package api

import (
	"context"
	"encoding/json"
	"errors"

	"connectrpc.com/connect/v2"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	rezifyv1 "github.com/rezify-labs/rezify/internal/gen/rezify/v1"
	"github.com/rezify-labs/rezify/internal/store/db"
)

// Limits on preferences: per call, and stored per subscriber.
const (
	maxPreferencesPerCall = 50
	maxPreferencesStored  = 500
)

var errTooManyPreferences = errors.New("too many preferences")

// preferenceRows checks a call's preferences and returns them as the columns
// UpsertPreferences takes.
func preferenceRows(ps []*rezifyv1.Preference) (cats, chans []string, enabled []bool, err error) {
	if len(ps) == 0 || len(ps) > maxPreferencesPerCall {
		return nil, nil, nil, invalid("preferences must list 1 to 50 categories")
	}
	seen := map[string]bool{}
	for _, p := range ps {
		if !keyRE.MatchString(p.GetCategory()) {
			return nil, nil, nil, invalid("a category must be 1 to 64 lowercase letters, digits, _ and -")
		}
		if p.GetChannel() != rezifyv1.Channel_CHANNEL_UNSPECIFIED && p.GetChannel() != rezifyv1.Channel_CHANNEL_PUSH {
			return nil, nil, nil, invalid("channel must be push")
		}
		if seen[p.GetCategory()] {
			return nil, nil, nil, invalid("each category may appear once")
		}
		seen[p.GetCategory()] = true
		cats, chans, enabled = append(cats, p.GetCategory()), append(chans, "push"), append(enabled, p.GetEnabled())
	}
	return cats, chans, enabled, nil
}

// setPreferences writes them in one statement, refusing to store more than the limit.
func setPreferences(ctx context.Context, q *db.Queries, env, sub uuid.UUID, cats, chans []string, enabled []bool) error {
	// Without the lock, two calls could each write 50 and then each count 500.
	if err := q.LockSubscriberPreferences(ctx, db.LockSubscriberPreferencesParams{EnvID: env, ID: sub}); err != nil {
		return err
	}
	if err := q.UpsertPreferences(ctx, db.UpsertPreferencesParams{EnvID: env, SubscriberID: sub, Categories: cats, Channels: chans, Enabled: enabled}); err != nil {
		return err
	}
	n, err := q.CountPreferences(ctx, db.CountPreferencesParams{EnvID: env, SubscriberID: sub})
	if err != nil {
		return err
	}
	if n > maxPreferencesStored {
		return errTooManyPreferences // rolls the write back
	}
	return nil
}

func listPreferences(ctx context.Context, q *db.Queries, env, sub uuid.UUID) ([]*rezifyv1.Preference, error) {
	rows, err := q.ListPreferences(ctx, db.ListPreferencesParams{EnvID: env, SubscriberID: sub})
	if err != nil {
		return nil, err
	}
	out := make([]*rezifyv1.Preference, 0, len(rows))
	for _, r := range rows {
		out = append(out, &rezifyv1.Preference{Category: r.Category, Channel: rezifyv1.Channel_CHANNEL_PUSH, Enabled: r.Enabled})
	}
	return out, nil
}

func (s *subscribers) preferencesError(op string, err error) error {
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return connect.NewError(connect.CodeNotFound, "subscriber not found")
	case errors.Is(err, errTooManyPreferences):
		return invalid("a subscriber can have at most 500 stored preferences")
	}
	return s.dbError(op, err)
}

func (s *subscribers) SetPreferences(ctx context.Context, req *rezifyv1.SetPreferencesRequest) (*rezifyv1.SetPreferencesResponse, error) {
	env, err := environment(ctx, req.GetEnvironmentId())
	if err != nil {
		return nil, err
	}
	if err := validExternalID(req.GetExternalId()); err != nil {
		return nil, err
	}
	cats, chans, enabled, err := preferenceRows(req.GetPreferences())
	if err != nil {
		return nil, err
	}
	err = s.st.InEnv(ctx, env, func(q *db.Queries) error {
		sub, err := q.GetSubscriberByExternalID(ctx, db.GetSubscriberByExternalIDParams{EnvID: env, ExternalID: req.GetExternalId()})
		if err != nil {
			return err
		}
		return setPreferences(ctx, q, env, sub.ID, cats, chans, enabled)
	})
	if err != nil {
		return nil, s.preferencesError("set preferences", err)
	}
	return &rezifyv1.SetPreferencesResponse{}, nil
}

func (s *subscribers) GetPreferences(ctx context.Context, req *rezifyv1.GetPreferencesRequest) (*rezifyv1.GetPreferencesResponse, error) {
	env, err := environment(ctx, req.GetEnvironmentId())
	if err != nil {
		return nil, err
	}
	if err := validExternalID(req.GetExternalId()); err != nil {
		return nil, err
	}
	var out []*rezifyv1.Preference
	err = s.st.InEnv(ctx, env, func(q *db.Queries) error {
		sub, err := q.GetSubscriberByExternalID(ctx, db.GetSubscriberByExternalIDParams{EnvID: env, ExternalID: req.GetExternalId()})
		if err != nil {
			return err
		}
		out, err = listPreferences(ctx, q, env, sub.ID)
		return err
	})
	if err != nil {
		return nil, s.preferencesError("get preferences", err)
	}
	return &rezifyv1.GetPreferencesResponse{Preferences: out}, nil
}

// verifiedSubscriber refuses anonymous client calls: preferences belong to a known
// subscriber. The message is the same whether or not the subscriber exists.
func verifiedSubscriber(ctx context.Context) (clientCaller, error) {
	who, err := clientFrom(ctx)
	if err != nil {
		return who, err
	}
	if who.subscriber == "" {
		return who, connect.NewError(connect.CodePermissionDenied, "preferences need a verified subscriber (X-Rezify-Subscriber-Id and -Hash)")
	}
	return who, nil
}

func (c *clientDevices) SetPreferences(ctx context.Context, req *rezifyv1.ClientServiceSetPreferencesRequest) (*rezifyv1.ClientServiceSetPreferencesResponse, error) {
	who, err := verifiedSubscriber(ctx)
	if err != nil {
		return nil, err
	}
	cats, chans, enabled, err := preferenceRows(req.GetPreferences())
	if err != nil {
		return nil, err
	}
	err = c.subs.st.InEnv(ctx, who.env, func(q *db.Queries) error {
		// A verified subscriber the backend has not created yet is created, as
		// RegisterDevice does.
		sub, err := q.UpsertSubscriber(ctx, db.UpsertSubscriberParams{
			ID: uuid.Must(uuid.NewV7()), EnvID: who.env, ExternalID: who.subscriber, Attributes: json.RawMessage(`{}`),
		})
		if err != nil {
			return err
		}
		return setPreferences(ctx, q, who.env, sub.ID, cats, chans, enabled)
	})
	if err != nil {
		return nil, c.subs.preferencesError("client set preferences", err)
	}
	return &rezifyv1.ClientServiceSetPreferencesResponse{}, nil
}

func (c *clientDevices) GetPreferences(ctx context.Context, _ *rezifyv1.ClientServiceGetPreferencesRequest) (*rezifyv1.ClientServiceGetPreferencesResponse, error) {
	who, err := verifiedSubscriber(ctx)
	if err != nil {
		return nil, err
	}
	var out []*rezifyv1.Preference
	err = c.subs.st.InEnv(ctx, who.env, func(q *db.Queries) error {
		sub, err := q.GetSubscriberByExternalID(ctx, db.GetSubscriberByExternalIDParams{EnvID: who.env, ExternalID: who.subscriber})
		if errors.Is(err, pgx.ErrNoRows) {
			return nil // no subscriber yet: no preferences, and nothing revealed
		}
		if err != nil {
			return err
		}
		out, err = listPreferences(ctx, q, who.env, sub.ID)
		return err
	})
	if err != nil {
		return nil, c.subs.preferencesError("client get preferences", err)
	}
	return &rezifyv1.ClientServiceGetPreferencesResponse{Preferences: out}, nil
}
