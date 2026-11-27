package api_test

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/rezify-labs/rezify/internal/auth"
	"github.com/rezify-labs/rezify/internal/pipeline"
	"github.com/rezify-labs/rezify/internal/store/db"
)

func (f fixture) envURL(env uuid.UUID, path string) string {
	return f.url + "/v1/environments/" + env.String() + path
}

func (f fixture) stored(t *testing.T, id string) (pipeline.Content, string) {
	t.Helper()
	nid := uuid.MustParse(id)
	sec, nsec := nid.Time().UnixTime()
	var n db.Notification
	if err := f.st.InEnv(context.Background(), f.dev, func(q *db.Queries) error {
		var err error
		n, err = q.GetNotification(context.Background(), db.GetNotificationParams{EnvID: f.dev, ID: nid, CreatedAt: time.Unix(sec, nsec).UTC().Truncate(time.Millisecond)})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	var c pipeline.Content
	_ = json.Unmarshal(n.Content, &c)
	return c, n.Lane
}

func TestTemplatesAndWorkflows(t *testing.T) {
	f := setup(t)
	key := f.key(t, f.dev, auth.ScopeTemplatesWrite, auth.ScopeSend)
	sendOnly := f.key(t, f.dev, auth.ScopeSend)
	tplURL := f.envURL(f.dev, "/templates/order-paid")

	if code, _ := call(t, http.MethodPut, tplURL, sendOnly, `{"content":{"title":"x"}}`); code != http.StatusForbidden {
		t.Fatalf("saving a template without templates:write: %d", code)
	}
	for _, bad := range []string{
		`{"content":{"title":"{{name"}}`,
		`{"content":{"title":"{{a | shout}}"}}`,
		`{"content":{}}`,
		`{}`,
	} {
		if code, raw := call(t, http.MethodPut, tplURL, key, bad); code != http.StatusBadRequest {
			t.Errorf("template %s: %d %s", bad, code, raw)
		}
	}
	if code, _ := call(t, http.MethodPut, f.envURL(f.dev, "/templates/Bad_Key"), key, `{"content":{"title":"x"}}`); code != http.StatusBadRequest {
		t.Errorf("an uppercase key: %d", code)
	}
	v1 := `{"content":{"title":"Order {{order.id}} paid","body":"Thanks {{name | default \"friend\"}}","localized":{"bn":{"title":"অর্ডার {{order.id}}"}}}}`
	for want := 1; want <= 2; want++ {
		code, raw := call(t, http.MethodPut, tplURL, key, v1)
		if code != http.StatusOK || !strings.Contains(raw, `"version":`+string(rune('0'+want))) {
			t.Fatalf("save %d: %d %s", want, code, raw)
		}
	}
	if code, raw := call(t, http.MethodGet, tplURL, key, ""); code != http.StatusOK || !strings.Contains(raw, `"version":2`) || strings.Contains(raw, `"usesSubscriber":true`) {
		t.Fatalf("get latest: %d %s", code, raw)
	}
	if code, raw := call(t, http.MethodGet, tplURL+"?version=1", key, ""); code != http.StatusOK || !strings.Contains(raw, `"version":1`) {
		t.Fatalf("get version 1: %d %s", code, raw)
	}
	if code, _ := call(t, http.MethodGet, f.envURL(f.prod, "/templates/order-paid"), f.key(t, f.prod, auth.ScopeTemplatesWrite), ""); code != http.StatusNotFound {
		t.Fatalf("another environment sees the template: %d", code)
	}

	wfURL := f.envURL(f.dev, "/workflows/order-paid")
	for _, bad := range []string{
		`{"workflow":{"category":"Orders","templateKey":"order-paid"}}`,
		`{"workflow":{"category":"orders"}}`,
		`{"workflow":{"category":"orders","templateKey":"order-paid","critical":true}}`, // critical must be transactional
		`{"workflow":{"key":"other","category":"orders","templateKey":"order-paid"}}`,
	} {
		if code, raw := call(t, http.MethodPut, wfURL, key, bad); code != http.StatusBadRequest {
			t.Errorf("workflow %s: %d %s", bad, code, raw)
		}
	}
	if code, raw := call(t, http.MethodPut, wfURL, key, `{"workflow":{"category":"orders","lane":"LANE_TRANSACTIONAL","templateKey":"order-paid"}}`); code != http.StatusOK {
		t.Fatalf("save workflow: %d %s", code, raw)
	}
	if code, raw := call(t, http.MethodGet, wfURL, key, ""); code != http.StatusOK || !strings.Contains(raw, `"category":"orders"`) {
		t.Fatalf("get workflow: %d %s", code, raw)
	}

	// Sending by workflow renders the template once per locale with the payload, and
	// takes the workflow's lane.
	body := `{"audience":{"subscribers":{"externalIds":["u1"]}},"workflow":"order-paid","payload":{"order":{"id":77},"name":"Rahim"}}`
	code, r, raw := send(t, f, key, body)
	if code != http.StatusOK {
		t.Fatalf("send by workflow: %d %s", code, raw)
	}
	c, lane := f.stored(t, r.Notification.ID)
	if lane != "transactional" || c.Templated || c.Title != "Order 77 paid" || c.Body != "Thanks Rahim" ||
		c.Localized["bn"].Title != "অর্ডার 77" || c.Workflow != "order-paid" || c.Category != "orders" || c.TemplateVersion != 2 {
		t.Fatalf("stored %+v on %s", c, lane)
	}
	for _, bad := range []struct {
		body string
		code int
	}{
		{`{"audience":{"subscribers":{"externalIds":["u1"]}},"workflow":"nope"}`, http.StatusNotFound},
		{`{"audience":{"subscribers":{"externalIds":["u1"]}},"workflow":"order-paid","content":{"title":"x"}}`, http.StatusBadRequest},
		{`{"audience":{"subscribers":{"externalIds":["u1"]}},"workflow":"order-paid","lane":"LANE_BULK"}`, http.StatusBadRequest},
		{`{"audience":{"subscribers":{"externalIds":["u1"]}},"content":{"title":"x"},"payload":{"a":1}}`, http.StatusBadRequest},
		{`{"audience":{"subscribers":{"externalIds":["u1"]}},"workflow":"order-paid","payload":{"name":"` + strings.Repeat("x", 17000) + `"}}`, http.StatusBadRequest},
	} {
		if code, _, raw := send(t, f, key, bad.body); code != bad.code {
			t.Errorf("%.90s: %d %s, want %d", bad.body, code, raw, bad.code)
		}
	}
	// A bulk-only key cannot send through a transactional workflow.
	bulk := f.laneKey(t, f.dev, "bulk", auth.ScopeSend)
	if code, _, _ := send(t, f, bulk, body); code != http.StatusForbidden {
		t.Errorf("a bulk key on a transactional workflow: %d", code)
	}
	// A payload that renders past the limit is refused at accept time.
	big := `{"audience":{"subscribers":{"externalIds":["u1"]}},"workflow":"order-paid","payload":{"name":"` + strings.Repeat("y", 3600) + `"}}`
	if code, _, raw := send(t, f, key, big); code != http.StatusBadRequest {
		t.Errorf("a rendered body over 3.5 KB: %d %s", code, raw)
	}
}

// A template that reads the subscriber is stored as source, for the provider worker.
func TestWorkflowWithSubscriberVariables(t *testing.T) {
	f := setup(t)
	key := f.key(t, f.dev, auth.ScopeTemplatesWrite, auth.ScopeSend)
	if code, raw := call(t, http.MethodPut, f.envURL(f.dev, "/templates/welcome"), key, `{"content":{"title":"Hi {{subscriber.first_name}}","body":"Code {{code}}"}}`); code != http.StatusOK {
		t.Fatalf("%d %s", code, raw)
	}
	if code, raw := call(t, http.MethodGet, f.envURL(f.dev, "/templates/welcome"), key, ""); !strings.Contains(raw, `"usesSubscriber":true`) {
		t.Fatalf("uses_subscriber not reported: %d %s", code, raw)
	}
	if code, _ := call(t, http.MethodPut, f.envURL(f.dev, "/workflows/welcome"), key, `{"workflow":{"category":"onboarding","templateKey":"welcome"}}`); code != http.StatusOK {
		t.Fatal(code)
	}
	code, r, raw := send(t, f, key, `{"audience":{"all":true},"workflow":"welcome","payload":{"code":"A1"}}`)
	if code != http.StatusOK {
		t.Fatalf("%d %s", code, raw)
	}
	c, lane := f.stored(t, r.Notification.ID)
	var payload map[string]any
	_ = json.Unmarshal(c.Payload, &payload)
	if lane != "bulk" || !c.Templated || c.Title != "Hi {{subscriber.first_name}}" || payload["code"] != "A1" {
		t.Fatalf("stored %+v %s", c, lane)
	}
	// Editing the template later does not change the accepted notification.
	_, _ = call(t, http.MethodPut, f.envURL(f.dev, "/templates/welcome"), key, `{"content":{"title":"Changed"}}`)
	if c2, _ := f.stored(t, r.Notification.ID); c2.Title != c.Title {
		t.Fatal("an accepted notification changed with its template")
	}
}

// Concurrent saves of one template each get the next version.
func TestConcurrentTemplateSaves(t *testing.T) {
	f := setup(t)
	key := f.key(t, f.dev, auth.ScopeTemplatesWrite)
	url := f.envURL(f.dev, "/templates/busy")
	codes := make(chan int, 16)
	for range 16 {
		go func() {
			req, _ := http.NewRequestWithContext(context.Background(), http.MethodPut, url, strings.NewReader(`{"content":{"title":"x"}}`))
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Authorization", "Bearer "+key)
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				codes <- 0
				return
			}
			_ = resp.Body.Close()
			codes <- resp.StatusCode
		}()
	}
	for range 16 {
		if c := <-codes; c != http.StatusOK {
			t.Errorf("a concurrent save answered %d", c)
		}
	}
	if code, raw := call(t, http.MethodGet, url, key, ""); !strings.Contains(raw, `"version":16`) {
		t.Fatalf("latest after 16 saves: %d %s", code, raw)
	}
}

// A retry with the same idempotency key returns the first notification, even after the
// template changed in a way that would refuse the request now.
func TestIdempotentRetryIgnoresLaterTemplateEdits(t *testing.T) {
	f := setup(t)
	key := f.key(t, f.dev, auth.ScopeTemplatesWrite, auth.ScopeSend)
	_, _ = call(t, http.MethodPut, f.envURL(f.dev, "/templates/t"), key, `{"content":{"title":"{{a}}"}}`)
	_, _ = call(t, http.MethodPut, f.envURL(f.dev, "/workflows/w"), key, `{"workflow":{"category":"c","templateKey":"t"}}`)
	body := `{"audience":{"subscribers":{"externalIds":["u1"]}},"workflow":"w","payload":{"a":"` + strings.Repeat("x", 2000) + `"},"idempotencyKey":"k1"}`
	code, first, raw := send(t, f, key, body)
	if code != http.StatusOK {
		t.Fatalf("%d %s", code, raw)
	}
	_, _ = call(t, http.MethodPut, f.envURL(f.dev, "/templates/t"), key, `{"content":{"title":"{{a}}","body":"{{a}}"}}`) // now over 3.5 KB
	code, again, raw := send(t, f, key, body)
	if code != http.StatusOK || !again.Duplicate || again.Notification.ID != first.Notification.ID {
		t.Fatalf("retry after a template edit: %d %s", code, raw)
	}
}

// A workflow's frequency cap is validated, read back, and copied into each
// notification accepted, so later edits never change it.
func TestWorkflowFrequencyCap(t *testing.T) {
	f := setup(t)
	key := f.key(t, f.dev, auth.ScopeTemplatesWrite, auth.ScopeSend, auth.ScopeWorkflowsCritical)
	if code, raw := call(t, http.MethodPut, f.envURL(f.dev, "/templates/promo"), key, `{"content":{"title":"Sale"}}`); code != http.StatusOK {
		t.Fatalf("save template: %d %s", code, raw)
	}
	wfURL := f.envURL(f.dev, "/workflows/promo")
	for _, cp := range []string{
		`{}`,
		`{"count":0,"windowSeconds":3600}`,
		`{"count":101,"windowSeconds":3600}`,
		`{"count":1}`,
		`{"count":1,"windowSeconds":59}`,
		`{"count":1,"windowSeconds":604801}`,
		`{"count":-1,"windowSeconds":3600}`,
	} {
		body := `{"workflow":{"category":"marketing","templateKey":"promo","frequencyCap":` + cp + `}}`
		if code, raw := call(t, http.MethodPut, wfURL, key, body); code != http.StatusBadRequest {
			t.Errorf("cap %s: %d %s", cp, code, raw)
		}
	}
	critical := `{"workflow":{"category":"otp","lane":"LANE_TRANSACTIONAL","critical":true,"templateKey":"promo","frequencyCap":{"count":1,"windowSeconds":60}}}`
	if code, raw := call(t, http.MethodPut, f.envURL(f.dev, "/workflows/otp"), key, critical); code != http.StatusBadRequest {
		t.Errorf("a critical workflow with a cap: %d %s", code, raw)
	}

	if code, raw := call(t, http.MethodPut, wfURL, key, `{"workflow":{"category":"marketing","templateKey":"promo","frequencyCap":{"count":3,"windowSeconds":86400}}}`); code != http.StatusOK {
		t.Fatalf("save capped workflow: %d %s", code, raw)
	}
	if code, raw := call(t, http.MethodGet, wfURL, key, ""); code != http.StatusOK || !strings.Contains(strings.ReplaceAll(raw, " ", ""), `"frequencyCap":{"count":3,"windowSeconds":86400}`) {
		t.Fatalf("get workflow: %d %s", code, raw)
	}
	body := `{"audience":{"subscribers":{"externalIds":["u1"]}},"workflow":"promo"}`
	_, r, raw := send(t, f, key, body)
	if r.Notification.ID == "" {
		t.Fatalf("send: %s", raw)
	}
	if c, _ := f.stored(t, r.Notification.ID); c.Cap == nil || c.Cap.Count != 3 || c.Cap.WindowSeconds != 86400 {
		t.Fatalf("stored cap %+v; want 3 per day", c.Cap)
	}

	// Removing the cap: later notifications carry none; the earlier one keeps its own.
	if code, raw := call(t, http.MethodPut, wfURL, key, `{"workflow":{"category":"marketing","templateKey":"promo"}}`); code != http.StatusOK {
		t.Fatalf("clear cap: %d %s", code, raw)
	}
	if code, raw := call(t, http.MethodGet, wfURL, key, ""); code != http.StatusOK || strings.Contains(raw, `"frequencyCap":{`) {
		t.Fatalf("get workflow after clearing: %d %s", code, raw)
	}
	_, r2, _ := send(t, f, key, body)
	if c, _ := f.stored(t, r2.Notification.ID); c.Cap != nil {
		t.Fatalf("a notification after clearing carries cap %+v", c.Cap)
	}
	if c, _ := f.stored(t, r.Notification.ID); c.Cap == nil {
		t.Fatal("the earlier notification lost its cap")
	}
}
