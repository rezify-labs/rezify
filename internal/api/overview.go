package api

import (
	"context"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	"google.golang.org/protobuf/types/known/timestamppb"

	rezifyv1 "github.com/rezify-labs/rezify/internal/gen/rezify/v1"
	"github.com/rezify-labs/rezify/internal/store"
	"github.com/rezify-labs/rezify/internal/store/db"
)

// overviewAPI serves the dashboard's home. Every number comes from bounded queries and
// the delivery_stats buckets, never a scan of deliveries.
type overviewAPI struct {
	st  *store.Store
	log *slog.Logger
}

func (o *overviewAPI) GetOverview(ctx context.Context, req *rezifyv1.GetOverviewRequest) (*rezifyv1.GetOverviewResponse, error) {
	env, err := environment(ctx, req.GetEnvironmentId())
	if err != nil {
		return nil, err
	}
	span, step := 24*time.Hour, time.Hour
	switch req.GetRange() {
	case "", "24h":
	case "7d":
		span, step = 7*24*time.Hour, 24*time.Hour
	default:
		return nil, invalid(`range must be "24h" or "7d"`)
	}
	now := time.Now().UTC()
	since := now.Add(-span).Truncate(step).Add(step)
	var (
		counts   db.OverviewCountsRow
		series   []db.DeliverySeriesRow
		problems []db.DeliveryProblemsRow
	)
	if err := o.st.InEnv(ctx, env, func(q *db.Queries) error {
		var err error
		if counts, err = q.OverviewCounts(ctx, env); err != nil {
			return err
		}
		if series, err = q.DeliverySeries(ctx, db.DeliverySeriesParams{EnvID: env, Since: since, Step: pgtype.Interval{Microseconds: step.Microseconds(), Valid: true}}); err != nil {
			return err
		}
		problems, err = q.DeliveryProblems(ctx, db.DeliveryProblemsParams{EnvID: env, Since: since})
		return err
	}); err != nil {
		return nil, (&subscribers{st: o.st, log: o.log}).dbError("overview", err)
	}
	out := &rezifyv1.GetOverviewResponse{
		Readiness: &rezifyv1.Readiness{
			Credentials: counts.Credentials, Subscribers: min(counts.Subscribers, estimateCap), Devices: min(counts.Devices, estimateCap),
			TemplateVersions: counts.TemplateVersions, Workflows: counts.Workflows, Keys: counts.Keys, Webhooks: counts.Webhooks,
		},
		Health: &rezifyv1.Health{
			PendingApprovals: counts.PendingApprovals, Notifications_24H: counts.Notifications24h,
			FailedNotifications_24H: counts.Failed24h, FailingWebhooks: counts.WebhooksFailing,
		},
	}
	// Every step gets a point, zero when nothing was delivered, so a chart has no gaps.
	points := map[time.Time]*rezifyv1.DeliveryPoint{}
	for t := since; !t.After(now); t = t.Add(step) {
		p := &rezifyv1.DeliveryPoint{At: timestamppb.New(t)}
		points[t] = p
		out.Series = append(out.Series, p)
	}
	for _, r := range series {
		p := points[r.At.UTC()]
		if p == nil {
			continue
		}
		switch r.Status {
		case "sent":
			p.Sent += r.N
		case "invalid":
			p.Invalid += r.N
		case "failed":
			p.Failed += r.N
		}
	}
	for _, r := range problems {
		out.Problems = append(out.Problems, &rezifyv1.DeliveryProblem{Provider: r.Provider, Status: r.Status, ErrorClass: r.ErrorClass, Count: r.N})
	}
	return out, nil
}
