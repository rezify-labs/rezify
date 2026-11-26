// Package pushservers keeps the UnifiedPush push servers an admin has reviewed and
// allowed (table push_servers). Rezify registers and sends UnifiedPush devices only on
// these; an empty list means UnifiedPush is off.
package pushservers

import (
	"context"
	"encoding/json"
	"errors"
	"net/netip"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/rezify-labs/rezify/internal/store"
	"github.com/rezify-labs/rezify/internal/store/db"
)

// limit bounds the list: push servers are reviewed one by one.
var limit int64 = 500

// maxHost keeps "push_server:" + host within the audit log's 200-character target.
const maxHost = 188

var labelRE = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)

// CanonicalHost checks a push server's host name, with an optional port, and returns it
// in the form endpoints are compared in: lower case, without port 443. IP addresses are
// refused: a push server is reviewed by name.
func CanonicalHost(s string) (string, error) {
	bad := errors.New("the push server must be a host name such as ntfy.example.org, optionally with :port")
	host, port, hasPort := strings.Cut(strings.ToLower(s), ":")
	if hasPort {
		n, err := strconv.Atoi(port)
		if err != nil || n < 1 || n > 65535 || strconv.Itoa(n) != port {
			return "", bad
		}
		if n == 443 {
			hasPort = false
		}
	}
	full := len(host)
	if hasPort {
		full += 1 + len(port)
	}
	if full > maxHost || !strings.Contains(host, ".") {
		return "", bad
	}
	labels := strings.Split(host, ".")
	if strings.Trim(labels[len(labels)-1], "0123456789") == "" {
		return "", bad // resolvers read 127.1 or 10.1 as an address
	}
	if _, err := netip.ParseAddr(host); err == nil {
		return "", bad
	}
	for _, l := range labels {
		if !labelRE.MatchString(l) {
			return "", bad
		}
	}
	if hasPort {
		return host + ":" + port, nil
	}
	return host, nil
}

// Server is one allowed push server.
type Server struct {
	Host, Note, AddedBy string
	AddedAt             time.Time
}

func audit(ctx context.Context, q *db.Queries, action, host, actor, note string) error {
	meta, _ := json.Marshal(map[string]string{"host": host, "note": note})
	return q.AppendAudit(ctx, db.AppendAuditParams{
		ID: uuid.Must(uuid.NewV7()), ActorType: "system", ActorID: actor, Action: action,
		Target: "push_server:" + host, Meta: meta,
	})
}

// Allow adds a reviewed push server, or updates its note.
func Allow(ctx context.Context, st *store.Store, host, note, actor string) error {
	h, err := CanonicalHost(host)
	if err != nil {
		return err
	}
	if utf8.RuneCountInString(note) > 500 || !utf8.ValidString(note) || strings.ContainsRune(note, 0) {
		return errors.New("the note must be at most 500 characters")
	}
	return st.Admin(ctx, func(q *db.Queries) error {
		n, err := q.CountPushServers(ctx)
		if err != nil {
			return err
		}
		if n >= limit {
			listed, err := q.PushServerListed(ctx, h)
			if err != nil {
				return err
			}
			if !listed {
				return errors.New("at most 500 push servers can be allowed")
			}
		}
		if err := q.AllowPushServer(ctx, db.AllowPushServerParams{Host: h, Note: note, AddedBy: actor}); err != nil {
			return err
		}
		return audit(ctx, q, "push_server.allowed", h, actor, note)
	})
}

// ErrNotAllowed means the push server is not on the list.
var ErrNotAllowed = errors.New("that push server is not on the list")

// Revoke removes a push server. Its devices stay registered but are not sent to;
// allowing the server again restores them.
func Revoke(ctx context.Context, st *store.Store, host, actor string) error {
	h, err := CanonicalHost(host)
	if err != nil {
		return err
	}
	return st.Admin(ctx, func(q *db.Queries) error {
		n, err := q.RevokePushServer(ctx, h)
		if err != nil {
			return err
		}
		if n == 0 {
			return ErrNotAllowed
		}
		return audit(ctx, q, "push_server.revoked", h, actor, "")
	})
}

// List returns the allowed push servers.
func List(ctx context.Context, st *store.Store) ([]Server, error) {
	var out []Server
	err := st.Admin(ctx, func(q *db.Queries) error {
		rows, err := q.ListPushServers(ctx)
		for _, r := range rows {
			out = append(out, Server{Host: r.Host, Note: r.Note, AddedBy: r.AddedBy, AddedAt: r.AddedAt})
		}
		return err
	})
	return out, err
}

// A Cache caches the allowed hosts for the API and the senders, re-read every ttl.
//
// Until a read has succeeded the list is unknown, not empty: callers then wait for the
// read in progress (up to 3 s) rather than refuse every device, and a failed read is
// tried again after 2 s. Once known, a failed read keeps the last list, and callers use
// the last list while one of them re-reads it.
type Cache struct {
	ttl  time.Duration
	read func(context.Context) ([]string, error)

	mu    sync.Mutex
	hosts []string
	known bool
	next  time.Time     // when to read again
	done  chan struct{} // closed when the read in progress ends
}

// failedRetry is how soon a failed read is tried again.
var failedRetry = 2 * time.Second

// NewCache returns a cached list (ttl 0: 30s).
func NewCache(st *store.Store, ttl time.Duration) *Cache {
	if ttl <= 0 {
		ttl = 30 * time.Second
	}
	return &Cache{ttl: ttl, read: func(ctx context.Context) ([]string, error) {
		servers, err := List(ctx, st)
		hosts := make([]string, len(servers))
		for i, s := range servers {
			hosts[i] = s.Host
		}
		return hosts, err
	}}
}

// Hosts returns the allowed hosts, and false while the list is unknown. A known list is
// never nil.
func (l *Cache) Hosts() ([]string, bool) {
	l.mu.Lock()
	if !time.Now().Before(l.next) && l.done == nil {
		done := make(chan struct{})
		l.done = done
		l.mu.Unlock()
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		read, err := l.read(ctx)
		cancel()
		l.mu.Lock()
		if err == nil {
			if read == nil {
				read = []string{}
			}
			l.hosts, l.known, l.next = read, true, time.Now().Add(l.ttl)
		} else {
			l.next = time.Now().Add(failedRetry)
			if l.known {
				l.next = time.Now().Add(min(l.ttl, 5*time.Second))
			}
		}
		l.done = nil
		close(done)
	} else if !l.known && l.done != nil {
		done := l.done
		l.mu.Unlock()
		select {
		case <-done:
		case <-time.After(3 * time.Second):
		}
		l.mu.Lock()
	}
	hosts, known := l.hosts, l.known
	l.mu.Unlock()
	return hosts, known
}
