package worker

import (
	"context"
	"slices"
	"testing"

	"github.com/rezify-labs/rezify/internal/pipeline"
	"github.com/rezify-labs/rezify/internal/queue/memqueue"
	"github.com/rezify-labs/rezify/internal/store/db"
	"github.com/rezify-labs/rezify/internal/store/storetest"
)

// Subscribers who opted out of a workflow's category are not sent to: each phone is
// recorded as skipped. A critical workflow ignores preferences.
func TestOptedOutSubscribersAreSkipped(t *testing.T) {
	for _, critical := range []bool{false, true} {
		st := storetest.Get(t)
		dev, _ := storetest.NewEnvs(t, st)
		ps := people(t, st, dev, 3, "", "fcm")
		ctx := context.Background()
		if err := st.InEnv(ctx, dev, func(q *db.Queries) error {
			// ps[0] opted out of marketing, ps[1] out of another category, ps[2] set nothing.
			if err := q.UpsertPreferences(ctx, db.UpsertPreferencesParams{EnvID: dev, SubscriberID: ps[0].id, Categories: []string{"marketing"}, Channels: []string{"push"}, Enabled: []bool{false}}); err != nil {
				return err
			}
			return q.UpsertPreferences(ctx, db.UpsertPreferencesParams{EnvID: dev, SubscriberID: ps[1].id, Categories: []string{"orders", "marketing"}, Channels: []string{"push", "push"}, Enabled: []bool{false, true}})
		}); err != nil {
			t.Fatal(err)
		}
		c := pipeline.Content{Title: "Sale", Workflow: "promo", Category: "marketing", Critical: critical}
		id, at := notification(t, st, dev, pipeline.Audience{Subscribers: []string{ps[0].ext, ps[1].ext, ps[2].ext}}, c, "")
		q := memqueue.New()
		if err := Handler(Options{Store: st, Queue: q, Log: quiet})(ctx, batchJob(t, pipeline.BatchJob{NotificationID: id, EnvID: dev, CreatedAt: at, List: true})); err != nil {
			t.Fatal(err)
		}
		queued := devicesOf(deliveries(t, q)["fcm"])
		counts := map[string]int64{}
		_ = st.InEnv(ctx, dev, func(qq *db.Queries) error {
			rows, err := qq.CountDeliveries(ctx, db.CountDeliveriesParams{EnvID: dev, NotificationID: id})
			for _, r := range rows {
				counts[r.Status] = r.N
			}
			return err
		})
		if critical {
			if len(queued) != 3 || counts["skipped"] != 0 {
				t.Errorf("critical: queued %d, skipped %d; want all 3 queued", len(queued), counts["skipped"])
			}
			continue
		}
		if slices.Contains(queued, ps[0].devices[0]) || !slices.Contains(queued, ps[1].devices[0]) || !slices.Contains(queued, ps[2].devices[0]) {
			t.Errorf("queued %v; want ps[1] and ps[2] only", queued)
		}
		if counts["skipped"] != 1 {
			t.Errorf("recorded %v; want one skipped phone", counts)
		}
	}
}
