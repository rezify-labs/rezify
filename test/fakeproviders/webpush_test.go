package fakeproviders

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
)

func webPush(t *testing.T, url string, body []byte, vapid bool) result {
	t.Helper()
	req, _ := http.NewRequestWithContext(context.Background(), http.MethodPost, url, bytes.NewReader(body))
	req.Header.Set("TTL", "60")
	req.Header.Set("Content-Encoding", "aes128gcm")
	if vapid {
		req.Header.Set("Authorization", "vapid t=fake.jwt, k=fakekey")
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	return read(t, resp)
}

func TestWebPush(t *testing.T) {
	p := NewWebPush(Behavior{})
	srv := httptest.NewServer(p.Handler())
	defer srv.Close()
	p.MarkUnregistered("gone-sub")

	if r := webPush(t, srv.URL+"/push/sub-1", []byte("cipher"), true); r.StatusCode != http.StatusCreated || r.Header.Get("Location") == "" {
		t.Fatalf("valid push: %d", r.StatusCode)
	}
	if r := webPush(t, srv.URL+"/push/gone-sub", []byte("cipher"), true); r.StatusCode != http.StatusGone {
		t.Fatalf("expired subscription: %d", r.StatusCode)
	}
	if r := webPush(t, srv.URL+"/push/sub-1", []byte("cipher"), false); r.StatusCode != http.StatusUnauthorized {
		t.Fatalf("missing VAPID: %d", r.StatusCode)
	}
	if r := webPush(t, srv.URL+"/push/sub-1", bytes.Repeat([]byte("a"), 4097), true); r.StatusCode != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized: %d", r.StatusCode)
	}
}
