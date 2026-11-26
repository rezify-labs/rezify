package fakeproviders

import (
	"net/http"
	"strconv"
	"unicode/utf8"
)

// Xiaomi imitates MiPush's /v3/message/regid API for one app.
type Xiaomi struct {
	*core
	secret, pkg string
}

// NewXiaomi returns a fake for one app secret and package name.
func NewXiaomi(secret, pkg string, b Behavior) *Xiaomi {
	return &Xiaomi{core: newCore(b), secret: secret, pkg: pkg}
}

// Handler serves POST /v3/message/regid.
func (f *Xiaomi) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /v3/message/regid", f.send)
	return mux
}

func (f *Xiaomi) send(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Authorization") != "key="+f.secret {
		f.stats.Rejected.Add(1)
		miError(w, 21301, "Authentication failed")
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
	if r.ParseForm() != nil {
		f.stats.Rejected.Add(1)
		miError(w, 10018, "Request too large")
		return
	}
	p := r.PostForm
	if p.Get("restricted_package_name") != f.pkg {
		f.stats.Rejected.Add(1)
		miError(w, 22022, "Invalid package name")
		return
	}
	notification := p.Get("pass_through") != "1"
	if p.Get("registration_id") == "" || notification && (p.Get("title") == "" || p.Get("description") == "" ||
		utf8.RuneCountInString(p.Get("title")) > 50 || utf8.RuneCountInString(p.Get("description")) > 128) {
		f.stats.Rejected.Add(1)
		miError(w, 10017, "Invalid parameter value")
		return
	}
	switch f.gate(r.Context()) {
	case throttle:
		miError(w, 10023, "User request rate exceeded")
		return
	case fail:
		w.WriteHeader(http.StatusServiceUnavailable)
		return
	}
	if f.authRefused(p.Get("registration_id")) {
		f.stats.Rejected.Add(1)
		miError(w, 21301, "Authentication failed")
		return
	}
	if f.unregistered(p.Get("registration_id")) {
		f.stats.Unregistered.Add(1)
		miError(w, 20301, "Invalid target")
		return
	}
	f.stats.Accepted.Add(1)
	writeJSON(w, http.StatusOK, map[string]any{"result": "ok", "code": 0, "trace_id": "t",
		"data": map[string]string{"id": "xm-" + strconv.FormatInt(f.nextID.Add(1), 10)}})
}

func miError(w http.ResponseWriter, code int, desc string) {
	writeJSON(w, http.StatusOK, map[string]any{"result": "error", "code": code, "description": desc, "trace_id": "t"})
}
