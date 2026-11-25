package fakeproviders

import (
	"encoding/json"
	"fmt"
	"net/http"
)

// FakeAccessToken is the OAuth token the fake FCM issues and expects.
const FakeAccessToken = "fake-fcm-access-token"

// FCM imitates the FCM HTTP v1 API and its OAuth token endpoint.
type FCM struct {
	*core
	project string
}

// NewFCM returns a fake for one Firebase project.
func NewFCM(project string, b Behavior) *FCM {
	return &FCM{core: newCore(b), project: project}
}

// Handler serves POST /token and POST /v1/projects/{project}/messages:send.
func (f *FCM) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /token", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{
			"access_token": FakeAccessToken, "token_type": "Bearer", "expires_in": 3600,
		})
	})
	mux.HandleFunc("POST /v1/projects/{project}/messages:send", f.send)
	return mux
}

func (f *FCM) send(w http.ResponseWriter, r *http.Request) {
	if r.PathValue("project") != f.project {
		f.stats.Rejected.Add(1)
		fcmError(w, http.StatusNotFound, "NOT_FOUND", "", "project not found")
		return
	}
	if r.Header.Get("Authorization") != "Bearer "+FakeAccessToken {
		f.stats.Rejected.Add(1)
		fcmError(w, http.StatusUnauthorized, "UNAUTHENTICATED", "", "request had invalid authentication credentials")
		return
	}
	var body struct {
		Message struct {
			Token string `json:"token"`
			Topic string `json:"topic"`
		} `json:"message"`
	}
	err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&body)
	if err != nil || (body.Message.Token == "" && body.Message.Topic == "") {
		f.stats.Rejected.Add(1)
		fcmError(w, http.StatusBadRequest, "INVALID_ARGUMENT", "INVALID_ARGUMENT", "message needs a token or a topic")
		return
	}
	switch f.gate(r.Context()) {
	case throttle:
		w.Header().Set("Retry-After", "1")
		fcmError(w, http.StatusTooManyRequests, "RESOURCE_EXHAUSTED", "QUOTA_EXCEEDED", "quota exceeded")
		return
	case fail:
		fcmError(w, http.StatusServiceUnavailable, "UNAVAILABLE", "UNAVAILABLE", "the service is unavailable")
		return
	}
	if body.Message.Token != "" && f.unregistered(body.Message.Token) {
		f.stats.Unregistered.Add(1)
		fcmError(w, http.StatusNotFound, "NOT_FOUND", "UNREGISTERED", "Requested entity was not found.")
		return
	}
	f.stats.Accepted.Add(1)
	writeJSON(w, http.StatusOK, map[string]string{
		"name": fmt.Sprintf("projects/%s/messages/%d", f.project, f.nextID.Add(1)),
	})
}

// fcmError writes FCM's error shape, including the FcmError detail Rezify classifies on.
func fcmError(w http.ResponseWriter, code int, status, errorCode, message string) {
	e := map[string]any{"code": code, "message": message, "status": status}
	if errorCode != "" {
		e["details"] = []map[string]string{{
			"@type":     "type.googleapis.com/google.firebase.fcm.v1.FcmError",
			"errorCode": errorCode,
		}}
	}
	writeJSON(w, code, map[string]any{"error": e})
}
