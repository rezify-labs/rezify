package fakeproviders

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// result is a fully read response, so callers never hold an open body.
type result struct {
	StatusCode int
	ProtoMajor int
	Header     http.Header
	Body       string
}

func read(t *testing.T, resp *http.Response) result {
	t.Helper()
	defer func() { _ = resp.Body.Close() }()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return result{StatusCode: resp.StatusCode, ProtoMajor: resp.ProtoMajor, Header: resp.Header, Body: string(b)}
}

func postJSON(t *testing.T, url, auth, body string) (result, string) {
	t.Helper()
	req, _ := http.NewRequestWithContext(context.Background(), http.MethodPost, url, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	if auth != "" {
		req.Header.Set("Authorization", auth)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	r := read(t, resp)
	return r, r.Body
}

func newFCMServer(t *testing.T, b Behavior) (*FCM, string) {
	f := NewFCM("demo", b)
	srv := httptest.NewServer(f.Handler())
	t.Cleanup(srv.Close)
	return f, srv.URL + "/v1/projects/demo/messages:send"
}

const bearer = "Bearer " + FakeAccessToken

func TestFCMAcceptsValidMessage(t *testing.T) {
	f, url := newFCMServer(t, Behavior{})
	resp, body := postJSON(t, url, bearer, `{"message":{"token":"tok-1","notification":{"title":"hi"}}}`)
	if resp.StatusCode != http.StatusOK || !strings.Contains(body, `"name":"projects/demo/messages/`) {
		t.Fatalf("%d %s", resp.StatusCode, body)
	}
	if f.Stats().Accepted.Load() != 1 {
		t.Fatal("accepted counter not incremented")
	}
}

func TestFCMRequiresAuth(t *testing.T) {
	_, url := newFCMServer(t, Behavior{})
	resp, _ := postJSON(t, url, "", `{"message":{"token":"tok-1"}}`)
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("code = %d", resp.StatusCode)
	}
}

func TestFCMUnregisteredToken(t *testing.T) {
	f, url := newFCMServer(t, Behavior{})
	f.MarkUnregistered("dead-token")
	resp, body := postJSON(t, url, bearer, `{"message":{"token":"dead-token"}}`)
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("code = %d", resp.StatusCode)
	}
	var e struct {
		Error struct {
			Status  string `json:"status"`
			Details []struct {
				ErrorCode string `json:"errorCode"`
			} `json:"details"`
		} `json:"error"`
	}
	if err := json.Unmarshal([]byte(body), &e); err != nil {
		t.Fatal(err)
	}
	if e.Error.Status != "NOT_FOUND" || len(e.Error.Details) != 1 || e.Error.Details[0].ErrorCode != "UNREGISTERED" {
		t.Fatalf("error body = %s", body)
	}
}

func TestFCMRateLimit(t *testing.T) {
	f, url := newFCMServer(t, Behavior{RatePerSec: 1, Burst: 1})
	postJSON(t, url, bearer, `{"message":{"token":"a"}}`)
	resp, _ := postJSON(t, url, bearer, `{"message":{"token":"b"}}`)
	if resp.StatusCode != http.StatusTooManyRequests || resp.Header.Get("Retry-After") != "1" {
		t.Fatalf("code = %d retry-after = %q", resp.StatusCode, resp.Header.Get("Retry-After"))
	}
	if f.Stats().Throttled.Load() != 1 {
		t.Fatal("throttled counter not incremented")
	}
}

func TestFCMInjectedFailure(t *testing.T) {
	_, url := newFCMServer(t, Behavior{FailureRate: 1})
	resp, _ := postJSON(t, url, bearer, `{"message":{"token":"a"}}`)
	if resp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("code = %d", resp.StatusCode)
	}
}

func TestFCMRejectsMessageWithoutTarget(t *testing.T) {
	_, url := newFCMServer(t, Behavior{})
	resp, _ := postJSON(t, url, bearer, `{"message":{}}`)
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("code = %d", resp.StatusCode)
	}
}

func TestFCMTokenEndpoint(t *testing.T) {
	f := NewFCM("demo", Behavior{})
	srv := httptest.NewServer(f.Handler())
	defer srv.Close()
	resp, body := postJSON(t, srv.URL+"/token", "", "")
	if resp.StatusCode != http.StatusOK || !strings.Contains(body, FakeAccessToken) {
		t.Fatalf("%d %s", resp.StatusCode, body)
	}
}
