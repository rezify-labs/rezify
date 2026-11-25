package pipeline

import (
	"context"
	"encoding/json"
	"slices"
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

func TestMessageKeyAgreesWithFor(t *testing.T) {
	c := Content{Title: "d", Localized: map[string]Variant{"bn": {Title: "b"}, "bn-IN": {Title: "i"}}}
	for _, loc := range []string{"bn-BD", "bn-IN", "bn", "en-US", "", "x"} {
		k := c.MessageKey(loc)
		a, b := c.For(loc), c.For(k)
		if a.Title != b.Title || a.Body != b.Body || a.ImageURL != b.ImageURL {
			t.Errorf("MessageKey(%q) = %q, but For gives different messages", loc, k)
		}
	}
	if c.MessageKey("bn-BD") != "bn" || c.MessageKey("bn-IN") != "bn-IN" || c.MessageKey("fr") != "" {
		t.Fatal("unexpected keys")
	}
}

func TestDecodeDeliveryRefusesBadJobs(t *testing.T) {
	ok := DeliveryJob{NotificationID: uuid.New(), EnvID: uuid.New(), CreatedAt: time.Now(), Provider: "fcm",
		Devices: []DeliveryDevice{{ID: uuid.New(), Message: ""}}}
	b, _ := json.Marshal(ok)
	if _, err := DecodeDelivery(b); err != nil {
		t.Fatal(err)
	}
	for name, mut := range map[string]func(*DeliveryJob){
		"unknown provider": func(j *DeliveryJob) { j.Provider = "sms" },
		"no devices":       func(j *DeliveryJob) { j.Devices = nil },
		"too many devices": func(j *DeliveryJob) { j.Devices = make([]DeliveryDevice, MaxDevicesPerDelivery+1) },
		"too many fallbacks": func(j *DeliveryJob) {
			j.Devices[0].Fallback = make([]Identity, MaxFallback+1)
			for i := range j.Devices[0].Fallback {
				j.Devices[0].Fallback[i] = Identity{ID: uuid.New(), Provider: "fcm"}
			}
		},
		"unknown fallback provider": func(j *DeliveryJob) { j.Devices[0].Fallback = []Identity{{ID: uuid.New(), Provider: "sms"}} },
	} {
		j := ok
		j.Devices = slices.Clone(ok.Devices)
		mut(&j)
		b, _ := json.Marshal(j)
		if _, err := DecodeDelivery(b); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
}

// Keys follow contents: the same devices in any order share a key, and a chunk whose
// devices differ gets a new one even at the same position.
func TestDeliveryKeyFollowsContents(t *testing.T) {
	a, b, c := uuid.New(), uuid.New(), uuid.New()
	j := func(ids ...uuid.UUID) DeliveryJob {
		out := DeliveryJob{NotificationID: uuid.Nil, Seq: 1, Chunk: 0, Provider: "fcm"}
		for _, id := range ids {
			out.Devices = append(out.Devices, DeliveryDevice{ID: id})
		}
		return out
	}
	if deliveryKey(j(a, b)) != deliveryKey(j(b, a)) {
		t.Fatal("the same devices in another order got another key")
	}
	if deliveryKey(j(a, b)) == deliveryKey(j(a, c)) {
		t.Fatal("different devices at the same position share a key")
	}
	retry := j(a, b)
	retry.Attempt = 1
	if deliveryKey(retry) == deliveryKey(j(a, b)) {
		t.Fatal("a retry of every device shares its job's key, so it would be dropped as a duplicate")
	}
}
