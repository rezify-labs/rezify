package pushservers

import (
	"context"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/rezify-labs/rezify/internal/store"
	"github.com/rezify-labs/rezify/internal/store/db"
	"github.com/rezify-labs/rezify/internal/store/storetest"
)

func TestCanonicalHost(t *testing.T) {
	for in, want := range map[string]string{
		strings.Repeat("a.", 92) + "org": strings.Repeat("a.", 92) + "org", // 187 characters
		"ntfy.sh":                        "ntfy.sh", "Push.Example.ORG": "push.example.org", "push.example.org:443": "push.example.org",
		"up.example.net:8443": "up.example.net:8443",
	} {
		if got, err := CanonicalHost(in); err != nil || got != want {
			t.Errorf("CanonicalHost(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	for _, bad := range []string{
		"", "localhost", "https://ntfy.sh", "ntfy.sh/path", "user@ntfy.sh", "127.0.0.1", "10.0.0.1:443", "[::1]",
		"-bad.example.org", "bad-.example.org", "ex ample.org", "ntfy.sh:0", "ntfy.sh:99999", "ntfy.sh:abc",
		strings.Repeat("a", 64) + ".example.org", "*.example.org", "ntfy.sh.", "ünïcode.example.org",
		"127.1", "0x7f.1", "push.example.123", strings.Repeat("a.", 95) + "org", // all-digit top label; over 188
	} {
		if got, err := CanonicalHost(bad); err == nil {
			t.Errorf("CanonicalHost(%q) accepted as %q", bad, got)
		}
	}
}

func audits(t *testing.T, st *store.Store, host, action string) int {
	t.Helper()
	var n int
	_ = st.Admin(context.Background(), func(q *db.Queries) error {
		rows, err := q.ListAuditByTarget(context.Background(), "push_server:"+host)
		for _, r := range rows {
			if r.Action == action {
				n++
			}
		}
		return err
	})
	return n
}

func TestAllowListRevoke(t *testing.T) {
	st := storetest.Get(t)
	ctx := context.Background()
	host := "push-" + strings.ReplaceAll(time.Now().Format("150405.000000"), ".", "") + ".example.org"
	l := NewCache(st, time.Hour)
	if h, _ := l.Hosts(); contains(h, host) {
		t.Fatal("listed before it was allowed")
	}
	if err := Allow(ctx, st, strings.ToUpper(host), "reviewed: our own ntfy", "cli"); err != nil {
		t.Fatal(err)
	}
	if h, _ := l.Hosts(); contains(h, host) {
		t.Fatal("the cache was not used: a list read an hour ago is still fresh")
	}
	if h, _ := NewCache(st, time.Hour).Hosts(); !contains(h, host) {
		t.Fatal("an allowed server is not listed")
	}
	all, err := List(ctx, st)
	if err != nil {
		t.Fatal(err)
	}
	var found bool
	for _, s := range all {
		found = found || s.Host == host && s.Note == "reviewed: our own ntfy" && s.AddedBy == "cli"
	}
	if !found {
		t.Fatalf("List: %+v", all)
	}
	if err := Revoke(ctx, st, host, "cli"); err != nil {
		t.Fatal(err)
	}
	if h, _ := NewCache(st, time.Hour).Hosts(); contains(h, host) {
		t.Fatal("a revoked server is still listed")
	}
	if err := Revoke(ctx, st, host, "cli"); err == nil {
		t.Fatal("revoking a server not on the list succeeded")
	}
	if audits(t, st, host, "push_server.allowed") != 1 || audits(t, st, host, "push_server.revoked") != 1 {
		t.Fatal("allow and revoke were not audited")
	}
	if err := Allow(ctx, st, "localhost", "", "cli"); err == nil {
		t.Fatal("a bad host was allowed")
	}
	if err := Allow(ctx, st, "ok.example.org", strings.Repeat("n", 501), "cli"); err == nil {
		t.Fatal("a note over 500 characters was accepted")
	}
}

// Until a list has been read, it is unknown, not empty: senders retry and the API asks
// callers to come back, rather than refusing every device. Callers wait for the first
// read; a failed one is retried after two seconds; a failure after a success keeps the
// last list.
func TestListIsUnknownUntilRead(t *testing.T) {
	st := storetest.Get(t)
	l := NewCache(st, time.Hour)
	fail := func(context.Context) ([]string, error) { return nil, context.DeadlineExceeded }
	l.read = fail
	if h, ok := l.Hosts(); ok || h != nil {
		t.Fatalf("after a failed first read: %v %v, want unknown", h, ok)
	}
	l.read = func(context.Context) ([]string, error) { return []string{"a.example.org"}, nil }
	if _, ok := l.Hosts(); ok {
		t.Fatal("a failed read was retried at once")
	}
	time.Sleep(failedRetry + 100*time.Millisecond) // well before the hour's ttl
	if h, ok := l.Hosts(); !ok || !contains(h, "a.example.org") {
		t.Fatalf("a failed first read was not retried after %v: %v %v", failedRetry, h, ok)
	}
	l.read = fail
	l.mu.Lock()
	l.next = time.Now()
	l.mu.Unlock()
	if h, ok := l.Hosts(); !ok || !contains(h, "a.example.org") {
		t.Fatalf("a failed read dropped the last list: %v %v", h, ok)
	}
	empty := NewCache(st, time.Hour)
	empty.read = func(context.Context) ([]string, error) { return nil, nil }
	if h, ok := empty.Hosts(); !ok || h == nil || len(h) != 0 {
		t.Fatalf("an empty list: %#v %v, want known and empty (nil would read as unknown)", h, ok)
	}
}

func TestCallersWaitForTheFirstRead(t *testing.T) {
	st := storetest.Get(t)
	l := NewCache(st, time.Hour)
	release := make(chan struct{})
	var reads atomic.Int32
	l.read = func(context.Context) ([]string, error) {
		reads.Add(1)
		<-release
		return []string{"a.example.org"}, nil
	}
	var wg sync.WaitGroup
	var unknown atomic.Int32
	for range 20 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if h, ok := l.Hosts(); !ok || !contains(h, "a.example.org") {
				unknown.Add(1)
			}
		}()
	}
	time.Sleep(50 * time.Millisecond)
	close(release)
	wg.Wait()
	if unknown.Load() != 0 || reads.Load() != 1 {
		t.Fatalf("%d of 20 callers did not get the list; %d reads, want 1", unknown.Load(), reads.Load())
	}
}

func contains(h []string, s string) bool {
	for _, x := range h {
		if x == s {
			return true
		}
	}
	return false
}

// Updating the note of a server already on a full list is allowed.
func TestFullListStillUpdatesNotes(t *testing.T) {
	st := storetest.Get(t)
	ctx := context.Background()
	host := "full-" + strings.ReplaceAll(time.Now().Format("150405.000000"), ".", "") + ".example.org"
	if err := Allow(ctx, st, host, "first", "cli"); err != nil {
		t.Fatal(err)
	}
	old := limit
	limit = 1
	defer func() { limit = old }()
	if err := Allow(ctx, st, host, "second", "cli"); err != nil {
		t.Fatalf("updating a listed server on a full list: %v", err)
	}
	if err := Allow(ctx, st, "x"+host, "", "cli"); err == nil {
		t.Fatal("a server was added past the limit")
	}
}
