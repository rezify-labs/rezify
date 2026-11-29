package api_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/rezify-labs/rezify/internal/api"
	"github.com/rezify-labs/rezify/internal/auth"
	"github.com/rezify-labs/rezify/internal/idv"
	"github.com/rezify-labs/rezify/internal/ratelimit"
	"github.com/rezify-labs/rezify/internal/store/db"
	"github.com/rezify-labs/rezify/internal/store/storetest"
)

type inboxList struct {
	Items []struct {
		NotificationID string            `json:"notificationId"`
		Title          string            `json:"title"`
		Body           string            `json:"body"`
		Data           map[string]string `json:"data"`
		Category       string            `json:"category"`
		CreatedAt      time.Time         `json:"createdAt"`
		Read           bool              `json:"read"`
		Archived       bool              `json:"archived"`
	} `json:"items"`
	NextPageToken string `json:"nextPageToken"`
	Unread        int    `json:"unread"`
}

const inboxRPC = "/rezify.v1.ClientService/"

// inboxUser is a verified user with a subscriber row.
func inboxUser(t *testing.T, f fixture, env uuid.UUID, secret []byte, locale, attrs string) (*identity, uuid.UUID) {
	t.Helper()
	ext := "inbox-" + uuid.NewString()
	var loc *string
	if locale != "" {
		loc = &locale
	}
	var id uuid.UUID
	if err := f.st.InEnv(context.Background(), env, func(q *db.Queries) error {
		s, err := q.UpsertSubscriber(context.Background(), db.UpsertSubscriberParams{ID: uuid.Must(uuid.NewV7()), EnvID: env, ExternalID: ext, Locale: loc, Attributes: []byte(attrs)})
		id = s.ID
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return &identity{ext, idv.Sign(secret, ext)}, id
}

// deliverToInbox stores a notification and its items, as the batch worker does.
func deliverToInbox(t *testing.T, f fixture, env uuid.UUID, content string, subs ...uuid.UUID) uuid.UUID {
	t.Helper()
	id := uuid.Must(uuid.NewV7())
	sec, nsec := id.Time().UnixTime()
	at := time.Unix(sec, nsec).UTC().Truncate(time.Millisecond)
	ctx := context.Background()
	if err := f.st.InEnv(ctx, env, func(q *db.Queries) error {
		if err := q.InsertNotification(ctx, db.InsertNotificationParams{ID: id, EnvID: env, Lane: "bulk", Audience: []byte(`{"all":true}`), Content: []byte(content), CreatedAt: at}); err != nil {
			return err
		}
		return q.InsertInboxItems(ctx, db.InsertInboxItemsParams{EnvID: env, NotificationID: id, CreatedAt: at, SubscriberIds: subs})
	}); err != nil {
		t.Fatal(err)
	}
	return id
}

func listInbox(t *testing.T, f fixture, pk string, who *identity, body string) inboxList {
	t.Helper()
	code, _, b := clientCall(t, f, inboxRPC+"ListInbox", pk, who, body)
	if code != http.StatusOK {
		t.Fatalf("ListInbox %s: %d %s", body, code, b)
	}
	var out inboxList
	if err := json.Unmarshal([]byte(b), &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func inboxIDs(l inboxList) []string {
	out := []string{}
	for _, it := range l.Items {
		out = append(out, it.NotificationID)
	}
	return out
}

func TestInboxListsAndChangesOnlyTheCallersItems(t *testing.T) {
	f := clientSetup(t, api.Options{})
	pk, secret := storetest.PublicKey(t, f.st, f.prod), f.secret(t, f.prod)
	alice, aliceID := inboxUser(t, f, f.prod, secret, "bn-BD", `{"name":"Alice"}`)
	bob, bobID := inboxUser(t, f, f.prod, secret, "", `{}`)
	one := deliverToInbox(t, f, f.prod, `{"title":"one","body":"b","data":{"k":"v"},"category":"orders","localized":{"bn":{"title":"এক"},"fr":{"title":"un"}}}`, aliceID, bobID)
	time.Sleep(2 * time.Millisecond)
	two := deliverToInbox(t, f, f.prod, `{"title":"Hi {{subscriber.name}}","templated":true}`, aliceID)

	l := listInbox(t, f, pk, alice, `{}`)
	if len(l.Items) != 2 || l.Unread != 2 || l.NextPageToken != "" {
		t.Fatalf("alice: %+v", l)
	}
	if l.Items[0].NotificationID != two.String() || l.Items[0].Title != "Hi Alice" {
		t.Errorf("newest first, rendered for her: %+v", l.Items[0])
	}
	if it := l.Items[1]; it.Title != "এক" || it.Body != "b" || it.Data["k"] != "v" || it.Category != "orders" || it.Read {
		t.Errorf("her locale's variant: %+v", it)
	}
	if b := listInbox(t, f, pk, bob, `{}`); len(b.Items) != 1 || b.Items[0].Title != "one" {
		t.Errorf("bob: %+v", b)
	}

	// Pages.
	p1 := listInbox(t, f, pk, alice, `{"pageSize":1}`)
	p2 := listInbox(t, f, pk, alice, `{"pageSize":1,"pageToken":"`+p1.NextPageToken+`"}`)
	if len(p1.Items) != 1 || len(p2.Items) != 1 || p1.Items[0].NotificationID != two.String() || p2.Items[0].NotificationID != one.String() || p2.NextPageToken != "" {
		t.Errorf("pages %+v %+v", p1, p2)
	}

	update := func(who *identity, action string, ids ...uuid.UUID) (int, string) {
		js, _ := json.Marshal(ids)
		code, _, b := clientCall(t, f, inboxRPC+"UpdateInbox", pk, who, fmt.Sprintf(`{"notificationIds":%s,"action":"INBOX_ACTION_%s"}`, js, action))
		return code, strings.ReplaceAll(b, " ", "") // protojson adds spaces at random
	}
	// Bob cannot touch what only Alice has, and the answer does not say so.
	if code, b := update(bob, "ARCHIVE", two); code != http.StatusOK || b != `{"unread":1}` {
		t.Errorf("another user's item: %d %s", code, b)
	}
	if code, b := update(alice, "READ", one, uuid.New()); code != http.StatusOK || b != `{"unread":1}` {
		t.Errorf("read: %d %s", code, b)
	}
	if b := listInbox(t, f, pk, bob, `{}`); b.Unread != 1 {
		t.Errorf("reading Alice's item changed Bob's: %+v", b)
	}
	if u := listInbox(t, f, pk, alice, `{"view":"INBOX_VIEW_UNREAD"}`); len(u.Items) != 1 || u.Items[0].NotificationID != two.String() {
		t.Errorf("unread view: %+v", u)
	}
	update(alice, "UNREAD", one)
	update(alice, "ARCHIVE", one)
	if l := listInbox(t, f, pk, alice, `{}`); len(l.Items) != 1 || l.Unread != 1 {
		t.Errorf("after archiving: %+v", l)
	}
	if a := listInbox(t, f, pk, alice, `{"view":"INBOX_VIEW_ARCHIVED"}`); len(a.Items) != 1 || !a.Items[0].Read || !a.Items[0].Archived {
		t.Errorf("archive: %+v", a)
	}
	update(alice, "UNARCHIVE", one)
	if got := inboxIDs(listInbox(t, f, pk, alice, `{}`)); strings.Join(got, ",") != two.String()+","+one.String() {
		t.Errorf("after unarchiving: %v", got)
	}

	// Mark all read stops at what the user has seen.
	seen := listInbox(t, f, pk, alice, `{}`).Items[0].CreatedAt
	time.Sleep(2 * time.Millisecond)
	three := deliverToInbox(t, f, f.prod, `{"title":"three"}`, aliceID)
	if code, _, b := clientCall(t, f, inboxRPC+"MarkAllInboxRead", pk, alice, `{"before":"`+seen.Format(time.RFC3339Nano)+`"}`); code != http.StatusOK || strings.ReplaceAll(b, " ", "") != `{"unread":1}` {
		t.Errorf("mark all read: %d %s", code, b)
	}
	if u := listInbox(t, f, pk, alice, `{"view":"INBOX_VIEW_UNREAD"}`); len(u.Items) != 1 || u.Items[0].NotificationID != three.String() {
		t.Errorf("left unread: %+v", u)
	}
	// Another environment's key sees none of it.
	devSecret := f.secret(t, f.dev)
	if l := listInbox(t, f, storetest.PublicKey(t, f.st, f.dev), &identity{alice.id, idv.Sign(devSecret, alice.id)}, `{}`); len(l.Items) != 0 || l.Unread != 0 {
		t.Errorf("development sees production's inbox: %+v", l)
	}
}

func TestInboxRefusals(t *testing.T) {
	f := clientSetup(t, api.Options{})
	pk, secret := storetest.PublicKey(t, f.st, f.prod), f.secret(t, f.prod)
	u, _ := inboxUser(t, f, f.prod, secret, "", `{}`)
	many, _ := json.Marshal(make([]uuid.UUID, 51))
	for _, c := range []struct {
		name, method, body string
		who                *identity
		want               int
	}{
		{"anonymous list", "ListInbox", `{}`, nil, 403},
		{"anonymous update", "UpdateInbox", `{"notificationIds":["` + uuid.NewString() + `"],"action":"INBOX_ACTION_READ"}`, nil, 403},
		{"anonymous read all", "MarkAllInboxRead", `{"before":"2026-01-01T00:00:00Z"}`, nil, 403},
		{"wrong hash", "ListInbox", `{}`, &identity{u.id, strings.Repeat("0", 64)}, 401},
		{"page size", "ListInbox", `{"pageSize":51}`, u, 400},
		{"page token", "ListInbox", `{"pageToken":"x"}`, u, 400},
		{"view", "ListInbox", `{"view":9}`, u, 400},
		{"no ids", "UpdateInbox", `{"action":"INBOX_ACTION_READ"}`, u, 400},
		{"too many ids", "UpdateInbox", `{"notificationIds":` + string(many) + `,"action":"INBOX_ACTION_READ"}`, u, 400},
		{"not an id", "UpdateInbox", `{"notificationIds":["x"],"action":"INBOX_ACTION_READ"}`, u, 400},
		{"no action", "UpdateInbox", `{"notificationIds":["` + uuid.NewString() + `"]}`, u, 400},
		{"no before", "MarkAllInboxRead", `{}`, u, 400},
	} {
		if code, _, b := clientCall(t, f, inboxRPC+c.method, pk, c.who, c.body); code != c.want {
			t.Errorf("%s: %d %s, want %d", c.name, code, b, c.want)
		}
	}
	// A verified user nobody has stored yet has an empty inbox.
	ghost := "ghost-" + uuid.NewString()
	if l := listInbox(t, f, pk, &identity{ghost, idv.Sign(secret, ghost)}, `{}`); len(l.Items) != 0 || l.Unread != 0 {
		t.Errorf("ghost: %+v", l)
	}
}

func TestInboxLeavesOutWhatCannotBeShown(t *testing.T) {
	f := clientSetup(t, api.Options{})
	pk, secret := storetest.PublicKey(t, f.st, f.prod), f.secret(t, f.prod)
	u, id := inboxUser(t, f, f.prod, secret, "", `{}`)
	deliverToInbox(t, f, f.prod, `{"title":"{{subscriber.name}}","templated":true}`, id) // renders to nothing
	ok := deliverToInbox(t, f, f.prod, `{"title":"fine"}`, id)
	l := listInbox(t, f, pk, u, `{}`)
	if len(l.Items) != 1 || l.Items[0].NotificationID != ok.String() || l.Unread != 1 {
		t.Errorf("%+v; want the one item, and only it unread", l)
	}
}

// Two devices changing the same items in opposite orders must not deadlock.
func TestInboxChangesDoNotDeadlock(t *testing.T) {
	f := clientSetup(t, api.Options{})
	pk, secret := storetest.PublicKey(t, f.st, f.prod), f.secret(t, f.prod)
	u, id := inboxUser(t, f, f.prod, secret, "", `{}`)
	var ids []uuid.UUID
	for range 40 {
		ids = append(ids, deliverToInbox(t, f, f.prod, `{"title":"x"}`, id))
	}
	back := slices.Clone(ids)
	slices.Reverse(back)
	var wg sync.WaitGroup
	var failed atomic.Int32
	call := func(method, body string) {
		if code, _, _ := clientCall(t, f, inboxRPC+method, pk, u, body); code != http.StatusOK {
			failed.Add(1)
		}
	}
	for w := range 4 {
		wg.Go(func() {
			list := ids
			if w%2 == 1 {
				list = back
			}
			js, _ := json.Marshal(list)
			for i := range 30 {
				action := []string{"READ", "UNREAD", "ARCHIVE", "UNARCHIVE"}[(i+w)%4]
				call("UpdateInbox", fmt.Sprintf(`{"notificationIds":%s,"action":"INBOX_ACTION_%s"}`, js, action))
				call("MarkAllInboxRead", `{"before":"`+time.Now().UTC().Format(time.RFC3339)+`"}`)
			}
		})
	}
	wg.Wait()
	if n := failed.Load(); n != 0 {
		t.Errorf("%d calls failed", n)
	}
}

func TestInboxIsLimitedPerSubscriber(t *testing.T) {
	f := clientSetup(t, api.Options{Limiter: ratelimit.NewMemory(1000), InboxPerSubscriber: slow(1)})
	pk, secret := storetest.PublicKey(t, f.st, f.prod), f.secret(t, f.prod)
	a, _ := inboxUser(t, f, f.prod, secret, "", `{}`)
	b, _ := inboxUser(t, f, f.prod, secret, "", `{}`)
	listInbox(t, f, pk, a, `{}`)
	code, h, _ := clientCall(t, f, inboxRPC+"ListInbox", pk, a, `{}`)
	if code != http.StatusTooManyRequests || h.Get("Retry-After") == "" {
		t.Errorf("second call: %d", code)
	}
	listInbox(t, f, pk, b, `{}`)
}

// A send asks for the inbox itself, or its workflow does.
func TestSendWithInbox(t *testing.T) {
	f := setup(t)
	key := f.key(t, f.dev, auth.ScopeTemplatesWrite, auth.ScopeSend)
	_, r, raw := send(t, f, key, `{"audience":{"subscribers":{"externalIds":["u1"]}},"content":{"title":"x"},"inbox":true}`)
	if c, _ := f.stored(t, r.Notification.ID); !c.Inbox {
		t.Errorf("send with inbox: %s, stored %+v", raw, c)
	}
	_, r, _ = send(t, f, key, okBody)
	if c, _ := f.stored(t, r.Notification.ID); c.Inbox {
		t.Error("inbox is off by default")
	}
	if code, raw := call(t, http.MethodPut, f.envURL(f.dev, "/templates/promo"), key, `{"content":{"title":"Sale"}}`); code != http.StatusOK {
		t.Fatalf("save template: %d %s", code, raw)
	}
	wf := f.envURL(f.dev, "/workflows/promo")
	for _, on := range []bool{true, false} {
		if code, raw := call(t, http.MethodPut, wf, key, fmt.Sprintf(`{"workflow":{"category":"marketing","templateKey":"promo","inbox":%t}}`, on)); code != http.StatusOK {
			t.Fatalf("save workflow: %d %s", code, raw)
		}
		if _, raw := call(t, http.MethodGet, wf, key, ""); strings.Contains(strings.ReplaceAll(raw, " ", ""), `"inbox":true`) != on {
			t.Errorf("get workflow: %s, want inbox %t", raw, on)
		}
		_, r, raw := send(t, f, key, `{"audience":{"subscribers":{"externalIds":["u1"]}},"workflow":"promo"}`)
		if c, _ := f.stored(t, r.Notification.ID); c.Inbox != on {
			t.Errorf("workflow inbox %t: %s, stored %+v", on, raw, c)
		}
	}
}
