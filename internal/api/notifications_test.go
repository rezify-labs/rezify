package api_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/rezify-labs/rezify/internal/api"
	"github.com/rezify-labs/rezify/internal/auth"
	"github.com/rezify-labs/rezify/internal/pipeline"
	"github.com/rezify-labs/rezify/internal/queue"
	"github.com/rezify-labs/rezify/internal/queue/memqueue"
	"github.com/rezify-labs/rezify/internal/store/db"
	"github.com/rezify-labs/rezify/internal/store/storetest"
)

func (f fixture) laneKey(t *testing.T, env uuid.UUID, lane string, scopes ...string) string {
	t.Helper()
	k, _, err := f.authn.CreateKey(context.Background(), auth.CreateKeyRequest{ServiceID: f.svc, EnvIDs: []uuid.UUID{env}, Scopes: scopes, Lane: lane, Actor: "test"})
	if err != nil {
		t.Fatal(err)
	}
	return k
}

func (f fixture) notifURL(env uuid.UUID) string {
	return f.url + "/v1/environments/" + env.String() + "/notifications"
}

type sendResult struct {
	Notification struct {
		ID     string `json:"id"`
		Status string `json:"status"`
		Lane   string `json:"lane"`
	} `json:"notification"`
	Duplicate bool `json:"duplicate"`
}

func send(t *testing.T, f fixture, key, body string) (int, sendResult, string) {
	t.Helper()
	code, raw := call(t, http.MethodPost, f.notifURL(f.dev), key, body)
	var r sendResult
	if code == 200 {
		if err := json.Unmarshal([]byte(raw), &r); err != nil {
			t.Fatalf("%s: %v", raw, err)
		}
	}
	return code, r, raw
}

const okBody = `{"audience":{"subscribers":{"externalIds":["u1","u2"]}},"content":{"title":"Hi","body":"There"}}`

// A broadcast still goes through the planner, which pages through every subscriber.
func TestBroadcastIsQueuedForThePlanner(t *testing.T) {
	q := memqueue.New()
	f := setupWith(t, api.Options{Queue: q})
	k := f.key(t, f.dev, auth.ScopeSend)
	code, r, raw := send(t, f, k, `{"audience":{"all":true},"content":{"title":"Hi"},"lane":"LANE_BULK"}`)
	if code != 200 || r.Notification.Status != "NOTIFICATION_STATUS_ACCEPTED" {
		t.Fatalf("send: %d %s", code, raw)
	}
	if jobs := planJobs(t, q); len(jobs) != 1 || jobs[0].NotificationID != uuid.MustParse(r.Notification.ID) {
		t.Fatalf("plan jobs = %+v", jobs)
	}
	if jobs := batchJobs(t, q); len(jobs) != 0 {
		t.Fatalf("batch jobs = %+v, want none from the API", jobs)
	}
}

// outbox lists the outbox rows for ids (older_than 0 sees every row).
func (f fixture) outbox(t *testing.T) map[uuid.UUID]bool {
	t.Helper()
	ctx := context.Background()
	out := map[uuid.UUID]bool{}
	if err := f.st.Admin(ctx, func(q *db.Queries) error {
		rows, err := q.ListStaleOutbox(ctx, db.ListStaleOutboxParams{OlderThanSeconds: 0, Limit: 10_000})
		for _, r := range rows {
			out[r.NotificationID] = true
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return out
}

func planJobs(t *testing.T, q queue.Driver) []pipeline.PlanJob {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	var mu sync.Mutex
	var got []pipeline.PlanJob
	_ = q.Consume(ctx, queue.ConsumeOptions{Queue: pipeline.QueuePlan, Concurrency: 4}, func(_ context.Context, j queue.Job) error {
		p, err := pipeline.DecodePlan(j.Payload)
		if err != nil {
			t.Error(err)
		}
		mu.Lock()
		got = append(got, p)
		mu.Unlock()
		return nil
	})
	return got
}

func batchJobs(t *testing.T, q queue.Driver) []pipeline.BatchJob {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	var mu sync.Mutex
	var got []pipeline.BatchJob
	_ = q.Consume(ctx, queue.ConsumeOptions{Queue: pipeline.QueueBatch, Concurrency: 4}, func(_ context.Context, j queue.Job) error {
		b, err := pipeline.DecodeBatch(j.Payload)
		if err != nil {
			t.Error(err)
		}
		mu.Lock()
		got = append(got, b)
		mu.Unlock()
		return nil
	})
	return got
}

// A list of subscribers is one batch: the API plans it itself and queues the batch
// straight to the worker, skipping the planner's lease and its three writes (found by
// the 1.8 load tests: the planner held transactional sends back by seconds).
func TestListNotificationIsQueuedStraightToTheWorker(t *testing.T) {
	q := memqueue.New()
	f := setupWith(t, api.Options{Queue: q})
	k := f.key(t, f.dev, auth.ScopeSend)
	code, r, raw := send(t, f, k, okBody)
	if code != 200 || r.Notification.Status != "NOTIFICATION_STATUS_PLANNED" || r.Notification.Lane != "LANE_BULK" || r.Duplicate {
		t.Fatalf("send: %d %s", code, raw)
	}
	id := uuid.MustParse(r.Notification.ID)
	if jobs := planJobs(t, q); len(jobs) != 0 {
		t.Fatalf("plan jobs = %+v, want none", jobs)
	}
	jobs := batchJobs(t, q)
	if len(jobs) != 1 || jobs[0].NotificationID != id || jobs[0].EnvID != f.dev || !jobs[0].List || jobs[0].Seq != 0 {
		t.Fatalf("batch jobs = %+v", jobs)
	}
	if f.outbox(t)[id] {
		t.Fatal("outbox row left behind after the batch job was queued")
	}
	code, raw = call(t, http.MethodGet, f.notifURL(f.dev)+"/"+id.String(), k, "")
	if code != 200 || !strings.Contains(raw, id.String()) || !strings.Contains(raw, "PLANNED") {
		t.Fatalf("get: %d %s", code, raw)
	}
	// Outcomes recorded by provider workers are counted.
	ctx0 := context.Background()
	if err := f.st.InEnv(ctx0, f.dev, func(qq *db.Queries) error {
		return qq.InsertDeliveries(ctx0, db.InsertDeliveriesParams{
			Ids: []uuid.UUID{uuid.Must(uuid.NewV7()), uuid.Must(uuid.NewV7())}, EnvID: f.dev, NotificationID: id, Provider: "fcm",
			SubscriberIds: []uuid.UUID{uuid.New(), uuid.New()}, DeviceIds: []uuid.UUID{uuid.New(), uuid.New()},
			Statuses: []string{"sent", "invalid"}, ErrorClasses: []string{"", ""}, ProviderMessageIds: []string{"m", ""}, Attempts: []int32{1, 1},
		})
	}); err != nil {
		t.Fatal(err)
	}
	_, raw = call(t, http.MethodGet, f.notifURL(f.dev)+"/"+id.String(), k, "")
	var got struct {
		Deliveries struct{ Sent, Invalid, Failed string }
	}
	if err := json.Unmarshal([]byte(raw), &got); err != nil || got.Deliveries.Sent != "1" || got.Deliveries.Invalid != "1" || got.Deliveries.Failed != "0" {
		t.Fatalf("get with outcomes: %s", raw)
	}
	// Stored as sent.
	var n db.Notification
	ctx := context.Background()
	_ = f.st.InEnv(ctx, f.dev, func(qq *db.Queries) error {
		var err error
		n, err = qq.GetNotification(ctx, db.GetNotificationParams{EnvID: f.dev, ID: id, CreatedAt: jobs[0].CreatedAt})
		return err
	})
	var aud pipeline.Audience
	var c pipeline.Content
	_ = json.Unmarshal(n.Audience, &aud)
	_ = json.Unmarshal(n.Content, &c)
	if len(aud.Subscribers) != 2 || c.Title != "Hi" || n.ServiceID == nil || *n.ServiceID != f.svc {
		t.Fatalf("stored audience %+v content %+v service %v", aud, c, n.ServiceID)
	}
}

type downQueue struct{ queue.Driver }

func (downQueue) Enqueue(context.Context, queue.Message) (string, error) {
	return "", errors.New("redis down")
}

// An accepted notification must survive a queue outage: its outbox row stays for the
// scheduler's sweeper.
func TestAcceptedNotificationSurvivesAQueueOutage(t *testing.T) {
	f := setupWith(t, api.Options{Queue: downQueue{memqueue.New()}})
	code, r, raw := send(t, f, f.key(t, f.dev, auth.ScopeSend), okBody)
	if code != 200 {
		t.Fatalf("send with the queue down: %d %s; the notification is stored, so it must be accepted", code, raw)
	}
	if !f.outbox(t)[uuid.MustParse(r.Notification.ID)] {
		t.Fatal("no outbox row: the notification would be lost")
	}
}

func TestIdempotencyKey(t *testing.T) {
	q := memqueue.New()
	f := setupWith(t, api.Options{Queue: q})
	k := f.key(t, f.dev, auth.ScopeSend)
	body := `{"audience":{"all":true},"content":{"title":"Once"},"idempotencyKey":"order-1"}`
	var wg sync.WaitGroup
	ids := make([]string, 10)
	dups := make([]bool, 10)
	for i := range 10 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			code, r, raw := send(t, f, k, body)
			if code != 200 {
				t.Errorf("send %d: %d %s", i, code, raw)
			}
			ids[i], dups[i] = r.Notification.ID, r.Duplicate
		}()
	}
	wg.Wait()
	first := 0
	for i := range ids {
		if ids[i] != ids[0] {
			t.Fatalf("concurrent sends with one key made different notifications: %v", ids)
		}
		if !dups[i] {
			first++
		}
	}
	if first != 1 {
		t.Fatalf("%d requests reported as the original, want 1", first)
	}
	if jobs := planJobs(t, q); len(jobs) != 1 {
		t.Fatalf("%d plan jobs, want 1", len(jobs))
	}
	// The same key in another environment is a different notification.
	code, r, _ := func() (int, sendResult, string) {
		c, raw := call(t, http.MethodPost, f.notifURL(f.prod), f.key(t, f.prod, auth.ScopeSend), body)
		var res sendResult
		_ = json.Unmarshal([]byte(raw), &res)
		return c, res, raw
	}()
	if code != 200 || r.Duplicate || r.Notification.ID == ids[0] {
		t.Fatalf("same key in another environment: %d duplicate=%v", code, r.Duplicate)
	}
}

func TestLanes(t *testing.T) {
	f := setupWith(t, api.Options{})
	tx := f.laneKey(t, f.dev, "transactional", auth.ScopeSend)
	if code, _, raw := send(t, f, tx, okBody); code != 403 {
		t.Fatalf("transactional-only key sending bulk (the default): %d %s", code, raw)
	}
	code, r, raw := send(t, f, tx, strings.Replace(okBody, `{"audience"`, `{"lane":"LANE_TRANSACTIONAL","audience"`, 1))
	if code != 200 || r.Notification.Lane != "LANE_TRANSACTIONAL" {
		t.Fatalf("transactional send: %d %s", code, raw)
	}
}

func TestSendNotificationValidation(t *testing.T) {
	f := setupWith(t, api.Options{})
	k := f.key(t, f.dev, auth.ScopeSend)
	many := make([]string, 1001)
	for i := range many {
		many[i] = fmt.Sprintf(`"u%d"`, i)
	}
	locales := make([]string, 51)
	for i := range locales {
		locales[i] = fmt.Sprintf(`"x%c%c":{"title":"t"}`, 'a'+i/26, 'a'+i%26)
	}
	aud := `"audience":{"all":true}`
	long := make([]string, 300)
	for i := range long {
		long[i] = `"` + fmt.Sprint(i) + strings.Repeat("x", 250) + `"`
	}
	longIDs := strings.Join(long, ",")
	for name, body := range map[string]string{
		"no audience":           `{"content":{"title":"t"}}`,
		"all false":             `{"audience":{"all":false},"content":{"title":"t"}}`,
		"no subscribers":        `{"audience":{"subscribers":{}},"content":{"title":"t"}}`,
		"1001 subscribers":      `{"audience":{"subscribers":{"externalIds":[` + strings.Join(many, ",") + `]}},"content":{"title":"t"}}`,
		"empty content":         `{` + aud + `,"content":{}}`,
		"http image":            `{` + aud + `,"content":{"title":"t","imageUrl":"http://x.example/a.png"}}`,
		"image with userinfo":   `{` + aud + `,"content":{"title":"t","imageUrl":"https://u:p@x.example/a.png"}}`,
		"reserved data key":     `{` + aud + `,"content":{"title":"t","data":{"from":"x"}}}`,
		"google. data key":      `{` + aud + `,"content":{"title":"t","data":{"google.c":"x"}}}`,
		"aps data key":          `{` + aud + `,"content":{"title":"t","data":{"aps":"x"}}}`,
		"rezify_ data key":      `{` + aud + `,"content":{"title":"t","data":{"rezify_nid":"x"}}}`,
		"too large":             `{` + aud + `,"content":{"title":"t","body":"` + strings.Repeat("b", 3500) + `"}}`,
		"too large in a locale": `{` + aud + `,"content":{"title":"t","localized":{"bn":{"body":"` + strings.Repeat("ব", 1200) + `"}}}}`,
		"bad locale":            `{` + aud + `,"content":{"title":"t","localized":{"not a locale":{"title":"x"}}}}`,
		"empty variant":         `{` + aud + `,"content":{"title":"t","localized":{"bn":{}}}}`,
		"51 locales":            `{` + aud + `,"content":{"title":"t","localized":{` + strings.Join(locales, ",") + `}}}`,
		"NUL in title":          `{` + aud + `,"content":{"title":"a\u0000b"}}`,
		"long idempotency key":  `{` + aud + `,"content":{"title":"t"},"idempotencyKey":"` + strings.Repeat("k", 256) + `"}`,
		"unknown lane":          `{"lane":7,` + aud + `,"content":{"title":"t"}}`,
		"all on transactional":  `{"lane":"LANE_TRANSACTIONAL",` + aud + `,"content":{"title":"t"}}`,
		"audience too large":    `{"audience":{"subscribers":{"externalIds":[` + longIDs + `]}},"content":{"title":"t"}}`,
		"locale key too long":   `{` + aud + `,"content":{"title":"t","localized":{"` + "aa-" + strings.Repeat("abcdefgh-", 4) + `xy":{"title":"x"}}}}`, // valid shape, 41 characters
	} {
		code, _, raw := send(t, f, k, body)
		if code != 400 {
			t.Errorf("%s: %d %s, want 400", name, code, raw)
		}
		if name == "audience too large" && !strings.Contains(raw, "60,000 bytes") {
			t.Errorf("an oversized audience reached the database instead of being refused up front: %s", raw)
		}
	}
}

func TestNotificationAccess(t *testing.T) {
	f := setupWith(t, api.Options{})
	sender := f.key(t, f.dev, auth.ScopeSend)
	if code, _, _ := send(t, f, f.key(t, f.dev, auth.ScopeSubscribersWrite), okBody); code != 403 {
		t.Fatalf("key without notifications:send: %d", code)
	}
	if code, _ := call(t, http.MethodPost, f.notifURL(f.prod), sender, okBody); code != 403 {
		t.Fatalf("key for another environment: %d", code)
	}
	_, r, _ := send(t, f, sender, okBody)
	prodKey := f.key(t, f.prod, auth.ScopeSend)
	for name, url := range map[string]string{
		"another environment's notification": f.notifURL(f.prod) + "/" + r.Notification.ID,
		"unknown id":                         f.notifURL(f.dev) + "/" + uuid.Must(uuid.NewV7()).String(),
		"not a UUIDv7":                       f.notifURL(f.dev) + "/" + uuid.NewString(),
	} {
		key := sender
		if strings.Contains(name, "another") {
			key = prodKey
		}
		code, raw := call(t, http.MethodGet, url, key, "")
		if code != 404 || strings.Contains(raw, r.Notification.ID) {
			t.Errorf("%s: %d %s, want 404 without the id", name, code, raw)
		}
	}
}

// The trigger falls back to creating partitions when an insert lands outside them; this
// checks that PostgreSQL reports that case the way the API detects it.
func TestInsertOutsidePartitionsIsDetectable(t *testing.T) {
	f := setupWith(t, api.Options{})
	ctx := context.Background()
	err := f.st.InEnv(ctx, f.dev, func(q *db.Queries) error {
		return q.InsertNotification(ctx, db.InsertNotificationParams{
			ID: uuid.Must(uuid.NewV7()), EnvID: f.dev, Lane: "bulk", Audience: []byte(`{"all":true}`), Content: []byte(`{"title":"x"}`),
			CreatedAt: time.Now().AddDate(3, 0, 0),
		})
	})
	var pg *pgconn.PgError
	if !errors.As(err, &pg) || pg.Code != "23514" || pg.TableName != "notifications" || pg.ConstraintName != "" {
		t.Fatalf("insert three years ahead: %v; the API's noPartition check would miss it", err)
	}
}

// Idempotency keys belong to a service: another backend in the same environment cannot
// claim a key first and so swallow this service's sends.
func TestIdempotencyKeysAreScopedToTheService(t *testing.T) {
	f := setupWith(t, api.Options{})
	mine := f.key(t, f.dev, auth.ScopeSend)
	other := f.svc
	f.svc = storetest.NewService(t, f.st)
	theirs := f.key(t, f.dev, auth.ScopeSend)
	f.svc = other
	body := `{"audience":{"subscribers":{"externalIds":["u"]}},"content":{"title":"t"},"idempotencyKey":"otp-u"}`
	_, a, _ := send(t, f, theirs, body)
	code, b, raw := send(t, f, mine, body)
	if code != 200 || b.Duplicate || b.Notification.ID == a.Notification.ID {
		t.Fatalf("another service's key swallowed this send: %d %s", code, raw)
	}
}
