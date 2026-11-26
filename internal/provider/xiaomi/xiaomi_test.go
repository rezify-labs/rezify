package xiaomi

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

	"github.com/rezify-labs/rezify/internal/pipeline"
	"github.com/rezify-labs/rezify/internal/provider"
	"github.com/rezify-labs/rezify/internal/provider/providertest"
	"github.com/rezify-labs/rezify/test/fakeproviders"
)

const secret = "xiaomi-app-secret-0123456789"

func credential(region string) []byte {
	b, _ := json.Marshal(map[string]string{"app_secret": secret, "package_name": "com.example.app", "region": region})
	return b
}

var msg = pipeline.Message{Title: "Hi", Body: "There", Data: map[string]string{"k": "v"}}

func TestContract(t *testing.T) {
	providertest.Run(t, providertest.Harness{
		New: func(t *testing.T, b fakeproviders.Behavior) (provider.Sender, providertest.Fake) {
			fake := fakeproviders.NewXiaomi(secret, "com.example.app", b)
			srv := httptest.NewServer(fake.Handler())
			t.Cleanup(srv.Close)
			s, err := New(Options{Endpoint: srv.URL})(credential("global"))
			if err != nil {
				t.Fatal(err)
			}
			return s, fake
		},
		Token:   providertest.Token("xiaomi"),
		Secrets: []string{secret},
		Message: msg,
	})
}

// answers serves one fixed MiPush answer and counts requests.
func answers(t *testing.T, status int, body string) (provider.Sender, *atomic.Int32) {
	t.Helper()
	var n atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		n.Add(1)
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	s, err := New(Options{Endpoint: srv.URL})(credential("global"))
	if err != nil {
		t.Fatal(err)
	}
	return s, &n
}

func send(s provider.Sender, token string) provider.Result {
	return s.Send(context.Background(), provider.Target{Token: token, CollapseID: "n1"}, msg)
}

func TestAnswerClasses(t *testing.T) {
	for name, c := range map[string]struct {
		status int
		code   int
		want   provider.Class
	}{
		"system error":           {200, 10001, provider.Retryable},
		"system busy":            {200, 10009, provider.Retryable},
		"rate exceeded":          {200, 10023, provider.Retryable},
		"too many notifications": {200, 22101, provider.Retryable},
		"invalid parameter":      {200, 10017, provider.BadRequest},
		"invalid package":        {200, 22022, provider.Credential},
		"app does not exist":     {200, 22001, provider.Credential},
		"app blacklisted":        {200, 10026, provider.Credential},
		"invalid target":         {200, 20301, provider.BadRequest}, // nothing delivered yet
		"unknown code":           {200, 99999, provider.BadRequest},
		"503":                    {503, 0, provider.Retryable},
		"429":                    {429, 0, provider.Retryable},
		"400 without a body":     {400, 0, provider.BadRequest},
	} {
		body := `{"result":"error","code":` + itoa(c.code) + `,"description":"d"}`
		if c.code == 0 {
			body = ""
		}
		s, _ := answers(t, c.status, body)
		if r := send(s, "t"); r.Class != c.want {
			t.Errorf("%s: %+v, want %v", name, r, c.want)
		}
	}
}

func itoa(n int) string { b, _ := json.Marshal(n); return string(b) }

// The app secret is checked on every request: a refused one is not tried for every
// device of a broadcast.
func TestRefusedSecretStopsForAMinute(t *testing.T) {
	s, n := answers(t, 200, `{"result":"error","code":21301,"description":"Authentication failed"}`)
	for range 20 {
		if r := send(s, "t"); r.Class != provider.Credential {
			t.Fatalf("send: %+v", r)
		}
	}
	if n.Load() != 1 {
		t.Fatalf("%d requests for 20 sends with a refused secret, want 1", n.Load())
	}
}

// MiPush may accept a request and list refused tokens in data.bad_regids.
func TestBadRegIDsInASuccess(t *testing.T) {
	var answer atomic.Value
	answer.Store(`{"result":"ok","code":0,"data":{"id":"m1"}}`)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(answer.Load().(string)))
	}))
	defer srv.Close()
	s, _ := New(Options{Endpoint: srv.URL})(credential("global"))
	if r := send(s, "good"); r.Class != provider.Sent || r.MessageID != "m1" {
		t.Fatalf("send: %+v", r)
	}
	answer.Store(`{"result":"ok","code":0,"data":{"id":"m2","bad_regids":"gone"}}`)
	if r := send(s, "gone"); r.Class != provider.Invalid {
		t.Fatalf("named in bad_regids: %+v, want invalid", r)
	}
	if r := send(s, "other"); r.Class != provider.Sent {
		t.Fatalf("not named: %+v, want sent", r)
	}
}

func TestMessageShape(t *testing.T) {
	var mu sync.Mutex
	var got url.Values
	var auth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		mu.Lock()
		got, auth = r.PostForm, r.Header.Get("Authorization")
		mu.Unlock()
		_, _ = w.Write([]byte(`{"result":"ok","code":0,"data":{"id":"m"}}`))
	}))
	defer srv.Close()
	cred, _ := json.Marshal(map[string]string{"app_secret": secret, "package_name": "com.example.app", "region": "india", "channel_id": "orders"})
	s, err := New(Options{Endpoint: srv.URL})(cred)
	if err != nil {
		t.Fatal(err)
	}
	long := strings.Repeat("x", 60)
	s.Send(context.Background(), provider.Target{Token: "dev", CollapseID: "n1"}, pipeline.Message{Title: long, Body: "B", Data: map[string]string{"a": "b"}})
	var data map[string]string
	_ = json.Unmarshal([]byte(got.Get("payload")), &data)
	switch {
	case auth != "key="+secret:
		t.Fatalf("auth = %q", auth)
	case got.Get("registration_id") != "dev" || got.Get("restricted_package_name") != "com.example.app":
		t.Fatalf("target = %v", got)
	case got.Get("pass_through") != "0" || got.Get("title") != strings.Repeat("x", 50) || got.Get("description") != "B":
		t.Fatalf("notification = %v", got)
	case data["a"] != "b" || got.Get("extra.channel_id") != "orders" || got.Get("extra.notify_effect") != "1":
		t.Fatalf("payload and extras = %v", got)
	case got.Get("notify_id") == "" || got.Get("notify_id") == "0":
		t.Fatalf("notify_id = %q", got.Get("notify_id"))
	}
	first := got.Get("notify_id")
	s.Send(context.Background(), provider.Target{Token: "dev", CollapseID: "n1"}, pipeline.Message{Body: "only a body"})
	if got.Get("title") != "only a body" || got.Get("description") != "only a body" || got.Get("notify_id") != first {
		t.Fatalf("body only: %v", got)
	}
	s.Send(context.Background(), provider.Target{Token: "dev"}, pipeline.Message{Data: map[string]string{"a": "b"}})
	if got.Get("pass_through") != "1" || got.Get("title") != "" {
		t.Fatalf("data only: %v", got)
	}
}

func TestRegionPicksTheHost(t *testing.T) {
	for region, host := range map[string]string{
		"china": "https://api.xmpush.xiaomi.com", "global": "https://sgp-api.xmpush.global.xiaomi.com",
		"europe": "https://fr-api.xmpush.global.xiaomi.com", "russia": "https://ru-api.xmpush.global.xiaomi.com",
		"india": "https://idmb-api.xmpush.global.xiaomi.com",
	} {
		c, err := Parse(credential(region))
		if err != nil || Hosts[c.Region] != host {
			t.Errorf("%s: %v %q", region, err, Hosts[c.Region])
		}
	}
}

func TestParseRefusesBadCredentials(t *testing.T) {
	for name, b := range map[string]string{
		"not JSON":       `nope`,
		"no secret":      `{"package_name":"com.example.app","region":"global"}`,
		"secret space":   `{"app_secret":"a b","package_name":"com.example.app","region":"global"}`,
		"bad package":    `{"app_secret":"s","package_name":"example","region":"global"}`,
		"unknown region": `{"app_secret":"s","package_name":"com.example.app","region":"mars"}`,
		"no region":      `{"app_secret":"s","package_name":"com.example.app"}`,
		"bad channel":    `{"app_secret":"s","package_name":"com.example.app","region":"global","channel_id":"a b"}`,
	} {
		if _, err := Parse([]byte(b)); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
	c, err := Parse(credential("global"))
	if err != nil {
		t.Fatal(err)
	}
	if fp := Fingerprint(c); strings.Contains(fp, secret) || !strings.Contains(fp, "com.example.app") || !strings.Contains(fp, "global") {
		t.Fatalf("fingerprint %q", fp)
	}
}
