package fakeproviders

import (
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

// apnsMaxPayload is Apple's limit for regular (non-VoIP) notifications.
const apnsMaxPayload = 4096

// APNs imitates Apple's provider API (POST /3/device/{token}). Serve it with TLS and
// HTTP/2 enabled, as Apple does: httptest.NewUnstartedServer, EnableHTTP2, StartTLS.
type APNs struct{ *core }

// NewAPNs returns a fake APNs.
func NewAPNs(b Behavior) *APNs { return &APNs{core: newCore(b)} }

// Handler serves POST /3/device/{token}.
func (a *APNs) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /3/device/{token}", a.push)
	return mux
}

func (a *APNs) push(w http.ResponseWriter, r *http.Request) {
	if !strings.HasPrefix(strings.ToLower(r.Header.Get("Authorization")), "bearer ") {
		a.reject(w, http.StatusForbidden, "MissingProviderToken")
		return
	}
	if r.Header.Get("apns-topic") == "" {
		a.reject(w, http.StatusBadRequest, "MissingTopic")
		return
	}
	token := r.PathValue("token")
	if _, err := hex.DecodeString(token); err != nil || len(token) != 64 {
		a.reject(w, http.StatusBadRequest, "BadDeviceToken")
		return
	}
	body, _ := io.ReadAll(io.LimitReader(r.Body, apnsMaxPayload+1))
	switch {
	case len(body) == 0:
		a.reject(w, http.StatusBadRequest, "PayloadEmpty")
		return
	case len(body) > apnsMaxPayload:
		a.reject(w, http.StatusRequestEntityTooLarge, "PayloadTooLarge")
		return
	}
	switch a.gate(r.Context()) {
	case throttle:
		writeJSON(w, http.StatusTooManyRequests, map[string]string{"reason": "TooManyRequests"})
		return
	case fail:
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"reason": "ServiceUnavailable"})
		return
	}
	if a.unregistered(token) {
		a.stats.Unregistered.Add(1)
		writeJSON(w, http.StatusGone, map[string]any{"reason": "Unregistered", "timestamp": time.Now().UnixMilli()})
		return
	}
	a.stats.Accepted.Add(1)
	w.Header().Set("apns-id", fmt.Sprintf("00000000-0000-4000-8000-%012d", a.nextID.Add(1)))
	w.WriteHeader(http.StatusOK)
}

func (a *APNs) reject(w http.ResponseWriter, code int, reason string) {
	a.stats.Rejected.Add(1)
	writeJSON(w, code, map[string]string{"reason": reason})
}
