package api_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/rezify-labs/rezify/internal/auth"
)

// Templates and workflows page by key; each template shows its latest version, and its
// versions page newest first (spec: dashboard v1, 2.3c).
func TestListTemplatesAndWorkflows(t *testing.T) {
	f := setup(t)
	key := f.key(t, f.dev, auth.ScopeTemplatesWrite)
	for i := range 5 {
		k := fmt.Sprintf("t%d", i)
		for v := range 3 {
			if code, raw := call(t, http.MethodPut, f.envURL(f.dev, "/templates/"+k), key, fmt.Sprintf(`{"content":{"title":"%s v%d"}}`, k, v+1)); code != http.StatusOK {
				t.Fatalf("save: %d %s", code, raw)
			}
		}
		if code, raw := call(t, http.MethodPut, f.envURL(f.dev, "/workflows/w"+k[1:]), key, `{"workflow":{"category":"orders","templateKey":"`+k+`"}}`); code != http.StatusOK {
			t.Fatalf("workflow: %d %s", code, raw)
		}
	}
	// Another environment's rows never show.
	other := f.key(t, f.prod, auth.ScopeTemplatesWrite)
	call(t, http.MethodPut, f.envURL(f.prod, "/templates/t0x"), other, `{"content":{"title":"prod"}}`)

	type page struct {
		Templates []struct {
			Key, Title string
			Version    int
		}
		Workflows []struct{ Key, TemplateKey string }
		Versions  []struct{ Version int }
		Next      string `json:"nextPageToken"`
	}
	get := func(path string) page {
		t.Helper()
		code, raw := call(t, http.MethodGet, f.envURL(f.dev, path), key, "")
		if code != http.StatusOK {
			t.Fatalf("%s: %d %s", path, code, raw)
		}
		var p page
		_ = json.Unmarshal([]byte(raw), &p)
		return p
	}
	var keys []string
	for tok, first := "", true; first || tok != ""; first = false {
		p := get("/templates?pageSize=2&pageToken=" + url.QueryEscape(tok))
		for _, x := range p.Templates {
			if x.Version != 3 || !strings.HasSuffix(x.Title, "v3") {
				t.Errorf("%s: latest is v%d %q", x.Key, x.Version, x.Title)
			}
			keys = append(keys, x.Key)
		}
		tok = p.Next
	}
	if strings.Join(keys, ",") != "t0,t1,t2,t3,t4" {
		t.Fatalf("templates by page: %v", keys)
	}
	p := get("/templates/t1/versions?pageSize=2")
	if len(p.Versions) != 2 || p.Versions[0].Version != 3 || p.Next == "" {
		t.Fatalf("versions page 1: %+v", p)
	}
	if p = get("/templates/t1/versions?pageSize=2&pageToken=" + url.QueryEscape(p.Next)); len(p.Versions) != 1 || p.Versions[0].Version != 1 || p.Next != "" {
		t.Fatalf("versions page 2: %+v", p)
	}
	if p = get("/workflows?pageSize=3"); len(p.Workflows) != 3 || p.Workflows[0].Key != "w0" || p.Next == "" {
		t.Fatalf("workflows page 1: %+v", p)
	}
	if p = get("/workflows?pageSize=3&pageToken=" + url.QueryEscape(p.Next)); len(p.Workflows) != 2 || p.Workflows[1].TemplateKey != "t4" || p.Next != "" {
		t.Fatalf("workflows page 2: %+v", p)
	}
	for _, bad := range []string{"/templates?pageSize=101", "/templates?pageToken=%21%21", "/templates?pageToken=" + url.QueryEscape("Li4v"), "/templates/t1/versions?pageToken=MQ", "/workflows?pageSize=-1"} {
		if code, raw := call(t, http.MethodGet, f.envURL(f.dev, bad), key, ""); code != http.StatusBadRequest {
			t.Errorf("%s: %d %s", bad, code, raw)
		}
	}
	if code, _ := call(t, http.MethodGet, f.envURL(f.dev, "/templates/nope/versions"), key, ""); code != http.StatusNotFound {
		t.Errorf("versions of no template: %d", code)
	}
	if code, _ := call(t, http.MethodGet, f.envURL(f.dev, "/templates"), f.key(t, f.dev, auth.ScopeSend), ""); code != http.StatusForbidden {
		t.Errorf("listing without templates:write: %d", code)
	}
}

// A preview renders content with a sample payload and subscriber, and stores nothing.
func TestRenderPreview(t *testing.T) {
	f := setup(t)
	key := f.key(t, f.dev, auth.ScopeTemplatesWrite)
	u := f.envURL(f.dev, "/templates:preview")
	body := `{"content":{"title":"Hi {{subscriber.first_name | default \"there\"}}","body":"Order #{{order.id}}","localized":{"bn":{"title":"হ্যালো {{subscriber.first_name}}"}}},` +
		`"payload":{"order":{"id":42}},"subscriber":{"first_name":"Rina"}}`
	code, raw := call(t, http.MethodPost, u, key, body)
	if code != http.StatusOK || !strings.Contains(raw, `"title":"Hi Rina"`) || !strings.Contains(raw, `"body":"Order #42"`) || !strings.Contains(raw, `"usesSubscriber":true`) {
		t.Fatalf("preview: %d %s", code, raw)
	}
	if code, raw := call(t, http.MethodPost, u, key, strings.Replace(body, `"subscriber":{"first_name":"Rina"}`, `"locale":"bn","subscriber":{"first_name":"Rina"}`, 1)); code != http.StatusOK || !strings.Contains(raw, "হ্যালো Rina") {
		t.Fatalf("localized preview: %d %s", code, raw)
	}
	if code, raw := call(t, http.MethodPost, u, key, `{"content":{"title":"Hi {{subscriber.first_name | default \"there\"}}"}}`); code != http.StatusOK || !strings.Contains(raw, "Hi there") {
		t.Fatalf("no sample: %d %s", code, raw)
	}
	for _, bad := range []string{
		`{"content":{"title":"{{x"}}`,
		`{"content":{"title":"x"},"locale":"fr"}`,
		`{"content":{"title":"x"},"payload":{"big":"` + strings.Repeat("a", 70<<10) + `"}}`,
	} {
		if code, raw := call(t, http.MethodPost, u, key, bad); code != http.StatusBadRequest {
			t.Errorf("%.50s: %d %s", bad, code, raw)
		}
	}
	if code, raw := call(t, http.MethodGet, f.envURL(f.dev, "/templates"), key, ""); code != http.StatusOK || strings.Contains(raw, `"key"`) {
		t.Errorf("a preview stored a template: %s", raw)
	}
}
