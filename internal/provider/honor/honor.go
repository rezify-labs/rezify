// Package honor sends through Honor Push, the push service of Honor phones: an OAuth
// access token for the app's client (client credentials), then one sendMessage request
// per device.
//
// Honor's service grew out of Huawei's, and so does the care taken here: an expired
// token is trusted only once the credential has delivered, and a 403 fails only the send
// it answers, since a registered token may cause it.
package honor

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
	"time"

	"github.com/rezify-labs/rezify/internal/pipeline"
	"github.com/rezify-labs/rezify/internal/provider"
	"github.com/rezify-labs/rezify/internal/provider/tokens"
)

// Defaults for Options.
const (
	DefaultEndpoint = "https://push-api.cloud.honor.com"
	DefaultTokenURL = "https://iam.developer.honor.com/auth/token" //nolint:gosec // a URL, not a credential
)

// Options configures the sender; tests point it at the fake Honor.
type Options struct {
	Endpoint string
	TokenURL string
	Client   *http.Client
	Now      func() time.Time
}

// Credential is a Honor app's OAuth client.
type Credential struct {
	AppID        string `json:"app_id"`
	ClientID     string `json:"client_id"`
	ClientSecret string `json:"client_secret"`
}

var (
	idRE  = regexp.MustCompile(`^[0-9]{1,20}$`)
	keyRE = regexp.MustCompile(`^[\x21-\x7e]{1,256}$`)
)

// Parse checks a credential file.
func Parse(b []byte) (Credential, error) {
	var c Credential
	if err := json.Unmarshal(b, &c); err != nil {
		return c, errors.New(`honor: the credential must be JSON: {"app_id","client_id","client_secret"}`)
	}
	switch {
	case !idRE.MatchString(c.AppID):
		return c, errors.New("honor: app_id must be the numeric id Honor's console shows")
	case !keyRE.MatchString(c.ClientID) || !keyRE.MatchString(c.ClientSecret):
		return c, errors.New("honor: client_id and client_secret must be 1 to 256 printable characters, without spaces")
	}
	return c, nil
}

// Fingerprint names a credential for people without revealing it.
func Fingerprint(c Credential) string { return "app " + c.AppID + ", client " + c.ClientID }

// New returns a factory for Honor senders.
func New(o Options) provider.Factory {
	if o.Endpoint == "" {
		o.Endpoint = DefaultEndpoint
	}
	if o.TokenURL == "" {
		o.TokenURL = DefaultTokenURL
	}
	if o.Client == nil {
		o.Client = provider.Client() // no redirects: the token request carries the secret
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
	trust  provider.Trust
}

const (
	codeOK          = 200
	codeAppUnknown  = 10205
	codeAllInvalid  = 80300007 // Huawei's code; answered as a gone token if Honor uses it
	maxExpiresInSec = 86400
)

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
		return "", time.Time{}, fmt.Errorf("honor: token endpoint answered %d", resp.StatusCode)
	}
	var tok struct {
		AccessToken string `json:"access_token"`
		ExpiresIn   int    `json:"expires_in"`
	}
	if err := json.Unmarshal(body, &tok); err != nil || tok.AccessToken == "" || tok.ExpiresIn <= 0 {
		return "", time.Time{}, errors.New("honor: the token endpoint's answer cannot be read")
	}
	return tok.AccessToken, now.Add(time.Duration(min(tok.ExpiresIn, maxExpiresInSec)) * time.Second), nil
}

type clickAction struct {
	Type int `json:"type"` // 3: open the app
}

type androidNotification struct {
	Title       string      `json:"title,omitempty"`
	Body        string      `json:"body,omitempty"`
	Image       string      `json:"image,omitempty"`
	ClickAction clickAction `json:"clickAction"`
	Tag         string      `json:"tag,omitempty"` // a copy delivered twice replaces the first
}

type android struct {
	TTL          string               `json:"ttl"`
	BiTag        string               `json:"biTag,omitempty"`
	Notification *androidNotification `json:"notification,omitempty"`
}

type message struct {
	Data         string            `json:"data,omitempty"`
	Notification map[string]string `json:"notification,omitempty"`
	Android      android           `json:"android"`
	Token        []string          `json:"token"`
}

func (s *sender) body(t provider.Target, m pipeline.Message) []byte {
	msg := message{Token: []string{t.Token}, Android: android{TTL: "86400s", BiTag: t.CollapseID}}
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
		msg.Android.Notification = &androidNotification{Title: m.Title, Body: m.Body, Image: m.ImageURL,
			ClickAction: clickAction{Type: 3}, Tag: t.CollapseID}
	}
	b, _ := json.Marshal(msg)
	return b
}

// Send implements provider.Sender.
func (s *sender) Send(ctx context.Context, t provider.Target, m pipeline.Message) provider.Result {
	if !provider.SingleToken(t.Token) {
		return provider.Result{Class: provider.Invalid, Detail: "honor: not a single token"}
	}
	access, minted, err := s.tokens.Get(ctx)
	if errors.Is(err, tokens.ErrRefused) {
		return provider.Result{Class: provider.Credential, Detail: "honor: the OAuth client was refused"}
	}
	if err != nil {
		return provider.Result{Class: provider.Retryable, Detail: "access token unavailable"}
	}
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, s.o.Endpoint+"/api/v1/"+s.c.AppID+"/sendMessage", bytes.NewReader(s.body(t, m)))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+access)
	req.Header.Set("timestamp", strconv.FormatInt(s.o.Now().UnixMilli(), 10))
	resp, err := s.o.Client.Do(req)
	if err != nil {
		return provider.Result{Class: provider.Retryable, Detail: "request failed"}
	}
	defer func() { _ = resp.Body.Close() }()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	var a struct {
		Code int `json:"code"`
		Data struct {
			SendResult   bool     `json:"sendResult"`
			RequestID    string   `json:"requestId"`
			ExpireTokens []string `json:"expireTokens"`
		} `json:"data"`
	}
	parsed := json.Unmarshal(raw, &a) == nil
	detail := "honor " + strconv.Itoa(resp.StatusCode) + " " + strconv.Itoa(a.Code)
	status := resp.StatusCode
	if status == http.StatusOK && parsed && a.Code >= 400 && a.Code < 600 {
		status = a.Code // Honor may carry the status in the body
	}
	switch {
	case status == http.StatusUnauthorized:
		return s.tokens.Refused(access, minted, s.trust.Trusted(), detail)
	case status == http.StatusForbidden:
		return provider.Result{Class: provider.Credential, Detail: detail}
	case status == http.StatusTooManyRequests || status >= 500:
		return provider.Result{Class: provider.Retryable, RetryAfter: provider.RetryAfter(resp.Header.Get("Retry-After")), Detail: detail}
	case status != http.StatusOK || !parsed:
		return provider.Result{Class: provider.BadRequest, Detail: detail}
	case a.Code == codeOK && slices.Contains(a.Data.ExpireTokens, t.Token):
		return s.trust.Gone(detail + " expired token")
	case a.Code == codeOK && a.Data.SendResult:
		s.trust.Delivered()
		return provider.Result{Class: provider.Sent, MessageID: a.Data.RequestID}
	case a.Code == codeAllInvalid:
		return s.trust.Gone(detail)
	case a.Code == codeAppUnknown:
		return provider.Result{Class: provider.Credential, Detail: detail}
	default:
		return provider.Result{Class: provider.BadRequest, Detail: detail}
	}
}
