package api_test

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/google/uuid"

	"github.com/rezify-labs/rezify/internal/store/db"
	"github.com/rezify-labs/rezify/internal/store/storetest"
)

// The overview counts what an environment has, and adds up delivery outcomes from the
// buckets InsertDeliveries writes, including from concurrent jobs.
func TestOverview(t *testing.T) {
	f := setup(t)
	app := f.appOf(t, f.dev)
	_, viewerEmail := f.newMember(t, false, map[uuid.UUID]string{app: "viewer"})
	viewer := f.mustLogin(t, viewerEmail)

	record := func(statuses ...string) {
		p := db.InsertDeliveriesParams{EnvID: f.dev, NotificationID: uuid.Must(uuid.NewV7()), Batch: 1, Provider: "fcm"}
		for _, s := range statuses {
			p.Ids = append(p.Ids, uuid.Must(uuid.NewV7()))
			p.SubscriberIds = append(p.SubscriberIds, uuid.Must(uuid.NewV7()))
			p.DeviceIds = append(p.DeviceIds, uuid.Must(uuid.NewV7()))
			p.Statuses = append(p.Statuses, s)
			class := ""
			if s == "failed" {
				class = "credential"
			}
			p.ErrorClasses = append(p.ErrorClasses, class)
			p.ProviderMessageIds = append(p.ProviderMessageIds, "")
			p.Attempts = append(p.Attempts, 1)
		}
		if err := f.st.InEnv(context.Background(), f.dev, func(q *db.Queries) error { return q.InsertDeliveries(context.Background(), p) }); err != nil {
			t.Error(err)
		}
	}
	var wg sync.WaitGroup
	for range 20 {
		wg.Add(1)
		go func() { defer wg.Done(); record("sent", "sent", "invalid", "failed") }()
	}
	wg.Wait()

	r := dcall(t, http.MethodGet, f.url+"/v1/dashboard/environments/"+f.dev.String()+"/overview", viewer, "")
	if r.status != http.StatusOK {
		t.Fatalf("overview: %d %s", r.status, r.body)
	}
	var o struct {
		Series []struct {
			Sent, Invalid, Failed string
		}
		Problems []struct {
			Provider, Status, ErrorClass, Count string
		}
	}
	_ = json.Unmarshal([]byte(r.body), &o)
	sum := map[string]int{}
	for _, p := range o.Series {
		for k, v := range map[string]string{"sent": p.Sent, "invalid": p.Invalid, "failed": p.Failed} {
			var n int
			_ = json.Unmarshal([]byte(v), &n)
			sum[k] += n
		}
	}
	if len(o.Series) < 24 || sum["sent"] != 40 || sum["invalid"] != 20 || sum["failed"] != 20 {
		t.Fatalf("series: %d points, %v (%s)", len(o.Series), sum, r.body)
	}
	if !strings.Contains(r.body, `"errorClass":"credential"`) || !strings.Contains(r.body, `"readiness"`) || !strings.Contains(r.body, `"health"`) {
		t.Fatalf("problems or sections: %s", r.body)
	}
	if r := dcall(t, http.MethodGet, f.url+"/v1/dashboard/environments/"+f.dev.String()+"/overview?range=7d", viewer, ""); r.status != http.StatusOK || strings.Count(r.body, `"at"`) < 7 {
		t.Fatalf("7d: %d %s", r.status, r.body)
	}
	if r := dcall(t, http.MethodGet, f.url+"/v1/dashboard/environments/"+f.dev.String()+"/overview?range=1y", viewer, ""); r.status != http.StatusBadRequest {
		t.Fatalf("a bad range: %d", r.status)
	}
	// A role on this app shows nothing of another environment's app.
	other, _ := storetest.NewEnvs(t, f.st)
	if r := dcall(t, http.MethodGet, f.url+"/v1/dashboard/environments/"+other.String()+"/overview", viewer, ""); r.status != http.StatusForbidden {
		t.Fatalf("another app: %d", r.status)
	}
}
