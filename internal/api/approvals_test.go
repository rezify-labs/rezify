package api_test

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/rezify-labs/rezify/internal/api"
	"github.com/rezify-labs/rezify/internal/auth"
	"github.com/rezify-labs/rezify/internal/store/storetest"
)

// A member's send to production waits for another member; development sends and API
// keys are not held.
func TestProductionSendsNeedASecondMember(t *testing.T) {
	f := setupWith(t, api.Options{Queue: webhookQueue})
	app := f.appOf(t, f.prod)
	member := func(role string) session {
		_, email := f.newMember(t, false, map[uuid.UUID]string{app: role})
		return f.mustLogin(t, email)
	}
	alice, bob, viewer := member("editor"), member("editor"), member("viewer")
	notif := func(env uuid.UUID) string { return f.url + "/v1/environments/" + env.String() + "/notifications" }
	body := `{"audience":{"subscribers":{"externalIds":["u1"]}},"content":{"title":"Big sale"}}`

	statusOf := func(raw string) (string, string) {
		var r struct{ Notification struct{ ID, Status string } }
		_ = json.Unmarshal([]byte(raw), &r)
		return r.Notification.ID, r.Notification.Status
	}
	// Development: sent at once.
	if r := dcall(t, http.MethodPost, notif(f.dev), alice, body); r.status != http.StatusOK || strings.Contains(r.body, "PENDING") {
		t.Fatalf("a development send: %d %s", r.status, r.body)
	}
	// An API key in production: not held either.
	key := f.key(t, f.prod, auth.ScopeSend)
	if code, _, raw := send(t, fixture{url: f.url, dev: f.prod, prod: f.prod, st: f.st}, key, body); code != http.StatusOK || strings.Contains(raw, "PENDING") {
		t.Fatalf("a key's production send: %d %s", code, raw)
	}
	// A member in production: held.
	r := dcall(t, http.MethodPost, notif(f.prod), alice, body)
	id, status := statusOf(r.body)
	if r.status != http.StatusOK || status != "NOTIFICATION_STATUS_PENDING_APPROVAL" {
		t.Fatalf("a member's production send: %d %s", r.status, r.body)
	}
	rpc := func(s session, method, payload string) reply {
		return dcall(t, http.MethodPost, f.url+"/rezify.v1.NotificationService/"+method, s, payload)
	}
	ref := `{"environmentId":"` + f.prod.String() + `","id":"` + id + `"}`
	if r := rpc(bob, "ListPendingApprovals", `{"environmentId":"`+f.prod.String()+`"}`); r.status != http.StatusOK || !strings.Contains(r.body, id) || !strings.Contains(r.body, "Big sale") {
		t.Fatalf("pending list: %d %s", r.status, r.body)
	}
	if r := rpc(alice, "ApproveNotification", ref); r.status != http.StatusForbidden {
		t.Fatalf("approving one's own send: %d %s", r.status, r.body)
	}
	if r := rpc(viewer, "ApproveNotification", ref); r.status != http.StatusForbidden {
		t.Fatalf("a viewer approving: %d %s", r.status, r.body)
	}
	key2 := f.key(t, f.prod, auth.ScopeSend)
	if code, _ := call(t, http.MethodPost, f.url+"/rezify.v1.NotificationService/ApproveNotification", key2, ref); code != http.StatusForbidden && code != http.StatusNotFound {
		t.Fatalf("an API key approving: %d", code)
	}
	if r := rpc(bob, "ApproveNotification", ref); r.status != http.StatusOK || !strings.Contains(r.body, "NOTIFICATION_STATUS_PLANNED") {
		t.Fatalf("approval: %d %s", r.status, r.body)
	}
	if r := rpc(bob, "ApproveNotification", ref); r.status != http.StatusBadRequest {
		t.Fatalf("approving twice: %d %s", r.status, r.body)
	}
	// Approved, a list send is stored as a direct one would be (planned, batch 1).
	var seq int32
	var plannedAt *time.Time
	conn, err := pgx.Connect(context.Background(), storetest.URL(t))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(context.Background()) //nolint:errcheck // test cleanup
	if err := pgx.BeginFunc(context.Background(), conn, func(tx pgx.Tx) error {
		if _, err := tx.Exec(context.Background(), "SELECT set_config('rezify.env_id', $1, true)", f.prod.String()); err != nil {
			return err
		}
		return tx.QueryRow(context.Background(), `SELECT plan_seq, planned_at FROM notifications WHERE id = $1`, id).Scan(&seq, &plannedAt)
	}); err != nil || seq != 1 || plannedAt == nil {
		t.Fatalf("approved list send: plan_seq %d, planned_at %v (%v)", seq, plannedAt, err)
	}

	// Rejection: the send never goes out.
	r = dcall(t, http.MethodPost, notif(f.prod), alice, body)
	id2, _ := statusOf(r.body)
	ref2 := `{"environmentId":"` + f.prod.String() + `","id":"` + id2 + `"}`
	if r := rpc(bob, "RejectNotification", ref2); r.status != http.StatusOK || !strings.Contains(r.body, "NOTIFICATION_STATUS_REJECTED") {
		t.Fatalf("rejection: %d %s", r.status, r.body)
	}
	if r := rpc(bob, "ApproveNotification", ref2); r.status != http.StatusBadRequest {
		t.Fatalf("approving a rejected send: %d %s", r.status, r.body)
	}
	if r := rpc(bob, "ListPendingApprovals", `{"environmentId":"`+f.prod.String()+`"}`); strings.Contains(r.body, id) || strings.Contains(r.body, id2) {
		t.Fatalf("decided sends still pending: %s", r.body)
	}
	// Unknown ids and other environments: 404, never echoing the id.
	if r := rpc(bob, "ApproveNotification", `{"environmentId":"`+f.prod.String()+`","id":"`+uuid.Must(uuid.NewV7()).String()+`"}`); r.status != http.StatusNotFound {
		t.Fatalf("an unknown id: %d %s", r.status, r.body)
	}
}
