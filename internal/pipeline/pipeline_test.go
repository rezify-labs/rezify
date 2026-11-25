package pipeline

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/rezify-labs/rezify/internal/queue"
	"github.com/rezify-labs/rezify/internal/queue/memqueue"
)

func TestEnqueuePlanOncePerNotification(t *testing.T) {
	q := memqueue.New()
	j := PlanJob{NotificationID: uuid.Must(uuid.NewV7()), EnvID: uuid.New(), CreatedAt: time.Now().UTC().Truncate(time.Millisecond)}
	for range 3 {
		if err := EnqueuePlan(context.Background(), q, j, queue.LaneBulk); err != nil {
			t.Fatal(err)
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	var got []PlanJob
	_ = q.Consume(ctx, queue.ConsumeOptions{Queue: QueuePlan}, func(_ context.Context, job queue.Job) error {
		p, err := DecodePlan(job.Payload)
		if err != nil {
			t.Error(err)
		}
		got = append(got, p)
		return nil
	})
	if len(got) != 1 || got[0] != j {
		t.Fatalf("got %+v, want one job %+v", got, j)
	}
}

func TestDecodePlanRefusesIncompleteJobs(t *testing.T) {
	for _, p := range []string{`{}`, `not json`, `{"notification_id":"` + uuid.NewString() + `"}`} {
		if _, err := DecodePlan([]byte(p)); err == nil {
			t.Errorf("%s accepted", p)
		}
	}
}

func TestContentForLocale(t *testing.T) {
	c := Content{
		Title: "Hello", Body: "default body", Data: map[string]string{"k": "v"}, ImageURL: "https://x/default.png",
		Localized: map[string]Variant{
			"bn":    {Title: "হ্যালো", Body: "বাংলা"},
			"bn-IN": {Body: "ভারত"},
		},
	}
	for locale, want := range map[string]Message{
		"bn-BD": {Title: "হ্যালো", Body: "বাংলা", Data: c.Data, ImageURL: c.ImageURL}, // language fallback
		"bn-IN": {Title: "Hello", Body: "ভারত", Data: c.Data, ImageURL: c.ImageURL},   // exact; empty title falls back to the default
		"bn":    {Title: "হ্যালো", Body: "বাংলা", Data: c.Data, ImageURL: c.ImageURL},
		"en-US": {Title: "Hello", Body: "default body", Data: c.Data, ImageURL: c.ImageURL},
		"":      {Title: "Hello", Body: "default body", Data: c.Data, ImageURL: c.ImageURL},
	} {
		got := c.For(locale)
		if got.Title != want.Title || got.Body != want.Body || got.ImageURL != want.ImageURL || got.Data["k"] != "v" {
			t.Errorf("For(%q) = %+v, want %+v", locale, got, want)
		}
	}
}
