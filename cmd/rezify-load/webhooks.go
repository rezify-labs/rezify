package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/rezify-labs/rezify/internal/webhooks"
)

// hookReceiver is the backend's side of event webhooks: it verifies every request's
// signature and counts what arrives.
type hookReceiver struct {
	srv    *http.Server
	url    string
	secret []byte

	mu        sync.Mutex
	events    map[string]int // event id → times received
	byType    map[string]int // events per type
	sentDevs  map[string]bool
	badSigs   int
	lastEvent time.Time
}

func (e *env) startHooks(ctx context.Context) (*hookReceiver, error) {
	ln, err := (&net.ListenConfig{}).Listen(ctx, "tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	h := &hookReceiver{url: "http://" + ln.Addr().String() + "/events", events: map[string]int{}, byType: map[string]int{}, sentDevs: map[string]bool{}}
	h.srv = &http.Server{ReadHeaderTimeout: 5 * time.Second, Handler: http.HandlerFunc(h.serve)}
	go func() { _ = h.srv.Serve(ln) }()
	code, body, err := e.post(ctx, "/v1/environments/"+e.envID.String()+"/webhooks",
		`{"url":"`+h.url+`","events":["notification.accepted","delivery.sent","delivery.failed","device.invalidated"]}`)
	if err != nil || code != http.StatusOK {
		h.close()
		return nil, fmt.Errorf("create webhook endpoint: %d %s: %w", code, body, err)
	}
	var created struct{ Secret string }
	if err := json.Unmarshal(body, &created); err != nil || created.Secret == "" {
		h.close()
		return nil, errors.New("create webhook endpoint: no secret in the answer")
	}
	h.secret = []byte(created.Secret)
	return h, nil
}

func (h *hookReceiver) close() { _ = h.srv.Close() }

func (h *hookReceiver) serve(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	h.mu.Lock()
	defer h.mu.Unlock()
	if webhooks.Verify(h.secret, r.Header.Get("Rezify-Signature"), body, time.Now()) != nil {
		h.badSigs++
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	var ev struct {
		ID   string
		Type string
		Data struct {
			Deliveries []struct{ DeviceID string }
		}
	}
	_ = json.Unmarshal(body, &ev)
	h.events[ev.ID]++
	if h.events[ev.ID] == 1 {
		h.byType[ev.Type]++
		if ev.Type == webhooks.EventDeliverySent {
			for _, d := range ev.Data.Deliveries {
				h.sentDevs[d.DeviceID] = true
			}
		}
	}
	h.lastEvent = time.Now()
	w.WriteHeader(http.StatusNoContent)
}

// checkHooks waits until every phone has appeared in a delivery.sent event, then
// reports what the receiver saw.
func (e *env) checkHooks(ctx context.Context, h *hookReceiver, _ uuid.UUID, lastDelivery time.Time) error {
	deadline := time.Now().Add(3 * time.Minute)
	for {
		h.mu.Lock()
		n := len(h.sentDevs)
		h.mu.Unlock()
		if n >= e.o.phones || time.Now().After(deadline) {
			break
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(500 * time.Millisecond):
		}
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	dups := 0
	for _, c := range h.events {
		dups += c - 1
	}
	lag := h.lastEvent.Sub(lastDelivery)
	fmt.Fprintf(e.report, "## Webhooks\n\n| | |\n|---|---|\n| events received | %d (%v) |\n| phones in delivery.sent | %d |\n| bad signatures | %d |\n| duplicate deliveries | %d |\n| last event after the last delivery | %s |\n\n",
		len(h.events), h.byType, len(h.sentDevs), h.badSigs, dups, lag.Round(time.Millisecond))
	return errors.Join(
		e.check(len(h.sentDevs) == e.o.phones, "every phone (%d of %d) appeared in a delivery.sent event", len(h.sentDevs), e.o.phones),
		e.check(h.badSigs == 0, "every signature verified (%d bad)", h.badSigs),
		e.check(h.byType[webhooks.EventNotificationAccepted] == 1, "one notification.accepted (%d)", h.byType[webhooks.EventNotificationAccepted]),
	)
}
