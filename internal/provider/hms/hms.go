// Package hms sends through Huawei Push Kit's v1 server API, authenticating with the
// app's OAuth 2.0 client (client credentials grant).
//
// Huawei answers 80300007 ("all tokens invalid") both for a token that is gone and for
// every token when the credential belongs to another app. So a token is treated as gone
// only after this credential has delivered at least once: a setup mistake must never
// deactivate every Huawei phone of an environment.
package hms

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/rezify-labs/rezify/internal/pipeline"
	"github.com/rezify-labs/rezify/internal/provider"
	"github.com/rezify-labs/rezify/internal/provider/tokens"
)

// Defaults for Options.
const (
	DefaultEndpoint = "https://push-api.cloud.huawei.com"
	DefaultTokenURL = "https://oauth-login.cloud.huawei.com/oauth2/v3/token" //nolint:gosec // a URL, not a credential
)

// Push Kit result codes that change what Rezify does.
const (
	codeSuccess       = "80000000"
	codePartial       = "80100000" // some tokens refused (listed in msg), or a parameter error
	codeOAuth         = "80200001"
	codeOAuthExpired  = "80200003"
	codeNoPermission  = "80300002"
	codeTokensInvalid = "80300007"
	codeNoHighUrgency = "80300011" // the app may not send high-priority messages
	codeInternal      = "81000001"
)

// Options configures the sender; tests point it at the fake HMS.
type Options struct {
	Endpoint string
	TokenURL string
	Client   *http.Client
	Now      func() time.Time
}

// Credential is an AppGallery Connect app's OAuth 2.0 client.
type Credential struct {
	AppID        string `json:"app_id"` // the id in the send URL; defaults to client_id
	ClientID     string `json:"client_id"`
	ClientSecret string `json:"client_secret"`
}

var (
	idRE     = regexp.MustCompile(`^[0-9]{1,20}$`)
	secretRE = regexp.MustCompile(`^[\x21-\x7e]{1,256}$`)
)

// Parse checks a credential file.
func Parse(b []byte) (Credential, error) {
	var c Credential
	if err := json.Unmarshal(b, &c); err != nil {
		return c, errors.New(`hms: the credential must be JSON: {"app_id","client_id","client_secret"}`)
	}
	if c.AppID == "" {
		c.AppID = c.ClientID
	}
	if !idRE.MatchString(c.ClientID) || !idRE.MatchString(c.AppID) {
		return c, errors.New("hms: client_id and app_id must be the numeric ids AppGallery Connect shows")
	}
	if !secretRE.MatchString(c.ClientSecret) {
		return c, errors.New("hms: client_secret must be 1 to 256 printable characters, without spaces")
	}
	return c, nil
}

// Fingerprint names a credential for people without revealing it.
func Fingerprint(c Credential) string { return "app " + c.AppID + ", client " + c.ClientID }

// New returns a factory for HMS senders.
func New(o Options) provider.Factory {
	if o.Endpoint == "" {
		o.Endpoint = DefaultEndpoint
	}
	if o.TokenURL == "" {
		o.TokenURL = DefaultTokenURL
	}
	if o.Client == nil {
		// Never follow a redirect: on a 307 the token request's body, with the client
		// secret, would go to the new host.
		o.Client = &http.Client{Timeout: 10 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		}}
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	return func(credential []byte) (provider.Sender, error) {
		c, err := Parse(credential)
		if err != nil {
			return nil, err
		}
		s := &sender{o: o, c: c}
		s.tokens = &tokens.Cache{Mint: s.mint, Now: o.Now}
		return s, nil
	}
}

type sender struct {
	o      Options
	c      Credential
	tokens *tokens.Cache

	delivered   atomic.Bool  // this credential has delivered: 80300007 now means a gone token
	normalUntil atomic.Int64 // unix seconds: Huawei refused high priority, send normal until then
}

// normalFor is how long normal priority is used after Huawei refuses high priority; then
// high priority is tried again, since the app may have been approved since.
const normalFor = time.Hour

// mint asks the token endpoint for an access token.
func (s *sender) mint(ctx context.Context) (string, time.Time, error) {
	now := s.o.Now()
	form := url.Values{"grant_type": {"client_credentials"}, "client_id": {s.c.ClientID}, "client_secret": {s.c.ClientSecret}}
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, s.o.TokenURL, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := s.o.Client.Do(req)
	if err != nil {
		return "", time.Time{}, err
	}
	defer func() { _ = resp.Body.Close() }()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	switch {
	case resp.StatusCode == http.StatusBadRequest || resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden:
		return "", time.Time{}, tokens.ErrRefused
	case resp.StatusCode != http.StatusOK:
		return "", time.Time{}, fmt.Errorf("hms: token endpoint answered %d", resp.StatusCode)
	}
	var tok struct {
		AccessToken string `json:"access_token"`
		ExpiresIn   int    `json:"expires_in"`
	}
	if err := json.Unmarshal(body, &tok); err != nil || tok.AccessToken == "" || tok.ExpiresIn <= 0 {
		return "", time.Time{}, errors.New("hms: the token endpoint's answer cannot be read")
	}
	return tok.AccessToken, now.Add(time.Duration(min(tok.ExpiresIn, 86400)) * time.Second), nil
}

type clickAction struct {
	Type int `json:"type"` // 3: open the app
}

type androidNotification struct {
	ClickAction clickAction `json:"click_action"`
	Tag         string      `json:"tag,omitempty"` // a copy delivered twice replaces the first
}

type android struct {
	Urgency      string               `json:"urgency"`
	BiTag        string               `json:"bi_tag,omitempty"`
	Notification *androidNotification `json:"notification,omitempty"`
}

type message struct {
	Data         string            `json:"data,omitempty"`
	Notification map[string]string `json:"notification,omitempty"`
	Android      android           `json:"android"`
	Token        []string          `json:"token"`
}

func (s *sender) body(t provider.Target, m pipeline.Message, high bool) []byte {
	msg := message{Token: []string{t.Token}, Android: android{Urgency: "NORMAL", BiTag: t.CollapseID}}
	if high {
		msg.Android.Urgency = "HIGH"
	}
	if len(m.Data) > 0 {
		d, _ := json.Marshal(m.Data)
		msg.Data = string(d)
	}
	n := map[string]string{}
	for k, v := range map[string]string{"title": m.Title, "body": m.Body, "image": m.ImageURL} {
		if v != "" {
			n[k] = v
		}
	}
	if len(n) > 0 {
		msg.Notification = n
		msg.Android.Notification = &androidNotification{ClickAction: clickAction{Type: 3}, Tag: t.CollapseID}
	}
	b, _ := json.Marshal(map[string]any{"validate_only": false, "message": msg})
	return b
}

// Send implements provider.Sender.
func (s *sender) Send(ctx context.Context, t provider.Target, m pipeline.Message) provider.Result {
	access, minted, err := s.tokens.Get(ctx)
	if errors.Is(err, tokens.ErrRefused) {
		return provider.Result{Class: provider.Credential, Detail: "the OAuth client was refused"}
	}
	if err != nil {
		return provider.Result{Class: provider.Retryable, Detail: "access token unavailable"}
	}
	high := t.Transactional && s.o.Now().Unix() >= s.normalUntil.Load()
	r, code := s.post(ctx, t.Token, access, minted, s.body(t, m, high))
	if high && code == codeNoHighUrgency {
		// Huawei approves high priority per app. Delivering at normal priority beats not
		// delivering; later sends skip the refused request for a while.
		s.normalUntil.Store(s.o.Now().Add(normalFor).Unix())
		r, _ = s.post(ctx, t.Token, access, minted, s.body(t, m, false))
	}
	return r
}

func (s *sender) post(ctx context.Context, token, access string, minted time.Time, body []byte) (provider.Result, string) {
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, s.o.Endpoint+"/v1/"+s.c.AppID+"/messages:send", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json; charset=UTF-8")
	req.Header.Set("Authorization", "Bearer "+access)
	resp, err := s.o.Client.Do(req)
	if err != nil {
		return provider.Result{Class: provider.Retryable, Detail: "request failed"}, ""
	}
	defer func() { _ = resp.Body.Close() }()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	var a struct {
		Code      string `json:"code"`
		Msg       string `json:"msg"`
		RequestID string `json:"requestId"`
	}
	_ = json.Unmarshal(raw, &a)
	return s.classify(resp, a.Code, a.RequestID, access, minted, a.Code == codePartial && names(a.Msg, token)), a.Code
}

// names reports whether a partial failure's msg ({"illegal_tokens":[...]}) lists token.
func names(msg, token string) bool {
	var m struct {
		IllegalTokens []string `json:"illegal_tokens"`
	}
	return json.Unmarshal([]byte(msg), &m) == nil && slices.Contains(m.IllegalTokens, token)
}

func (s *sender) classify(resp *http.Response, code, requestID, access string, minted time.Time, named bool) provider.Result {
	detail := strconv.Itoa(resp.StatusCode) + " " + truncate(code, 16)
	switch {
	case code == codeSuccess && resp.StatusCode == http.StatusOK:
		s.delivered.Store(true)
		return provider.Result{Class: provider.Sent, MessageID: requestID}
	case code == codeTokensInvalid || named:
		if s.delivered.Load() {
			return provider.Result{Class: provider.Invalid, Detail: detail}
		}
		// Not yet trusted: it may be another app's credential answering for every device.
		return provider.Result{Class: provider.BadRequest, Detail: detail + " (not deactivated: this credential has not delivered yet)"}
	case code == codeOAuth || code == codeOAuthExpired || resp.StatusCode == http.StatusUnauthorized:
		// A token revoked or expired early is worth one fresh try; a fresh token refused
		// means the client itself may not send.
		if s.o.Now().Sub(minted) < time.Minute {
			s.tokens.Refuse(access)
			return provider.Result{Class: provider.Credential, Detail: detail}
		}
		s.tokens.Forget(access)
		return provider.Result{Class: provider.Retryable, Detail: detail}
	case code == codeNoPermission || resp.StatusCode == http.StatusForbidden:
		// Huawei also answers 80300002 for a token the app may not send to (another app's,
		// a region without rights), and anyone can register a token: it fails only this
		// send. The worker logs a credential error when most of a job gets it.
		return provider.Result{Class: provider.Credential, Detail: detail}
	case code == codeInternal || resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500:
		return provider.Result{Class: provider.Retryable, RetryAfter: retryAfter(resp.Header.Get("Retry-After")), Detail: detail}
	default:
		return provider.Result{Class: provider.BadRequest, Detail: detail}
	}
}

func truncate(s string, n int) string {
	if len(s) > n {
		return s[:n]
	}
	return s
}

// retryAfter reads Retry-After in seconds, bounded to an hour.
func retryAfter(v string) time.Duration {
	n, err := strconv.Atoi(strings.TrimSpace(v))
	if err != nil || n <= 0 {
		return 0
	}
	return min(time.Duration(n)*time.Second, time.Hour)
}
