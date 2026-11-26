package fakeproviders

import (
	"net/http/httptest"
	"strings"
	"testing"
)

func TestAllRoutesEachProvider(t *testing.T) {
	a := NewAll(Behavior{})
	srv := httptest.NewServer(a.Handler())
	defer srv.Close()
	if r, body := postJSON(t, srv.URL+"/v1/projects/"+LoadProject+"/messages:send", "Bearer "+FakeAccessToken, `{"message":{"token":"t"}}`); r.StatusCode != 200 || !strings.Contains(body, "projects/") {
		t.Fatalf("fcm: %d %s", r.StatusCode, body)
	}
	if r, body := postJSON(t, srv.URL+"/v1/"+LoadAppID+"/messages:send", "Bearer "+FakeHMSAccessToken, `{"message":{"token":["t"]}}`); r.StatusCode != 200 || !strings.Contains(body, "80000000") {
		t.Fatalf("hms: %d %s", r.StatusCode, body)
	}
	if r, body := postJSON(t, srv.URL+"/api/v1/"+LoadAppID+"/sendMessage", "Bearer "+FakeHonorAccessToken, `{"token":["t"]}`); r.StatusCode != 400 || !strings.Contains(body, "400") {
		t.Fatalf("honor (no timestamp header): %d %s", r.StatusCode, body)
	}
	if a.Accepted() != 2 {
		t.Fatalf("accepted %d, want 2", a.Accepted())
	}
}
