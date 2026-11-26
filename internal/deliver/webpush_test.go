package deliver

import (
	"context"
	"crypto/ecdh"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"log/slog"
	"net/http/httptest"
	"net/url"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"

	"github.com/rezify-labs/rezify/internal/credentials"
	"github.com/rezify-labs/rezify/internal/pipeline"
	"github.com/rezify-labs/rezify/internal/provider"
	"github.com/rezify-labs/rezify/internal/provider/unifiedpush"
	"github.com/rezify-labs/rezify/internal/provider/webpush"
	"github.com/rezify-labs/rezify/internal/queue"
	"github.com/rezify-labs/rezify/internal/store/db"
	"github.com/rezify-labs/rezify/test/fakeproviders"
)

func TestDeliversThroughWebPush(t *testing.T) {
	f := setup(t, "demo-project", fakeproviders.Behavior{})
	fake := fakeproviders.NewWebPush(fakeproviders.Behavior{})
	srv := httptest.NewTLSServer(fake.Handler())
	defer srv.Close()
	u, _ := url.Parse(srv.URL)
	f.o.Factories["webpush"] = webpush.New(webpush.Options{AllowedHosts: []string{u.Host}, Client: srv.Client()})
	c, _ := webpush.Generate("mailto:ops@example.com")
	cred, _ := json.Marshal(c)
	ctx := context.Background()
	if err := credentials.New(f.st, keys).Save(ctx, f.env, "webpush", cred, "test", "test"); err != nil {
		t.Fatal(err)
	}
	k, _ := ecdh.P256().GenerateKey(rand.Reader)
	auth := make([]byte, 16)
	_, _ = rand.Read(auth)
	tok := `{"endpoint":"` + srv.URL + `/push/one","keys":{"p256dh":"` + base64.RawURLEncoding.EncodeToString(k.PublicKey().Bytes()) +
		`","auth":"` + base64.RawURLEncoding.EncodeToString(auth) + `"}}`
	var d device
	if err := f.st.InEnv(ctx, f.env, func(q *db.Queries) error {
		s, err := q.UpsertSubscriber(ctx, db.UpsertSubscriberParams{ID: uuid.Must(uuid.NewV7()), EnvID: f.env, ExternalID: uuid.NewString(), Attributes: []byte(`{}`)})
		if err != nil {
			return err
		}
		row, err := q.UpsertDevice(ctx, db.UpsertDeviceParams{ID: uuid.Must(uuid.NewV7()), EnvID: f.env, SubscriberID: &s.ID, Platform: "web", Provider: "webpush", Token: tok})
		d = device{sub: s.ID, id: row.ID, token: tok}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	id, at := f.notification(t, "")
	j := pipeline.DeliveryJob{NotificationID: id, EnvID: f.env, CreatedAt: at, Provider: "webpush", Devices: []pipeline.DeliveryDevice{{ID: d.id, SubscriberID: d.sub}}}
	b, _ := json.Marshal(j)
	if err := Handler(f.o)(ctx, queue.Job{ID: "w", Queue: pipeline.DeliveryQueue("webpush"), Lane: queue.LaneBulk, Payload: b}); err != nil {
		t.Fatal(err)
	}
	if n := fake.Stats().Accepted.Load(); n != 1 {
		t.Fatalf("the push service accepted %d", n)
	}
	if c := f.counts(t, id); c["sent"] != 1 {
		t.Fatalf("recorded %v", c)
	}
}

// A de-Googled phone is sent to through its UnifiedPush server, once an admin has allowed
// the server; before that its delivery fails without a request.
func TestDeliversThroughUnifiedPush(t *testing.T) {
	f := setup(t, "demo-project", fakeproviders.Behavior{})
	fake := fakeproviders.NewWebPush(fakeproviders.Behavior{})
	srv := httptest.NewTLSServer(fake.Handler())
	defer srv.Close()
	u, _ := url.Parse(srv.URL)
	var hosts atomic.Value
	hosts.Store([]string{})
	f.o.Factories["unifiedpush"] = unifiedpush.New(unifiedpush.Options{Hosts: func() ([]string, bool) { return hosts.Load().([]string), true }, Client: srv.Client()})
	c, _ := webpush.Generate("mailto:ops@example.com")
	cred, _ := json.Marshal(c)
	ctx := context.Background()
	if err := credentials.New(f.st, keys).Save(ctx, f.env, "unifiedpush", cred, "test", "test"); err != nil {
		t.Fatal(err)
	}
	k, _ := ecdh.P256().GenerateKey(rand.Reader)
	auth := make([]byte, 16)
	_, _ = rand.Read(auth)
	tok := `{"endpoint":"` + srv.URL + `/push/up1","keys":{"p256dh":"` + base64.RawURLEncoding.EncodeToString(k.PublicKey().Bytes()) +
		`","auth":"` + base64.RawURLEncoding.EncodeToString(auth) + `"}}`
	var d device
	if err := f.st.InEnv(ctx, f.env, func(q *db.Queries) error {
		s, err := q.UpsertSubscriber(ctx, db.UpsertSubscriberParams{ID: uuid.Must(uuid.NewV7()), EnvID: f.env, ExternalID: uuid.NewString(), Attributes: []byte(`{}`)})
		if err != nil {
			return err
		}
		row, err := q.UpsertDevice(ctx, db.UpsertDeviceParams{ID: uuid.Must(uuid.NewV7()), EnvID: f.env, SubscriberID: &s.ID, Platform: "android", Provider: "unifiedpush", Token: tok})
		d = device{sub: s.ID, id: row.ID, token: tok}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	deliver := func() (uuid.UUID, map[string]int64) {
		id, at := f.notification(t, "")
		j := pipeline.DeliveryJob{NotificationID: id, EnvID: f.env, CreatedAt: at, Provider: "unifiedpush", Devices: []pipeline.DeliveryDevice{{ID: d.id, SubscriberID: d.sub}}}
		b, _ := json.Marshal(j)
		if err := Handler(f.o)(ctx, queue.Job{ID: id.String(), Queue: pipeline.DeliveryQueue("unifiedpush"), Lane: queue.LaneBulk, Payload: b}); err != nil {
			t.Fatal(err)
		}
		return id, f.counts(t, id)
	}
	if _, c := deliver(); c["failed"] != 1 || fake.Stats().Accepted.Load() != 0 {
		t.Fatalf("server not allowed: recorded %v, accepted %d", c, fake.Stats().Accepted.Load())
	}
	hosts.Store([]string{u.Host})
	if _, c := deliver(); c["sent"] != 1 || fake.Stats().Accepted.Load() != 1 {
		t.Fatalf("server allowed: recorded %v, accepted %d", c, fake.Stats().Accepted.Load())
	}
}

// errorCount counts error-level log records.
type errorCount struct{ n *atomic.Int32 }

func (e errorCount) Enabled(context.Context, slog.Level) bool { return true }
func (e errorCount) Handle(_ context.Context, r slog.Record) error {
	if r.Level >= slog.LevelError {
		e.n.Add(1)
	}
	return nil
}
func (e errorCount) WithAttrs([]slog.Attr) slog.Handler { return e }
func (e errorCount) WithGroup(string) slog.Handler      { return e }

// refusingSender refuses one token's credential and sends the rest.
type refusingSender struct{ refused map[string]bool }

func (r refusingSender) Send(_ context.Context, t provider.Target, _ pipeline.Message) provider.Result {
	if r.refused[t.Token] {
		return provider.Result{Class: provider.Credential, Detail: "403"}
	}
	return provider.Result{Class: provider.Sent, MessageID: "m"}
}

// Anyone can register a web push subscription that its push service refuses: one such
// device in a job must not raise an error about the environment's credential.
func TestOneRefusedDeviceIsNotACredentialError(t *testing.T) {
	f := setup(t, "demo-project", fakeproviders.Behavior{})
	ds := f.devices(t, 4)
	for _, c := range []struct {
		refused    int
		wantErrors int32
	}{{1, 0}, {4, 1}} {
		refused := map[string]bool{}
		for _, d := range ds[:c.refused] {
			refused[d.token] = true
		}
		n := &atomic.Int32{}
		o := f.o
		o.Log = slog.New(errorCount{n})
		o.Factories = map[string]provider.Factory{"fcm": func([]byte) (provider.Sender, error) { return refusingSender{refused}, nil }}
		id, at := f.notification(t, "")
		if err := Handler(o)(context.Background(), job(t, id, at, f.env, ds, 0)); err != nil {
			t.Fatal(err)
		}
		if got := f.counts(t, id); got["failed"] != int64(c.refused) || got["sent"] != int64(4-c.refused) {
			t.Fatalf("%d refused: recorded %v", c.refused, got)
		}
		if n.Load() != c.wantErrors {
			t.Errorf("%d of 4 refused: %d error logs, want %d", c.refused, n.Load(), c.wantErrors)
		}
	}
}
