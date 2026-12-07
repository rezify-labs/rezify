package api_test

import (
	"context"
	"crypto/hmac"
	"crypto/sha1" //nolint:gosec // RFC 6238
	"encoding/base32"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/rezify-labs/rezify/internal/api"
	"github.com/rezify-labs/rezify/internal/clientip"
	"github.com/rezify-labs/rezify/internal/members"
	"github.com/rezify-labs/rezify/internal/ratelimit"
	"github.com/rezify-labs/rezify/internal/secrets"
	"github.com/rezify-labs/rezify/internal/store/db"
	"github.com/rezify-labs/rezify/internal/store/storetest"
)

const testPassword = "correct horse battery"

func memberKeys(t *testing.T) *secrets.KeyRing {
	t.Helper()
	k, err := secrets.ParseKeyRing("1:" + secrets.GenerateKey())
	if err != nil {
		t.Fatal(err)
	}
	return k
}

// newMember adds a member straight to the store, with roles on apps.
func (f fixture) newMember(t *testing.T, owner bool, roles map[uuid.UUID]string) (uuid.UUID, string) {
	t.Helper()
	ctx := context.Background()
	h, err := members.HashPassword(testPassword)
	if err != nil {
		t.Fatal(err)
	}
	id := uuid.Must(uuid.NewV7())
	email := "m-" + id.String() + "@example.com"
	if err := f.st.Admin(ctx, func(q *db.Queries) error {
		if _, err := q.CreateMember(ctx, db.CreateMemberParams{ID: id, Email: email, PasswordHash: h, Owner: owner}); err != nil {
			return err
		}
		for app, role := range roles {
			if err := q.SetMemberRole(ctx, db.SetMemberRoleParams{MemberID: id, AppID: app, Role: role}); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return id, email
}

func (f fixture) appOf(t *testing.T, env uuid.UUID) uuid.UUID {
	t.Helper()
	var app uuid.UUID
	if err := f.st.Admin(context.Background(), func(q *db.Queries) error {
		e, err := q.GetEnvironment(context.Background(), env)
		app = e.AppID
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return app
}

type session struct{ cookie, csrf string }

type reply struct {
	status int
	body   string
	header http.Header
}

func dcall(t *testing.T, method, u string, s session, body string) reply {
	t.Helper()
	req, _ := http.NewRequestWithContext(context.Background(), method, u, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	if s.cookie != "" {
		req.Header.Set("Cookie", api.SessionCookie+"="+s.cookie)
	}
	if s.csrf != "" {
		req.Header.Set(api.HeaderCSRF, s.csrf)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	b, _ := io.ReadAll(resp.Body)
	return reply{resp.StatusCode, string(b), resp.Header}
}

func (f fixture) login(t *testing.T, email, password, code string) (session, reply) {
	t.Helper()
	b, _ := json.Marshal(map[string]string{"email": email, "password": password, "totpCode": code})
	r := dcall(t, http.MethodPost, f.url+"/v1/dashboard/login", session{}, string(b))
	if r.status != http.StatusOK {
		return session{}, r
	}
	var out struct{ CsrfToken string }
	_ = json.Unmarshal([]byte(r.body), &out)
	for _, c := range (&http.Response{Header: r.header}).Cookies() {
		if c.Name == api.SessionCookie {
			return session{cookie: c.Value, csrf: out.CsrfToken}, r
		}
	}
	t.Fatalf("login set no session cookie: %v", r.header)
	return session{}, r
}

func (f fixture) mustLogin(t *testing.T, email string) session {
	t.Helper()
	s, r := f.login(t, email, testPassword, "")
	if r.status != http.StatusOK {
		t.Fatalf("login: %d %s", r.status, r.body)
	}
	return s
}

func TestDashboardLoginAndSession(t *testing.T) {
	f := setup(t)
	_, email := f.newMember(t, false, nil)

	_, wrong := f.login(t, email, "not the password", "")
	_, unknown := f.login(t, "nobody-"+uuid.NewString()+"@example.com", testPassword, "")
	if wrong.status != http.StatusUnauthorized || unknown.status != http.StatusUnauthorized || wrong.body != unknown.body {
		t.Fatalf("a wrong password (%d %s) and an unknown email (%d %s) must look the same", wrong.status, wrong.body, unknown.status, unknown.body)
	}
	if strings.Contains(wrong.body, email) {
		t.Fatal("the error echoes the email")
	}

	s, r := f.login(t, " "+strings.ToUpper(email)+" ", testPassword, "")
	if r.status != http.StatusOK {
		t.Fatalf("login with a differently written email: %d %s", r.status, r.body)
	}
	setCookie := r.header.Get("Set-Cookie")
	for _, want := range []string{api.SessionCookie + "=", "Path=/", "HttpOnly", "Secure", "SameSite=Lax"} {
		if !strings.Contains(setCookie, want) {
			t.Errorf("Set-Cookie %q lacks %q", setCookie, want)
		}
	}
	if strings.Contains(strings.ToLower(setCookie), "domain=") {
		t.Error("a __Host- cookie must not carry a Domain")
	}
	me := f.url + "/v1/dashboard/me"
	if r := dcall(t, http.MethodGet, me, s, ""); r.status != http.StatusOK || !strings.Contains(r.body, email) {
		t.Fatalf("GetMe: %d %s", r.status, r.body)
	}
	if r := dcall(t, http.MethodGet, me, session{cookie: s.cookie}, ""); r.status != http.StatusForbidden {
		t.Errorf("without the CSRF token: %d, want 403", r.status)
	}
	if r := dcall(t, http.MethodGet, me, session{cookie: s.cookie, csrf: s.csrf + "x"}, ""); r.status != http.StatusForbidden {
		t.Errorf("with a wrong CSRF token: %d, want 403", r.status)
	}
	other := f.mustLogin(t, email)
	if r := dcall(t, http.MethodGet, me, session{cookie: s.cookie, csrf: other.csrf}, ""); r.status != http.StatusForbidden {
		t.Errorf("with another session's CSRF token: %d, want 403", r.status)
	}
	if r := dcall(t, http.MethodGet, me, session{csrf: s.csrf}, ""); r.status != http.StatusUnauthorized {
		t.Errorf("without the cookie: %d, want 401", r.status)
	}
	// A service key is not a session, and a session cookie does not open the server API.
	if r := dcall(t, http.MethodGet, me, session{}, ""); r.status != http.StatusUnauthorized {
		t.Errorf("anonymous GetMe: %d", r.status)
	}
	if code, _ := call(t, http.MethodGet, f.subURL(f.dev, "x"), "", ""); code != http.StatusUnauthorized {
		t.Errorf("server API without a key: %d", code)
	}

	sessions := dcall(t, http.MethodGet, f.url+"/v1/dashboard/sessions", s, "")
	if sessions.status != http.StatusOK || strings.Count(sessions.body, `"id"`) != 2 || !strings.Contains(sessions.body, `"current":true`) {
		t.Fatalf("ListSessions: %d %s", sessions.status, sessions.body)
	}
	if r := dcall(t, http.MethodPost, f.url+"/v1/dashboard/logout", s, "{}"); r.status != http.StatusOK ||
		!strings.Contains(r.header.Get("Set-Cookie"), "Max-Age=0") {
		t.Fatalf("Logout: %d %v", r.status, r.header)
	}
	if r := dcall(t, http.MethodGet, me, s, ""); r.status != http.StatusUnauthorized {
		t.Errorf("after logout: %d, want 401", r.status)
	}
	if r := dcall(t, http.MethodGet, me, other, ""); r.status != http.StatusOK {
		t.Errorf("logout ended the member's other session too: %d", r.status)
	}
}

func TestDashboardSessionRules(t *testing.T) {
	f := setup(t)
	id, email := f.newMember(t, false, nil)
	_, otherEmail := f.newMember(t, false, nil)
	s := f.mustLogin(t, email)
	o := f.mustLogin(t, otherEmail)

	// One member cannot revoke another's session, and it looks like no session at all.
	var list struct{ Sessions []struct{ ID string } }
	_ = json.Unmarshal([]byte(dcall(t, http.MethodGet, f.url+"/v1/dashboard/sessions", o, "").body), &list)
	if r := dcall(t, http.MethodPost, f.url+"/v1/dashboard/sessions/"+list.Sessions[0].ID+":revoke", s, "{}"); r.status != http.StatusNotFound {
		t.Errorf("revoking another member's session: %d, want 404", r.status)
	}
	if r := dcall(t, http.MethodGet, f.url+"/v1/dashboard/me", o, ""); r.status != http.StatusOK {
		t.Fatal("another member's session was revoked")
	}

	// Idle sessions end.
	owner, err := pgx.Connect(context.Background(), storetest.OwnerURL(t))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = owner.Close(context.Background()) }()
	if _, err := owner.Exec(context.Background(), `UPDATE member_sessions SET last_seen_at = now() - interval '31 minutes' WHERE member_id = $1`, id); err != nil {
		t.Fatal(err)
	}
	if r := dcall(t, http.MethodGet, f.url+"/v1/dashboard/me", s, ""); r.status != http.StatusUnauthorized {
		t.Errorf("a session idle for 31 minutes: %d, want 401", r.status)
	}
}

// Every dashboard procedure, called as every kind of member, is allowed or denied as
// its permission says.
func TestDashboardRBAC(t *testing.T) {
	f := setup(t)
	app, otherApp := f.appOf(t, f.dev), f.appOf(t, setup(t).dev)
	_, ownerEmail := f.newMember(t, true, nil)
	_, adminEmail := f.newMember(t, false, map[uuid.UUID]string{app: "admin"})
	_, editorEmail := f.newMember(t, false, map[uuid.UUID]string{app: "editor"})
	_, viewerEmail := f.newMember(t, false, map[uuid.UUID]string{app: "viewer"})
	_, otherAdminEmail := f.newMember(t, false, map[uuid.UUID]string{otherApp: "admin"})
	target, _ := f.newMember(t, false, nil)

	type who struct {
		name string
		s    session
	}
	callers := []who{
		{"anonymous", session{}},
		{"viewer", f.mustLogin(t, viewerEmail)},
		{"editor", f.mustLogin(t, editorEmail)},
		{"other app admin", f.mustLogin(t, otherAdminEmail)},
		{"app admin", f.mustLogin(t, adminEmail)},
		{"owner", f.mustLogin(t, ownerEmail)},
	}
	roleURL := f.url + "/v1/dashboard/apps/" + app.String() + "/members/" + target.String()
	cases := []struct {
		method, path, body string
		allowed            []string // callers that pass authorization
	}{
		{http.MethodGet, "/v1/dashboard/me", "", []string{"viewer", "editor", "other app admin", "app admin", "owner"}},
		{http.MethodGet, "/v1/dashboard/sessions", "", []string{"viewer", "editor", "other app admin", "app admin", "owner"}},
		{http.MethodPost, "/v1/dashboard/sessions/" + uuid.NewString() + ":revoke", "{}", []string{"viewer", "editor", "other app admin", "app admin", "owner"}},
		{http.MethodPut, strings.TrimPrefix(roleURL, f.url), `{"role":"ROLE_VIEWER"}`, []string{"app admin", "owner"}},
		{http.MethodDelete, strings.TrimPrefix(roleURL, f.url), "", []string{"app admin", "owner"}},
		{http.MethodGet, "/v1/dashboard/apps/" + app.String() + "/members", "", []string{"app admin", "owner"}},
		{http.MethodGet, "/v1/dashboard/members", "", []string{"owner"}},
		{http.MethodPost, "/v1/dashboard/members", `{"email":"new-` + uuid.NewString() + `@example.com","password":"` + testPassword + `"}`, []string{"owner"}},
		{http.MethodPost, "/v1/dashboard/members/" + uuid.NewString() + ":disable", "{}", []string{"owner"}},
		{http.MethodPut, "/v1/dashboard/settings/require-totp", `{"requireTotp":false}`, []string{"owner"}},
	}
	for _, c := range cases {
		for _, w := range callers {
			r := dcall(t, c.method, f.url+c.path, w.s, c.body)
			denied := r.status == http.StatusUnauthorized || r.status == http.StatusForbidden
			allowed := false
			for _, a := range c.allowed {
				allowed = allowed || a == w.name
			}
			if allowed == denied {
				t.Errorf("%s %s as %s: %d %s (allowed: %v)", c.method, c.path, w.name, r.status, r.body, allowed)
			}
		}
	}
}

func TestDashboardListAppMembers(t *testing.T) {
	f := setup(t)
	app, otherApp := f.appOf(t, f.dev), f.appOf(t, setup(t).dev)
	_, adminEmail := f.newMember(t, false, map[uuid.UUID]string{app: "admin"})
	ids := map[string]string{}
	for _, role := range []string{"editor", "viewer", "viewer"} {
		id, _ := f.newMember(t, false, map[uuid.UUID]string{app: role, otherApp: "admin"})
		ids[id.String()] = role
	}
	f.newMember(t, false, map[uuid.UUID]string{otherApp: "viewer"}) // not on app
	s := f.mustLogin(t, adminEmail)
	type page struct {
		Members []struct {
			MemberId, Email, Role string
		}
		NextAfterId string
	}
	seen := map[string]string{}
	after := ""
	for pages := 0; ; pages++ {
		r := dcall(t, http.MethodGet, f.url+"/v1/dashboard/apps/"+app.String()+"/members?pageSize=2&afterId="+after, s, "")
		if r.status != http.StatusOK {
			t.Fatalf("list: %d %s", r.status, r.body)
		}
		var p page
		_ = json.Unmarshal([]byte(r.body), &p)
		for _, m := range p.Members {
			seen[m.MemberId] = m.Role
		}
		if p.NextAfterId == "" || pages > 5 {
			break
		}
		after = p.NextAfterId
	}
	if len(seen) != 4 { // three plus the admin
		t.Fatalf("want 4 members, got %v", seen)
	}
	want := map[string]string{"editor": "ROLE_EDITOR", "viewer": "ROLE_VIEWER"}
	for id, role := range ids {
		if seen[id] != want[role] {
			t.Errorf("member %s: role %q, want %q", id, seen[id], want[role])
		}
	}
	// An admin of the other app only: same answer as an app that does not exist.
	_, otherEmail := f.newMember(t, false, map[uuid.UUID]string{otherApp: "admin"})
	o := f.mustLogin(t, otherEmail)
	a := dcall(t, http.MethodGet, f.url+"/v1/dashboard/apps/"+app.String()+"/members", o, "")
	b := dcall(t, http.MethodGet, f.url+"/v1/dashboard/apps/"+uuid.NewString()+"/members", o, "")
	if a.status != http.StatusForbidden || a.status != b.status || a.body != b.body {
		t.Errorf("other admin: %d %s vs missing app: %d %s", a.status, a.body, b.status, b.body)
	}
	if r := dcall(t, http.MethodGet, f.url+"/v1/dashboard/apps/"+app.String()+"/members?pageSize=501", s, ""); r.status != http.StatusBadRequest {
		t.Errorf("page size 501: %d", r.status)
	}
}

func totpNow(secret []byte, at time.Time) string {
	var msg [8]byte
	binary.BigEndian.PutUint64(msg[:], uint64(at.Unix()/30)) //nolint:gosec // positive
	m := hmac.New(sha1.New, secret)
	m.Write(msg[:])
	sum := m.Sum(nil)
	off := sum[len(sum)-1] & 0x0f
	return fmt.Sprintf("%06d", (binary.BigEndian.Uint32(sum[off:off+4])&0x7fffffff)%1_000_000)
}

func TestDashboardTOTP(t *testing.T) {
	f := setupWith(t, api.Options{MemberKeys: memberKeys(t)})
	_, email := f.newMember(t, false, nil)
	s := f.mustLogin(t, email)
	r := dcall(t, http.MethodPost, f.url+"/v1/dashboard/totp:enroll", s, "{}")
	if r.status != http.StatusOK {
		t.Fatalf("enrol: %d %s", r.status, r.body)
	}
	var e struct{ ProvisioningUri string }
	_ = json.Unmarshal([]byte(r.body), &e)
	u, err := url.Parse(e.ProvisioningUri)
	if err != nil {
		t.Fatal(err)
	}
	secret, err := base32.StdEncoding.WithPadding(base32.NoPadding).DecodeString(u.Query().Get("secret"))
	if err != nil {
		t.Fatal(err)
	}
	if r := dcall(t, http.MethodPost, f.url+"/v1/dashboard/totp:confirm", s, `{"code":"000000"}`); r.status == http.StatusOK && totpNow(secret, time.Now()) != "000000" {
		t.Fatal("a wrong code confirmed TOTP")
	}
	// Codes from the previous step are accepted, so the login below can use the
	// current one: the confirm code's step is spent.
	prev := totpNow(secret, time.Now().Add(-30*time.Second))
	if r := dcall(t, http.MethodPost, f.url+"/v1/dashboard/totp:confirm", s, `{"code":"`+prev+`"}`); r.status != http.StatusOK {
		t.Fatalf("confirm: %d %s", r.status, r.body)
	}
	if r := dcall(t, http.MethodPost, f.url+"/v1/dashboard/totp:enroll", s, "{}"); r.status != http.StatusBadRequest {
		t.Errorf("re-enrolling over an enabled TOTP: %d, want 400 (failed precondition)", r.status)
	}
	if _, r := f.login(t, email, testPassword, ""); r.status != http.StatusUnauthorized || !strings.Contains(r.body, "TOTP code is required") {
		t.Fatalf("login without a code: %d %s", r.status, r.body)
	}
	if _, r := f.login(t, email, "not the password", ""); strings.Contains(r.body, "TOTP") {
		t.Fatal("a wrong password revealed that the member has TOTP")
	}
	if _, r := f.login(t, email, testPassword, prev); r.status != http.StatusUnauthorized {
		t.Fatalf("the confirm code was accepted again: %d", r.status)
	}
	code := totpNow(secret, time.Now())
	if code == prev {
		t.Skip("the clock did not move a step; rerun")
	}
	if _, r := f.login(t, email, testPassword, code); r.status != http.StatusOK {
		t.Fatalf("login with a code: %d %s", r.status, r.body)
	}
	if _, r := f.login(t, email, testPassword, code); r.status != http.StatusUnauthorized {
		t.Fatalf("one code signed in twice: %d", r.status)
	}
}

func TestDashboardRequireTOTP(t *testing.T) {
	f := setupWith(t, api.Options{MemberKeys: memberKeys(t)})
	_, ownerEmail := f.newMember(t, true, nil)
	_, email := f.newMember(t, false, nil)
	o := f.mustLogin(t, ownerEmail)
	set := func(v bool) {
		t.Helper()
		if r := dcall(t, http.MethodPut, f.url+"/v1/dashboard/settings/require-totp", o, fmt.Sprintf(`{"requireTotp":%v}`, v)); r.status != http.StatusOK {
			t.Fatalf("set require_totp: %d %s", r.status, r.body)
		}
	}
	if r := dcall(t, http.MethodGet, f.url+"/v1/dashboard/me", o, ""); strings.Contains(r.body, `"totpEnrollmentRequired":true`) {
		t.Errorf("enrolment required before the install asks for it: %s", r.body)
	}
	set(true)
	t.Cleanup(func() {
		_ = f.st.Admin(context.Background(), func(q *db.Queries) error { return q.SetRequireTOTP(context.Background(), false) })
	})
	s, r := f.login(t, email, testPassword, "")
	if r.status != http.StatusOK || !strings.Contains(r.body, `"totpEnrollmentRequired":true`) {
		t.Fatalf("login while TOTP is required: %d %s", r.status, r.body)
	}
	if r := dcall(t, http.MethodGet, f.url+"/v1/dashboard/sessions", s, ""); r.status != http.StatusForbidden {
		t.Errorf("a member without TOTP used the dashboard: %d", r.status)
	}
	if r := dcall(t, http.MethodGet, f.url+"/v1/dashboard/me", s, ""); r.status != http.StatusOK || !strings.Contains(r.body, `"totpEnrollmentRequired":true`) || !strings.Contains(r.body, `"requireTotp":true`) {
		t.Errorf("me during enrolment: %d %s", r.status, r.body)
	}
	if r := dcall(t, http.MethodPost, f.url+"/v1/dashboard/totp:enroll", s, "{}"); r.status != http.StatusOK {
		t.Errorf("enrolment refused: %d %s", r.status, r.body)
	}
}

func TestDashboardLoginLimits(t *testing.T) {
	f := setupWith(t, api.Options{
		Limiter:                 ratelimit.NewMemory(1000),
		DashboardMemberFailures: ratelimit.Limit{Rate: 0.001, Burst: 3},
	})
	_, email := f.newMember(t, false, nil)
	for range 3 {
		if _, r := f.login(t, email, "not the password", ""); r.status != http.StatusUnauthorized {
			t.Fatalf("wrong password: %d", r.status)
		}
	}
	if _, r := f.login(t, email, testPassword, ""); r.status != http.StatusTooManyRequests || r.header.Get("Retry-After") == "" {
		t.Fatalf("after 3 failures the right password: %d %v, want 429 with Retry-After", r.status, r.header)
	}
	_, other := f.newMember(t, false, nil)
	if _, r := f.login(t, other, testPassword, ""); r.status != http.StatusOK {
		t.Fatalf("another account was locked too: %d", r.status)
	}
}

// Guesses from one address cannot lock a member out: the strict bucket is per account
// and address (IPv6 by /48), and the account-wide one is far looser.
func TestDashboardLoginLimitsDoNotLockOutFromOneAddress(t *testing.T) {
	trusted, _ := clientip.ParseTrusted("127.0.0.1,::1")
	f := setupWith(t, api.Options{
		Limiter:                  ratelimit.NewMemory(1000),
		Proxies:                  clientip.New(trusted),
		DashboardMemberFailures:  ratelimit.Limit{Rate: 0.001, Burst: 3},
		DashboardAccountFailures: ratelimit.Limit{Rate: 0.001, Burst: 5},
	})
	_, email := f.newMember(t, false, nil)
	fromAs := func(ip, who, password string) int {
		t.Helper()
		b, _ := json.Marshal(map[string]string{"email": who, "password": password})
		req, _ := http.NewRequestWithContext(context.Background(), http.MethodPost, f.url+"/v1/dashboard/login", strings.NewReader(string(b)))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Forwarded-For", ip)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		return resp.StatusCode
	}
	from := func(ip, password string) int { t.Helper(); return fromAs(ip, email, password) }
	for range 3 {
		if code := from("198.51.100.1", "not the password"); code != http.StatusUnauthorized {
			t.Fatalf("wrong password: %d", code)
		}
	}
	if code := from("198.51.100.1", "not the password"); code != http.StatusTooManyRequests {
		t.Fatalf("the attacking address was not limited: %d", code)
	}
	if code := from("198.51.100.2", testPassword); code != http.StatusOK {
		t.Fatalf("the member was locked out from another address: %d", code)
	}
	// Attempts from many addresses still use up the account-wide bucket (4 so far; the
	// refused one never reached it).
	for _, ip := range []string{"198.51.100.3", "198.51.100.4"} {
		from(ip, "not the password")
	}
	if code := from("198.51.100.5", testPassword); code != http.StatusTooManyRequests {
		t.Fatalf("after the account-wide attempts the right password: %d, want 429", code)
	}
	// Every /64 of one /48 is the same source (another member, whose account bucket still
	// has room after these 3).
	_, other := f.newMember(t, false, nil)
	for i := range 3 {
		fromAs(fmt.Sprintf("2001:db8:7:%x::1", i+1), other, "not the password")
	}
	if code := fromAs("2001:db8:8::1", other, testPassword); code != http.StatusOK {
		t.Fatalf("another /48 was refused: %d", code)
	}
	if code := fromAs("2001:db8:7:ff::1", other, "not the password"); code != http.StatusTooManyRequests {
		t.Fatalf("another /64 of the same /48 got a fresh bucket: %d", code)
	}
}

func TestDashboardMembers(t *testing.T) {
	f := setup(t)
	ownerID, ownerEmail := f.newMember(t, true, nil)
	o := f.mustLogin(t, ownerEmail)
	email := "new-" + uuid.NewString() + "@example.com"
	r := dcall(t, http.MethodPost, f.url+"/v1/dashboard/members", o, `{"email":"`+email+`","password":"short"}`)
	if r.status != http.StatusBadRequest {
		t.Fatalf("a short password: %d", r.status)
	}
	r = dcall(t, http.MethodPost, f.url+"/v1/dashboard/members", o, `{"email":"`+email+`","password":"`+testPassword+`"}`)
	if r.status != http.StatusOK {
		t.Fatalf("create: %d %s", r.status, r.body)
	}
	var created struct{ MemberId string }
	_ = json.Unmarshal([]byte(r.body), &created)
	if r := dcall(t, http.MethodPost, f.url+"/v1/dashboard/members", o, `{"email":"`+strings.ToUpper(email)+`","password":"`+testPassword+`"}`); r.status != http.StatusConflict {
		t.Errorf("a duplicate email: %d, want 409", r.status)
	}
	s := f.mustLogin(t, email)

	// Disabling a member ends their sessions and their sign-ins.
	if r := dcall(t, http.MethodPost, f.url+"/v1/dashboard/members/"+created.MemberId+":disable", o, "{}"); r.status != http.StatusOK {
		t.Fatalf("disable: %d %s", r.status, r.body)
	}
	if r := dcall(t, http.MethodGet, f.url+"/v1/dashboard/me", s, ""); r.status != http.StatusUnauthorized {
		t.Errorf("a disabled member's session still works: %d", r.status)
	}
	if _, r := f.login(t, email, testPassword, ""); r.status != http.StatusUnauthorized {
		t.Errorf("a disabled member signed in: %d", r.status)
	}
	// Revoked too, not only refused while disabled.
	var live []db.ListSessionsRow
	_ = f.st.Admin(context.Background(), func(q *db.Queries) error {
		var err error
		live, err = q.ListSessions(context.Background(), uuid.MustParse(created.MemberId))
		return err
	})
	if len(live) != 0 {
		t.Errorf("a disabled member keeps %d sessions", len(live))
	}

	// The audit log holds the changes, never a password.
	var audit []db.AuditLog
	_ = f.st.Admin(context.Background(), func(q *db.Queries) error {
		var err error
		audit, err = q.ListAuditByTarget(context.Background(), "member:"+created.MemberId)
		return err
	})
	actions := map[string]bool{}
	for _, a := range audit {
		actions[a.Action] = true
		if strings.Contains(string(a.Meta), testPassword) || strings.Contains(a.Target, testPassword) {
			t.Fatal("the audit log holds a password")
		}
	}
	for _, want := range []string{"member.created", "member.login", "member.disabled"} {
		if !actions[want] {
			t.Errorf("audit lacks %s (has %v)", want, actions)
		}
	}
	_ = ownerID
}

func TestLastOwnerCannotBeDisabled(t *testing.T) {
	f := setup(t)
	// Other tests add owners to the shared database: disable them all but one.
	ownerID, ownerEmail := f.newMember(t, true, nil)
	conn, err := pgx.Connect(context.Background(), storetest.OwnerURL(t))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close(context.Background()) }()
	if _, err := conn.Exec(context.Background(), `UPDATE members SET status = 'disabled' WHERE owner AND id <> $1`, ownerID); err != nil {
		t.Fatal(err)
	}
	o := f.mustLogin(t, ownerEmail)
	if r := dcall(t, http.MethodPost, f.url+"/v1/dashboard/members/"+ownerID.String()+":disable", o, "{}"); r.status != http.StatusBadRequest {
		t.Fatalf("disabling the last owner: %d %s, want 400 (failed precondition)", r.status, r.body)
	}
	second, _ := f.newMember(t, true, nil)
	if r := dcall(t, http.MethodPost, f.url+"/v1/dashboard/members/"+second.String()+":disable", o, "{}"); r.status != http.StatusOK {
		t.Fatalf("disabling a second owner: %d %s", r.status, r.body)
	}
}

// Login needs no session, so it must not accept what a cross-site HTML form can send
// without a CORS preflight (text/plain, form encoding): otherwise another site could
// sign a visitor in to an account of its choosing (login CSRF).
func TestDashboardLoginRefusesSimpleRequests(t *testing.T) {
	f := setup(t)
	_, email := f.newMember(t, false, nil)
	body := `{"email":"` + email + `","password":"` + testPassword + `"}`
	for _, path := range []string{"/v1/dashboard/login", "/rezify.v1.DashboardAuthService/Login"} {
		for _, ct := range []string{"text/plain", "application/x-www-form-urlencoded", "multipart/form-data; boundary=x"} {
			req, _ := http.NewRequestWithContext(context.Background(), http.MethodPost, f.url+path, strings.NewReader(body))
			req.Header.Set("Content-Type", ct)
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			_ = resp.Body.Close()
			if resp.StatusCode == http.StatusOK || resp.Header.Get("Set-Cookie") != "" {
				t.Errorf("POST %s as %s signed in (%d)", path, ct, resp.StatusCode)
			}
		}
	}
}

// Concurrent guesses must not all pass the limit before the first failures are charged.
func TestDashboardLoginLimitsHoldUnderConcurrency(t *testing.T) {
	f := setupWith(t, api.Options{
		Limiter:                 ratelimit.NewMemory(1000),
		DashboardMemberFailures: ratelimit.Limit{Rate: 0.001, Burst: 5},
	})
	_, email := f.newMember(t, false, nil)
	results := make(chan int, 30)
	for range 30 {
		go func() {
			_, r := f.login(t, email, "not the password", "")
			results <- r.status
		}()
	}
	checked := 0
	for range 30 {
		if s := <-results; s != http.StatusTooManyRequests {
			checked++
		}
	}
	if checked > 5 {
		t.Fatalf("%d of 30 concurrent guesses reached the password check; the account allows 5", checked)
	}
}

// A cross-site link carries the Lax cookie but no CSRF token: it must not keep the
// session alive.
func TestDashboardCallWithoutCSRFDoesNotRefreshSession(t *testing.T) {
	f := setup(t)
	id, email := f.newMember(t, false, nil)
	s := f.mustLogin(t, email)
	owner, err := pgx.Connect(context.Background(), storetest.OwnerURL(t))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = owner.Close(context.Background()) }()
	if _, err := owner.Exec(context.Background(), `UPDATE member_sessions SET last_seen_at = now() - interval '20 minutes' WHERE member_id = $1`, id); err != nil {
		t.Fatal(err)
	}
	if r := dcall(t, http.MethodGet, f.url+"/v1/dashboard/me", session{cookie: s.cookie}, ""); r.status != http.StatusForbidden {
		t.Fatalf("without CSRF: %d", r.status)
	}
	var idle time.Duration
	if err := owner.QueryRow(context.Background(), `SELECT (extract(epoch FROM now() - last_seen_at) * 1e9)::bigint FROM member_sessions WHERE member_id = $1`, id).Scan(&idle); err != nil {
		t.Fatal(err)
	}
	if idle < 19*time.Minute {
		t.Fatalf("a call without the CSRF token refreshed the session (idle %s)", idle)
	}
}

// A client that hangs up during the hash still leaves its failed sign-in in the audit log.
func TestDashboardAbortedLoginIsAudited(t *testing.T) {
	f := setup(t)
	_, email := f.newMember(t, false, nil)
	owner, err := pgx.Connect(context.Background(), storetest.OwnerURL(t))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = owner.Close(context.Background()) }()
	attempt := func(timeout time.Duration) {
		client := &http.Client{Timeout: timeout}
		req, _ := http.NewRequestWithContext(context.Background(), http.MethodPost, f.url+"/v1/dashboard/login",
			strings.NewReader(`{"email":"`+email+`","password":"not the password"}`))
		req.Header.Set("Content-Type", "application/json")
		if resp, err := client.Do(req); err == nil {
			_ = resp.Body.Close()
		}
	}
	// Nearly all of a sign-in is the hash: cut off within its first half, a request never
	// got as far as the audit before the client left. How soon it reaches the hash depends
	// on the machine, so the client waits a little longer each time.
	full := time.Hour
	for range 3 {
		began := time.Now()
		attempt(0)
		full = min(full, time.Since(began))
	}
	var since time.Time
	_ = owner.QueryRow(context.Background(), `SELECT now()`).Scan(&since)
	for wait := full / 16; wait <= full/2; wait += full / 16 {
		attempt(wait)
		for deadline := time.Now().Add(full + 500*time.Millisecond); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
			var n int
			_ = owner.QueryRow(context.Background(), `SELECT count(*) FROM audit_log WHERE action = 'member.login_failed' AND at >= $1`, since).Scan(&n)
			if n >= 1 {
				return
			}
		}
	}
	t.Fatalf("no aborted failed sign-in was audited (a full one takes %s)", full)
}
