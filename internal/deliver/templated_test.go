package deliver

import (
	"context"
	"encoding/json"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/rezify-labs/rezify/internal/pipeline"
	"github.com/rezify-labs/rezify/internal/provider"
	"github.com/rezify-labs/rezify/internal/store/db"
	"github.com/rezify-labs/rezify/test/fakeproviders"
)

type capturingSender struct {
	mu   *sync.Mutex
	seen map[string]pipeline.Message // by token
}

func (c capturingSender) Send(_ context.Context, t provider.Target, m pipeline.Message) provider.Result {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.seen[t.Token] = m
	return provider.Result{Class: provider.Sent, MessageID: "m"}
}

func (f fixture) templatedNotification(t *testing.T, c pipeline.Content) (uuid.UUID, time.Time) {
	t.Helper()
	ctx := context.Background()
	id := uuid.Must(uuid.NewV7())
	sec, nsec := id.Time().UnixTime()
	at := time.Unix(sec, nsec).UTC().Truncate(time.Millisecond)
	body, _ := json.Marshal(c)
	if err := f.st.InEnv(ctx, f.env, func(q *db.Queries) error {
		return q.InsertNotification(ctx, db.InsertNotificationParams{ID: id, EnvID: f.env, Lane: "bulk", Audience: []byte(`{"all":true}`), Content: body, CreatedAt: at})
	}); err != nil {
		t.Fatal(err)
	}
	return id, at
}

func (f fixture) setAttributes(t *testing.T, d device, attrs string) {
	t.Helper()
	ctx := context.Background()
	if err := f.st.InEnv(ctx, f.env, func(q *db.Queries) error {
		s, err := q.GetSubscriberByID(ctx, db.GetSubscriberByIDParams{EnvID: f.env, ID: d.sub})
		if err != nil {
			return err
		}
		_, err = q.UpsertSubscriber(ctx, db.UpsertSubscriberParams{ID: s.ID, EnvID: f.env, ExternalID: s.ExternalID, Attributes: []byte(attrs)})
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

// A template that reads the subscriber is rendered for each one; one that cannot render
// fails that device as a bad request without sending.
func TestTemplatedContentIsRenderedPerSubscriber(t *testing.T) {
	f := setup(t, "demo-project", fakeproviders.Behavior{})
	cap := capturingSender{mu: &sync.Mutex{}, seen: map[string]pipeline.Message{}}
	f.o.Factories["fcm"] = func([]byte) (provider.Sender, error) { return cap, nil }
	ds := f.devices(t, 3)
	f.setAttributes(t, ds[0], `{"first_name":"Karim"}`)
	f.setAttributes(t, ds[1], `{"first_name":"Rahim"}`)
	f.setAttributes(t, ds[2], `{"first_name":"`+string(make([]byte, 0))+`x","big":"`+string(bytesOf('y', 3600))+`"}`)
	id, at := f.templatedNotification(t, pipeline.Content{
		Title: "Hi {{subscriber.first_name}}", Body: "Order #{{order}} {{subscriber.big}}",
		Templated: true, Payload: json.RawMessage(`{"order":42}`), Workflow: "orders", Category: "orders",
	})
	if err := Handler(f.o)(context.Background(), job(t, id, at, f.env, ds, 0)); err != nil {
		t.Fatal(err)
	}
	if m := cap.seen[ds[0].token]; m.Title != "Hi Karim" || m.Body != "Order #42 " {
		t.Errorf("first subscriber got %+v", m)
	}
	if m := cap.seen[ds[1].token]; m.Title != "Hi Rahim" {
		t.Errorf("second subscriber got %+v", m)
	}
	if _, sent := cap.seen[ds[2].token]; sent {
		t.Error("a message over 3.5 KB was sent")
	}
	if c := f.counts(t, id); c["sent"] != 2 || c["failed"] != 1 {
		t.Fatalf("recorded %v, want 2 sent and 1 failed", c)
	}
}

func bytesOf(b byte, n int) []byte {
	out := make([]byte, n)
	for i := range out {
		out[i] = b
	}
	return out
}

// A message that does not render is not handed on to the phone's other identities,
// which would fail the same way.
func TestRenderFailureIsNotHandedOn(t *testing.T) {
	f := setup(t, "demo-project", fakeproviders.Behavior{})
	sends := f.withXiaomi(t, provider.Result{Class: provider.Sent})
	sub, xiaomi, fcmID := f.xiaomiFirst(t)
	id, at := f.templatedNotification(t, pipeline.Content{
		Title: "{{subscriber.external_id}}{{big}}", Templated: true,
		Payload: json.RawMessage(`{"big":"` + string(bytesOf('z', 3600)) + `"}`),
	})
	if err := Handler(f.o)(context.Background(), xiaomiJob(t, id, at, f.env, sub, xiaomi, fcmID)); err != nil {
		t.Fatal(err)
	}
	if sends.Load() != 0 {
		t.Fatal("an unrenderable message was sent")
	}
	if n, err := f.q.Depth(context.Background(), pipeline.DeliveryQueue("fcm")); err != nil || n != 0 {
		t.Fatalf("handed on to FCM: %d jobs queued (%v)", n, err)
	}
	if c := f.counts(t, id); c["failed"] != 1 || c["replaced"] != 0 {
		t.Fatalf("recorded %v, want one failed phone", c)
	}
}
