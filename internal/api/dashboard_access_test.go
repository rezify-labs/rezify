package api_test

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/rezify-labs/rezify/internal/api"
	"github.com/rezify-labs/rezify/internal/egress"
	"github.com/rezify-labs/rezify/internal/secrets"
	"github.com/rezify-labs/rezify/internal/store/storetest"
)

// Members reach the same services as keys, with the dashboard's cookie and CSRF token,
// limited by their role on the environment's app (spec: dashboard v1, section 2).
func TestMembersUseTheServicesByRole(t *testing.T) {
	keys, err := secrets.ParseKeyRing("1:" + secrets.GenerateKey())
	if err != nil {
		t.Fatal(err)
	}
	f := setupWith(t, api.Options{
		Queue: webhookQueue, WebhookKeys: keys, MemberKeys: keys,
		WebhookGuard: &egress.Guard{Resolver: dnsMap{"hooks.example.com": "93.184.216.34"}},
	})
	app := f.appOf(t, f.dev)
	login := func(owner bool, role string) session {
		t.Helper()
		roles := map[uuid.UUID]string{}
		if role != "" {
			roles[app] = role
		}
		_, email := f.newMember(t, owner, roles)
		return f.mustLogin(t, email)
	}
	viewer, editor, admin, owner, outsider := login(false, "viewer"), login(false, "editor"), login(false, "admin"), login(true, ""), login(false, "")
	other, _ := storetest.NewEnvs(t, f.st) // another app, where nobody here has a role

	env := func(e uuid.UUID, path string) string { return f.url + "/v1/environments/" + e.String() + path }
	cases := []struct {
		name, method, path, body string
		allowed                  []session
	}{
		{"read a subscriber", http.MethodGet, "/subscribers/u1", "", []session{viewer, editor, admin, owner}},
		{"write a subscriber", http.MethodPut, "/subscribers/u1", `{}`, []session{editor, admin, owner}},
		{"save a template", http.MethodPut, "/templates/promo", `{"content":{"title":"Hi"}}`, []session{editor, admin, owner}},
		{"save a critical workflow", http.MethodPut, "/workflows/otp", `{"workflow":{"category":"otp","lane":"LANE_TRANSACTIONAL","critical":true,"templateKey":"promo"}}`, []session{admin, owner}},
		{"list webhook endpoints", http.MethodGet, "/webhooks", "", []session{viewer, editor, admin, owner}},
		{"create a webhook endpoint", http.MethodPost, "/webhooks", `{"url":"https://hooks.example.com/a","events":["delivery.sent"]}`, []session{admin, owner}},
		{"send in development", http.MethodPost, "/notifications", `{"audience":{"subscribers":{"externalIds":["u1"]}},"content":{"title":"Hi"}}`, []session{editor, admin, owner}},
	}
	names := map[session]string{viewer: "viewer", editor: "editor", admin: "admin", owner: "owner", outsider: "no role"}
	for _, c := range cases {
		for _, s := range []session{viewer, editor, admin, owner, outsider} {
			want := false
			for _, a := range c.allowed {
				want = want || a == s
			}
			r := dcall(t, c.method, env(f.dev, c.path), s, c.body)
			// Allowed means past authorization: a 404 for a row not there yet still counts.
			if got := r.status != http.StatusForbidden && r.status != http.StatusUnauthorized; got != want {
				t.Errorf("%s as %s: %d %s; allowed %v", c.name, names[s], r.status, r.body, want)
			}
		}
		// A role on one app gives nothing on another.
		if r := dcall(t, c.method, env(other, c.path), admin, c.body); r.status != http.StatusForbidden {
			t.Errorf("%s in another app as its non-member: %d", c.name, r.status)
		}
	}

	// A receiver URL's query may hold its token: viewers and editors see it redacted,
	// admins and owners in full.
	if r := dcall(t, http.MethodPost, env(f.dev, "/webhooks"), admin, `{"url":"https://hooks.example.com/q?token=s3cr3t","events":["delivery.sent"]}`); r.status != http.StatusOK {
		t.Fatalf("create with a query: %d %s", r.status, r.body)
	}
	for s, full := range map[session]bool{viewer: false, editor: false, admin: true, owner: true} {
		r := dcall(t, http.MethodGet, env(f.dev, "/webhooks"), s, "")
		if r.status != http.StatusOK || strings.Contains(r.body, "s3cr3t") == !full || (!full && !strings.Contains(r.body, "/q?…")) {
			t.Errorf("list as %s: %d %s; full URL wanted: %v", names[s], r.status, r.body, full)
		}
	}

	// The CSRF token is needed, as for every dashboard call.
	if r := dcall(t, http.MethodGet, env(f.dev, "/subscribers/u1"), session{cookie: admin.cookie}, ""); r.status != http.StatusForbidden {
		t.Errorf("without the CSRF token: %d", r.status)
	}
	// Sending from the dashboard takes no idempotency key: it is a key's retry handle.
	if r := dcall(t, http.MethodPost, env(f.dev, "/notifications"), editor, `{"audience":{"subscribers":{"externalIds":["u1"]}},"content":{"title":"Hi"},"idempotencyKey":"k1"}`); r.status != http.StatusBadRequest {
		t.Errorf("an idempotency key from the dashboard: %d %s", r.status, r.body)
	}

	// The audit log names the member, not a service.
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, storetest.OwnerURL(t))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx) //nolint:errcheck // test cleanup
	var actorType string
	if err := conn.QueryRow(ctx, `SELECT actor_type FROM audit_log WHERE action = 'template.saved' AND env_id = $1 ORDER BY at DESC LIMIT 1`, f.dev).Scan(&actorType); err != nil || actorType != "member" {
		t.Errorf("template saved by a member is audited as %q (%v)", actorType, err)
	}
}

// A service key keeps working on the same paths, and a session cookie does not turn a
// key call into a member call.
func TestKeysAndSessionsStaySeparate(t *testing.T) {
	f := setup(t)
	key := f.key(t, f.dev, "subscribers:read")
	if code, raw := call(t, http.MethodGet, f.envURL(f.dev, "/subscribers/nobody"), key, ""); code != http.StatusNotFound {
		t.Fatalf("a key call: %d %s", code, raw)
	}
	if r := dcall(t, http.MethodGet, f.envURL(f.dev, "/subscribers/nobody"), session{}, ""); r.status != http.StatusUnauthorized || !strings.Contains(strings.ToLower(r.body), "key") {
		t.Fatalf("no key and no session: %d %s", r.status, r.body)
	}
}

// The switcher's list: an owner sees every app, a member only those they hold a role
// on; only an owner adds apps, each with its two environments.
func TestListAndCreateApps(t *testing.T) {
	f := setup(t)
	app := f.appOf(t, f.dev)
	_, ownerEmail := f.newMember(t, true, nil)
	_, editorEmail := f.newMember(t, false, map[uuid.UUID]string{app: "editor"})
	owner, editor := f.mustLogin(t, ownerEmail), f.mustLogin(t, editorEmail)
	r := dcall(t, http.MethodPost, f.url+"/v1/dashboard/apps", owner, `{"name":"Shop"}`)
	if r.status != http.StatusOK || strings.Count(r.body, `"kind"`) != 2 || !strings.Contains(r.body, `"production"`) {
		t.Fatalf("create: %d %s", r.status, r.body)
	}
	if r := dcall(t, http.MethodPost, f.url+"/v1/dashboard/apps", editor, `{"name":"Nope"}`); r.status != http.StatusForbidden {
		t.Fatalf("an editor creating an app: %d", r.status)
	}
	for _, bad := range []string{`{"name":""}`, `{"name":"` + strings.Repeat("x", 101) + `"}`} {
		if r := dcall(t, http.MethodPost, f.url+"/v1/dashboard/apps", owner, bad); r.status != http.StatusBadRequest {
			t.Errorf("%.40s: %d", bad, r.status)
		}
	}
	if r := dcall(t, http.MethodGet, f.url+"/v1/dashboard/apps", owner, ""); !strings.Contains(r.body, "Shop") || !strings.Contains(r.body, app.String()) {
		t.Fatalf("owner's list: %s", r.body)
	}
	r = dcall(t, http.MethodGet, f.url+"/v1/dashboard/apps", editor, "")
	if r.status != http.StatusOK || strings.Contains(r.body, "Shop") || !strings.Contains(r.body, app.String()) || !strings.Contains(r.body, "ROLE_EDITOR") {
		t.Fatalf("editor's list: %d %s", r.status, r.body)
	}
}
