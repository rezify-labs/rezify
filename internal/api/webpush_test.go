package api_test

import (
	"context"
	"crypto/ecdh"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/rezify-labs/rezify/internal/api"
	"github.com/rezify-labs/rezify/internal/auth"
	"github.com/rezify-labs/rezify/internal/provider/webpush"
	"github.com/rezify-labs/rezify/internal/store/db"
	"github.com/rezify-labs/rezify/internal/store/storetest"
)

// pushSubscription is a browser's subscription: padded and with its fields in the
// order a browser's toJSON() might give them, so it is not already in normal form.
func pushSubscription(t *testing.T, endpoint string) string {
	t.Helper()
	k, _ := ecdh.P256().GenerateKey(rand.Reader)
	auth := make([]byte, 16)
	_, _ = rand.Read(auth)
	return `{"expirationTime":null,"keys":{"auth":"` + base64.URLEncoding.EncodeToString(auth) + `","p256dh":"` +
		base64.URLEncoding.EncodeToString(k.PublicKey().Bytes()) + `"},"endpoint":"` + endpoint + `"}`
}

func deviceBody(t *testing.T, fields map[string]string) string {
	t.Helper()
	b, _ := json.Marshal(fields)
	return string(b)
}

func activeDevices(t *testing.T, f fixture, env uuid.UUID, ext string) int {
	t.Helper()
	ctx := context.Background()
	var rows int
	if err := f.st.InEnv(ctx, env, func(q *db.Queries) error {
		s, err := q.GetSubscriberByExternalID(ctx, db.GetSubscriberByExternalIDParams{EnvID: env, ExternalID: ext})
		if err != nil {
			return err
		}
		d, err := q.ListActiveDevicesForSubscribers(ctx, db.ListActiveDevicesForSubscribersParams{EnvID: env, SubscriberIds: []uuid.UUID{s.ID}})
		rows = len(d)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return rows
}

func TestWebPushSubscriptionsAreCheckedAndNormalized(t *testing.T) {
	f := setup(t)
	k := f.key(t, f.dev, auth.ScopeSubscribersWrite)
	devices := f.url + "/v1/environments/" + f.dev.String() + "/devices"
	sub := pushSubscription(t, "https://fcm.googleapis.com/fcm/send/abc")
	register := func(token string) (int, string) {
		return call(t, http.MethodPost, devices, k, deviceBody(t, map[string]string{
			"subscriberExternalId": "web", "platform": "PLATFORM_WEB", "provider": "PROVIDER_WEBPUSH", "token": token,
		}))
	}
	if code, body := register(sub); code != 200 {
		t.Fatalf("register: %d %s", code, body)
	}
	normal, _ := webpush.Normalize(sub)
	var again map[string]any
	_ = json.Unmarshal([]byte(sub), &again)
	reordered, _ := json.Marshal(again) // the same subscription, keys sorted, expirationTime kept
	if code, body := register(string(reordered)); code != 200 {
		t.Fatalf("register again: %d %s", code, body)
	}
	if d := activeDevices(t, f, f.dev, "web"); d != 1 {
		t.Fatalf("one subscription in two forms made %d devices, want 1", d)
	}
	ctx := context.Background()
	if err := f.st.InEnv(ctx, f.dev, func(q *db.Queries) error {
		_, err := q.GetDeviceByToken(ctx, db.GetDeviceByTokenParams{EnvID: f.dev, Provider: "webpush", Token: normal})
		return err
	}); err != nil {
		t.Fatal("the subscription is not stored in its normal form")
	}

	p256dh := strings.Split(strings.Split(sub, `"p256dh":"`)[1], `"`)[0]
	for name, token := range map[string]string{
		"not a subscription": "tok-1",
		"http endpoint":      pushSubscription(t, "http://fcm.googleapis.com/fcm/send/abc"),
		"unknown host":       pushSubscription(t, "https://push.example.com/abc"),
		"cloud metadata":     pushSubscription(t, "https://169.254.169.254/latest/meta-data"),
		"lookalike host":     pushSubscription(t, "https://fcm.googleapis.com.example.com/abc"),
		"short auth":         `{"endpoint":"https://fcm.googleapis.com/x","keys":{"p256dh":"` + p256dh + `","auth":"AAAA"}}`,
	} {
		if code, body := register(token); code != 400 || strings.Contains(body, "googleapis") || strings.Contains(body, "example.com") {
			t.Errorf("%s: %d %s, want 400 that does not echo the endpoint", name, code, body)
		}
	}

	code, body := call(t, http.MethodPost, devices+":deactivate", k, deviceBody(t, map[string]string{"provider": "PROVIDER_WEBPUSH", "token": string(reordered)}))
	if code != 200 || !strings.Contains(body, `"deactivated":true`) {
		t.Fatalf("deactivate with the subscription in another form: %d %s", code, body)
	}
}

func TestClientWebPushSubscriptionsAreChecked(t *testing.T) {
	f := clientSetup(t, api.Options{})
	pk := storetest.PublicKey(t, f.st, f.dev)
	reg := func(token string) int {
		code, _, _ := clientCall(t, f, "/v1/client/devices", pk, nil, deviceBody(t, map[string]string{
			"platform": "PLATFORM_WEB", "provider": "PROVIDER_WEBPUSH", "token": token,
		}))
		return code
	}
	if code := reg(pushSubscription(t, "https://169.254.169.254/latest/meta-data")); code != 400 {
		t.Fatalf("a browser naming the cloud metadata address: %d, want 400", code)
	}
	sub := pushSubscription(t, "https://updates.push.services.mozilla.com/wpush/v2/abc")
	if code := reg(sub); code != 200 {
		t.Fatalf("register: %d", code)
	}
	normal, _ := webpush.Normalize(sub)
	ctx := context.Background()
	if err := f.st.InEnv(ctx, f.dev, func(q *db.Queries) error {
		_, err := q.GetDeviceByToken(ctx, db.GetDeviceByTokenParams{EnvID: f.dev, Provider: "webpush", Token: normal})
		return err
	}); err != nil {
		t.Fatal("the subscription is not stored in its normal form")
	}
	code, _, _ := clientCall(t, f, "/v1/client/devices:deactivate", pk, nil, deviceBody(t, map[string]string{"provider": "PROVIDER_WEBPUSH", "token": sub}))
	if code != 200 {
		t.Fatalf("deactivate: %d", code)
	}
	if err := f.st.InEnv(ctx, f.dev, func(q *db.Queries) error {
		d, err := q.GetDeviceByToken(ctx, db.GetDeviceByTokenParams{EnvID: f.dev, Provider: "webpush", Token: normal})
		if err == nil && d.Active {
			t.Error("the padded form did not deactivate the stored subscription")
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
}
