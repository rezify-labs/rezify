package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/rezify-labs/rezify/internal/auth"
	"github.com/rezify-labs/rezify/internal/config"
	"github.com/rezify-labs/rezify/internal/credentials"
	"github.com/rezify-labs/rezify/internal/idv"
	"github.com/rezify-labs/rezify/internal/provider/apns"
	"github.com/rezify-labs/rezify/internal/provider/fcm"
	"github.com/rezify-labs/rezify/internal/provider/hms"
	"github.com/rezify-labs/rezify/internal/provider/honor"
	"github.com/rezify-labs/rezify/internal/provider/oppo"
	"github.com/rezify-labs/rezify/internal/provider/vivo"
	"github.com/rezify-labs/rezify/internal/provider/webpush"
	"github.com/rezify-labs/rezify/internal/provider/xiaomi"
	"github.com/rezify-labs/rezify/internal/pushservers"
	"github.com/rezify-labs/rezify/internal/store"
	"github.com/rezify-labs/rezify/internal/store/db"
)

const adminUsage = `usage:
  rezify admin create-app NAME
  rezify admin create-service NAME
  rezify admin create-key SERVICE_ID ENVIRONMENT_ID SCOPE[,SCOPE...] [EXPIRES_IN, e.g. 2160h]
  rezify admin revoke-key KEY_ID
  rezify admin idv-secret ENVIRONMENT_ID [GRACE, default 24h; 0 ends the old secret at once]
  rezify admin idv-required ENVIRONMENT_ID true|false   (development environments only)
  rezify admin set-credential ENVIRONMENT_ID fcm SERVICE_ACCOUNT_JSON_FILE
  rezify admin set-credential ENVIRONMENT_ID apns APNS_KEY_JSON_FILE   ({"key_id","team_id","bundle_id","private_key","sandbox"})
  rezify admin generate-vapid SUBJECT FILE   (SUBJECT: mailto:you@example.com or https://example.com; FILE: new, 0600)
  rezify admin set-credential ENVIRONMENT_ID webpush VAPID_JSON_FILE
  rezify admin set-credential ENVIRONMENT_ID hms HMS_CLIENT_JSON_FILE   ({"app_id","client_id","client_secret"})
  rezify admin set-credential ENVIRONMENT_ID xiaomi FILE   ({"app_secret","package_name","region","channel_id"})
  rezify admin set-credential ENVIRONMENT_ID oppo FILE     ({"app_key","master_secret","region","channel_id"})
  rezify admin set-credential ENVIRONMENT_ID vivo FILE     ({"app_id","app_key","app_secret","system_category"})
  rezify admin set-credential ENVIRONMENT_ID honor FILE    ({"app_id","client_id","client_secret"})
  rezify admin set-credential ENVIRONMENT_ID unifiedpush VAPID_JSON_FILE   (from generate-vapid)
  rezify admin allow-push-server HOST[:PORT] [NOTE...]   (a UnifiedPush server you have reviewed; none allowed by default)
  rezify admin revoke-push-server HOST[:PORT]
  rezify admin list-push-servers
  rezify admin create-owner EMAIL     (dashboard owner; the password is read from stdin)
  rezify admin reset-password EMAIL   (password from stdin; ends the member's sessions)
  rezify admin reset-totp EMAIL       (for a member who lost their authenticator)

Scopes: ` + auth.ScopeSend + ", " + auth.ScopeSubscribersWrite + ", " + auth.ScopeSubscribersRead + ", " +
	auth.ScopeTemplatesWrite + ", " + auth.ScopeAnalyticsRead

// admin bootstraps apps, services and keys before the dashboard exists. Every action is
// audited with the actor "cli".
func admin(ctx context.Context, args []string, stdout io.Writer) error {
	if len(args) < 2 && (len(args) == 0 || args[0] != "list-push-servers") {
		return errors.New(adminUsage)
	}
	if args[0] == "generate-vapid" {
		if len(args) != 3 {
			return errors.New(adminUsage)
		}
		return generateVAPID(args[1], args[2], stdout)
	}
	cfg, err := config.Load(os.Getenv)
	if err != nil {
		return fmt.Errorf("invalid configuration:\n%w", err)
	}
	if cfg.DatabaseURL == "" {
		return errors.New("REZIFY_DATABASE_URL is required for admin commands")
	}
	st, err := store.Open(ctx, cfg.DatabaseURL)
	if err != nil {
		return err
	}
	defer st.Close()

	switch {
	case args[0] == "allow-push-server" && len(args) >= 2:
		host, err := pushservers.CanonicalHost(args[1])
		if err != nil {
			return err
		}
		if err := pushservers.Allow(ctx, st, host, strings.Join(args[2:], " "), "cli"); err != nil {
			return err
		}
		_, err = fmt.Fprintf(stdout, "push server %s allowed; registrations and workers use it within 30 seconds\n", host)
		return err
	case args[0] == "revoke-push-server" && len(args) == 2:
		if err := pushservers.Revoke(ctx, st, args[1], "cli"); err != nil {
			return err
		}
		_, err = fmt.Fprintln(stdout, "push server revoked; within 30 seconds its devices stay registered but are no longer sent to")
		return err
	case args[0] == "list-push-servers" && len(args) == 1:
		servers, err := pushservers.List(ctx, st)
		if err != nil {
			return err
		}
		if len(servers) == 0 {
			_, err = fmt.Fprintln(stdout, "no push servers allowed: UnifiedPush is off")
			return err
		}
		for _, s := range servers {
			if _, err := fmt.Fprintf(stdout, "%s\t%s\t%s\t%s\n", s.Host, s.AddedAt.UTC().Format(time.RFC3339), s.AddedBy, s.Note); err != nil {
				return err
			}
		}
		return nil
	case (args[0] == "create-owner" || args[0] == "reset-password" || args[0] == "reset-totp") && len(args) == 2:
		return memberAdmin(ctx, st, args[0], args[1], stdout)
	case args[0] == "create-app" && len(args) == 2:
		return createApp(ctx, st, args[1], stdout)
	case args[0] == "create-service" && len(args) == 2:
		var svc db.Service
		if err := st.Admin(ctx, func(q *db.Queries) error {
			if svc, err = q.CreateService(ctx, db.CreateServiceParams{ID: uuid.Must(uuid.NewV7()), Name: args[1]}); err != nil {
				return err
			}
			return audit(ctx, q, "service.created", "service:"+svc.ID.String(), nil)
		}); err != nil {
			return err
		}
		_, err = fmt.Fprintf(stdout, "service %s\n", svc.ID)
		return err
	case args[0] == "create-key" && (len(args) == 4 || len(args) == 5):
		svc, err1 := uuid.Parse(args[1])
		env, err2 := uuid.Parse(args[2])
		if err1 != nil || err2 != nil {
			return errors.New("SERVICE_ID and ENVIRONMENT_ID must be UUIDs")
		}
		var expires *time.Time
		if len(args) == 5 {
			d, err := time.ParseDuration(args[4])
			if err != nil || d <= 0 {
				return errors.New("EXPIRES_IN must be a positive duration such as 2160h")
			}
			t := time.Now().Add(d)
			expires = &t
		}
		key, row, err := auth.New(st).CreateKey(ctx, auth.CreateKeyRequest{
			ServiceID: svc, EnvIDs: []uuid.UUID{env}, Scopes: strings.Split(args[3], ","), ExpiresAt: expires, Actor: "cli",
		})
		if err != nil {
			return err
		}
		_, err = fmt.Fprintf(stdout, "key id %s\n%s\n\nThis is the only time the key is shown. Store it in your secret manager.\n", row.ID, key)
		return err
	case args[0] == "revoke-key" && len(args) == 2:
		id, err := uuid.Parse(args[1])
		if err != nil {
			return errors.New("KEY_ID must be a UUID")
		}
		if err := auth.New(st).RevokeKey(ctx, id, "cli"); err != nil {
			return err
		}
		_, err = fmt.Fprintln(stdout, "key revoked")
		return err
	case args[0] == "idv-secret" && (len(args) == 2 || len(args) == 3):
		env, err := uuid.Parse(args[1])
		if err != nil {
			return errors.New("ENVIRONMENT_ID must be a UUID")
		}
		grace := 24 * time.Hour
		if len(args) == 3 {
			if grace, err = time.ParseDuration(args[2]); err != nil || grace < 0 || grace > idv.MaxGrace {
				return errors.New("GRACE must be a duration from 0 to 720h, such as 24h")
			}
		}
		if cfg.MasterKeys == nil {
			return errors.New("idv-secret seals the secret: it needs REZIFY_MASTER_KEYS (or REZIFY_MASTER_KEYS_FILE)")
		}
		if err := environmentExists(ctx, st, env); err != nil {
			return err
		}
		secret, err := idv.New(st, cfg.MasterKeys).Rotate(ctx, env, grace, "cli")
		if err != nil {
			return err
		}
		previous := fmt.Sprintf("Any previous secret keeps working for %s.", grace)
		if grace == 0 {
			previous = "Any previous secret has stopped working."
		}
		_, err = fmt.Fprintf(stdout, "%s\n\nThis is the only time the secret is shown. Give it to your backend, which signs\n"+
			"subscriber ids with it: hex(HMAC-SHA256(secret, external_id)).\n%s Running instances notice within 30s.\n", secret, previous)
		return err
	case args[0] == "idv-required" && len(args) == 3 && (args[2] == "true" || args[2] == "false"):
		env, err := uuid.Parse(args[1])
		if err != nil {
			return errors.New("ENVIRONMENT_ID must be a UUID")
		}
		required := args[2] == "true"
		err = st.Admin(ctx, func(q *db.Queries) error {
			n, err := q.SetIDVRequired(ctx, db.SetIDVRequiredParams{ID: env, IdvRequired: required})
			if err != nil {
				return err
			}
			if n == 0 {
				return errNoEnvironment
			}
			meta, _ := json.Marshal(map[string]bool{"required": required})
			return q.AppendAudit(ctx, db.AppendAuditParams{
				ID: uuid.Must(uuid.NewV7()), ActorType: "system", ActorID: "cli", Action: "idv.required_changed",
				Target: "environment:" + env.String(), EnvID: &env, Meta: meta,
			})
		})
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.ConstraintName == "environments_idv_required_in_production" {
			return errors.New("production environments always require identity verification")
		}
		if err != nil {
			return err
		}
		_, err = fmt.Fprintf(stdout, "identity verification required: %t (instances pick this up within 30s)\n", required)
		return err
	case args[0] == "set-credential" && len(args) == 4:
		env, err := uuid.Parse(args[1])
		if err != nil {
			return errors.New("ENVIRONMENT_ID must be a UUID")
		}
		parse, ok := credentialParsers[args[2]]
		if !ok {
			return errors.New("only fcm, apns, webpush, hms, xiaomi, oppo, vivo, honor and unifiedpush credentials can be set")
		}
		if cfg.MasterKeys == nil {
			return errors.New("set-credential seals the credential: it needs REZIFY_MASTER_KEYS (or REZIFY_MASTER_KEYS_FILE)")
		}
		f, err := os.Open(args[3]) //nolint:gosec // the operator names the file
		if err != nil {
			return errors.New("the credential file cannot be read")
		}
		raw, err := io.ReadAll(io.LimitReader(f, 64<<10+1))
		_ = f.Close()
		if err != nil || len(raw) > 64<<10 {
			return errors.New("the credential file cannot be read, or is over 64 KiB")
		}
		fingerprint, err := parse(raw)
		if err != nil {
			return err
		}
		if err := environmentExists(ctx, st, env); err != nil {
			return err
		}
		if err := credentials.New(st, cfg.MasterKeys).Save(ctx, env, args[2], raw, fingerprint, "cli"); err != nil {
			return err
		}
		_, err = fmt.Fprintf(stdout, "%s credential saved (%s); workers use it within a minute\n", args[2], fingerprint)
		return err
	default:
		return errors.New(adminUsage)
	}
}

var errNoEnvironment = errors.New("no such environment")

// credentialParsers check an uploaded credential and name it for people, without
// revealing it.
var credentialParsers = map[string]func([]byte) (string, error){
	"fcm": func(b []byte) (string, error) {
		c, _, err := fcm.Parse(b)
		return fcm.Fingerprint(c), err
	},
	"apns": func(b []byte) (string, error) {
		c, _, err := apns.Parse(b)
		return apns.Fingerprint(c), err
	},
	"webpush": func(b []byte) (string, error) {
		c, _, err := webpush.ParseCredential(b)
		return webpush.Fingerprint(c), err
	},
	"hms": func(b []byte) (string, error) {
		c, err := hms.Parse(b)
		return hms.Fingerprint(c), err
	},
	"xiaomi": func(b []byte) (string, error) {
		c, err := xiaomi.Parse(b)
		return xiaomi.Fingerprint(c), err
	},
	"oppo": func(b []byte) (string, error) {
		c, err := oppo.Parse(b)
		return oppo.Fingerprint(c), err
	},
	"vivo": func(b []byte) (string, error) {
		c, err := vivo.Parse(b)
		return vivo.Fingerprint(c), err
	},
	"honor": func(b []byte) (string, error) {
		c, err := honor.Parse(b)
		return honor.Fingerprint(c), err
	},
	"unifiedpush": func(b []byte) (string, error) { // a VAPID key, as for Web Push
		c, _, err := webpush.ParseCredential(b)
		return webpush.Fingerprint(c), err
	},
}

// generateVAPID writes a new VAPID key pair to a new file, readable only by its owner,
// and prints the public key: the private key never reaches the terminal.
func generateVAPID(subject, path string, stdout io.Writer) error {
	c, err := webpush.Generate(subject)
	if err != nil {
		return err
	}
	b, _ := json.MarshalIndent(c, "", "  ")                               //nolint:gosec // the key file itself, written only to a new 0600 file
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600) //nolint:gosec // the operator names the file
	if err != nil {
		return errors.New("the file cannot be created (it must not exist yet)")
	}
	if _, err := f.Write(append(b, '\n')); err != nil {
		_ = f.Close()
		return errors.New("the file cannot be written")
	}
	if err := f.Close(); err != nil {
		return errors.New("the file cannot be written")
	}
	_, err = fmt.Fprintf(stdout, "VAPID key written to %s\n\npublic key (the web apps' applicationServerKey):\n%s\n\n"+
		"Save it with: rezify admin set-credential ENVIRONMENT_ID webpush %s\n"+
		"Changing the key later means every browser subscribes again.\n", path, c.PublicKey, path)
	return err
}

func environmentExists(ctx context.Context, st *store.Store, env uuid.UUID) error {
	return st.Admin(ctx, func(q *db.Queries) error {
		_, err := q.GetEnvironment(ctx, env)
		if errors.Is(err, pgx.ErrNoRows) {
			return errNoEnvironment
		}
		return err
	})
}

func audit(ctx context.Context, q *db.Queries, action, target string, env *uuid.UUID) error {
	return q.AppendAudit(ctx, db.AppendAuditParams{
		ID: uuid.Must(uuid.NewV7()), ActorType: "system", ActorID: "cli",
		Action: action, Target: target, EnvID: env, Meta: json.RawMessage(`{}`),
	})
}

func createApp(ctx context.Context, st *store.Store, name string, stdout io.Writer) error {
	var app db.App
	var envs []db.Environment
	err := st.Admin(ctx, func(q *db.Queries) error {
		var err error
		if app, err = q.CreateApp(ctx, db.CreateAppParams{ID: uuid.Must(uuid.NewV7()), Name: name}); err != nil {
			return err
		}
		for _, kind := range []string{"development", "production"} {
			env, err := q.CreateEnvironment(ctx, db.CreateEnvironmentParams{
				ID: uuid.Must(uuid.NewV7()), AppID: app.ID, Kind: kind, PublicKey: auth.NewPublicKey(kind == "production"),
			})
			if err != nil {
				return err
			}
			envs = append(envs, env)
		}
		return audit(ctx, q, "app.created", "app:"+app.ID.String(), nil)
	})
	if err != nil {
		return err
	}
	if _, err := fmt.Fprintf(stdout, "app %s (%s)\n", app.ID, app.Name); err != nil {
		return err
	}
	for _, e := range envs {
		if _, err := fmt.Fprintf(stdout, "  %-11s environment %s  public key %s\n", e.Kind, e.ID, e.PublicKey); err != nil {
			return err
		}
	}
	return nil
}
