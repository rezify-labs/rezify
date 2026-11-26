package fakeproviders

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"net/http"
)

// The accounts NewAll's fakes accept, for load runs and rezify-fakes.
const (
	LoadProject = "rezify-load"        // FCM project
	LoadAppID   = "10001"              // HMS, vivo and Honor app id, and HMS and Honor client id
	LoadKey     = "rezify-load"        // OPPO and vivo app key
	LoadSecret  = "rezify-load-secret" // every secret
	LoadPackage = "com.rezify.load"    // Xiaomi package
)

// All is every HTTP fake on one handler: FCM, HMS, Xiaomi, OPPO, vivo and Honor. Their
// paths do not overlap. APNs and Web Push need TLS and run on their own.
type All struct {
	FCM    *FCM
	HMS    *HMS
	Xiaomi *Xiaomi
	OPPO   *OPPO
	Vivo   *Vivo
	Honor  *Honor
}

// NewAll returns the fakes, all behaving as b.
func NewAll(b Behavior) *All {
	return &All{
		FCM:    NewFCM(LoadProject, b),
		HMS:    NewHMS(LoadAppID, LoadAppID, LoadSecret, b),
		Xiaomi: NewXiaomi(LoadSecret, LoadPackage, b),
		OPPO:   NewOPPO(LoadKey, LoadSecret, b),
		Vivo:   NewVivo(LoadAppID, LoadKey, LoadSecret, b),
		Honor:  NewHonor(LoadAppID, LoadAppID, LoadSecret, b),
	}
}

// Handler routes each provider's paths to its fake.
func (a *All) Handler() http.Handler {
	mux := http.NewServeMux()
	fcm, hms, honor := a.FCM.Handler(), a.HMS.Handler(), a.Honor.Handler()
	mux.Handle("/token", fcm)
	mux.Handle("/v1/projects/", fcm)
	mux.Handle("/oauth2/", hms)
	mux.Handle("/v1/", hms) // /v1/{app}/messages:send; FCM's longer prefix wins for its own
	mux.Handle("/v3/message/", a.Xiaomi.Handler())
	mux.Handle("/server/v1/", a.OPPO.Handler())
	mux.Handle("/message/", a.Vivo.Handler())
	mux.Handle("/auth/token", honor)
	mux.Handle("/api/v1/", honor)
	return mux
}

// Accepted is the number of messages every fake accepted.
func (a *All) Accepted() int64 {
	return a.FCM.Stats().Accepted.Load() + a.HMS.Stats().Accepted.Load() + a.Xiaomi.Stats().Accepted.Load() +
		a.OPPO.Stats().Accepted.Load() + a.Vivo.Stats().Accepted.Load() + a.Honor.Stats().Accepted.Load()
}

// LoadCredentials returns a credential file each fake in NewAll accepts, by provider.
// The FCM service account has a fresh RSA key; the fake does not check the JWT.
func LoadCredentials() (map[string][]byte, error) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		return nil, err
	}
	der, _ := x509.MarshalPKCS8PrivateKey(key)
	enc := func(v any) []byte { b, _ := json.Marshal(v); return b }
	return map[string][]byte{
		"fcm": enc(map[string]string{
			"type": "service_account", "project_id": LoadProject, "private_key_id": "load",
			"private_key":  string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})),
			"client_email": "load@" + LoadProject + ".iam.gserviceaccount.com",
		}),
		"hms":    enc(map[string]string{"app_id": LoadAppID, "client_id": LoadAppID, "client_secret": LoadSecret}),
		"xiaomi": enc(map[string]string{"app_secret": LoadSecret, "package_name": LoadPackage, "region": "global"}),
		"oppo":   enc(map[string]string{"app_key": LoadKey, "master_secret": LoadSecret, "region": "global", "channel_id": "load"}),
		"vivo":   enc(map[string]string{"app_id": LoadAppID, "app_key": LoadKey, "app_secret": LoadSecret}),
		"honor":  enc(map[string]string{"app_id": LoadAppID, "client_id": LoadAppID, "client_secret": LoadSecret}),
	}, nil
}
