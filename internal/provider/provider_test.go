package provider

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestTrustTreatsGoneTokensAsBadRequestsUntilADelivery(t *testing.T) {
	var tr Trust
	if r := tr.Gone("80300007"); r.Class != BadRequest || !strings.Contains(r.Detail, "80300007") {
		t.Fatalf("before a delivery: %+v", r)
	}
	tr.Delivered()
	if r := tr.Gone("80300007"); r.Class != Invalid {
		t.Fatalf("after a delivery: %+v", r)
	}
}

func TestClientDoesNotFollowRedirects(t *testing.T) {
	followed := false
	other := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { followed = true }))
	defer other.Close()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, other.URL, http.StatusTemporaryRedirect)
	}))
	defer srv.Close()
	resp, err := Client().Post(srv.URL, "text/plain", strings.NewReader("secret"))
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if followed || resp.StatusCode != http.StatusTemporaryRedirect {
		t.Fatalf("followed %v, status %d", followed, resp.StatusCode)
	}
	if Client().Timeout != 10*time.Second {
		t.Fatal("no timeout")
	}
}

func TestRetryAfter(t *testing.T) {
	for in, want := range map[string]time.Duration{"": 0, "x": 0, "-1": 0, "3": 3 * time.Second, " 2 ": 2 * time.Second, "99999": time.Hour} {
		if got := RetryAfter(in); got != want {
			t.Errorf("RetryAfter(%q) = %v, want %v", in, got, want)
		}
	}
}

func TestShorten(t *testing.T) {
	if got := Shorten("你好世界", 2); got != "你好" {
		t.Fatalf("Shorten counts runes, got %q", got)
	}
	if got := Shorten("abc", 5); got != "abc" {
		t.Fatal(got)
	}
}

func TestNotifyIDIsStablePositiveAndSpread(t *testing.T) {
	a, b := NotifyID("n1"), NotifyID("n2")
	if a != NotifyID("n1") || a == b || a < 1 || b < 1 {
		t.Fatalf("ids %d %d", a, b)
	}
	if NotifyID("") < 1 {
		t.Fatal("empty collapse id gives no valid id")
	}
}

func TestSingleToken(t *testing.T) {
	for tok, want := range map[string]bool{"abc:DEF_12-3.x+/=": true, "": false, "a,b": false, "a;b": false, "a b": false, "a\nb": false, "a\x00b": false,
		"a\u00a0b": false, "a\u2028b": false, "a\x7fb": false, "tok\u00e9n": false} {
		if SingleToken(tok) != want {
			t.Errorf("SingleToken(%q) = %v, want %v", tok, !want, want)
		}
	}
}

func TestTrusted(t *testing.T) {
	var tr Trust
	if tr.Trusted() {
		t.Fatal("trusted before a delivery")
	}
	tr.Delivered()
	if !tr.Trusted() {
		t.Fatal("not trusted after a delivery")
	}
}

// One delivery must not let every "gone" answer deactivate a device: with another app's
// credential, a single real token of that app (anyone can register one) would. Gone
// answers are trusted only while deliveries keep up with them.
func TestTrustNeedsDeliveriesToKeepUpWithGoneAnswers(t *testing.T) {
	var tr Trust
	tr.Delivered()
	if r := tr.Gone("x"); r.Class != Invalid {
		t.Fatalf("first gone answer after a delivery: %+v", r)
	}
	if r := tr.Gone("x"); r.Class != BadRequest {
		t.Fatalf("second gone answer after one delivery: %+v, want a bad request", r)
	}
	tr.Delivered()
	tr.Delivered()
	if r := tr.Gone("x"); r.Class != Invalid {
		t.Fatalf("after more deliveries: %+v", r)
	}
}

func TestShortenWidth(t *testing.T) {
	for _, c := range []struct {
		in    string
		units int
		want  string
	}{
		{"abcdef", 4, "abcd"},
		{"你好世界", 5, "你好"}, // each counts 2
		{"a你b", 3, "a你"},
		{"abc", 10, "abc"},
	} {
		if got := ShortenWidth(c.in, c.units); got != c.want {
			t.Errorf("ShortenWidth(%q, %d) = %q, want %q", c.in, c.units, got, c.want)
		}
	}
}

func TestNextMidnightInChina(t *testing.T) {
	at := time.Date(2026, 11, 26, 15, 30, 0, 0, time.UTC) // 23:30 in Beijing
	if got := NextMidnightInChina(at); !got.Equal(time.Date(2026, 11, 26, 16, 0, 0, 0, time.UTC)) {
		t.Fatalf("got %v", got)
	}
	at = time.Date(2026, 11, 26, 16, 0, 0, 0, time.UTC) // exactly midnight
	if got := NextMidnightInChina(at); !got.Equal(time.Date(2026, 11, 27, 16, 0, 0, 0, time.UTC)) {
		t.Fatalf("got %v", got)
	}
}
