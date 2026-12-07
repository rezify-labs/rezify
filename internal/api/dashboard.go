package api

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"log/slog"
	"mime"
	"net/http"
	"net/netip"
	"strings"
	"time"
	"unicode/utf8"

	"connectrpc.com/connect/v2"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/rezify-labs/rezify/internal/auth"
	"github.com/rezify-labs/rezify/internal/clientip"
	rezifyv1 "github.com/rezify-labs/rezify/internal/gen/rezify/v1"
	"github.com/rezify-labs/rezify/internal/gen/rezify/v1/rezifyv1connect"
	"github.com/rezify-labs/rezify/internal/members"
	"github.com/rezify-labs/rezify/internal/ratelimit"
	"github.com/rezify-labs/rezify/internal/secrets"
	"github.com/rezify-labs/rezify/internal/store"
	"github.com/rezify-labs/rezify/internal/store/db"
)

// Dashboard sessions (spec 9.5).
const (
	SessionCookie = "__Host-rezify_session"
	HeaderCSRF    = "X-Rezify-CSRF"

	sessionIdle     = 30 * time.Minute
	sessionLifetime = 12 * time.Hour
	totpIssuer      = "Rezify"
)

var dashboardPrefixes = []string{
	"/v1/dashboard/", "/" + rezifyv1connect.DashboardAuthServiceName + "/", "/" + rezifyv1connect.MemberServiceName + "/",
	"/" + rezifyv1connect.WorkspaceServiceName + "/", "/" + rezifyv1connect.CredentialServiceName + "/",
	"/" + rezifyv1connect.KeyServiceName + "/", "/" + rezifyv1connect.OverviewServiceName + "/",
}

// permission is who may call a dashboard procedure.
type permission int

const (
	permAnyone   permission = iota + 1 // no session: Login only
	permSession                        // any session, even one that must still enrol TOTP
	permMember                         // a session that has met the install's TOTP rule
	permAppAdmin                       // permMember; the handler checks the app's admin role (or owner)
	permOwner                          // an install owner
	// Environment-scoped: a session that has met the TOTP rule, and environment() checks
	// the member's role on the environment's app (owners pass).
	permEnvViewer
	permEnvEditor
	permEnvAdmin
)

// envPermission is the role a member needs on an app for each level.
var envRoleRank = map[string]int{"viewer": 1, "editor": 2, "admin": 3}

var envPermNeeds = map[permission]int{permEnvViewer: 1, permEnvEditor: 2, permEnvAdmin: 3}

// procedurePermissions is who may call each dashboard procedure. A procedure missing
// here is denied to everyone.
var procedurePermissions = map[string]permission{
	rezifyv1connect.DashboardAuthServiceLoginProcedure:         permAnyone,
	rezifyv1connect.DashboardAuthServiceLogoutProcedure:        permSession,
	rezifyv1connect.DashboardAuthServiceGetMeProcedure:         permSession,
	rezifyv1connect.DashboardAuthServiceEnrollTotpProcedure:    permSession,
	rezifyv1connect.DashboardAuthServiceConfirmTotpProcedure:   permSession,
	rezifyv1connect.DashboardAuthServiceListSessionsProcedure:  permMember,
	rezifyv1connect.DashboardAuthServiceRevokeSessionProcedure: permMember,
	rezifyv1connect.MemberServiceSetRoleProcedure:              permAppAdmin,
	rezifyv1connect.MemberServiceRemoveRoleProcedure:           permAppAdmin,
	rezifyv1connect.MemberServiceListAppMembersProcedure:       permAppAdmin,
	rezifyv1connect.MemberServiceCreateMemberProcedure:         permOwner,
	rezifyv1connect.MemberServiceListMembersProcedure:          permOwner,
	rezifyv1connect.MemberServiceDisableMemberProcedure:        permOwner,
	rezifyv1connect.MemberServiceSetRequireTotpProcedure:       permOwner,
	rezifyv1connect.WorkspaceServiceListAppsProcedure:          permMember,
	rezifyv1connect.WorkspaceServiceCreateAppProcedure:         permOwner,
	rezifyv1connect.CredentialServiceListCredentialsProcedure:  permEnvAdmin,
	rezifyv1connect.CredentialServiceSetCredentialProcedure:    permEnvAdmin,
	rezifyv1connect.CredentialServiceDeleteCredentialProcedure: permEnvAdmin,
	rezifyv1connect.CredentialServiceTestSendProcedure:         permEnvAdmin,
	rezifyv1connect.KeyServiceListKeysProcedure:                permEnvAdmin,
	rezifyv1connect.KeyServiceCreateKeyProcedure:               permEnvAdmin,
	rezifyv1connect.KeyServiceRevokeKeyProcedure:               permEnvAdmin,

	// The services keys use, served to members by role on the environment's app.
	rezifyv1connect.SubscriberServiceGetSubscriberProcedure:          permEnvViewer,
	rezifyv1connect.SubscriberServiceListSubscribersProcedure:        permEnvViewer,
	rezifyv1connect.SubscriberServiceListDevicesProcedure:            permEnvViewer,
	rezifyv1connect.SubscriberServiceGetPreferencesProcedure:         permEnvViewer,
	rezifyv1connect.SubscriberServiceUpsertSubscriberProcedure:       permEnvEditor,
	rezifyv1connect.SubscriberServiceRegisterDeviceProcedure:         permEnvEditor,
	rezifyv1connect.SubscriberServiceDeactivateDeviceProcedure:       permEnvEditor,
	rezifyv1connect.SubscriberServiceSetPreferencesProcedure:         permEnvEditor,
	rezifyv1connect.NotificationServiceGetNotificationProcedure:      permEnvViewer,
	rezifyv1connect.OverviewServiceGetOverviewProcedure:              permEnvViewer,
	rezifyv1connect.NotificationServiceListNotificationsProcedure:    permEnvViewer,
	rezifyv1connect.NotificationServiceEstimateAudienceProcedure:     permEnvEditor,
	rezifyv1connect.NotificationServiceSendNotificationProcedure:     permEnvEditor,
	rezifyv1connect.NotificationServiceListPendingApprovalsProcedure: permEnvViewer,
	rezifyv1connect.NotificationServiceApproveNotificationProcedure:  permEnvEditor,
	rezifyv1connect.NotificationServiceRejectNotificationProcedure:   permEnvEditor,
	rezifyv1connect.TemplateServiceGetTemplateProcedure:              permEnvViewer,
	rezifyv1connect.TemplateServiceSaveTemplateProcedure:             permEnvEditor,
	rezifyv1connect.WorkflowServiceGetWorkflowProcedure:              permEnvViewer,
	rezifyv1connect.TemplateServiceListTemplatesProcedure:            permEnvViewer,
	rezifyv1connect.TemplateServiceListTemplateVersionsProcedure:     permEnvViewer,
	rezifyv1connect.TemplateServiceRenderPreviewProcedure:            permEnvViewer,
	rezifyv1connect.WorkflowServiceListWorkflowsProcedure:            permEnvViewer,
	rezifyv1connect.WorkflowServiceSaveWorkflowProcedure:             permEnvEditor, // critical ones need admin (mayCritical)
	rezifyv1connect.WebhookServiceListWebhookEndpointsProcedure:      permEnvViewer,
	rezifyv1connect.WebhookServiceGetWebhookEndpointProcedure:        permEnvViewer,
	rezifyv1connect.WebhookServiceListWebhookDeliveriesProcedure:     permEnvViewer,
	rezifyv1connect.WebhookServiceCreateWebhookEndpointProcedure:     permEnvAdmin,
	rezifyv1connect.WebhookServiceUpdateWebhookEndpointProcedure:     permEnvAdmin,
	rezifyv1connect.WebhookServiceDeleteWebhookEndpointProcedure:     permEnvAdmin,
	rezifyv1connect.WebhookServiceRotateWebhookSecretProcedure:       permEnvAdmin,
	rezifyv1connect.WebhookServiceReplayWebhookEventProcedure:        permEnvAdmin,
}

// IsDashboardProcedure reports whether a procedure is a dashboard method.
func IsDashboardProcedure(procedure string) bool {
	_, ok := procedurePermissions[procedure]
	return ok
}

type memberCtxKey struct{}

// memberCaller is the signed-in member, set by the dashboard interceptor.
type memberCaller struct {
	sessionID   uuid.UUID
	memberID    uuid.UUID
	email       string
	owner       bool
	totp        bool
	requireTotp bool
}

const (
	bucketDashIP      = "dip:"
	bucketLoginFail   = "dloginfail:"
	bucketLoginMember = "dloginacct:" // account and address
	bucketLoginAcct   = "dloginall:"  // account, every address
	bucketTestSend    = "dtestsend:"
)

func dashboardAuthenticate(st *store.Store, lim *limits, log *slog.Logger) connect.ServerInterceptor {
	var logged throttle
	return func(next connect.ServerFunc) connect.ServerFunc {
		return func(ctx context.Context, spec connect.Spec, stream connect.ServerStream) error {
			ctx, cancel := context.WithTimeout(ctx, callTimeout)
			defer cancel()
			perm, ok := procedurePermissions[spec.Procedure]
			if !ok {
				return connect.NewError(connect.CodePermissionDenied, "this method is not available")
			}
			info, ok := connect.CallInfoForServerContext(ctx)
			if !ok {
				return connect.NewError(connect.CodeInternal, "internal error")
			}
			client := clientip.Key(clientip.From(ctx))
			if d := lim.check(ctx, false, bucketDashIP+client, lim.o.DashboardPerIP); !d.Allowed {
				return tooMany(info, d, "too many requests from this address")
			}
			if perm == permAnyone {
				return next(ctx, spec, stream)
			}
			token := sessionToken(info.RequestHeader())
			if token == "" {
				return errNoSession()
			}
			var s db.GetSessionRow
			sctx, scancel := context.WithTimeout(context.WithoutCancel(ctx), authTimeout)
			err := st.Admin(sctx, func(q *db.Queries) error {
				var err error
				s, err = q.GetSession(sctx, members.HashToken(token))
				if err != nil {
					return err
				}
				if time.Since(s.LastSeenAt) > sessionIdle {
					return pgx.ErrNoRows
				}
				// Only a call with the session's CSRF token keeps it alive: a link from
				// another site carries the Lax cookie but not the token.
				csrf := info.RequestHeader().Get(HeaderCSRF)
				if csrf == "" || subtle.ConstantTimeCompare(members.HashToken(csrf), s.CsrfHash) != 1 {
					return errBadCSRF
				}
				return q.TouchSession(sctx, s.ID)
			})
			scancel()
			if errors.Is(err, pgx.ErrNoRows) {
				return errNoSession()
			}
			if errors.Is(err, errBadCSRF) {
				// Every call needs the token, reads too: the header alone keeps other
				// origins out (it forces a CORS preflight), and the token binds it to this session.
				return connect.NewError(connect.CodePermissionDenied, "missing or wrong CSRF token")
			}
			if err != nil {
				if logged.ok() {
					log.Error("api: session lookup failed", "procedure", spec.Procedure, "err", err)
				}
				return connect.NewError(connect.CodeUnavailable, "authentication is temporarily unavailable")
			}
			if perm >= permMember && s.RequireTotp && !s.TotpEnabled {
				return connect.NewError(connect.CodePermissionDenied, "this install requires TOTP: enrol it first")
			}
			if perm == permOwner && !s.Owner {
				return connect.NewError(connect.CodePermissionDenied, "only an owner may do this")
			}
			c := memberCaller{sessionID: s.ID, memberID: s.MemberID, email: s.Email, owner: s.Owner, totp: s.TotpEnabled, requireTotp: s.RequireTotp}
			ctx = context.WithValue(ctx, memberCtxKey{}, c)
			if need, ok := envPermNeeds[perm]; ok {
				ctx = context.WithValue(ctx, ctxKey{}, caller{member: &memberAccess{
					id: s.MemberID, owner: s.Owner, need: need, roleFor: memberRole(st, s.MemberID),
				}})
			}
			return next(ctx, spec, stream)
		}
	}
}

// preflighted refuses dashboard writes in a content type an HTML form can send across
// sites without a CORS preflight (text/plain, form encodings). Login takes no session or
// CSRF token, so without this another site could sign a visitor in to an account of its
// choosing (login CSRF). Every type allowed here forces a preflight, which the
// dashboard (no CORS) never passes. DELETE always needs one, with or without a body.
func preflighted(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead && r.Method != http.MethodDelete {
			mt, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
			if err != nil || !preflightedType(mt) {
				http.Error(w, "unsupported content type", http.StatusUnsupportedMediaType)
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

var errBadCSRF = errors.New("missing or wrong CSRF token")

func preflightedType(mt string) bool {
	return mt == "application/json" || mt == "application/proto" ||
		strings.HasPrefix(mt, "application/connect+") || strings.HasPrefix(mt, "application/grpc")
}

func errNoSession() error {
	return connect.NewError(connect.CodeUnauthenticated, "sign in first")
}

// sessionToken reads the session cookie. Only the __Host- cookie is read, so a cookie
// planted by a sibling subdomain (which cannot set a __Host- cookie) is never used.
func sessionToken(h interface{ Values(string) []string }) string {
	for _, line := range h.Values("Cookie") {
		cs, err := http.ParseCookie(line)
		if err != nil {
			continue
		}
		for _, c := range cs {
			if c.Name == SessionCookie {
				return c.Value
			}
		}
	}
	return ""
}

func currentMember(ctx context.Context) (memberCaller, error) {
	c, ok := ctx.Value(memberCtxKey{}).(memberCaller)
	if !ok { // the interceptor did not run; never serve unauthenticated
		return memberCaller{}, connect.NewError(connect.CodeInternal, "internal error")
	}
	return c, nil
}

// dashboard serves DashboardAuthService and MemberService.
type dashboard struct {
	st   *store.Store
	keys *secrets.KeyRing // seals TOTP secrets; nil refuses TOTP enrolment
	lim  *limits
	log  *slog.Logger
	// hashing bounds concurrent Argon2id work (64 MiB each), so a login flood cannot
	// exhaust memory; callers wait for a slot within their deadline.
	hashing chan struct{}
	now     func() time.Time
}

func newDashboard(st *store.Store, keys *secrets.KeyRing, lim *limits, log *slog.Logger) *dashboard {
	return &dashboard{st: st, keys: keys, lim: lim, log: log, hashing: make(chan struct{}, 4), now: time.Now}
}

func (d *dashboard) hash(ctx context.Context, f func()) error {
	select {
	case d.hashing <- struct{}{}:
	case <-ctx.Done():
		return connect.NewError(connect.CodeUnavailable, "the server is busy; try again")
	}
	defer func() { <-d.hashing }()
	f()
	return nil
}

func errLogin() error {
	return connect.NewError(connect.CodeUnauthenticated, "wrong email, password or code")
}

func (d *dashboard) audit(ctx context.Context, q *db.Queries, actor, action, target string, meta map[string]string) error {
	if meta == nil {
		meta = map[string]string{}
	}
	m, _ := json.Marshal(meta)
	var ip *netip.Addr
	if a := clientip.From(ctx); a.IsValid() {
		ip = &a
	}
	return q.AppendAudit(ctx, db.AppendAuditParams{
		ID: uuid.Must(uuid.NewV7()), ActorType: "member", ActorID: actor, Action: action, Target: target, Ip: ip, Meta: m,
	})
}

// loginAttempt admits one sign-in or TOTP attempt before any hashing. Per address, and
// per account and address, every attempt takes a token, so a burst of concurrent guesses
// cannot all pass before the first failure is charged. The account-wide bucket is only
// peeked here and charged by failures: an attacker's guesses from one address then
// cannot keep a member from signing in elsewhere.
func (d *dashboard) loginAttempt(ctx context.Context, email, client string) ratelimit.Decision {
	if dec := d.lim.check(ctx, false, bucketLoginFail+client, d.lim.o.DashboardLoginFailures); !dec.Allowed {
		return dec
	}
	if dec := d.lim.check(ctx, false, bucketLoginMember+email+"\x00"+client, d.lim.o.DashboardMemberFailures); !dec.Allowed {
		return dec
	}
	return d.lim.check(ctx, true, bucketLoginAcct+email, d.lim.o.DashboardAccountFailures)
}

func (d *dashboard) Login(ctx context.Context, req *rezifyv1.LoginRequest) (*rezifyv1.LoginResponse, error) {
	info, _ := connect.CallInfoForServerContext(ctx)
	client := clientip.Key(clientip.From(ctx))
	email, err := members.NormalizeEmail(req.GetEmail())
	if err != nil {
		return nil, errLogin()
	}
	if dec := d.loginAttempt(ctx, email, client); !dec.Allowed {
		return nil, tooMany(info, dec, "too many sign-in attempts; wait before trying again")
	}
	fail := func(reason string) error {
		d.lim.charge(ctx, bucketLoginAcct+email, d.lim.o.DashboardAccountFailures)
		// The email is not recorded: an unknown address is no member's, and a known one
		// would tell the log's readers who is being guessed at.
		// Recorded even when the client hung up during the hash.
		actx := context.WithoutCancel(ctx)
		_ = d.st.Admin(actx, func(q *db.Queries) error {
			return d.audit(actx, q, "anonymous", "member.login_failed", "member_login", map[string]string{"reason": reason})
		})
		return errLogin()
	}
	var m db.Member
	err = d.st.Admin(ctx, func(q *db.Queries) error {
		var err error
		m, err = q.GetMemberByEmail(ctx, email)
		return err
	})
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return nil, d.unavailable("member lookup", err)
	}
	found := err == nil && m.Status == "active"
	var ok bool
	if herr := d.hash(ctx, func() {
		if found {
			ok = members.CheckPassword(m.PasswordHash, req.GetPassword())
		} else {
			ok = members.CheckDummy(req.GetPassword())
		}
	}); herr != nil {
		return nil, herr
	}
	if !ok {
		return nil, fail("password")
	}
	if m.TotpEnabledAt != nil {
		if req.GetTotpCode() == "" {
			// The password was right, so saying a code is needed reveals nothing new.
			return nil, connect.NewError(connect.CodeUnauthenticated, "a TOTP code is required")
		}
		if !d.checkTOTP(ctx, m, req.GetTotpCode()) {
			return nil, fail("totp")
		}
	}
	var settings bool
	token, tokenHash, err := members.NewToken()
	if err != nil {
		return nil, d.unavailable("session token", err)
	}
	csrf, csrfHash, err := members.NewToken()
	if err != nil {
		return nil, d.unavailable("csrf token", err)
	}
	ua := info.RequestHeader().Get("User-Agent")
	if len(ua) > 300 || !utf8.ValidString(ua) || strings.ContainsRune(ua, 0) {
		ua = ""
	}
	var ip *netip.Addr
	if a := clientip.From(ctx); a.IsValid() {
		ip = &a
	}
	err = d.st.Admin(ctx, func(q *db.Queries) error {
		var err error
		if settings, err = q.GetInstallSettings(ctx); err != nil {
			return err
		}
		if err := q.CreateSession(ctx, db.CreateSessionParams{
			ID: uuid.Must(uuid.NewV7()), MemberID: m.ID, TokenHash: tokenHash, CsrfHash: csrfHash,
			Ip: ip, UserAgent: optional(ua), ExpiresAt: d.now().Add(sessionLifetime),
		}); err != nil {
			return err
		}
		if err := q.TouchMemberLogin(ctx, m.ID); err != nil {
			return err
		}
		return d.audit(ctx, q, m.ID.String(), "member.login", "member:"+m.ID.String(), nil)
	})
	if err != nil {
		return nil, d.unavailable("session create", err)
	}
	info.ResponseHeader().Add("Set-Cookie", (&http.Cookie{
		Name: SessionCookie, Value: token, Path: "/", HttpOnly: true, Secure: true, SameSite: http.SameSiteLaxMode,
		MaxAge: int(sessionLifetime.Seconds()),
	}).String())
	return &rezifyv1.LoginResponse{CsrfToken: csrf, TotpEnrollmentRequired: settings && m.TotpEnabledAt == nil}, nil
}

// checkTOTP opens the member's secret and spends the code's step, so it works once.
func (d *dashboard) checkTOTP(ctx context.Context, m db.Member, code string) bool {
	if d.keys == nil || m.TotpSealed == nil {
		return false
	}
	secret, err := d.keys.Open(m.TotpSealed, members.TOTPAAD(m.ID))
	if err != nil {
		if d.lim.logged.ok() {
			d.log.Error("api: a member's TOTP secret does not open", "member", m.ID, "err", err)
		}
		return false
	}
	step, ok := members.VerifyTOTP(secret, code, d.now(), uint64(max(m.TotpLastStep, 0))) //nolint:gosec // non-negative
	if !ok {
		return false
	}
	var n int64
	err = d.st.Admin(ctx, func(q *db.Queries) error {
		var err error
		n, err = q.UseTOTPStep(ctx, db.UseTOTPStepParams{ID: m.ID, Step: int64(step)}) //nolint:gosec // a 30 s step count
		return err
	})
	return err == nil && n == 1
}

func (d *dashboard) unavailable(what string, err error) error {
	if d.lim.logged.ok() {
		d.log.Error("api: dashboard "+what+" failed", "err", err)
	}
	return connect.NewError(connect.CodeUnavailable, "temporarily unavailable; try again")
}

func (d *dashboard) Logout(ctx context.Context, _ *rezifyv1.LogoutRequest) (*rezifyv1.LogoutResponse, error) {
	c, err := currentMember(ctx)
	if err != nil {
		return nil, err
	}
	err = d.st.Admin(ctx, func(q *db.Queries) error {
		if _, err := q.RevokeSession(ctx, db.RevokeSessionParams{ID: c.sessionID, MemberID: c.memberID}); err != nil {
			return err
		}
		return d.audit(ctx, q, c.memberID.String(), "member.logout", "member:"+c.memberID.String(), nil)
	})
	if err != nil {
		return nil, d.unavailable("logout", err)
	}
	if info, ok := connect.CallInfoForServerContext(ctx); ok {
		info.ResponseHeader().Add("Set-Cookie", (&http.Cookie{
			Name: SessionCookie, Value: "", Path: "/", HttpOnly: true, Secure: true, SameSite: http.SameSiteLaxMode, MaxAge: -1,
		}).String())
	}
	return &rezifyv1.LogoutResponse{}, nil
}

var roleNames = map[string]rezifyv1.Role{"admin": rezifyv1.Role_ROLE_ADMIN, "editor": rezifyv1.Role_ROLE_EDITOR, "viewer": rezifyv1.Role_ROLE_VIEWER}

func (d *dashboard) GetMe(ctx context.Context, _ *rezifyv1.GetMeRequest) (*rezifyv1.GetMeResponse, error) {
	c, err := currentMember(ctx)
	if err != nil {
		return nil, err
	}
	var roles []db.ListMemberRolesRow
	if err := d.st.Admin(ctx, func(q *db.Queries) error {
		var err error
		roles, err = q.ListMemberRoles(ctx, c.memberID)
		return err
	}); err != nil {
		return nil, d.unavailable("roles", err)
	}
	resp := &rezifyv1.GetMeResponse{MemberId: c.memberID.String(), Email: c.email, Owner: c.owner, TotpEnabled: c.totp, TotpEnrollmentRequired: c.requireTotp && !c.totp, RequireTotp: c.requireTotp}
	for _, r := range roles {
		resp.Roles = append(resp.Roles, &rezifyv1.AppRole{AppId: r.AppID.String(), Role: roleNames[r.Role]})
	}
	return resp, nil
}

func (d *dashboard) ListSessions(ctx context.Context, _ *rezifyv1.ListSessionsRequest) (*rezifyv1.ListSessionsResponse, error) {
	c, err := currentMember(ctx)
	if err != nil {
		return nil, err
	}
	var rows []db.ListSessionsRow
	if err := d.st.Admin(ctx, func(q *db.Queries) error {
		var err error
		rows, err = q.ListSessions(ctx, c.memberID)
		return err
	}); err != nil {
		return nil, d.unavailable("sessions", err)
	}
	resp := &rezifyv1.ListSessionsResponse{}
	for _, r := range rows {
		s := &rezifyv1.Session{
			Id: r.ID.String(), CreatedAt: timestamppb.New(r.CreatedAt), LastSeenAt: timestamppb.New(r.LastSeenAt),
			ExpiresAt: timestamppb.New(r.ExpiresAt), Current: r.ID == c.sessionID,
		}
		if r.Ip != nil {
			s.Ip = r.Ip.String()
		}
		if r.UserAgent != nil {
			s.UserAgent = *r.UserAgent
		}
		resp.Sessions = append(resp.Sessions, s)
	}
	return resp, nil
}

func (d *dashboard) RevokeSession(ctx context.Context, req *rezifyv1.RevokeSessionRequest) (*rezifyv1.RevokeSessionResponse, error) {
	c, err := currentMember(ctx)
	if err != nil {
		return nil, err
	}
	id, err := uuid.Parse(req.GetSessionId())
	if err != nil {
		return nil, invalid("session_id must be a UUID")
	}
	var n int64
	err = d.st.Admin(ctx, func(q *db.Queries) error {
		if n, err = q.RevokeSession(ctx, db.RevokeSessionParams{ID: id, MemberID: c.memberID}); err != nil || n == 0 {
			return err
		}
		return d.audit(ctx, q, c.memberID.String(), "member.session_revoked", "member:"+c.memberID.String(), map[string]string{"session": id.String()})
	})
	if err != nil {
		return nil, d.unavailable("revoke session", err)
	}
	if n == 0 { // another member's session looks the same as none
		return nil, connect.NewError(connect.CodeNotFound, "no such session")
	}
	return &rezifyv1.RevokeSessionResponse{}, nil
}

func (d *dashboard) EnrollTotp(ctx context.Context, _ *rezifyv1.EnrollTotpRequest) (*rezifyv1.EnrollTotpResponse, error) {
	c, err := currentMember(ctx)
	if err != nil {
		return nil, err
	}
	if d.keys == nil {
		return nil, connect.NewError(connect.CodeFailedPrecondition, "TOTP needs REZIFY_MASTER_KEYS on this server")
	}
	secret, uri, err := members.NewTOTPSecret(totpIssuer, c.email)
	if err != nil {
		return nil, d.unavailable("totp secret", err)
	}
	sealed, err := d.keys.Seal(secret, members.TOTPAAD(c.memberID))
	if err != nil {
		return nil, d.unavailable("totp seal", err)
	}
	var n int64
	err = d.st.Admin(ctx, func(q *db.Queries) error {
		n, err = q.SetPendingTOTP(ctx, db.SetPendingTOTPParams{
			ID: c.memberID, TotpSealed: sealed, TotpKeyVersion: ptr(int32(d.keys.Current())), //nolint:gosec // small versions
		})
		if err != nil || n == 0 {
			return err
		}
		return d.audit(ctx, q, c.memberID.String(), "member.totp_enrolling", "member:"+c.memberID.String(), nil)
	})
	if err != nil {
		return nil, d.unavailable("totp enrol", err)
	}
	if n == 0 {
		return nil, connect.NewError(connect.CodeFailedPrecondition, "TOTP is already enabled")
	}
	return &rezifyv1.EnrollTotpResponse{ProvisioningUri: uri}, nil
}

func ptr[T any](v T) *T { return &v }

func (d *dashboard) ConfirmTotp(ctx context.Context, req *rezifyv1.ConfirmTotpRequest) (*rezifyv1.ConfirmTotpResponse, error) {
	c, err := currentMember(ctx)
	if err != nil {
		return nil, err
	}
	info, _ := connect.CallInfoForServerContext(ctx)
	// Codes are guessed against the member's buckets, as at login.
	if dec := d.loginAttempt(ctx, c.email, clientip.Key(clientip.From(ctx))); !dec.Allowed {
		return nil, tooMany(info, dec, "too many wrong codes; wait before trying again")
	}
	var m db.Member
	if err := d.st.Admin(ctx, func(q *db.Queries) error {
		var err error
		m, err = q.GetMember(ctx, c.memberID)
		return err
	}); err != nil {
		return nil, d.unavailable("member", err)
	}
	if m.TotpEnabledAt != nil {
		return nil, connect.NewError(connect.CodeFailedPrecondition, "TOTP is already enabled")
	}
	if m.TotpSealed == nil || d.keys == nil {
		return nil, connect.NewError(connect.CodeFailedPrecondition, "enrol TOTP first")
	}
	secret, err := d.keys.Open(m.TotpSealed, members.TOTPAAD(m.ID))
	if err != nil {
		return nil, d.unavailable("totp open", err)
	}
	step, ok := members.VerifyTOTP(secret, req.GetCode(), d.now(), 0)
	if !ok {
		d.lim.charge(ctx, bucketLoginAcct+c.email, d.lim.o.DashboardAccountFailures)
		return nil, invalid("wrong code")
	}
	var n int64
	err = d.st.Admin(ctx, func(q *db.Queries) error {
		n, err = q.EnableTOTP(ctx, db.EnableTOTPParams{ID: m.ID, Sealed: m.TotpSealed, Step: int64(step)}) //nolint:gosec // a 30 s step count
		if err != nil || n == 0 {
			return err
		}
		return d.audit(ctx, q, m.ID.String(), "member.totp_enabled", "member:"+m.ID.String(), nil)
	})
	if err != nil {
		return nil, d.unavailable("totp confirm", err)
	}
	if n == 0 {
		return nil, connect.NewError(connect.CodeAborted, "TOTP was enrolled again meanwhile; confirm the newest secret")
	}
	return &rezifyv1.ConfirmTotpResponse{}, nil
}

func (d *dashboard) CreateMember(ctx context.Context, req *rezifyv1.CreateMemberRequest) (*rezifyv1.CreateMemberResponse, error) {
	c, err := currentMember(ctx)
	if err != nil {
		return nil, err
	}
	email, err := members.NormalizeEmail(req.GetEmail())
	if err != nil {
		return nil, invalid(err.Error())
	}
	var hash string
	if herr := d.hash(ctx, func() { hash, err = members.HashPassword(req.GetPassword()) }); herr != nil {
		return nil, herr
	}
	if err != nil {
		return nil, invalid(err.Error())
	}
	id := uuid.Must(uuid.NewV7())
	err = d.st.Admin(ctx, func(q *db.Queries) error {
		if _, err := q.CreateMember(ctx, db.CreateMemberParams{ID: id, Email: email, PasswordHash: hash, Owner: req.GetOwner()}); err != nil {
			return err
		}
		return d.audit(ctx, q, c.memberID.String(), "member.created", "member:"+id.String(), map[string]string{"owner": boolString(req.GetOwner())})
	})
	if pgErr := (*pgconn.PgError)(nil); errors.As(err, &pgErr) && pgErr.Code == "23505" {
		return nil, connect.NewError(connect.CodeAlreadyExists, "a member with this email exists")
	}
	if err != nil {
		return nil, d.unavailable("create member", err)
	}
	return &rezifyv1.CreateMemberResponse{MemberId: id.String()}, nil
}

func boolString(b bool) string {
	if b {
		return "true"
	}
	return "false"
}

func (d *dashboard) ListMembers(ctx context.Context, req *rezifyv1.ListMembersRequest) (*rezifyv1.ListMembersResponse, error) {
	if _, err := currentMember(ctx); err != nil {
		return nil, err
	}
	after := uuid.Nil
	if req.GetAfterId() != "" {
		var err error
		if after, err = uuid.Parse(req.GetAfterId()); err != nil {
			return nil, invalid("after_id must be a UUID")
		}
	}
	size := req.GetPageSize()
	if size == 0 {
		size = 100
	}
	if size < 1 || size > 500 {
		return nil, invalid("page_size must be 1 to 500")
	}
	var rows []db.ListMembersRow
	if err := d.st.Admin(ctx, func(q *db.Queries) error {
		var err error
		rows, err = q.ListMembers(ctx, db.ListMembersParams{AfterID: after, PageSize: size})
		return err
	}); err != nil {
		return nil, d.unavailable("list members", err)
	}
	resp := &rezifyv1.ListMembersResponse{}
	for _, r := range rows {
		m := &rezifyv1.Member{
			Id: r.ID.String(), Email: r.Email, Owner: r.Owner, Disabled: r.Status != "active", TotpEnabled: r.TotpEnabled,
			CreatedAt: timestamppb.New(r.CreatedAt),
		}
		if r.LastLoginAt != nil {
			m.LastLoginAt = timestamppb.New(*r.LastLoginAt)
		}
		resp.Members = append(resp.Members, m)
	}
	if len(rows) == int(size) {
		resp.NextAfterId = rows[len(rows)-1].ID.String()
	}
	return resp, nil
}

var roleValues = map[rezifyv1.Role]string{rezifyv1.Role_ROLE_ADMIN: "admin", rezifyv1.Role_ROLE_EDITOR: "editor", rezifyv1.Role_ROLE_VIEWER: "viewer"}

// appAdmin checks the caller is an owner or an admin of app. An app the caller has no
// admin role on looks the same whether it exists or not.
func (d *dashboard) appAdmin(ctx context.Context, q *db.Queries, c memberCaller, app uuid.UUID) error {
	if c.owner {
		ok, err := q.AppExists(ctx, app)
		if err != nil {
			return err
		}
		if !ok {
			return connect.NewError(connect.CodeNotFound, "no such app or member")
		}
		return nil
	}
	roles, err := q.ListMemberRoles(ctx, c.memberID)
	if err != nil {
		return err
	}
	for _, r := range roles {
		if r.AppID == app && r.Role == "admin" {
			return nil
		}
	}
	return connect.NewError(connect.CodePermissionDenied, "only an owner or this app's admin may do this")
}

func parseAppMember(appID, memberID string) (uuid.UUID, uuid.UUID, error) {
	app, err := uuid.Parse(appID)
	if err != nil {
		return uuid.Nil, uuid.Nil, invalid("app_id must be a UUID")
	}
	member, err := uuid.Parse(memberID)
	if err != nil {
		return uuid.Nil, uuid.Nil, invalid("member_id must be a UUID")
	}
	return app, member, nil
}

func (d *dashboard) SetRole(ctx context.Context, req *rezifyv1.SetRoleRequest) (*rezifyv1.SetRoleResponse, error) {
	c, err := currentMember(ctx)
	if err != nil {
		return nil, err
	}
	app, member, err := parseAppMember(req.GetAppId(), req.GetMemberId())
	if err != nil {
		return nil, err
	}
	role, ok := roleValues[req.GetRole()]
	if !ok {
		return nil, invalid("role must be admin, editor or viewer")
	}
	err = d.st.Admin(ctx, func(q *db.Queries) error {
		if err := d.appAdmin(ctx, q, c, app); err != nil {
			return err
		}
		if err := q.SetMemberRole(ctx, db.SetMemberRoleParams{MemberID: member, AppID: app, Role: role}); err != nil {
			return err
		}
		return d.audit(ctx, q, c.memberID.String(), "member.role_set", "member:"+member.String(), map[string]string{"app": app.String(), "role": role})
	})
	return &rezifyv1.SetRoleResponse{}, d.roleErr(err)
}

func (d *dashboard) ListAppMembers(ctx context.Context, req *rezifyv1.ListAppMembersRequest) (*rezifyv1.ListAppMembersResponse, error) {
	c, err := currentMember(ctx)
	if err != nil {
		return nil, err
	}
	app, err := uuid.Parse(req.GetAppId())
	if err != nil {
		return nil, invalid("app_id must be a UUID")
	}
	after := uuid.Nil
	if req.GetAfterId() != "" {
		if after, err = uuid.Parse(req.GetAfterId()); err != nil {
			return nil, invalid("after_id must be a UUID")
		}
	}
	size := req.GetPageSize()
	if size == 0 {
		size = 100
	}
	if size < 1 || size > 500 {
		return nil, invalid("page_size must be 1 to 500")
	}
	var rows []db.ListAppMembersRow
	err = d.st.Admin(ctx, func(q *db.Queries) error {
		if err := d.appAdmin(ctx, q, c, app); err != nil {
			return err
		}
		var err error
		rows, err = q.ListAppMembers(ctx, db.ListAppMembersParams{AppID: app, AfterID: after, PageSize: size})
		return err
	})
	if err != nil {
		return nil, d.roleErr(err)
	}
	resp := &rezifyv1.ListAppMembersResponse{}
	for _, r := range rows {
		m := &rezifyv1.AppMember{
			MemberId: r.ID.String(), Email: r.Email, Role: roleNames[r.Role], Owner: r.Owner,
			Disabled: r.Status != "active", TotpEnabled: r.TotpEnabled,
		}
		if r.LastLoginAt != nil {
			m.LastLoginAt = timestamppb.New(*r.LastLoginAt)
		}
		resp.Members = append(resp.Members, m)
	}
	if len(rows) == int(size) {
		resp.NextAfterId = rows[len(rows)-1].ID.String()
	}
	return resp, nil
}

func (d *dashboard) roleErr(err error) error {
	if err == nil {
		return nil
	}
	var ce *connect.Error
	if errors.As(err, &ce) {
		return ce
	}
	if pgErr := (*pgconn.PgError)(nil); errors.As(err, &pgErr) && pgErr.Code == "23503" {
		return connect.NewError(connect.CodeNotFound, "no such app or member")
	}
	return d.unavailable("role", err)
}

func (d *dashboard) RemoveRole(ctx context.Context, req *rezifyv1.RemoveRoleRequest) (*rezifyv1.RemoveRoleResponse, error) {
	c, err := currentMember(ctx)
	if err != nil {
		return nil, err
	}
	app, member, err := parseAppMember(req.GetAppId(), req.GetMemberId())
	if err != nil {
		return nil, err
	}
	err = d.st.Admin(ctx, func(q *db.Queries) error {
		if err := d.appAdmin(ctx, q, c, app); err != nil {
			return err
		}
		n, err := q.DeleteMemberRole(ctx, db.DeleteMemberRoleParams{MemberID: member, AppID: app})
		if err != nil {
			return err
		}
		if n == 0 {
			return connect.NewError(connect.CodeNotFound, "no such app or member")
		}
		return d.audit(ctx, q, c.memberID.String(), "member.role_removed", "member:"+member.String(), map[string]string{"app": app.String()})
	})
	return &rezifyv1.RemoveRoleResponse{}, d.roleErr(err)
}

func (d *dashboard) DisableMember(ctx context.Context, req *rezifyv1.DisableMemberRequest) (*rezifyv1.DisableMemberResponse, error) {
	c, err := currentMember(ctx)
	if err != nil {
		return nil, err
	}
	id, err := uuid.Parse(req.GetMemberId())
	if err != nil {
		return nil, invalid("member_id must be a UUID")
	}
	err = d.st.Admin(ctx, func(q *db.Queries) error {
		owners, err := q.LockActiveOwners(ctx)
		if err != nil {
			return err
		}
		if len(owners) == 1 && owners[0] == id {
			return connect.NewError(connect.CodeFailedPrecondition, "the last active owner cannot be disabled")
		}
		n, err := q.SetMemberStatus(ctx, db.SetMemberStatusParams{ID: id, Status: "disabled"})
		if err != nil {
			return err
		}
		if n == 0 {
			return connect.NewError(connect.CodeNotFound, "no such member")
		}
		if _, err := q.RevokeMemberSessions(ctx, id); err != nil {
			return err
		}
		return d.audit(ctx, q, c.memberID.String(), "member.disabled", "member:"+id.String(), nil)
	})
	return &rezifyv1.DisableMemberResponse{}, d.roleErr(err)
}

func (d *dashboard) SetRequireTotp(ctx context.Context, req *rezifyv1.SetRequireTotpRequest) (*rezifyv1.SetRequireTotpResponse, error) {
	c, err := currentMember(ctx)
	if err != nil {
		return nil, err
	}
	err = d.st.Admin(ctx, func(q *db.Queries) error {
		if err := q.SetRequireTOTP(ctx, req.GetRequireTotp()); err != nil {
			return err
		}
		return d.audit(ctx, q, c.memberID.String(), "settings.require_totp", "install", map[string]string{"value": boolString(req.GetRequireTotp())})
	})
	if err != nil {
		return nil, d.unavailable("settings", err)
	}
	return &rezifyv1.SetRequireTotpResponse{}, nil
}

// memberAccess is a member calling a service keys also use: environment() checks their
// role on the environment's app against need.
type memberAccess struct {
	id      uuid.UUID
	owner   bool
	need    int // envRoleRank of the least role the procedure needs
	roleFor func(ctx context.Context, env uuid.UUID) (string, error)
}

// rank is the member's role rank on env's app; an owner outranks every role.
func (m *memberAccess) rank(ctx context.Context, env uuid.UUID) (int, error) {
	if m.owner {
		return len(envRoleRank) + 1, nil
	}
	role, err := m.roleFor(ctx, env)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, nil
	}
	return envRoleRank[role], err
}

func memberRole(st *store.Store, member uuid.UUID) func(context.Context, uuid.UUID) (string, error) {
	return func(ctx context.Context, env uuid.UUID) (string, error) {
		var role string
		err := st.Admin(ctx, func(q *db.Queries) error {
			var err error
			role, err = q.MemberRoleForEnvironment(ctx, db.MemberRoleForEnvironmentParams{MemberID: member, EnvID: env})
			return err
		})
		return role, err
	}
}

// ListApps returns the apps the member holds a role on (all of them for an owner), each
// with its environments.
func (d *dashboard) ListApps(ctx context.Context, _ *rezifyv1.ListAppsRequest) (*rezifyv1.ListAppsResponse, error) {
	c, err := currentMember(ctx)
	if err != nil {
		return nil, err
	}
	var rows []db.ListAppsWithEnvironmentsRow
	var roles []db.ListMemberRolesRow
	if err := d.st.Admin(ctx, func(q *db.Queries) error {
		if roles, err = q.ListMemberRoles(ctx, c.memberID); err != nil {
			return err
		}
		rows, err = q.ListAppsWithEnvironments(ctx)
		return err
	}); err != nil {
		return nil, d.unavailable("list apps", err)
	}
	role := map[uuid.UUID]string{}
	for _, r := range roles {
		role[r.AppID] = r.Role
	}
	out := &rezifyv1.ListAppsResponse{}
	var cur *rezifyv1.App
	for _, r := range rows {
		rl, has := role[r.AppID]
		if !has && !c.owner {
			continue
		}
		if cur == nil || cur.Id != r.AppID.String() {
			cur = &rezifyv1.App{Id: r.AppID.String(), Name: r.AppName, Role: roleNames[rl]}
			out.Apps = append(out.Apps, cur)
		}
		cur.Environments = append(cur.Environments, &rezifyv1.Environment{Id: r.EnvID.String(), Kind: r.Kind, PublicKey: r.PublicKey})
	}
	return out, nil
}

// CreateApp adds an app with a development and a production environment.
func (d *dashboard) CreateApp(ctx context.Context, req *rezifyv1.CreateAppRequest) (*rezifyv1.CreateAppResponse, error) {
	c, err := currentMember(ctx)
	if err != nil {
		return nil, err
	}
	name := strings.TrimSpace(req.GetName())
	if name == "" || utf8.RuneCountInString(name) > 100 || strings.ContainsRune(name, 0) {
		return nil, invalid("name must be 1 to 100 characters")
	}
	out := &rezifyv1.App{Name: name}
	err = d.st.Admin(ctx, func(q *db.Queries) error {
		app, err := q.CreateApp(ctx, db.CreateAppParams{ID: uuid.Must(uuid.NewV7()), Name: name})
		if err != nil {
			return err
		}
		out.Id = app.ID.String()
		for _, kind := range []string{"development", "production"} {
			env, err := q.CreateEnvironment(ctx, db.CreateEnvironmentParams{
				ID: uuid.Must(uuid.NewV7()), AppID: app.ID, Kind: kind, PublicKey: auth.NewPublicKey(kind == "production"),
			})
			if err != nil {
				return err
			}
			out.Environments = append(out.Environments, &rezifyv1.Environment{Id: env.ID.String(), Kind: env.Kind, PublicKey: env.PublicKey})
		}
		meta, _ := json.Marshal(map[string]any{"name": name})
		return q.AppendAudit(ctx, db.AppendAuditParams{
			ID: uuid.Must(uuid.NewV7()), ActorType: "member", ActorID: c.memberID.String(), Action: "app.created",
			Target: "app:" + app.ID.String(), Meta: meta,
		})
	})
	if err != nil {
		return nil, d.unavailable("create app", err)
	}
	return &rezifyv1.CreateAppResponse{App: out}, nil
}
