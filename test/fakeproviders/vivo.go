package fakeproviders

import (
	"bytes"
	"crypto/md5" //nolint:gosec // vivo's signature scheme, imitated
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"strconv"
	"sync"
)

// FakeVivoAuthToken is the auth token the fake vivo issues and expects.
const FakeVivoAuthToken = "fake-vivo-auth-token"

// Vivo imitates vivo Push's auth and single-send APIs for one app.
type Vivo struct {
	*core
	appID, appKey, appSecret string
	mu                       sync.Mutex
	requests                 map[string]bool
}

// NewVivo returns a fake for one app.
func NewVivo(appID, appKey, appSecret string, b Behavior) *Vivo {
	return &Vivo{core: newCore(b), appID: appID, appKey: appKey, appSecret: appSecret, requests: map[string]bool{}}
}

// Handler serves POST /message/auth and POST /message/send.
func (f *Vivo) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /message/auth", f.auth)
	mux.HandleFunc("POST /message/send", f.send)
	return mux
}

func (f *Vivo) auth(w http.ResponseWriter, r *http.Request) {
	var a struct {
		AppID     json.Number `json:"appId"`
		AppKey    string      `json:"appKey"`
		Timestamp int64       `json:"timestamp"`
		Sign      string      `json:"sign"`
	}
	raw, _ := io.ReadAll(io.LimitReader(r.Body, 64<<10))
	_ = json.Unmarshal(raw, &a)
	sum := md5.Sum([]byte(f.appID + f.appKey + strconv.FormatInt(a.Timestamp, 10) + f.appSecret)) //nolint:gosec // imitated
	if !bytes.Contains(raw, []byte(`"appId":`+f.appID)) || a.AppID.String() != f.appID || a.AppKey != f.appKey || a.Sign != hex.EncodeToString(sum[:]) {
		f.stats.Rejected.Add(1)
		writeJSON(w, http.StatusOK, map[string]any{"result": 10000, "desc": "Permission authentication failed"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"result": 0, "desc": "ok", "authToken": FakeVivoAuthToken})
}

func (f *Vivo) send(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("authToken") != FakeVivoAuthToken {
		f.stats.Rejected.Add(1)
		vivoAnswer(w, 10000, "Permission authentication failed", "")
		return
	}
	var m struct {
		AppID      int    `json:"appId"`
		RegID      string `json:"regId"`
		NotifyType int    `json:"notifyType"`
		Title      string `json:"title"`
		Content    string `json:"content"`
		RequestID  string `json:"requestId"`
	}
	if json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&m) != nil || strconv.Itoa(m.AppID) != f.appID ||
		m.RegID == "" || m.NotifyType == 0 || m.RequestID == "" || len(m.RequestID) > 64 {
		f.stats.Rejected.Add(1)
		vivoAnswer(w, 10050, "Invalid parameter", "")
		return
	}
	if m.Title == "" || width(m.Title) > 40 || width(m.Content) > 100 {
		f.stats.Rejected.Add(1)
		vivoAnswer(w, 10056, "Invalid title or content", "")
		return
	}
	switch f.gate(r.Context()) {
	case throttle:
		vivoAnswer(w, 10072, "Push rate too high", "")
		return
	case fail:
		vivoAnswer(w, 10102, "Unknown server exception", "")
		return
	}
	if f.authRefused(m.RegID) {
		f.stats.Rejected.Add(1)
		vivoAnswer(w, 10000, "Permission authentication failed", "")
		return
	}
	if f.unregistered(m.RegID) {
		f.stats.Unregistered.Add(1)
		vivoAnswer(w, 10302, "regId invalid or expired", "")
		return
	}
	f.mu.Lock()
	seen := f.requests[m.RequestID]
	f.requests[m.RequestID] = true
	f.mu.Unlock()
	if seen {
		vivoAnswer(w, 10303, "requestId already exists", "")
		return
	}
	f.stats.Accepted.Add(1)
	vivoAnswer(w, 0, "ok", "vv-"+strconv.FormatInt(f.nextID.Add(1), 10))
}

// width counts as vivo does: an ASCII character is one unit, any other two.
func width(s string) int {
	n := 0
	for _, r := range s {
		n++
		if r > 0x7f {
			n++
		}
	}
	return n
}

func vivoAnswer(w http.ResponseWriter, result int, desc, task string) {
	v := map[string]any{"result": result, "desc": desc}
	if task != "" {
		v["taskId"] = task
	}
	writeJSON(w, http.StatusOK, v)
}
