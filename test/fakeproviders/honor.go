package fakeproviders

import (
	"encoding/json"
	"io"
	"net/http"
	"slices"
	"strconv"
)

// FakeHonorAccessToken is the access token the fake Honor issues and expects.
const FakeHonorAccessToken = "fake-honor-access-token"

// Honor imitates Honor Push's token endpoint and sendMessage API for one app.
type Honor struct {
	*core
	appID, clientID, secret string
}

// NewHonor returns a fake for one app and its OAuth client.
func NewHonor(appID, clientID, secret string, b Behavior) *Honor {
	return &Honor{core: newCore(b), appID: appID, clientID: clientID, secret: secret}
}

// Handler serves POST /auth/token and POST /api/v1/{app}/sendMessage.
func (f *Honor) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /auth/token", func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		if r.PostForm.Get("grant_type") != "client_credentials" || r.PostForm.Get("client_id") != f.clientID ||
			r.PostForm.Get("client_secret") != f.secret {
			f.stats.Rejected.Add(1)
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid_client"})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"access_token": FakeHonorAccessToken, "token_type": "Bearer", "expires_in": 3600})
	})
	mux.HandleFunc("POST /api/v1/{app}/sendMessage", f.send)
	return mux
}

func (f *Honor) send(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Authorization") != "Bearer "+FakeHonorAccessToken {
		f.stats.Rejected.Add(1)
		honorAnswer(w, http.StatusForbidden, 403, "Authentication failed", nil)
		return
	}
	if r.PathValue("app") != f.appID {
		f.stats.Rejected.Add(1)
		honorAnswer(w, http.StatusOK, 10205, "appId does not exist", nil)
		return
	}
	raw, _ := io.ReadAll(io.LimitReader(r.Body, 64<<10))
	var m struct {
		Token []string `json:"token"`
	}
	if r.Header.Get("timestamp") == "" || json.Unmarshal(raw, &m) != nil || len(m.Token) < 1 || len(m.Token) > 1000 ||
		slices.Contains(m.Token, "") || len(raw) > 4096 {
		f.stats.Rejected.Add(1)
		honorAnswer(w, http.StatusBadRequest, 400, "Invalid parameter", nil)
		return
	}
	switch f.gate(r.Context()) {
	case throttle:
		w.Header().Set("Retry-After", "1")
		honorAnswer(w, http.StatusTooManyRequests, 429, "Too many requests", nil)
		return
	case fail:
		honorAnswer(w, http.StatusInternalServerError, 500, "Internal error", nil)
		return
	}
	data := map[string]any{"sendResult": true, "requestId": "ho-" + strconv.FormatInt(f.nextID.Add(1), 10),
		"failTokens": []string{}, "expireTokens": []string{}}
	for _, t := range m.Token {
		if f.authRefused(t) {
			f.stats.Rejected.Add(1)
			honorAnswer(w, http.StatusUnauthorized, 401, "Authentication failed", nil)
			return
		}
		if f.unregistered(t) {
			f.stats.Unregistered.Add(1)
			data["sendResult"], data["expireTokens"] = false, []string{t}
			honorAnswer(w, http.StatusOK, 200, "success", data)
			return
		}
	}
	f.stats.Accepted.Add(1)
	honorAnswer(w, http.StatusOK, 200, "success", data)
}

func honorAnswer(w http.ResponseWriter, status, code int, msg string, data map[string]any) {
	v := map[string]any{"code": code, "message": msg}
	if data != nil {
		v["data"] = data
	}
	writeJSON(w, status, v)
}
