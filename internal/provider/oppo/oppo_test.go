package oppo

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/rezify-labs/rezify/internal/pipeline"
	"github.com/rezify-labs/rezify/internal/provider"
	"github.com/rezify-labs/rezify/internal/provider/providertest"
	"github.com/rezify-labs/rezify/test/fakeproviders"
)

const (
	appKey = "oppo-app-key"
	master = "oppo-master-secret-0123456789"
)

func credential(secret string) []byte {
	b, _ := json.Marshal(map[string]string{"app_key": appKey, "master_secret": secret, "region": "global", "channel_id": "general"})
	return b
}

var msg = pipeline.Message{Title: "Hi", Body: "There", Data: map[string]string{"k": "v"}}

func fake(t *testing.T, b fakeproviders.Behavior) (*fakeproviders.OPPO, string, *atomic.Int32) {
	t.Helper()
	f := fakeproviders.NewOPPO(appKey, master, b)
	var auths atomic.Int32
	h := f.Handler()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/auth") {
			auths.Add(1)
		}
		h.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	return f, srv.URL, &auths
}

func TestContract(t *testing.T) {
	providertest.Run(t, providertest.Harness{
		New: func(t *testing.T, b fakeproviders.Behavior) (provider.Sender, providertest.Fake) {
			f, u, _ := fake(t, b)
			s, err := New(Options{Endpoint: u})(credential(master))
			if err != nil {
				t.Fatal(err)
			}
			return s, f
		},
		Token:   providertest.Token("oppo"),
		Secrets: []string{master, fakeproviders.FakeOPPOAuthToken},
		Message: msg,
	})
}

func send(s provider.Sender, token string) provider.Result {
	return s.Send(context.Background(), provider.Target{Token: token, CollapseID: "n1"}, msg)
}

func TestAuthTokenIsSignedAndCached(t *testing.T) {
	_, u, auths := fake(t, fakeproviders.Behavior{})
	s, _ := New(Options{Endpoint: u})(credential(master))
	for range 3 {
		if r := send(s, "t"); r.Class != provider.Sent {
			t.Fatalf("send: %+v", r)
		}
	}
	if auths.Load() != 1 {
		t.Fatalf("%d auth requests for 3 sends, want 1", auths.Load())
	}
}

func TestRefusedSecretIsACredentialErrorAskedOnce(t *testing.T) {
	_, u, auths := fake(t, fakeproviders.Behavior{})
	s, _ := New(Options{Endpoint: u})(credential("wrong-secret"))
	for range 20 {
		if r := send(s, "t"); r.Class != provider.Credential {
			t.Fatalf("send: %+v", r)
		}
	}
	if auths.Load() != 1 {
		t.Fatalf("%d auth requests for 20 sends with a refused secret, want 1", auths.Load())
	}
}

// OPPO's push sends notifications only: a data-only message goes to the phone's next
// identity without a request.
func TestDataOnlyIsRefusedWithoutARequest(t *testing.T) {
	f, u, _ := fake(t, fakeproviders.Behavior{})
	s, _ := New(Options{Endpoint: u})(credential(master))
	if r := s.Send(context.Background(), provider.Target{Token: "t"}, pipeline.Message{Data: map[string]string{"a": "b"}}); r.Class != provider.BadRequest {
		t.Fatalf("data only: %+v", r)
	}
	if f.Stats().Accepted.Load()+f.Stats().Rejected.Load() != 0 {
		t.Fatal("a request was made")
	}
}

// answers serves a working auth endpoint and one fixed send answer.
func answers(t *testing.T, status int, body string, now func() time.Time) (provider.Sender, *atomic.Int32) {
	t.Helper()
	var auths atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/auth") {
			auths.Add(1)
			_, _ = w.Write([]byte(`{"code":0,"data":{"auth_token":"tok","create_time":1}}`))
			return
		}
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	s, err := New(Options{Endpoint: srv.URL, Now: now})(credential(master))
	if err != nil {
		t.Fatal(err)
	}
	return s, &auths
}

func TestAnswerClasses(t *testing.T) {
	for name, c := range map[string]struct {
		status int
		body   string
		want   provider.Class
	}{
		"service unavailable": {200, `{"code":-1}`, provider.Retryable},
		"flow control":        {200, `{"code":-2}`, provider.Retryable},
		"call limit":          {200, `{"code":13}`, provider.Retryable},
		"invalid app key":     {200, `{"code":14}`, provider.Credential},
		"app unavailable":     {200, `{"code":28}`, provider.Credential},
		"no push permission":  {200, `{"code":30}`, provider.Credential},
		"invalid regid":       {200, `{"code":10000}`, provider.BadRequest}, // nothing delivered yet
		"unknown code":        {200, `{"code":12345}`, provider.BadRequest},
		"502":                 {502, ``, provider.Retryable},
		"not JSON":            {200, `<html>`, provider.BadRequest},
	} {
		s, _ := answers(t, c.status, c.body, nil)
		if r := send(s, "t"); r.Class != c.want {
			t.Errorf("%s: %+v, want %v", name, r, c.want)
		}
	}
}

// An auth token refused right after it was issued means the app may not send; an older
// one may have expired early, so it is forgotten and the send retried.
func TestInvalidAuthTokenDependsOnItsAge(t *testing.T) {
	var auths atomic.Int32
	var refuse atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/auth") {
			auths.Add(1)
			_, _ = w.Write([]byte(`{"code":0,"data":{"auth_token":"tok","create_time":1}}`))
			return
		}
		if refuse.Load() {
			_, _ = w.Write([]byte(`{"code":11,"message":"Invalid AuthToken"}`))
			return
		}
		_, _ = w.Write([]byte(`{"code":0,"data":{"messageId":"m"}}`))
	}))
	defer srv.Close()
	now := time.Now()
	s, _ := New(Options{Endpoint: srv.URL, Now: func() time.Time { return now }})(credential(master))

	refuse.Store(true)
	if r := send(s, "t"); r.Class != provider.Credential {
		t.Fatalf("fresh token refused: %+v", r)
	}
	if r := send(s, "t"); r.Class != provider.Credential || auths.Load() != 1 {
		t.Fatalf("after a fresh refusal: %+v, %d auths; want a credential error without asking again", r, auths.Load())
	}
	now = now.Add(2 * time.Minute) // the refusal has lapsed
	refuse.Store(false)
	if r := send(s, "t"); r.Class != provider.Sent {
		t.Fatalf("send: %+v", r)
	}
	now = now.Add(2 * time.Minute)
	refuse.Store(true)
	if r := send(s, "t"); r.Class != provider.Retryable {
		t.Fatalf("older token refused: %+v, want a retry", r)
	}
	before := auths.Load()
	send(s, "t")
	if auths.Load() == before {
		t.Fatal("the older token was not forgotten")
	}
}

func TestMessageShape(t *testing.T) {
	var mu sync.Mutex
	var form url.Values
	var header string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		if strings.HasSuffix(r.URL.Path, "/auth") {
			_, _ = w.Write([]byte(`{"code":0,"data":{"auth_token":"tok","create_time":1}}`))
			return
		}
		mu.Lock()
		form, header = r.PostForm, r.Header.Get("auth_token")
		mu.Unlock()
		_, _ = w.Write([]byte(`{"code":0,"data":{"messageId":"m"}}`))
	}))
	defer srv.Close()
	cred, _ := json.Marshal(map[string]string{"app_key": appKey, "master_secret": master, "region": "china", "channel_id": "orders"})
	s, err := New(Options{Endpoint: srv.URL})(cred)
	if err != nil {
		t.Fatal(err)
	}
	read := func() map[string]any {
		var m map[string]any
		_ = json.Unmarshal([]byte(form.Get("message")), &m)
		return m
	}
	s.Send(context.Background(), provider.Target{Token: "dev", CollapseID: "notif-1"}, pipeline.Message{Title: "T", Body: "B", Data: map[string]string{"a": "b"}})
	m := read()
	n := m["notification"].(map[string]any)
	var params map[string]string
	_ = json.Unmarshal([]byte(n["action_parameters"].(string)), &params)
	switch {
	case form.Get("auth_token") != "tok" || header != "tok":
		t.Fatalf("auth token: form %q header %q", form.Get("auth_token"), header)
	case m["target_type"] != float64(2) || m["target_value"] != "dev":
		t.Fatalf("target: %v", m)
	case n["title"] != "T" || n["content"] != "B" || n["style"] != float64(1) || n["channel_id"] != "orders":
		t.Fatalf("notification: %v", n)
	case n["app_message_id"] == "" || n["app_message_id"] == "notif-1" || n["off_line"] != true || params["a"] != "b" || n["click_action_type"] != float64(0):
		t.Fatalf("delivery fields: %v", n)
	}
	// OPPO sends an app_message_id once: it must name the device too, or a broadcast
	// would reach only its first OPPO phone.
	first := n["app_message_id"]
	s.Send(context.Background(), provider.Target{Token: "dev2", CollapseID: "notif-1"}, msg)
	if other := read()["notification"].(map[string]any)["app_message_id"]; other == first {
		t.Fatalf("two devices share app_message_id %v", first)
	}
	s.Send(context.Background(), provider.Target{Token: "dev", CollapseID: "notif-1"}, msg)
	if again := read()["notification"].(map[string]any)["app_message_id"]; again != first {
		t.Fatalf("a retry to one device changed app_message_id: %v, then %v", first, again)
	}
	s.Send(context.Background(), provider.Target{Token: "dev"}, pipeline.Message{Title: strings.Repeat("t", 60), Body: strings.Repeat("b", 200)})
	n = read()["notification"].(map[string]any)
	if n["style"] != float64(2) || len([]rune(n["title"].(string))) != 50 || len([]rune(n["content"].(string))) != 128 {
		t.Fatalf("long text: %v", n)
	}
}

func TestParseRefusesBadCredentials(t *testing.T) {
	for name, b := range map[string]string{
		"not JSON":       `nope`,
		"no key":         `{"master_secret":"s","region":"china"}`,
		"no secret":      `{"app_key":"k","region":"china"}`,
		"secret space":   `{"app_key":"k","master_secret":"a b","region":"china"}`,
		"unknown region": `{"app_key":"k","master_secret":"s","region":"eu","channel_id":"c"}`,
		"no channel":     `{"app_key":"k","master_secret":"s","region":"china"}`,
	} {
		if _, err := Parse([]byte(b)); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
	c, err := Parse(credential(master))
	if err != nil {
		t.Fatal(err)
	}
	if fp := Fingerprint(c); strings.Contains(fp, master) || !strings.Contains(fp, appKey) {
		t.Fatalf("fingerprint %q", fp)
	}
}

// Past its daily limit OPPO asks senders to stop until the next day: one answer pauses
// every send of the credential until midnight in China (no device can cause it).
func TestDailyLimitPausesUntilMidnight(t *testing.T) {
	var sends atomic.Int32
	var limited atomic.Bool
	limited.Store(true)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/auth") {
			_, _ = w.Write([]byte(`{"code":0,"data":{"auth_token":"tok","create_time":1}}`))
			return
		}
		sends.Add(1)
		if limited.Load() {
			_, _ = w.Write([]byte(`{"code":33,"message":"daily limit"}`))
			return
		}
		_, _ = w.Write([]byte(`{"code":0,"data":{"messageId":"m"}}`))
	}))
	defer srv.Close()
	now := time.Date(2026, 11, 26, 10, 0, 0, 0, time.UTC) // 18:00 in Beijing
	s, _ := New(Options{Endpoint: srv.URL, Now: func() time.Time { return now }})(credential(master))
	if r := send(s, "t"); r.Class != provider.Retryable || r.RetryAfter != 6*time.Hour {
		t.Fatalf("daily limit: %+v, want retryable after 6h", r)
	}
	limited.Store(false)
	if r := send(s, "t"); r.Class != provider.Retryable || sends.Load() != 1 {
		t.Fatalf("while paused: %+v after %d requests, want no request", r, sends.Load())
	}
	now = now.Add(6*time.Hour + time.Second)
	if r := send(s, "t"); r.Class != provider.Sent {
		t.Fatalf("after midnight: %+v", r)
	}
}
