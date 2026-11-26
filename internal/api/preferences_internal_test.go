package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/rezify-labs/rezify/internal/store/db"
	"github.com/rezify-labs/rezify/internal/store/storetest"
)

// Two writes for one subscriber cannot both count under the limit and overshoot it: the
// second waits for the first and then counts what it wrote.
func TestPreferenceLimitHoldsUnderConcurrency(t *testing.T) {
	st := storetest.Get(t)
	dev, _ := storetest.NewEnvs(t, st)
	ctx := context.Background()
	rows := func(prefix string) ([]string, []string, []bool) {
		var c, ch []string
		var e []bool
		for i := range maxPreferencesPerCall {
			c, ch, e = append(c, fmt.Sprintf("%s%d", prefix, i)), append(ch, "push"), append(e, false)
		}
		return c, ch, e
	}
	var sub uuid.UUID
	if err := st.InEnv(ctx, dev, func(q *db.Queries) error {
		s, err := q.UpsertSubscriber(ctx, db.UpsertSubscriberParams{ID: uuid.Must(uuid.NewV7()), EnvID: dev, ExternalID: "full", Attributes: json.RawMessage(`{}`)})
		if err != nil {
			return err
		}
		sub = s.ID
		for i := range 9 { // 450 stored
			c, ch, e := rows(fmt.Sprintf("p%d-", i))
			if err := setPreferences(ctx, q, dev, sub, c, ch, e); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	firstWrote, release := make(chan struct{}), make(chan struct{})
	firstErr := make(chan error, 1)
	go func() {
		firstErr <- st.InEnv(ctx, dev, func(q *db.Queries) error {
			c, ch, e := rows("a-")
			if err := setPreferences(ctx, q, dev, sub, c, ch, e); err != nil {
				return err
			}
			close(firstWrote)
			<-release // hold the transaction open while the second write starts
			return nil
		})
	}()
	<-firstWrote
	secondErr := make(chan error, 1)
	go func() {
		secondErr <- st.InEnv(ctx, dev, func(q *db.Queries) error {
			c, ch, e := rows("b-")
			return setPreferences(ctx, q, dev, sub, c, ch, e)
		})
	}()
	time.Sleep(200 * time.Millisecond) // the second write is now waiting, or has counted
	close(release)
	if err := <-firstErr; err != nil {
		t.Fatal(err)
	}
	if err := <-secondErr; !errors.Is(err, errTooManyPreferences) {
		t.Fatalf("the second write: %v, want it refused at the limit", err)
	}
	var n int64
	_ = st.InEnv(ctx, dev, func(q *db.Queries) error {
		n, _ = q.CountPreferences(ctx, db.CountPreferencesParams{EnvID: dev, SubscriberID: sub})
		return nil
	})
	if n > maxPreferencesStored {
		t.Fatalf("%d stored, limit %d", n, maxPreferencesStored)
	}
}
