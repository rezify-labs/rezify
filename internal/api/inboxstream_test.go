package api_test

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/rezify-labs/rezify/internal/api"
	"github.com/rezify-labs/rezify/internal/httpserver"
	"github.com/rezify-labs/rezify/internal/idv"
	"github.com/rezify-labs/rezify/internal/ratelimit"
	"github.com/rezify-labs/rezify/internal/realtime"
	"github.com/rezify-labs/rezify/internal/store/db"
	"github.com/rezify-labs/rezify/internal/store/storetest"
)

type streamServer struct {
	fixture
	hub *realtime.Hub
	bus *realtime.Memory
}

// streamSetup serves the API and streams as `serve --roles all` does, with short timeouts
// for ordinary requests.
func streamSetup(t *testing.T, o api.StreamOptions, ho realtime.HubOptions) streamServer {
	t.Helper()
	bus := realtime.NewMemory()
	f := clientSetup(t, api.Options{Bus: bus})
	log := slog.New(slog.DiscardHandler)
	ho.Count, ho.Log = api.CountUnread(f.st), log
	hub := realtime.NewHub(ho)
	o.Hub, o.IDVKeys = hub, testKeys
	srv := httpserver.New(httpserver.Options{Logger: log, Stream: api.NewInboxStream(f.st, log, o), StreamPath: api.InboxStreamPath})
	srv.ReadTimeout, srv.WriteTimeout = 300*time.Millisecond, 300*time.Millisecond
	srv.ConnContext = func(ctx context.Context, c net.Conn) context.Context {
		_ = c.(*net.TCPConn).SetWriteBuffer(4096) // so a reader that stops is noticed soon
		return ctx
	}
	ln, err := (&net.ListenConfig{}).Listen(context.Background(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv.RegisterOnShutdown(hub.Close)
	go func() { _ = srv.Serve(ln) }()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); _ = hub.Run(ctx, bus) }()
	t.Cleanup(func() {
		sctx, scancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer scancel()
		if err := srv.Shutdown(sctx); err != nil {
			t.Errorf("open streams held up the shutdown: %v", err)
		}
		cancel()
		<-done
	})
	s := streamServer{fixture: f, hub: hub, bus: bus}
	s.url = "http://" + ln.Addr().String()
	return s
}

type sse struct {
	resp  *http.Response
	lines chan string
	err   error // why it ended, once lines is closed
}

func openStream(t *testing.T, url, pk string, who *identity, h2 bool) (*sse, int, string) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, url+api.InboxStreamPath, nil)
	req.Header.Set(api.HeaderAppKey, pk)
	if who != nil {
		req.Header.Set(api.HeaderSubscriberID, who.id)
		if who.hash != "" {
			req.Header.Set(api.HeaderSubscriberHash, who.hash)
		}
	}
	p := new(http.Protocols)
	p.SetHTTP1(!h2)
	p.SetUnencryptedHTTP2(h2)
	tr := &http.Transport{Protocols: p}
	t.Cleanup(tr.CloseIdleConnections)
	resp, err := (&http.Client{Transport: tr}).Do(req)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = resp.Body.Close() })
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(resp.Body)
		return nil, resp.StatusCode, string(b) + resp.Header.Get("Retry-After")
	}
	s := &sse{resp: resp, lines: make(chan string, 1000)}
	go func() {
		defer close(s.lines)
		sc := bufio.NewScanner(resp.Body)
		for sc.Scan() {
			s.lines <- sc.Text()
		}
		s.err = sc.Err()
	}()
	return s, resp.StatusCode, ""
}

// event waits for a line that starts with prefix.
func (s *sse) event(t *testing.T, prefix string) string {
	t.Helper()
	end := time.After(10 * time.Second)
	for {
		select {
		case l, ok := <-s.lines:
			if !ok {
				t.Fatalf("stream ended; wanted %q", prefix)
			}
			if strings.HasPrefix(l, prefix) {
				return l
			}
		case <-end:
			t.Fatalf("no %q", prefix)
		}
	}
}

func (s *sse) unread(t *testing.T) int {
	t.Helper()
	var d struct{ Unread int }
	if err := json.Unmarshal([]byte(strings.TrimPrefix(s.event(t, "data: "), "data: ")), &d); err != nil {
		t.Fatal(err)
	}
	return d.Unread
}

func (s *sse) ended(t *testing.T) {
	t.Helper()
	end := time.After(10 * time.Second)
	for {
		select {
		case _, ok := <-s.lines:
			if !ok {
				return
			}
		case <-end:
			t.Fatal("the stream is still open")
		}
	}
}

func TestInboxStream(t *testing.T) {
	for _, h2 := range []bool{false, true} {
		t.Run(fmt.Sprintf("h2=%v", h2), func(t *testing.T) {
			f := streamSetup(t, api.StreamOptions{Heartbeat: 100 * time.Millisecond}, realtime.HubOptions{Interval: 10 * time.Millisecond})
			pk, secret := storetest.PublicKey(t, f.st, f.prod), f.secret(t, f.prod)
			alice, aliceID := inboxUser(t, f.fixture, f.prod, secret, "", `{}`)
			bob, _ := inboxUser(t, f.fixture, f.prod, secret, "", `{}`)
			deliverToInbox(t, f.fixture, f.prod, `{"title":"one"}`, aliceID)
			a, _, _ := openStream(t, f.url, pk, alice, h2)
			b, _, _ := openStream(t, f.url, pk, bob, h2)
			if a.resp.Header.Get("Content-Type") != "text/event-stream" || a.resp.Header.Get("Cache-Control") != "no-store" {
				t.Errorf("headers %v", a.resp.Header)
			}
			if a.unread(t) != 1 || b.unread(t) != 0 {
				t.Fatal("the first event is not the user's own count")
			}
			time.Sleep(700 * time.Millisecond) // past the server's read and write timeouts
			a.event(t, ": hb")
			id := deliverToInbox(t, f.fixture, f.prod, `{"title":"two"}`, aliceID)
			_ = f.bus.Publish(context.Background(), f.prod, []uuid.UUID{aliceID})
			if n := a.unread(t); n != 2 {
				t.Fatalf("unread %d", n)
			}
			select {
			case l := <-b.lines:
				if strings.HasPrefix(l, "event") {
					t.Error("bob heard of Alice's item")
				}
			default:
			}
		drained:
			for {
				select {
				case <-a.lines:
				default:
					break drained
				}
			}
			// Another device reads an item.
			if code, body := f.readInbox(t, pk, alice, id); code != http.StatusOK {
				t.Fatal(body)
			}
			if n := a.unread(t); n != 1 {
				t.Errorf("after reading: %d", n)
			}
		})
	}
}

// readInbox marks an item read through the API.
func (s streamServer) readInbox(t *testing.T, pk string, who *identity, id uuid.UUID) (int, string) {
	t.Helper()
	f := clientSetup(t, api.Options{Bus: s.bus}) // the same database and bus, another process
	code, _, body := clientCall(t, f, inboxRPC+"UpdateInbox", pk, who, `{"notificationIds":["`+id.String()+`"],"action":"INBOX_ACTION_READ"}`)
	return code, body
}

func TestInboxStreamRefuses(t *testing.T) {
	f := streamSetup(t, api.StreamOptions{Options: api.Options{
		Limiter: ratelimit.NewMemory(1000), InboxPerSubscriber: ratelimit.Limit{Rate: 0.01, Burst: 1}, ClientPerIP: ratelimit.Limit{Rate: 100, Burst: 100},
	}}, realtime.HubOptions{MaxPerIP: 1})
	pk, secret := storetest.PublicKey(t, f.st, f.prod), f.secret(t, f.prod)
	alice, _ := inboxUser(t, f.fixture, f.prod, secret, "", `{}`)
	bob, _ := inboxUser(t, f.fixture, f.prod, secret, "", `{}`)
	for name, c := range map[string]struct {
		pk   string
		who  *identity
		code int
	}{
		"unknown key": {"pk_live_nope", alice, 401},
		"no user":     {pk, nil, 403},
		"no hash":     {pk, &identity{id: alice.id}, 401},
		"other hash":  {pk, &identity{alice.id, bob.hash}, 401},
		"hash only":   {pk, &identity{"", alice.hash}, 400},
		"too long":    {pk, &identity{strings.Repeat("a", 256), idv.Sign(secret, strings.Repeat("a", 256))}, 400},
	} {
		_, code, body := openStream(t, f.url, c.pk, c.who, false)
		if code != c.code || !strings.Contains(body, `"code":`) || strings.Contains(body, alice.id) {
			t.Errorf("%s: %d %s", name, code, body)
		}
	}
	if _, code, body := openStream(t, f.url, pk, alice, false); code != 200 {
		t.Fatal(code, body)
	}
	if _, code, body := openStream(t, f.url, pk, alice, false); code != 429 || !strings.Contains(body, "for this user") {
		t.Errorf("rate: %d %s", code, body)
	}
	if _, code, body := openStream(t, f.url, pk, bob, false); code != 429 || !strings.HasSuffix(body, "30") {
		t.Errorf("streams of the address: %d %s", code, body)
	}
	// A browser asks first.
	req, _ := http.NewRequestWithContext(context.Background(), http.MethodOptions, f.url+api.InboxStreamPath, nil)
	req.Header.Set("Origin", "https://shop.example")
	req.Header.Set("Access-Control-Request-Method", "GET")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusNoContent || !strings.Contains(resp.Header.Get("Access-Control-Allow-Headers"), api.HeaderSubscriberHash) {
		t.Errorf("preflight: %d %v", resp.StatusCode, resp.Header)
	}
}

func TestInboxStreamEnds(t *testing.T) {
	f := streamSetup(t, api.StreamOptions{MaxAge: 600 * time.Millisecond}, realtime.HubOptions{MaxPerUser: 1})
	pk, secret := storetest.PublicKey(t, f.st, f.prod), f.secret(t, f.prod)
	alice, _ := inboxUser(t, f.fixture, f.prod, secret, "", `{}`)
	one, _, _ := openStream(t, f.url, pk, alice, false)
	two, _, _ := openStream(t, f.url, pk, alice, false)
	one.event(t, "event: replaced")
	one.ended(t)
	two.ended(t) // its age
	for end := time.Now().Add(5 * time.Second); f.hub.Streams() != 0; time.Sleep(5 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("%d streams left", f.hub.Streams())
		}
	}
}

// A user whose subscriber does not exist yet gets events once it does.
func TestInboxStreamBeforeTheSubscriberExists(t *testing.T) {
	f := streamSetup(t, api.StreamOptions{Heartbeat: 50 * time.Millisecond}, realtime.HubOptions{})
	pk, secret := storetest.PublicKey(t, f.st, f.prod), f.secret(t, f.prod)
	ext := "new-" + uuid.NewString()
	s, _, _ := openStream(t, f.url, pk, &identity{ext, idv.Sign(secret, ext)}, false)
	if n := s.unread(t); n != 0 {
		t.Fatalf("unread %d", n)
	}
	id := uuid.Must(uuid.NewV7())
	if err := f.st.InEnv(context.Background(), f.prod, func(q *db.Queries) error {
		_, err := q.UpsertSubscriber(context.Background(), db.UpsertSubscriberParams{ID: id, EnvID: f.prod, ExternalID: ext, Attributes: []byte(`{}`)})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	deliverToInbox(t, f.fixture, f.prod, `{"title":"hi"}`, id)
	for s.unread(t) != 1 { //nolint:revive // the first event after it exists may precede the item
	}
}

// Between two events a stream is idle for longer than a write may take.
func TestInboxStreamIsIdleBetweenHeartbeats(t *testing.T) {
	f := streamSetup(t, api.StreamOptions{Heartbeat: 700 * time.Millisecond, WriteWait: 100 * time.Millisecond, MaxAge: 2 * time.Second}, realtime.HubOptions{})
	pk, secret := storetest.PublicKey(t, f.st, f.prod), f.secret(t, f.prod)
	alice, _ := inboxUser(t, f.fixture, f.prod, secret, "", `{}`)
	for _, h2 := range []bool{false, true} {
		s, _, _ := openStream(t, f.url, pk, alice, h2)
		s.event(t, ": hb")
		s.event(t, ": hb")
		s.ended(t)
		if s.err != nil {
			t.Errorf("h2=%v: the stream's normal end looks like a failure: %v", h2, s.err)
		}
	}
}

// A body that never comes must not pin the connection past every limit.
func TestInboxStreamTakesNoBody(t *testing.T) {
	f := streamSetup(t, api.StreamOptions{}, realtime.HubOptions{})
	pk, secret := storetest.PublicKey(t, f.st, f.prod), f.secret(t, f.prod)
	alice, _ := inboxUser(t, f.fixture, f.prod, secret, "", `{}`)
	for _, extra := range []string{"Content-Length: 100", "Transfer-Encoding: chunked"} {
		c, err := (&net.Dialer{}).DialContext(context.Background(), "tcp", strings.TrimPrefix(f.url, "http://"))
		if err != nil {
			t.Fatal(err)
		}
		_, _ = fmt.Fprintf(c, "GET %s HTTP/1.1\r\nHost: x\r\n%s: %s\r\n%s: %s\r\n%s: %s\r\n%s\r\n\r\n", api.InboxStreamPath, api.HeaderAppKey, pk, api.HeaderSubscriberID, alice.id, api.HeaderSubscriberHash, alice.hash, extra)
		_ = c.SetReadDeadline(time.Now().Add(5 * time.Second))
		b, err := io.ReadAll(c) // until the server closes it
		_ = c.Close()
		if err != nil || !strings.HasPrefix(string(b), "HTTP/1.1 400") {
			t.Errorf("%s: %q %v", extra, b, err)
		}
	}
	if n := f.hub.Streams(); n != 0 {
		t.Errorf("%d streams", n)
	}
}

// A reader that stops reading is cut off rather than kept.
func TestInboxStreamDropsASlowReader(t *testing.T) {
	f := streamSetup(t, api.StreamOptions{Heartbeat: time.Millisecond, WriteWait: 200 * time.Millisecond}, realtime.HubOptions{})
	pk, secret := storetest.PublicKey(t, f.st, f.prod), f.secret(t, f.prod)
	alice, _ := inboxUser(t, f.fixture, f.prod, secret, "", `{}`)
	c, err := (&net.Dialer{}).DialContext(context.Background(), "tcp", strings.TrimPrefix(f.url, "http://"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.Close() }()
	_ = c.(*net.TCPConn).SetReadBuffer(1024)
	_, _ = fmt.Fprintf(c, "GET %s HTTP/1.1\r\nHost: x\r\n%s: %s\r\n%s: %s\r\n%s: %s\r\n\r\n", api.InboxStreamPath, api.HeaderAppKey, pk, api.HeaderSubscriberID, alice.id, api.HeaderSubscriberHash, alice.hash)
	opened := false
	for end := time.Now().Add(60 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		n := f.hub.Streams()
		opened = opened || n == 1
		if opened && n == 0 {
			return
		}
		if time.Now().After(end) {
			t.Fatalf("opened %v, %d streams", opened, n)
		}
	}
}
