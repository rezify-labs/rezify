package fakeproviders

import (
	"encoding/json"
	"io"
	"net/http"
	"slices"
	"strconv"
)

// FakeHMSAccessToken is the OAuth token the fake HMS issues and expects.
const FakeHMSAccessToken = "fake-hms-access-token"

// HMS imitates Huawei Push Kit's v1 send API and its OAuth token endpoint.
type HMS struct {
	*core
	appID, clientID, secret string
}

// NewHMS returns a fake for one app and its OAuth client.
func NewHMS(appID, clientID, secret string, b Behavior) *HMS {
	return &HMS{core: newCore(b), appID: appID, clientID: clientID, secret: secret}
}

// Handler serves POST /oauth2/v3/token and POST /v1/{app}/messages:send.
func (f *HMS) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /oauth2/v3/token", func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		if r.PostForm.Get("grant_type") != "client_credentials" || r.PostForm.Get("client_id") != f.clientID ||
			r.PostForm.Get("client_secret") != f.secret {
			f.stats.Rejected.Add(1)
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": 1101, "sub_error": 20152, "error_description": "invalid client"})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"access_token": FakeHMSAccessToken, "token_type": "Bearer", "expires_in": 3600})
	})
	mux.HandleFunc("POST /v1/{app}/messages:send", f.send)
	return mux
}

func (f *HMS) send(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Authorization") != "Bearer "+FakeHMSAccessToken {
		f.stats.Rejected.Add(1)
		hmsError(w, http.StatusUnauthorized, "80200001", "Oauth authentication error")
		return
	}
	if r.PathValue("app") != f.appID {
		f.stats.Rejected.Add(1)
		hmsError(w, http.StatusForbidden, "80300002", "The current app does not have the permission to send messages")
		return
	}
	raw, _ := io.ReadAll(io.LimitReader(r.Body, 64<<10))
	var body struct {
		Message struct {
			Token []string `json:"token"`
		} `json:"message"`
	}
	if json.Unmarshal(raw, &body) != nil {
		f.stats.Rejected.Add(1)
		hmsError(w, http.StatusBadRequest, "80100003", "Incorrect message structure")
		return
	}
	if n := len(body.Message.Token); n < 1 || n > 1000 || slices.Contains(body.Message.Token, "") {
		f.stats.Rejected.Add(1)
		hmsError(w, http.StatusBadRequest, "80100001", "Some request parameters are incorrect")
		return
	}
	if len(raw) > 4096 {
		f.stats.Rejected.Add(1)
		hmsError(w, http.StatusBadRequest, "80300008", "The message body size exceeds the default value")
		return
	}
	switch f.gate(r.Context()) {
	case throttle:
		w.Header().Set("Retry-After", "1")
		hmsError(w, http.StatusTooManyRequests, "80300013", "Flow control")
		return
	case fail:
		hmsError(w, http.StatusInternalServerError, "81000001", "System internal error")
		return
	}
	for _, t := range body.Message.Token {
		if f.authRefused(t) {
			f.stats.Rejected.Add(1)
			hmsError(w, http.StatusUnauthorized, "80200001", "Oauth authentication error")
			return
		}
		if f.unregistered(t) {
			f.stats.Unregistered.Add(1)
			hmsError(w, http.StatusBadRequest, "80300007", "All the tokens are invalid")
			return
		}
	}
	f.stats.Accepted.Add(1)
	writeJSON(w, http.StatusOK, map[string]string{"code": "80000000", "msg": "Success", "requestId": "hms-" + strconv.FormatInt(f.nextID.Add(1), 10)})
}

func hmsError(w http.ResponseWriter, status int, code, msg string) {
	writeJSON(w, status, map[string]string{"code": code, "msg": msg, "requestId": "hms-error"})
}
