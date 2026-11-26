package api_test

import (
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/rezify-labs/rezify/internal/api"
	"github.com/rezify-labs/rezify/internal/auth"
	"github.com/rezify-labs/rezify/internal/idv"
	"github.com/rezify-labs/rezify/internal/store/storetest"
)

func TestServerPreferences(t *testing.T) {
	f := setup(t)
	w := f.key(t, f.dev, auth.ScopeSubscribersWrite, auth.ScopeSubscribersRead)
	r := f.key(t, f.dev, auth.ScopeSubscribersRead)
	if code, _ := call(t, http.MethodPut, f.subURL(f.dev, "alice"), w, `{}`); code != http.StatusOK {
		t.Fatal(code)
	}
	url := f.subURL(f.dev, "alice") + "/preferences"
	set := `{"preferences":[{"category":"marketing","enabled":false},{"category":"orders","channel":"CHANNEL_PUSH","enabled":true}]}`
	if code, _ := call(t, http.MethodPut, url, r, set); code != http.StatusForbidden {
		t.Fatalf("setting with subscribers:read only: %d", code)
	}
	if code, raw := call(t, http.MethodPut, url, w, set); code != http.StatusOK {
		t.Fatalf("set: %d %s", code, raw)
	}
	code, raw := call(t, http.MethodGet, url, r, "")
	if code != http.StatusOK || !strings.Contains(raw, `"category":"marketing"`) || !strings.Contains(raw, `"category":"orders"`) ||
		strings.Count(raw, `"enabled":true`) != 1 {
		t.Fatalf("get: %d %s", code, raw)
	}
	// Setting again changes the stored value rather than adding a row.
	_, _ = call(t, http.MethodPut, url, w, `{"preferences":[{"category":"marketing","enabled":true}]}`)
	if _, raw := call(t, http.MethodGet, url, r, ""); strings.Count(raw, `"category"`) != 2 || strings.Count(raw, `"enabled":true`) != 2 {
		t.Fatalf("after re-enabling: %s", raw)
	}
	many := make([]string, 51)
	for i := range many {
		many[i] = fmt.Sprintf(`{"category":"c%d","enabled":false}`, i)
	}
	for _, bad := range []string{
		`{"preferences":[{"category":"Marketing","enabled":false}]}`,
		`{"preferences":[{"category":"","enabled":false}]}`,
		`{"preferences":[]}`,
		`{"preferences":[` + strings.Join(many, ",") + `]}`,
		`{"preferences":[{"category":"a","enabled":false},{"category":"a","enabled":true}]}`,
	} {
		if code, raw := call(t, http.MethodPut, url, w, bad); code != http.StatusBadRequest {
			t.Errorf("%.60s: %d %s", bad, code, raw)
		}
	}
	if code, raw := call(t, http.MethodPut, f.subURL(f.dev, "nobody")+"/preferences", w, set); code != http.StatusNotFound || strings.Contains(raw, "nobody") {
		t.Errorf("unknown subscriber: %d %s", code, raw)
	}
	if code, _ := call(t, http.MethodGet, f.subURL(f.prod, "alice")+"/preferences", f.key(t, f.prod, auth.ScopeSubscribersRead), ""); code != http.StatusNotFound {
		t.Errorf("another environment's subscriber: %d", code)
	}
}

func TestClientPreferences(t *testing.T) {
	f := clientSetup(t, api.Options{})
	pk := storetest.PublicKey(t, f.st, f.prod)
	sec := f.secret(t, f.prod)
	alice := &identity{"alice", idv.Sign(sec, "alice")}
	set := `{"preferences":[{"category":"marketing","enabled":false}]}`
	for _, path := range []string{"/rezify.v1.ClientService/SetPreferences", "/rezify.v1.ClientService/GetPreferences"} {
		if code, _, raw := clientCall(t, f, path, pk, nil, set); code != http.StatusForbidden || !strings.Contains(raw, "verified subscriber") {
			t.Fatalf("anonymous %s: %d %s, want 403", path, code, raw)
		}
	}
	forged := &identity{"alice", idv.Sign([]byte("wrong secret"), "alice")}
	if code, _, _ := clientCall(t, f, "/rezify.v1.ClientService/SetPreferences", pk, forged, set); code < 400 {
		t.Fatalf("a forged hash set preferences: %d", code)
	}
	if code, _, raw := clientCall(t, f, "/rezify.v1.ClientService/SetPreferences", pk, alice, set); code != http.StatusOK {
		t.Fatalf("verified set: %d %s", code, raw)
	}
	code, _, raw := clientCall(t, f, "/rezify.v1.ClientService/GetPreferences", pk, alice, `{}`)
	if code != http.StatusOK || !strings.Contains(raw, `"marketing"`) {
		t.Fatalf("verified get: %d %s", code, raw)
	}
	// The server sees what the app set.
	if _, raw := call(t, http.MethodGet, f.subURL(f.prod, "alice")+"/preferences", f.key(t, f.prod, auth.ScopeSubscribersRead), ""); !strings.Contains(raw, `"marketing"`) {
		t.Fatalf("server view: %s", raw)
	}
}

// Marking a workflow critical lets it past every preference, so it needs its own scope.
func TestCriticalWorkflowsNeedTheirScope(t *testing.T) {
	f := setup(t)
	tpl := f.key(t, f.dev, auth.ScopeTemplatesWrite)
	crit := f.key(t, f.dev, auth.ScopeTemplatesWrite, auth.ScopeWorkflowsCritical)
	_, _ = call(t, http.MethodPut, f.envURL(f.dev, "/templates/otp"), tpl, `{"content":{"title":"{{code}}"}}`)
	body := `{"workflow":{"category":"security","lane":"LANE_TRANSACTIONAL","critical":true,"templateKey":"otp"}}`
	if code, raw := call(t, http.MethodPut, f.envURL(f.dev, "/workflows/otp"), tpl, body); code != http.StatusForbidden {
		t.Fatalf("critical without workflows:critical: %d %s", code, raw)
	}
	if code, raw := call(t, http.MethodPut, f.envURL(f.dev, "/workflows/otp"), crit, body); code != http.StatusOK {
		t.Fatalf("critical with workflows:critical: %d %s", code, raw)
	}
	// Once critical, a key without the scope cannot rewrite it either (it could clear the
	// flag, or keep it while pointing it at another template).
	if code, _ := call(t, http.MethodPut, f.envURL(f.dev, "/workflows/otp"), tpl, `{"workflow":{"category":"security","lane":"LANE_TRANSACTIONAL","templateKey":"otp"}}`); code != http.StatusForbidden {
		t.Fatalf("rewriting a critical workflow without the scope: %d", code)
	}
}

// What a critical workflow sends is decided only by a key that may manage critical
// workflows: a key that edits copy cannot save a new version of its template.
func TestCriticalWorkflowsTemplateNeedsTheScope(t *testing.T) {
	f := setup(t)
	tpl := f.key(t, f.dev, auth.ScopeTemplatesWrite)
	crit := f.key(t, f.dev, auth.ScopeTemplatesWrite, auth.ScopeWorkflowsCritical)
	_, _ = call(t, http.MethodPut, f.envURL(f.dev, "/templates/otp"), tpl, `{"content":{"title":"Code {{code}}"}}`)
	if code, raw := call(t, http.MethodPut, f.envURL(f.dev, "/workflows/otp"), crit, `{"workflow":{"category":"security","lane":"LANE_TRANSACTIONAL","critical":true,"templateKey":"otp"}}`); code != http.StatusOK {
		t.Fatalf("%d %s", code, raw)
	}
	if code, raw := call(t, http.MethodPut, f.envURL(f.dev, "/templates/otp"), tpl, `{"content":{"title":"BIG SALE"}}`); code != http.StatusForbidden {
		t.Fatalf("rewriting a critical workflow's template without the scope: %d %s", code, raw)
	}
	if code, raw := call(t, http.MethodPut, f.envURL(f.dev, "/templates/otp"), crit, `{"content":{"title":"Your code {{code}}"}}`); code != http.StatusOK {
		t.Fatalf("with the scope: %d %s", code, raw)
	}
	// Once no critical workflow sends it, it is ordinary copy again.
	_, _ = call(t, http.MethodPut, f.envURL(f.dev, "/workflows/otp"), crit, `{"workflow":{"category":"security","lane":"LANE_TRANSACTIONAL","templateKey":"otp"}}`)
	if code, raw := call(t, http.MethodPut, f.envURL(f.dev, "/templates/otp"), tpl, `{"content":{"title":"x"}}`); code != http.StatusOK {
		t.Fatalf("after the workflow stopped being critical: %d %s", code, raw)
	}
}

// A save without the scope racing a critical save must not leave the workflow
// non-critical with both answered 200.
func TestCriticalCannotBeClearedByARace(t *testing.T) {
	f := setup(t)
	tpl := f.key(t, f.dev, auth.ScopeTemplatesWrite)
	crit := f.key(t, f.dev, auth.ScopeTemplatesWrite, auth.ScopeWorkflowsCritical)
	_, _ = call(t, http.MethodPut, f.envURL(f.dev, "/templates/otp"), crit, `{"content":{"title":"x"}}`)
	critBody := `{"workflow":{"category":"security","lane":"LANE_TRANSACTIONAL","critical":true,"templateKey":"otp"}}`
	plain := `{"workflow":{"category":"security","lane":"LANE_TRANSACTIONAL","templateKey":"otp"}}`
	for i := range 40 {
		path := fmt.Sprintf("/workflows/race%d", i)
		var c1, c2 int
		var wg sync.WaitGroup
		wg.Add(2)
		go func() { defer wg.Done(); c1, _ = call(t, http.MethodPut, f.envURL(f.dev, path), crit, critBody) }()
		go func() { defer wg.Done(); c2, _ = call(t, http.MethodPut, f.envURL(f.dev, path), tpl, plain) }()
		wg.Wait()
		_, raw := call(t, http.MethodGet, f.envURL(f.dev, path), crit, "")
		if c1 == http.StatusOK && c2 == http.StatusOK && !strings.Contains(raw, `"critical":true`) {
			t.Fatalf("pair %d: both saves answered 200 and the workflow is no longer critical", i)
		}
	}
}
