package api_test

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/google/uuid"
)

// Admins make keys for one environment (shown once), list them and revoke them; the
// new key works at once and stops at revocation; others are refused.
func TestDashboardKeys(t *testing.T) {
	f := setup(t)
	app := f.appOf(t, f.dev)
	_, adminEmail := f.newMember(t, false, map[uuid.UUID]string{app: "admin"})
	_, editorEmail := f.newMember(t, false, map[uuid.UUID]string{app: "editor"})
	admin, editor := f.mustLogin(t, adminEmail), f.mustLogin(t, editorEmail)
	base := f.url + "/v1/dashboard/environments/" + f.dev.String() + "/keys"
	body := `{"service":"orders-api","scopes":["subscribers:read"],"expiresInDays":30}`
	if r := dcall(t, http.MethodPost, base, editor, body); r.status != http.StatusForbidden {
		t.Fatalf("an editor making a key: %d", r.status)
	}
	for _, bad := range []string{`{"service":"","scopes":["subscribers:read"]}`, `{"service":"x","scopes":["root"]}`, `{"service":"x","scopes":[]}`, `{"service":"x","scopes":["subscribers:read"],"expiresInDays":5000}`} {
		if r := dcall(t, http.MethodPost, base, admin, bad); r.status != http.StatusBadRequest {
			t.Errorf("%s: %d %s", bad, r.status, r.body)
		}
	}
	r := dcall(t, http.MethodPost, base, admin, body)
	var made struct {
		Key    struct{ ID, Prefix string }
		Secret string
	}
	_ = json.Unmarshal([]byte(r.body), &made)
	if r.status != http.StatusOK || !strings.HasPrefix(made.Secret, "rzf_test_") || made.Key.ID == "" {
		t.Fatalf("create: %d %s", r.status, r.body)
	}
	if code, _ := call(t, http.MethodGet, f.envURL(f.dev, "/subscribers/nobody"), made.Secret, ""); code != http.StatusNotFound {
		t.Fatalf("the new key: %d", code)
	}
	if r := dcall(t, http.MethodGet, base, admin, ""); !strings.Contains(r.body, "orders-api") || strings.Contains(r.body, made.Secret) {
		t.Fatalf("list: %s", r.body)
	}
	if r := dcall(t, http.MethodPost, f.url+"/v1/dashboard/environments/"+f.prod.String()+"/keys/"+made.Key.ID+"/revoke", admin, `{}`); r.status != http.StatusNotFound {
		t.Fatalf("revoking through another environment: %d", r.status)
	}
	if r := dcall(t, http.MethodPost, base+"/"+made.Key.ID+"/revoke", admin, `{}`); r.status != http.StatusOK {
		t.Fatalf("revoke: %d %s", r.status, r.body)
	}
	if r := dcall(t, http.MethodPost, base+"/"+made.Key.ID+"/revoke", admin, `{}`); r.status != http.StatusNotFound {
		t.Fatalf("revoking twice: %d %s", r.status, r.body)
	}
	// The Connect route reaches the same service (it is in the server's prefixes).
	if r := dcall(t, http.MethodPost, f.url+"/rezify.v1.KeyService/ListKeys", admin, `{"environmentId":"`+f.dev.String()+`"}`); r.status != http.StatusOK || !strings.Contains(r.body, made.Key.ID) {
		t.Fatalf("ListKeys over Connect: %d %s", r.status, r.body)
	}
	dup := dcall(t, http.MethodPost, base, admin, `{"service":"dup","scopes":["subscribers:read","subscribers:read"]}`)
	if dup.status != http.StatusOK || strings.Count(dup.body, "subscribers:read") != 1 {
		t.Fatalf("duplicate scopes: %d %s", dup.status, dup.body)
	}
	if code, _ := call(t, http.MethodGet, f.envURL(f.dev, "/subscribers/nobody"), made.Secret, ""); code != http.StatusUnauthorized {
		t.Fatalf("a revoked key: %d", code)
	}
}
