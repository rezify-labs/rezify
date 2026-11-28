package api

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"slices"

	"connectrpc.com/connect/v2"
	"github.com/google/uuid"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/rezify-labs/rezify/internal/credentials"
	rezifyv1 "github.com/rezify-labs/rezify/internal/gen/rezify/v1"
	"github.com/rezify-labs/rezify/internal/provider"
	"github.com/rezify-labs/rezify/internal/secrets"
	"github.com/rezify-labs/rezify/internal/store"
	"github.com/rezify-labs/rezify/internal/store/db"
)

// TestSender sends one test notification with an environment's stored credential.
type TestSender func(ctx context.Context, env uuid.UUID, provider, token string) (provider.Result, error)

const (
	maxCredential = 64 << 10
	maxTestToken  = 4096
)

// credentialAPI serves CredentialService to the dashboard (admins of the app).
type credentialAPI struct {
	st   *store.Store
	keys *secrets.KeyRing // nil: credentials cannot be sealed
	test TestSender       // nil: test sends are unavailable (no worker providers here)
	lim  *limits
	log  *slog.Logger
}

var errNoCredential = connect.NewError(connect.CodeNotFound, "no credential for this provider")

func validProvider(p string) error {
	if !slices.Contains(credentials.Providers(), p) {
		return invalid("provider must be one of fcm, apns, webpush, hms, xiaomi, oppo, vivo, honor, unifiedpush")
	}
	return nil
}

func (c *credentialAPI) ListCredentials(ctx context.Context, req *rezifyv1.ListCredentialsRequest) (*rezifyv1.ListCredentialsResponse, error) {
	env, err := environment(ctx, req.GetEnvironmentId())
	if err != nil {
		return nil, err
	}
	var rows []db.ListProviderCredentialsRow
	if err := c.st.InEnv(ctx, env, func(q *db.Queries) error {
		var err error
		rows, err = q.ListProviderCredentials(ctx, env)
		return err
	}); err != nil {
		return nil, (&subscribers{st: c.st, log: c.log}).dbError("list credentials", err)
	}
	out := &rezifyv1.ListCredentialsResponse{}
	for _, r := range rows {
		out.Credentials = append(out.Credentials, &rezifyv1.Credential{Provider: r.Provider, Fingerprint: r.Fingerprint, UpdatedAt: timestamppb.New(r.UpdatedAt)})
	}
	return out, nil
}

func (c *credentialAPI) SetCredential(ctx context.Context, req *rezifyv1.SetCredentialRequest) (*rezifyv1.SetCredentialResponse, error) {
	env, err := environment(ctx, req.GetEnvironmentId())
	if err != nil {
		return nil, err
	}
	if err := validProvider(req.GetProvider()); err != nil {
		return nil, err
	}
	if c.keys == nil {
		return nil, connect.NewError(connect.CodeFailedPrecondition, "credentials are sealed with the master keys: set REZIFY_MASTER_KEYS")
	}
	raw := []byte(req.GetSecret())
	if len(raw) == 0 || len(raw) > maxCredential {
		return nil, invalid("secret must be 1 byte to 64 KiB")
	}
	parse, _ := credentials.Parser(req.GetProvider())
	fingerprint, err := parse(raw)
	if err != nil {
		// The parser's own message could quote the file: say only what was wrong.
		if req.GetProvider() == "fcm" && isAppFirebaseConfig(raw) {
			return nil, invalid("this is google-services.json, the app's own config; FCM needs a service account key: " +
				"Firebase console, Project settings, Service accounts, Generate new private key")
		}
		return nil, invalid("this is not a valid " + req.GetProvider() + " credential")
	}
	who, _ := ctx.Value(ctxKey{}).(caller)
	_, actor := who.actor()
	if err := credentials.New(c.st, c.keys).Save(ctx, env, req.GetProvider(), raw, fingerprint, actor); err != nil {
		return nil, (&subscribers{st: c.st, log: c.log}).dbError("save credential", err)
	}
	return &rezifyv1.SetCredentialResponse{Credential: &rezifyv1.Credential{Provider: req.GetProvider(), Fingerprint: fingerprint, UpdatedAt: timestamppb.Now()}}, nil
}

func (c *credentialAPI) DeleteCredential(ctx context.Context, req *rezifyv1.DeleteCredentialRequest) (*rezifyv1.DeleteCredentialResponse, error) {
	env, err := environment(ctx, req.GetEnvironmentId())
	if err != nil {
		return nil, err
	}
	if err := validProvider(req.GetProvider()); err != nil {
		return nil, err
	}
	err = c.st.InEnv(ctx, env, func(q *db.Queries) error {
		n, err := q.DeleteProviderCredential(ctx, db.DeleteProviderCredentialParams{EnvID: env, Provider: req.GetProvider()})
		if err != nil {
			return err
		}
		if n == 0 {
			return errNoCredential
		}
		return auditAs(ctx, q, env, "credential.deleted", "credential:"+env.String()+":"+req.GetProvider(), map[string]any{})
	})
	if errors.Is(err, errNoCredential) {
		return nil, errNoCredential
	}
	if err != nil {
		return nil, (&subscribers{st: c.st, log: c.log}).dbError("delete credential", err)
	}
	return &rezifyv1.DeleteCredentialResponse{}, nil
}

func (c *credentialAPI) TestSend(ctx context.Context, req *rezifyv1.TestSendRequest) (*rezifyv1.TestSendResponse, error) {
	env, err := environment(ctx, req.GetEnvironmentId())
	if err != nil {
		return nil, err
	}
	if err := validProvider(req.GetProvider()); err != nil {
		return nil, err
	}
	if l := len(req.GetToken()); l == 0 || l > maxTestToken || hasNUL(req.GetToken()) {
		return nil, invalid("token must be 1 to 4096 characters")
	}
	if c.test == nil {
		return nil, connect.NewError(connect.CodeFailedPrecondition, "test sends need the worker role in this process")
	}
	// Each test send builds a provider client and calls the provider, so an environment
	// gets a few, whoever asks and from wherever.
	if d := c.lim.check(ctx, false, bucketTestSend+env.String(), c.lim.o.DashboardTestSends); !d.Allowed {
		info, ok := connect.CallInfoForServerContext(ctx)
		if !ok {
			return nil, connect.NewError(connect.CodeInternal, "internal error")
		}
		return nil, tooMany(info, d, "too many test sends for this environment; wait before trying again")
	}
	res, err := c.test(ctx, env, req.GetProvider(), req.GetToken())
	if errors.Is(err, credentials.ErrNotFound) {
		return nil, errNoCredential
	}
	if err != nil {
		c.log.Warn("credentials: a test send could not start", "provider", req.GetProvider(), "err", err)
		return nil, connect.NewError(connect.CodeFailedPrecondition, "the stored credential could not be used; upload it again")
	}
	if err := c.st.InEnv(ctx, env, func(q *db.Queries) error {
		return auditAs(ctx, q, env, "credential.test_sent", "credential:"+env.String()+":"+req.GetProvider(), map[string]any{"outcome": res.Class.String()})
	}); err != nil {
		c.log.Warn("credentials: auditing a test send failed", "err", err)
	}
	return &rezifyv1.TestSendResponse{Outcome: res.Class.String(), MessageId: res.MessageID, Detail: res.Detail}, nil
}

// isAppFirebaseConfig tells the app's google-services.json (what Android builds use) from
// a service account key, the usual mix-up when adding FCM.
func isAppFirebaseConfig(raw []byte) bool {
	var f struct {
		ProjectInfo json.RawMessage `json:"project_info"`
		Client      json.RawMessage `json:"client"`
	}
	return json.Unmarshal(raw, &f) == nil && f.ProjectInfo != nil && f.Client != nil
}
