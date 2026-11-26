package fakeproviders

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"strconv"
	"time"
	"unicode/utf8"
)

// FakeOPPOAuthToken is the auth token the fake OPPO issues and expects.
const FakeOPPOAuthToken = "fake-oppo-auth-token"

// OPPO imitates OPPO (HeyTap) Push's auth and unicast APIs for one app.
type OPPO struct {
	*core
	appKey, masterSecret string
}

// NewOPPO returns a fake for one app key and master secret.
func NewOPPO(appKey, masterSecret string, b Behavior) *OPPO {
	return &OPPO{core: newCore(b), appKey: appKey, masterSecret: masterSecret}
}

// Handler serves POST /server/v1/auth and POST /server/v1/message/notification/unicast.
func (f *OPPO) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /server/v1/auth", f.auth)
	mux.HandleFunc("POST /server/v1/message/notification/unicast", f.send)
	return mux
}

func (f *OPPO) auth(w http.ResponseWriter, r *http.Request) {
	_ = r.ParseForm()
	ts := r.PostForm.Get("timestamp")
	ms, err := strconv.ParseInt(ts, 10, 64)
	sum := sha256.Sum256([]byte(f.appKey + ts + f.masterSecret))
	switch {
	case r.PostForm.Get("app_key") != f.appKey:
		f.stats.Rejected.Add(1)
		oppoAnswer(w, 14, "Invalid AppKey", nil)
	case err != nil || time.Since(time.UnixMilli(ms)).Abs() > 10*time.Minute || r.PostForm.Get("sign") != hex.EncodeToString(sum[:]):
		f.stats.Rejected.Add(1)
		oppoAnswer(w, 16, "Invalid Signature", nil)
	default:
		oppoAnswer(w, 0, "Success", map[string]any{"auth_token": FakeOPPOAuthToken, "create_time": time.Now().UnixMilli()})
	}
}

func (f *OPPO) send(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
	_ = r.ParseForm()
	if r.PostForm.Get("auth_token") != FakeOPPOAuthToken && r.Header.Get("auth_token") != FakeOPPOAuthToken {
		f.stats.Rejected.Add(1)
		oppoAnswer(w, 11, "Invalid AuthToken", nil)
		return
	}
	var m struct {
		TargetType   int    `json:"target_type"`
		TargetValue  string `json:"target_value"`
		Notification struct {
			Title   string `json:"title"`
			Content string `json:"content"`
			Style   int    `json:"style"`
			Channel string `json:"channel_id"`
		} `json:"notification"`
	}
	n := &m.Notification
	limit := 50
	if json.Unmarshal([]byte(r.PostForm.Get("message")), &m) == nil && n.Style == 2 {
		limit = 128
	}
	if m.TargetType != 2 || m.TargetValue == "" || n.Title == "" || n.Content == "" || n.Channel == "" ||
		utf8.RuneCountInString(n.Title) > 50 || utf8.RuneCountInString(n.Content) > limit {
		f.stats.Rejected.Add(1)
		oppoAnswer(w, 20, "Invalid parameter", nil)
		return
	}
	switch f.gate(r.Context()) {
	case throttle:
		oppoAnswer(w, -2, "Flow control", nil)
		return
	case fail:
		oppoAnswer(w, -1, "Service currently unavailable", nil)
		return
	}
	if f.authRefused(m.TargetValue) {
		f.stats.Rejected.Add(1)
		oppoAnswer(w, 11, "Invalid AuthToken", nil)
		return
	}
	if f.unregistered(m.TargetValue) {
		f.stats.Unregistered.Add(1)
		oppoAnswer(w, 10000, "Invalid RegistrationId", nil)
		return
	}
	f.stats.Accepted.Add(1)
	oppoAnswer(w, 0, "Success", map[string]any{"messageId": "op-" + strconv.FormatInt(f.nextID.Add(1), 10)})
}

func oppoAnswer(w http.ResponseWriter, code int, msg string, data map[string]any) {
	v := map[string]any{"code": code, "message": msg}
	if data != nil {
		v["data"] = data
	}
	writeJSON(w, http.StatusOK, v)
}
