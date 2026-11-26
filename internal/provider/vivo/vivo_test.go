package vivo

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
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
	appID     = "10004"
	appKey    = "vivo-app-key"
	appSecret = "vivo-app-secret-0123456789"
)

func credential(secret string, extra ...string) []byte {
	m := map[string]string{"app_id": appID, "app_key": appKey, "app_secret": secret}
	for i := 0; i+1 < len(extra); i += 2 {
		m[extra[i]] = extra[i+1]
	}
	b, _ := json.Marshal(m)
	return b
}

var msg = pipeline.Message{Title: "Hi", Body: "There", Data: map[string]string{"k": "v"}}

func fake(t *testing.T, b fakeproviders.Behavior) (*fakeproviders.Vivo, string, *atomic.Int32) {
	t.Helper()
	f := fakeproviders.NewVivo(appID, appKey, appSecret, b)
	var auths atomic.Int32
	h := f.Handler()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/message/auth" {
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
			s, err := New(Options{Endpoint: u})(credential(appSecret))
			if err != nil {
				t.Fatal(err)
			}
			return s, f
		},
		Token:   providertest.Token("vivo"),
		Secrets: []string{appSecret, fakeproviders.FakeVivoAuthToken},
		Message: msg,
	})
}

func send(s provider.Sender, token, collapse string) provider.Result {
	return s.Send(context.Background(), provider.Target{Token: token, CollapseID: collapse}, msg)
}

func TestAuthIsSignedAndCached(t *testing.T) {
	_, u, auths := fake(t, fakeproviders.Behavior{})
	s, _ := New(Options{Endpoint: u})(credential(appSecret))
	for i := range 3 {
		if r := send(s, "t", "n"+string(rune('0'+i))); r.Class != provider.Sent {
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
		if r := send(s, "t", "n"); r.Class != provider.Credential {
			t.Fatalf("send: %+v", r)
		}
	}
	if auths.Load() != 1 {
		t.Fatalf("%d auth requests for 20 sends, want 1", auths.Load())
	}
}

// vivo refuses a requestId it has seen: a retry of a message it accepted is a duplicate,
// already delivered.
func TestRepeatedRequestIsSent(t *testing.T) {
	f, u, _ := fake(t, fakeproviders.Behavior{})
	s, _ := New(Options{Endpoint: u})(credential(appSecret))
	for range 2 {
		if r := send(s, "t", "notification-1"); r.Class != provider.Sent {
			t.Fatalf("send: %+v", r)
		}
	}
	if f.Stats().Accepted.Load() != 1 {
		t.Fatalf("accepted %d, want 1 (the same request twice)", f.Stats().Accepted.Load())
	}
	if r := send(s, "other-device", "notification-1"); r.Class != provider.Sent || f.Stats().Accepted.Load() != 2 {
		t.Fatalf("another device of the same notification: %+v", r)
	}
}

func TestDataOnlyIsRefusedWithoutARequest(t *testing.T) {
	f, u, _ := fake(t, fakeproviders.Behavior{})
	s, _ := New(Options{Endpoint: u})(credential(appSecret))
	if r := s.Send(context.Background(), provider.Target{Token: "t"}, pipeline.Message{Data: map[string]string{"a": "b"}}); r.Class != provider.BadRequest {
		t.Fatalf("data only: %+v", r)
	}
	if f.Stats().Accepted.Load()+f.Stats().Rejected.Load() != 0 {
		t.Fatal("a request was made")
	}
}

type server struct {
	auths  atomic.Int32
	answer atomic.Value
	mu     sync.Mutex
	last   map[string]any
}

func answers(t *testing.T, body string, now func() time.Time, cred []byte) (provider.Sender, *server) {
	t.Helper()
	sv := &server{}
	sv.answer.Store(body)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/message/auth" {
			sv.auths.Add(1)
			_, _ = w.Write([]byte(`{"result":0,"authToken":"tok"}`))
			return
		}
		var m map[string]any
		_ = json.NewDecoder(r.Body).Decode(&m)
		sv.mu.Lock()
		sv.last = m
		sv.mu.Unlock()
		_, _ = w.Write([]byte(sv.answer.Load().(string)))
	}))
	t.Cleanup(srv.Close)
	if cred == nil {
		cred = credential(appSecret)
	}
	s, err := New(Options{Endpoint: srv.URL, Now: now})(cred)
	if err != nil {
		t.Fatal(err)
	}
	return s, sv
}

func TestAnswerClasses(t *testing.T) {
	for name, c := range map[string]struct {
		body string
		want provider.Class
	}{
		"resource limit":     {`{"result":10040}`, provider.Retryable},
		"daily total":        {`{"result":10070}`, provider.Retryable},
		"rate too high":      {`{"result":10072}`, provider.Retryable},
		"server exception":   {`{"result":10102}`, provider.Retryable},
		"commercial limit":   {`{"result":10110}`, provider.Retryable},
		"content refused":    {`{"result":10101}`, provider.BadRequest},
		"title too long":     {`{"result":10056}`, provider.BadRequest},
		"regid gone":         {`{"result":10302}`, provider.BadRequest}, // nothing delivered yet
		"unknown":            {`{"result":12345}`, provider.BadRequest},
		"not a test user":    {`{"result":0,"invalidUser":{"userid":"t","status":4}}`, provider.BadRequest},
		"user not in app":    {`{"result":0,"invalidUser":{"userid":"t","status":1}}`, provider.BadRequest},
		"uninstalled":        {`{"result":0,"invalidUser":{"userid":"t","status":2}}`, provider.BadRequest},
		"accepted with task": {`{"result":0,"taskId":"task-1"}`, provider.Sent},
	} {
		s, _ := answers(t, c.body, nil, nil)
		if r := send(s, "t", "n"); r.Class != c.want {
			t.Errorf("%s: %+v, want %v", name, r, c.want)
		}
	}
}

func TestInvalidUserIsGoneOnceTheCredentialHasDelivered(t *testing.T) {
	s, sv := answers(t, `{"result":0,"taskId":"task-1"}`, nil, nil)
	send(s, "good", "n")
	for _, c := range []struct {
		status string
		want   provider.Class
	}{{"1", provider.Invalid}, {"4", provider.BadRequest}} {
		send(s, "good", "n") // deliveries keep up with gone answers
		sv.answer.Store(`{"result":0,"invalidUser":{"userid":"t","status":` + c.status + `}}`)
		if r := send(s, "t", "n"); r.Class != c.want {
			t.Errorf("status %s: %+v, want %v", c.status, r, c.want)
		}
		sv.answer.Store(`{"result":0,"taskId":"task-1"}`)
	}
	for _, status := range []string{"2", "3"} {
		send(s, "good", "n")
		sv.answer.Store(`{"result":0,"invalidUser":{"userid":"t","status":` + status + `}}`)
		if r := send(s, "t", "n"); r.Class != provider.Invalid {
			t.Errorf("status %s: %+v, want invalid", status, r)
		}
		sv.answer.Store(`{"result":0,"taskId":"task-1"}`)
	}
	send(s, "good", "n")
	sv.answer.Store(`{"result":10302}`)
	if r := send(s, "t", "n"); r.Class != provider.Invalid {
		t.Errorf("10302 after a delivery: %+v", r)
	}
}

func TestInvalidAuthTokenDependsOnItsAge(t *testing.T) {
	now := time.Now()
	s, sv := answers(t, `{"result":10000}`, func() time.Time { return now }, nil)
	if r := send(s, "t", "n"); r.Class != provider.Credential {
		t.Fatalf("fresh token refused: %+v", r)
	}
	if r := send(s, "t", "n"); r.Class != provider.Credential || sv.auths.Load() != 1 {
		t.Fatalf("after a fresh refusal: %+v, %d auths", r, sv.auths.Load())
	}
	now = now.Add(2 * time.Minute)
	sv.answer.Store(`{"result":0,"taskId":"x"}`)
	send(s, "t", "n")
	now = now.Add(2 * time.Minute)
	sv.answer.Store(`{"result":10000}`)
	if r := send(s, "t", "n"); r.Class != provider.Retryable {
		t.Fatalf("older token refused: %+v, want a retry", r)
	}
	before := sv.auths.Load()
	send(s, "t", "n")
	if sv.auths.Load() == before {
		t.Fatal("the older token was not forgotten")
	}
}

func TestMessageShape(t *testing.T) {
	s, sv := answers(t, `{"result":0,"taskId":"x"}`, nil, credential(appSecret, "system_category", "ACCOUNT"))
	s.Send(context.Background(), provider.Target{Token: "dev", CollapseID: "notif-1", Transactional: true},
		pipeline.Message{Title: strings.Repeat("t", 45), Body: "B", Data: map[string]string{"a": "b"}})
	m := sv.last
	switch {
	case m["appId"] != float64(10004) || m["regId"] != "dev" || m["notifyType"] != float64(4) || m["skipType"] != float64(1):
		t.Fatalf("target: %v", m)
	case len([]rune(m["title"].(string))) != 40 || m["content"] != "B" || m["appId"] != float64(10004):
		t.Fatalf("text: %v", m)
	case m["classification"] != float64(1) || m["category"] != "ACCOUNT":
		t.Fatalf("transactional with a category: %v", m)
	case m["clientCustomMap"].(map[string]any)["a"] != "b" || m["notifyId"] == nil:
		t.Fatalf("data: %v", m)
	}
	id := m["requestId"].(string)
	if len(id) == 0 || len(id) > 64 || strings.Contains(id, "dev") {
		t.Fatalf("requestId %q: must be set, at most 64 characters, and not the token", id)
	}
	s.Send(context.Background(), provider.Target{Token: "dev", CollapseID: "notif-1"}, msg)
	if sv.last["classification"] != float64(0) || sv.last["category"] != nil {
		t.Fatalf("bulk: %v", sv.last)
	}
	// Without a category, a transactional message is an operational one: vivo refuses a
	// system message that names none.
	s, sv = answers(t, `{"result":0,"taskId":"x"}`, nil, nil)
	s.Send(context.Background(), provider.Target{Token: "dev", Transactional: true}, msg)
	if sv.last["classification"] != float64(0) {
		t.Fatalf("transactional without a category: %v", sv.last)
	}
}

func TestParseRefusesBadCredentials(t *testing.T) {
	for name, b := range map[string]string{
		"not JSON":       `nope`,
		"no app id":      `{"app_key":"k","app_secret":"s"}`,
		"non-numeric id": `{"app_id":"x1","app_key":"k","app_secret":"s"}`,
		"no key":         `{"app_id":"1","app_secret":"s"}`,
		"secret space":   `{"app_id":"1","app_key":"k","app_secret":"a b"}`,
		"bad category":   `{"app_id":"1","app_key":"k","app_secret":"s","system_category":"a b"}`,
	} {
		if _, err := Parse([]byte(b)); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
	c, err := Parse(credential(appSecret))
	if err != nil {
		t.Fatal(err)
	}
	if fp := Fingerprint(c); strings.Contains(fp, appSecret) || !strings.Contains(fp, appID) {
		t.Fatalf("fingerprint %q", fp)
	}
}

func TestServerErrorsAreRetried(t *testing.T) {
	for _, status := range []int{http.StatusTooManyRequests, http.StatusBadGateway, http.StatusServiceUnavailable} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/message/auth" {
				_, _ = w.Write([]byte(`{"result":0,"authToken":"tok"}`))
				return
			}
			w.Header().Set("Retry-After", "2")
			w.WriteHeader(status)
		}))
		s, _ := New(Options{Endpoint: srv.URL})(credential(appSecret))
		if r := send(s, "t", "n"); r.Class != provider.Retryable || r.RetryAfter != 2*time.Second {
			t.Errorf("%d: %+v, want retryable after 2s", status, r)
		}
		srv.Close()
	}
}

// vivo counts a Chinese (or any non-ASCII) character as two: a title holds 40 units, the
// content 100.
func TestTextLimitsCountWideCharactersTwice(t *testing.T) {
	f, u, _ := fake(t, fakeproviders.Behavior{})
	s, _ := New(Options{Endpoint: u})(credential(appSecret))
	wide := pipeline.Message{Title: strings.Repeat("你", 25), Body: strings.Repeat("好", 60)}
	if r := s.Send(context.Background(), provider.Target{Token: "t", CollapseID: "n"}, wide); r.Class != provider.Sent {
		t.Fatalf("wide text: %+v", r)
	}
	if f.Stats().Accepted.Load() != 1 {
		t.Fatal("not accepted")
	}
}

// Past the daily total (10070) vivo asks senders not to call again that day, or it
// lowers the app's quota: one answer pauses the credential's sends until midnight in China.
func TestDailyTotalPausesUntilMidnight(t *testing.T) {
	now := time.Date(2026, 11, 26, 12, 0, 0, 0, time.UTC) // 20:00 in Beijing
	s, sv := answers(t, `{"result":10070}`, func() time.Time { return now }, nil)
	if r := send(s, "t", "n"); r.Class != provider.Retryable || r.RetryAfter != 4*time.Hour {
		t.Fatalf("daily total: %+v, want retryable after 4h", r)
	}
	sv.answer.Store(`{"result":0,"taskId":"x"}`)
	if r := send(s, "t", "n"); r.Class != provider.Retryable {
		t.Fatalf("while paused: %+v, want no request", r)
	}
	now = now.Add(4*time.Hour + time.Second)
	if r := send(s, "t", "n"); r.Class != provider.Sent {
		t.Fatalf("after midnight: %+v", r)
	}
}

// vivo allows 10,000 auth calls a day: a failing auth endpoint is asked at most once a minute.
func TestFailingAuthIsAskedAtMostOnceAMinute(t *testing.T) {
	var auths int
	var mu sync.Mutex
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		mu.Lock()
		auths++
		mu.Unlock()
		w.WriteHeader(http.StatusBadGateway)
	}))
	defer srv.Close()
	now := time.Now()
	s, _ := New(Options{Endpoint: srv.URL, Now: func() time.Time { return now }})(credential(appSecret))
	for range 10 {
		send(s, "t", "n")
		now = now.Add(5 * time.Second)
	}
	if auths > 1 {
		t.Fatalf("%d auth calls in 50 seconds, want 1", auths)
	}
}
