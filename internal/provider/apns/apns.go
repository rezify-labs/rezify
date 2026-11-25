// Package apns sends through Apple's provider API over HTTP/2 with token-based
// authentication: a JWT signed (ES256) with the team's .p8 key, refreshed every 40
// minutes (Apple refuses one refreshed more often than every 20).
//
// Only 410 Unregistered marks a token gone. BadDeviceToken is also what Apple answers
// when a credential's sandbox setting does not match the app's build, for every device
// at once, so it is a bad request: treating it as a gone token would deactivate them
// all. DeviceTokenNotForTopic (a wrong bundle id) is a credential error for the same
// reason.
package apns

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"io"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/rezify-labs/rezify/internal/pipeline"
	"github.com/rezify-labs/rezify/internal/provider"
)

// Endpoints.
const (
	Production = "https://api.push.apple.com"
	Sandbox    = "https://api.sandbox.push.apple.com"
)

// tokenLife is how long a provider token is reused. Apple accepts one for an hour and
// refuses refreshes less than 20 minutes apart.
const tokenLife = 40 * time.Minute

// Options configures the sender; tests point it at the fake APNs.
type Options struct {
	Endpoint string // overrides the production or sandbox endpoint the credential picks
	// Transport is cloned for each sender (nil: http.DefaultTransport). Each credential
	// gets its own connections: Apple refuses tokens from several keys or teams on one
	// HTTP/2 connection, which a shared pool would mix.
	Transport *http.Transport
	Client    *http.Client // tests only: one client shared by every sender
	Now       func() time.Time
}

// refusedFor is how long a credential Apple refused fails sends without asking again, so
// a broadcast through a revoked key does not send a million refused requests.
const refusedFor = time.Minute

// client builds a sender's own HTTP client: its own connection pool, HTTP/2 over TLS,
// and pings that find a half-open connection instead of waiting out each request.
func client(base *http.Transport) *http.Client {
	if base == nil {
		base = http.DefaultTransport.(*http.Transport) //nolint:forcetypeassert // the standard library's
	}
	t := base.Clone()
	t.ForceAttemptHTTP2 = true
	t.HTTP2 = &http.HTTP2Config{SendPingTimeout: 30 * time.Second, PingTimeout: 10 * time.Second}
	return &http.Client{Transport: t, Timeout: 10 * time.Second}
}

// Credential is an APNs token-auth key and the app it sends for.
type Credential struct {
	KeyID      string `json:"key_id"`
	TeamID     string `json:"team_id"`
	BundleID   string `json:"bundle_id"`
	PrivateKey string `json:"private_key"` // the .p8 file's contents
	Sandbox    bool   `json:"sandbox"`     // development builds; TestFlight and the App Store use production
}

var (
	appleIDRE = regexp.MustCompile(`^[A-Z0-9]{10}$`)
	bundleRE  = regexp.MustCompile(`^[A-Za-z0-9-]+(\.[A-Za-z0-9-]+)+$`)
)

// Parse checks a credential file and returns it with its key.
func Parse(b []byte) (Credential, *ecdsa.PrivateKey, error) {
	var c Credential
	if err := json.Unmarshal(b, &c); err != nil {
		return c, nil, errors.New("apns: the credential is not JSON with key_id, team_id, bundle_id and private_key")
	}
	if !appleIDRE.MatchString(c.KeyID) || !appleIDRE.MatchString(c.TeamID) || !bundleRE.MatchString(c.BundleID) || len(c.BundleID) > 155 {
		return c, nil, errors.New("apns: key_id and team_id must be Apple's 10-character ids, and bundle_id a bundle identifier such as com.example.app")
	}
	block, _ := pem.Decode([]byte(c.PrivateKey))
	if block == nil {
		return c, nil, errors.New("apns: private_key is not the .p8 file's PEM contents")
	}
	k, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	if err != nil {
		return c, nil, errors.New("apns: private_key cannot be read")
	}
	key, ok := k.(*ecdsa.PrivateKey)
	if !ok || key.Curve.Params().Name != "P-256" {
		return c, nil, errors.New("apns: private_key is not an APNs (P-256) key")
	}
	return c, key, nil
}

// Fingerprint names a credential for people without revealing it.
func Fingerprint(c Credential) string {
	env := "production"
	if c.Sandbox {
		env = "sandbox"
	}
	return "key " + c.KeyID + ", team " + c.TeamID + ", " + c.BundleID + " (" + env + ")"
}

// New returns a factory for APNs senders.
func New(o Options) provider.Factory {
	if o.Now == nil {
		o.Now = time.Now
	}
	return func(credential []byte) (provider.Sender, error) {
		c, key, err := Parse(credential)
		if err != nil {
			return nil, err
		}
		endpoint := o.Endpoint
		if endpoint == "" {
			endpoint = Production
			if c.Sandbox {
				endpoint = Sandbox
			}
		}
		hc := o.Client
		if hc == nil {
			hc = client(o.Transport)
		}
		return &sender{o: o, c: c, key: key, endpoint: endpoint, http: hc}, nil
	}
}

type sender struct {
	o        Options
	c        Credential
	key      *ecdsa.PrivateKey
	endpoint string
	http     *http.Client

	mu      sync.Mutex
	token   string
	minted  time.Time
	refused time.Time
}

func b64(b []byte) string { return base64.RawURLEncoding.EncodeToString(b) }

// providerToken returns the current JWT, signing a new one when it is tokenLife old.
// Signing is local and fast, so it is done under the lock.
func (s *sender) providerToken() (string, time.Time, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.o.Now()
	if s.token != "" && now.Sub(s.minted) < tokenLife {
		return s.token, s.minted, nil
	}
	h, _ := json.Marshal(map[string]string{"alg": "ES256", "kid": s.c.KeyID})
	c, _ := json.Marshal(map[string]any{"iss": s.c.TeamID, "iat": now.Unix()})
	unsigned := b64(h) + "." + b64(c)
	sum := sha256.Sum256([]byte(unsigned))
	r, sig, err := ecdsa.Sign(rand.Reader, s.key, sum[:])
	if err != nil {
		return "", time.Time{}, err
	}
	raw := make([]byte, 64) // JWS wants r || s, each 32 bytes, not ASN.1
	r.FillBytes(raw[:32])
	sig.FillBytes(raw[32:])
	s.token, s.minted = unsigned+"."+b64(raw), now
	return s.token, s.minted, nil
}

// forget drops a token Apple said has expired, unless a newer one replaced it.
func (s *sender) forget(token string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.token == token {
		s.token = ""
	}
}

// payload builds the notification: the alert in aps, custom data at the top level (the
// API refuses an "aps" or "rezify" data key), and the image under rezify for the app's
// notification service extension.
func payload(m pipeline.Message) []byte {
	alert := map[string]string{}
	if m.Title != "" {
		alert["title"] = m.Title
	}
	if m.Body != "" {
		alert["body"] = m.Body
	}
	aps := map[string]any{"alert": alert, "sound": "default"}
	body := map[string]any{}
	for k, v := range m.Data {
		body[k] = v
	}
	if m.ImageURL != "" {
		aps["mutable-content"] = 1
		body["rezify"] = map[string]string{"image": m.ImageURL}
	}
	body["aps"] = aps
	b, _ := json.Marshal(body)
	return b
}

func validToken(t string) bool {
	_, err := hex.DecodeString(t)
	return err == nil && len(t) >= 64 && len(t) <= 200
}

func (s *sender) wasRefused() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.o.Now().Sub(s.refused) < refusedFor
}

func (s *sender) refuse() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.refused = s.o.Now()
}

// Send implements provider.Sender.
func (s *sender) Send(ctx context.Context, t provider.Target, m pipeline.Message) provider.Result {
	if !validToken(t.Token) {
		// Checked here, before Apple: a token that is not hex can never work, whatever
		// the configuration, so the device is gone.
		return provider.Result{Class: provider.Invalid, Detail: "the device token is not an APNs token"}
	}
	if s.wasRefused() {
		return provider.Result{Class: provider.Credential, Detail: "Apple refused this credential within the last minute"}
	}
	jwt, minted, err := s.providerToken()
	if err != nil {
		return provider.Result{Class: provider.Credential, Detail: "the key cannot sign"}
	}
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, s.endpoint+"/3/device/"+t.Token, bytes.NewReader(payload(m)))
	req.Header.Set("authorization", "bearer "+jwt)
	req.Header.Set("apns-topic", s.c.BundleID)
	req.Header.Set("apns-push-type", "alert")
	if t.Transactional {
		req.Header.Set("apns-priority", "10")
	} else {
		req.Header.Set("apns-priority", "5")
	}
	if t.CollapseID != "" && len(t.CollapseID) <= 64 {
		req.Header.Set("apns-collapse-id", t.CollapseID)
	}
	resp, err := s.http.Do(req)
	if err != nil {
		return provider.Result{Class: provider.Retryable, Detail: "request failed"}
	}
	defer func() { _ = resp.Body.Close() }()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 16<<10))
	if resp.StatusCode == http.StatusOK {
		return provider.Result{Class: provider.Sent, MessageID: resp.Header.Get("apns-id")}
	}
	var e struct {
		Reason string `json:"reason"`
	}
	_ = json.Unmarshal(raw, &e)
	detail := strconv.Itoa(resp.StatusCode) + " " + e.Reason
	switch {
	case resp.StatusCode == http.StatusGone || e.Reason == "Unregistered":
		return provider.Result{Class: provider.Invalid, Detail: detail}
	case e.Reason == "ExpiredProviderToken":
		s.forget(jwt)
		if s.o.Now().Sub(minted) < time.Minute { // a fresh token refused as expired: the clock or key is wrong
			return provider.Result{Class: provider.Credential, Detail: detail}
		}
		return provider.Result{Class: provider.Retryable, Detail: detail}
	case resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500 || e.Reason == "IdleTimeout":
		return provider.Result{Class: provider.Retryable, RetryAfter: retryAfter(resp.Header.Get("Retry-After")), Detail: detail}
	case resp.StatusCode == http.StatusForbidden:
		s.refuse() // the key, team or certificate: every send through it would be refused
		return provider.Result{Class: provider.Credential, Detail: detail}
	case e.Reason == "DeviceTokenNotForTopic" || e.Reason == "TopicDisallowed" || e.Reason == "BadTopic" || e.Reason == "MissingTopic":
		return provider.Result{Class: provider.Credential, Detail: detail}
	default: // BadDeviceToken included: see the package comment
		return provider.Result{Class: provider.BadRequest, Detail: detail}
	}
}

func retryAfter(v string) time.Duration {
	n, err := strconv.Atoi(strings.TrimSpace(v))
	if err != nil || n <= 0 {
		return 0
	}
	return min(time.Duration(n)*time.Second, time.Hour)
}
