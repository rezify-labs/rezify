package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"net/http"
	"time"

	"connectrpc.com/connect/v2"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/rezify-labs/rezify/internal/clientip"
	"github.com/rezify-labs/rezify/internal/ratelimit"
	"github.com/rezify-labs/rezify/internal/realtime"
	"github.com/rezify-labs/rezify/internal/store"
	"github.com/rezify-labs/rezify/internal/store/db"
)

// InboxStreamPath is where the realtime role serves inbox streams.
const InboxStreamPath = "/v1/client/inbox/stream"

// StreamOptions configures NewInboxStream. Zero values take the defaults shown.
type StreamOptions struct {
	Options // the limits, keys and proxies of the client API
	Hub     *realtime.Hub

	Heartbeat time.Duration // 25s, under common proxies' idle limits
	MaxAge    time.Duration // 1h, then the app connects again and its hash is checked again
	WriteWait time.Duration // 10s for a slow reader
}

// CountUnread reads unread counts for a realtime.Hub.
func CountUnread(st *store.Store) realtime.Counter {
	return func(ctx context.Context, env uuid.UUID, subs []uuid.UUID) (map[uuid.UUID]int32, error) {
		out := make(map[uuid.UUID]int32, len(subs))
		err := st.InEnv(ctx, env, func(q *db.Queries) error {
			rows, err := q.CountUnreadInboxMany(ctx, db.CountUnreadInboxManyParams{EnvID: env, SubscriberIds: subs})
			for _, r := range rows {
				out[r.SubscriberID] = int32(r.Unread) //nolint:gosec // at most 100
			}
			return err
		})
		return out, err
	}
}

// NewInboxStream serves GET /v1/client/inbox/stream as Server-Sent Events, with the
// headers and limits of every client call.
func NewInboxStream(st *store.Store, log *slog.Logger, o StreamOptions) http.Handler {
	o.defaults()
	if o.Heartbeat <= 0 {
		o.Heartbeat = 25 * time.Second
	}
	if o.MaxAge <= 0 {
		o.MaxAge = time.Hour
	}
	if o.WriteWait <= 0 {
		o.WriteWait = 10 * time.Second
	}
	lim := newLimits(o.Options, log)
	s := &inboxStream{o: o, st: st, log: log, lim: lim, auth: newClientAuth(st, lim, log)}
	return o.Proxies.Middleware(cors(http.HandlerFunc(s.serve)))
}

type inboxStream struct {
	o      StreamOptions
	st     *store.Store
	log    *slog.Logger
	lim    *limits
	auth   *clientAuth
	logged throttle
}

func (s *inboxStream) serve(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", http.MethodGet)
		http.Error(w, http.StatusText(http.StatusMethodNotAllowed), http.StatusMethodNotAllowed)
		return
	}
	if r.ContentLength != 0 {
		// Over HTTP/1.1 a body that never comes would block the first write in a read,
		// past every limit here.
		w.Header().Set("Connection", "close")
		refuse(w, invalid("this call takes no body"))
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), callTimeout)
	defer cancel()
	who, err := s.auth.caller(ctx, r.Header.Get)
	if err == nil && who.subscriber == "" {
		err = errNotVerified()
	}
	if err == nil {
		if d := s.lim.inbox(ctx, who); !d.Allowed {
			err = &limited{d, "too many inbox requests for this user"}
		}
	}
	if err != nil {
		refuse(w, err)
		return
	}
	st, err := s.o.Hub.Open(who.env, who.subscriber, clientip.Key(clientip.From(ctx)), who.verified)
	if err != nil {
		wait, msg := 30*time.Second, "too many streams; try again later"
		if errors.Is(err, realtime.ErrClosed) {
			wait, msg = time.Second, "the server is shutting down"
		}
		refuse(w, &limited{ratelimit.Decision{RetryAfter: wait}, msg})
		return
	}
	defer st.Close()
	// Admitted before the subscriber is read, so a change in between is not missed and a
	// full server answers without a query.
	known, err := s.identify(ctx, who, st)
	if err != nil {
		refuse(w, connect.NewError(connect.CodeUnavailable, "the inbox is temporarily unavailable"))
		return
	}
	cancel()
	s.stream(w, r, who, st, known)
}

// identify tells the hub which subscriber the stream is for; false while there is none.
func (s *inboxStream) identify(ctx context.Context, who clientCaller, st *realtime.Stream) (bool, error) {
	var id uuid.UUID
	err := s.st.InEnv(ctx, who.env, func(q *db.Queries) error {
		sub, err := q.GetSubscriberByExternalID(ctx, db.GetSubscriberByExternalIDParams{EnvID: who.env, ExternalID: who.subscriber})
		id = sub.ID
		return err
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		if s.logged.ok() && !errors.Is(err, context.Canceled) {
			s.log.Error("api: inbox stream lookup failed", "err", err)
		}
		return false, err
	}
	st.Identify(id)
	return true, nil
}

func (s *inboxStream) stream(w http.ResponseWriter, r *http.Request, who clientCaller, st *realtime.Stream, known bool) {
	rc := http.NewResponseController(w)
	// The server's read and write timeouts are for ordinary requests.
	_ = rc.SetReadDeadline(time.Time{})
	send := func(text string) bool {
		_ = rc.SetWriteDeadline(time.Now().Add(s.o.WriteWait))
		if _, err := w.Write([]byte(text)); err != nil || rc.Flush() != nil {
			return false
		}
		_ = rc.SetWriteDeadline(time.Time{}) // HTTP/2 resets an idle stream whose deadline passes
		return true
	}
	defer func() { _ = rc.SetWriteDeadline(time.Now().Add(s.o.WriteWait)) }() // the last chunk
	h := w.Header()
	h.Set("Content-Type", "text/event-stream")
	h.Set("Cache-Control", "no-store")
	h.Set("X-Accel-Buffering", "no") // nginx
	w.WriteHeader(http.StatusOK)
	if !send(": connected\n\n") {
		return
	}
	if !known {
		st.Empty() // as for a subscriber without items, so it reveals nothing
	}
	// Spread, so streams opened together are not all opened again together.
	end := time.NewTimer(s.o.MaxAge - time.Duration(rand.Int64N(int64(s.o.MaxAge)/6+1))) //nolint:gosec // not a secret
	defer end.Stop()
	beat := time.NewTicker(s.o.Heartbeat)
	defer beat.Stop()
	var wait <-chan time.Time
	for {
		select {
		case <-r.Context().Done():
			return
		case <-end.C:
			return
		case <-st.Done():
			if errors.Is(st.Err(), realtime.ErrReplaced) {
				send("event: replaced\ndata: {}\n\n") // do not connect again at once
			}
			return
		case <-beat.C:
			if !send(": hb\n\n") {
				return
			}
			if !known {
				ctx, cancel := context.WithTimeout(r.Context(), callTimeout)
				known, _ = s.identify(ctx, who, st) // tried again at the next heartbeat
				cancel()
			}
			continue
		case <-st.Ready():
			if wait != nil {
				continue // the timer takes the newest count
			}
		case <-wait:
			wait = nil
		}
		unread, d, ok := st.Take()
		switch {
		case !ok:
		case d > 0:
			wait = time.After(d)
		case !send(changedEvent(unread)):
			return
		}
	}
}

func changedEvent(unread int32) string {
	return fmt.Sprintf("event: changed\ndata: {\"unread\":%d}\n\n", unread)
}

// refuse answers as the REST API does.
func refuse(w http.ResponseWriter, err error) {
	code, msg := connect.CodeInternal, "internal error"
	var l *limited
	var ce *connect.Error
	switch {
	case errors.As(err, &l):
		code, msg = connect.CodeResourceExhausted, l.msg
		w.Header().Set("Retry-After", retryAfter(l.d))
	case errors.As(err, &ce):
		code, msg = ce.Code(), ce.Message()
	}
	status := map[connect.Code]int{
		connect.CodeInvalidArgument: http.StatusBadRequest, connect.CodeUnauthenticated: http.StatusUnauthorized,
		connect.CodePermissionDenied: http.StatusForbidden, connect.CodeResourceExhausted: http.StatusTooManyRequests,
		connect.CodeUnavailable: http.StatusServiceUnavailable,
	}[code]
	if status == 0 {
		status = http.StatusInternalServerError
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{"code": code.String(), "message": msg})
}
