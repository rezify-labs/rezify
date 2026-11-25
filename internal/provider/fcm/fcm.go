// Package fcm sends through Firebase Cloud Messaging's HTTP v1 API, authenticating with
// a service account (OAuth 2.0 JWT bearer grant, signed here with the standard library).
//
// The service account file's own token_uri is ignored: tokens always come from the
// configured token URL (Google's), so an uploaded file cannot point Rezify's servers at
// another host.
package fcm

import (
	"bytes"
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/sync/singleflight"

	"github.com/rezify-labs/rezify/internal/pipeline"
	"github.com/rezify-labs/rezify/internal/provider"
)

// Defaults for Options.
const (
	DefaultEndpoint = "https://fcm.googleapis.com"
	DefaultTokenURL = "https://oauth2.googleapis.com/token" //nolint:gosec // a URL, not a credential
	scope           = "https://www.googleapis.com/auth/firebase.messaging"
)

// Options configures the sender; tests point it at the fake FCM.
type Options struct {
	Endpoint string
	TokenURL string
	Client   *http.Client
	Now      func() time.Time
}

// Credential is the parts of a service account file that are used.
type Credential struct {
	Type         string `json:"type"`
	ProjectID    string `json:"project_id"`
	PrivateKeyID string `json:"private_key_id"`
	PrivateKey   string `json:"private_key"`
	ClientEmail  string `json:"client_email"`
}

var projectRE = regexp.MustCompile(`^[a-z][a-z0-9-]{4,61}[a-z0-9]$`)

// Parse checks a service account file and returns it with its key.
func Parse(b []byte) (Credential, *rsa.PrivateKey, error) {
	var c Credential
	if err := json.Unmarshal(b, &c); err != nil {
		return c, nil, errors.New("fcm: the credential is not a service account JSON file")
	}
	if c.Type != "service_account" || !projectRE.MatchString(c.ProjectID) || !strings.Contains(c.ClientEmail, "@") {
		return c, nil, errors.New("fcm: the credential needs type service_account, a project_id and a client_email")
	}
	block, _ := pem.Decode([]byte(c.PrivateKey))
	if block == nil {
		return c, nil, errors.New("fcm: the credential's private_key is not PEM")
	}
	k, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	if err != nil {
		return c, nil, errors.New("fcm: the credential's private_key cannot be read")
	}
	key, ok := k.(*rsa.PrivateKey)
	if !ok {
		return c, nil, errors.New("fcm: the credential's private_key is not RSA")
	}
	return c, key, nil
}

// Fingerprint names a credential for people without revealing it: project and account.
func Fingerprint(c Credential) string { return "project " + c.ProjectID + ", " + c.ClientEmail }

// New returns a factory for FCM senders.
func New(o Options) provider.Factory {
	if o.Endpoint == "" {
		o.Endpoint = DefaultEndpoint
	}
	if o.TokenURL == "" {
		o.TokenURL = DefaultTokenURL
	}
	if o.Client == nil {
		o.Client = &http.Client{Timeout: 10 * time.Second}
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	return func(credential []byte) (provider.Sender, error) {
		c, key, err := Parse(credential)
		if err != nil {
			return nil, err
		}
		return &sender{o: o, c: c, key: key}, nil
	}
}

type sender struct {
	o   Options
	c   Credential
	key *rsa.PrivateKey

	fetch   singleflight.Group // one token request at a time, which callers wait on with their own ctx
	mu      sync.Mutex
	token   string
	expires time.Time
	minted  time.Time
	refused time.Time // when the token endpoint last refused the account: fail fast for a minute
}

// refusedFor is how long a refused service account fails sends without asking again, so
// a broadcast through a disabled account does not send one token request per device.
const refusedFor = time.Minute

func b64(b []byte) string { return base64.RawURLEncoding.EncodeToString(b) }

// assertion is the signed JWT exchanged for an access token.
func (s *sender) assertion(now time.Time) (string, error) {
	h, _ := json.Marshal(map[string]string{"alg": "RS256", "typ": "JWT", "kid": s.c.PrivateKeyID})
	c, _ := json.Marshal(map[string]any{
		"iss": s.c.ClientEmail, "scope": scope, "aud": s.o.TokenURL,
		"iat": now.Unix(), "exp": now.Add(time.Hour).Unix(),
	})
	unsigned := b64(h) + "." + b64(c)
	sum := sha256.Sum256([]byte(unsigned))
	sig, err := rsa.SignPKCS1v15(rand.Reader, s.key, crypto.SHA256, sum[:])
	if err != nil {
		return "", err
	}
	return unsigned + "." + b64(sig), nil
}

// errCredential means the token endpoint refused the service account itself.
var errCredential = errors.New("fcm: the service account was refused")

type minted struct {
	token string
	at    time.Time
}

// accessToken returns a cached token, minting one a minute before the old one expires.
// Minting happens once for all callers, outside the lock, and each caller stops waiting
// when its own ctx ends.
func (s *sender) accessToken(ctx context.Context) (string, time.Time, error) {
	s.mu.Lock()
	now := s.o.Now()
	if now.Sub(s.refused) < refusedFor {
		s.mu.Unlock()
		return "", time.Time{}, errCredential
	}
	if s.token != "" && now.Before(s.expires.Add(-time.Minute)) {
		tok, at := s.token, s.minted
		s.mu.Unlock()
		return tok, at, nil
	}
	s.mu.Unlock()
	ch := s.fetch.DoChan("token", func() (any, error) {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
		defer cancel()
		tok, at, err := s.mint(ctx)
		s.mu.Lock()
		defer s.mu.Unlock()
		if errors.Is(err, errCredential) {
			s.refused = s.o.Now()
		}
		if err != nil {
			return nil, err
		}
		s.token, s.minted, s.expires = tok.token, at, tok.at
		return minted{token: tok.token, at: at}, nil
	})
	select {
	case <-ctx.Done():
		return "", time.Time{}, ctx.Err()
	case r := <-ch:
		if r.Err != nil {
			return "", time.Time{}, r.Err
		}
		m := r.Val.(minted) //nolint:forcetypeassert // the flight returns only minted
		return m.token, m.at, nil
	}
}

// mint asks the token endpoint for a new access token; it returns the token with its
// expiry and the time it was minted.
func (s *sender) mint(ctx context.Context) (minted, time.Time, error) {
	now := s.o.Now()
	a, err := s.assertion(now)
	if err != nil {
		return minted{}, time.Time{}, err
	}
	form := url.Values{"grant_type": {"urn:ietf:params:oauth:grant-type:jwt-bearer"}, "assertion": {a}}
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, s.o.TokenURL, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := s.o.Client.Do(req)
	if err != nil {
		return minted{}, time.Time{}, err
	}
	defer func() { _ = resp.Body.Close() }()
	var tok struct {
		AccessToken string `json:"access_token"`
		ExpiresIn   int    `json:"expires_in"`
	}
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	switch {
	case resp.StatusCode == http.StatusBadRequest || resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden:
		return minted{}, time.Time{}, errCredential
	case resp.StatusCode != http.StatusOK:
		return minted{}, time.Time{}, fmt.Errorf("fcm: token endpoint answered %d", resp.StatusCode)
	}
	if err := json.Unmarshal(body, &tok); err != nil || tok.AccessToken == "" || tok.ExpiresIn <= 0 {
		return minted{}, time.Time{}, errors.New("fcm: the token endpoint's answer cannot be read")
	}
	return minted{token: tok.AccessToken, at: now.Add(time.Duration(tok.ExpiresIn) * time.Second)}, now, nil
}

func (s *sender) forget(token string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.token == token {
		s.token = ""
	}
}

type message struct {
	Token        string            `json:"token"`
	Notification map[string]string `json:"notification,omitempty"`
	Data         map[string]string `json:"data,omitempty"`
	Android      map[string]string `json:"android,omitempty"`
	APNS         map[string]any    `json:"apns,omitempty"`
}

// Send implements provider.Sender.
func (s *sender) Send(ctx context.Context, t provider.Target, m pipeline.Message) provider.Result {
	access, minted, err := s.accessToken(ctx)
	if errors.Is(err, errCredential) {
		return provider.Result{Class: provider.Credential, Detail: "the service account was refused"}
	}
	if err != nil {
		return provider.Result{Class: provider.Retryable, Detail: "access token unavailable"}
	}
	msg := message{Token: t.Token, Data: m.Data, Notification: map[string]string{}}
	for k, v := range map[string]string{"title": m.Title, "body": m.Body, "image": m.ImageURL} {
		if v != "" {
			msg.Notification[k] = v
		}
	}
	if t.Transactional {
		msg.Android = map[string]string{"priority": "HIGH"}
		msg.APNS = map[string]any{"headers": map[string]string{"apns-priority": "10"}}
	} else {
		msg.Android = map[string]string{"priority": "NORMAL"}
		msg.APNS = map[string]any{"headers": map[string]string{"apns-priority": "5"}}
	}
	body, _ := json.Marshal(map[string]any{"message": msg})
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, s.o.Endpoint+"/v1/projects/"+s.c.ProjectID+"/messages:send", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+access)
	resp, err := s.o.Client.Do(req)
	if err != nil {
		return provider.Result{Class: provider.Retryable, Detail: "request failed"}
	}
	defer func() { _ = resp.Body.Close() }()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	return s.classify(resp, raw, access, minted)
}

func (s *sender) classify(resp *http.Response, raw []byte, access string, minted time.Time) provider.Result {
	if resp.StatusCode == http.StatusOK {
		var ok struct {
			Name string `json:"name"`
		}
		_ = json.Unmarshal(raw, &ok)
		return provider.Result{Class: provider.Sent, MessageID: ok.Name}
	}
	var e struct {
		Error struct {
			Status  string `json:"status"`
			Details []struct {
				Type      string `json:"@type"`
				ErrorCode string `json:"errorCode"`
			} `json:"details"`
		} `json:"error"`
	}
	_ = json.Unmarshal(raw, &e)
	code := ""
	for _, d := range e.Error.Details {
		if strings.HasSuffix(d.Type, "google.firebase.fcm.v1.FcmError") {
			code = d.ErrorCode
		}
	}
	detail := strconv.Itoa(resp.StatusCode) + " " + e.Error.Status + " " + code
	switch {
	case code == "UNREGISTERED":
		return provider.Result{Class: provider.Invalid, Detail: detail}
	case code == "SENDER_ID_MISMATCH":
		// The token belongs to another Firebase project. One stray token is possible, but
		// this is how an environment configured with the wrong project's credential answers
		// for every device: deactivating them would wipe its devices, so it is a
		// credential error, never an invalid token.
		return provider.Result{Class: provider.Credential, Detail: detail}
	case resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500:
		return provider.Result{Class: provider.Retryable, RetryAfter: retryAfter(resp.Header.Get("Retry-After")), Detail: detail}
	case code == "THIRD_PARTY_AUTH_ERROR" || resp.StatusCode == http.StatusForbidden || resp.StatusCode == http.StatusNotFound:
		return provider.Result{Class: provider.Credential, Detail: detail}
	case resp.StatusCode == http.StatusUnauthorized:
		// A token revoked early is worth one fresh try; a fresh token refused means the
		// service account itself is not allowed to send.
		s.forget(access)
		if s.o.Now().Sub(minted) < time.Minute {
			return provider.Result{Class: provider.Credential, Detail: detail}
		}
		return provider.Result{Class: provider.Retryable, Detail: detail}
	default:
		return provider.Result{Class: provider.BadRequest, Detail: detail}
	}
}

// retryAfter reads Retry-After in seconds, bounded to an hour.
func retryAfter(v string) time.Duration {
	n, err := strconv.Atoi(strings.TrimSpace(v))
	if err != nil || n <= 0 {
		return 0
	}
	return min(time.Duration(n)*time.Second, time.Hour)
}
