package fakeproviders

import (
	"fmt"
	"io"
	"net/http"
	"strings"
)

// webPushMaxPayload is the encrypted record size push services accept.
const webPushMaxPayload = 4096

// WebPush imitates a browser push service endpoint (RFC 8030) with VAPID (RFC 8292).
type WebPush struct{ *core }

// NewWebPush returns a fake push service.
func NewWebPush(b Behavior) *WebPush { return &WebPush{core: newCore(b)} }

// Handler serves POST /push/{subscription}.
func (p *WebPush) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /push/{subscription}", p.push)
	return mux
}

func (p *WebPush) push(w http.ResponseWriter, r *http.Request) {
	if !strings.HasPrefix(r.Header.Get("Authorization"), "vapid ") {
		p.stats.Rejected.Add(1)
		http.Error(w, "missing VAPID authorization", http.StatusUnauthorized)
		return
	}
	if r.Header.Get("TTL") == "" {
		p.stats.Rejected.Add(1)
		http.Error(w, "missing TTL header", http.StatusBadRequest)
		return
	}
	body, _ := io.ReadAll(io.LimitReader(r.Body, webPushMaxPayload+1))
	if len(body) > webPushMaxPayload {
		p.stats.Rejected.Add(1)
		http.Error(w, "payload too large", http.StatusRequestEntityTooLarge)
		return
	}
	if len(body) > 0 && r.Header.Get("Content-Encoding") != "aes128gcm" {
		p.stats.Rejected.Add(1)
		http.Error(w, "payload must use aes128gcm", http.StatusBadRequest)
		return
	}
	switch p.gate(r.Context()) {
	case throttle:
		w.Header().Set("Retry-After", "1")
		http.Error(w, "too many requests", http.StatusTooManyRequests)
		return
	case fail:
		http.Error(w, "unavailable", http.StatusServiceUnavailable)
		return
	}
	if p.unregistered(r.PathValue("subscription")) {
		p.stats.Unregistered.Add(1)
		http.Error(w, "subscription expired", http.StatusGone)
		return
	}
	p.stats.Accepted.Add(1)
	w.Header().Set("Location", fmt.Sprintf("/messages/%d", p.nextID.Add(1)))
	w.WriteHeader(http.StatusCreated)
}
