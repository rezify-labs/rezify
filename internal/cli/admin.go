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

	"github.com/rezify-labs/rezify/internal/auth"
	"github.com/rezify-labs/rezify/internal/config"
	"github.com/rezify-labs/rezify/internal/store"
	"github.com/rezify-labs/rezify/internal/store/db"
)

const adminUsage = `usage:
  rezify admin create-app NAME
  rezify admin create-service NAME
  rezify admin create-key SERVICE_ID ENVIRONMENT_ID SCOPE[,SCOPE...] [EXPIRES_IN, e.g. 2160h]
  rezify admin revoke-key KEY_ID

Scopes: ` + auth.ScopeSend + ", " + auth.ScopeSubscribersWrite + ", " + auth.ScopeSubscribersRead + ", " +
	auth.ScopeTemplatesWrite + ", " + auth.ScopeAnalyticsRead

// admin bootstraps apps, services and keys before the dashboard exists. Every action is
// audited with the actor "cli".
func admin(ctx context.Context, args []string, stdout io.Writer) error {
	if len(args) < 2 {
		return errors.New(adminUsage)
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
	default:
		return errors.New(adminUsage)
	}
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
