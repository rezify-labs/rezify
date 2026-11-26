// Package oppo sends through OPPO Push (HeyTap), the push service of OPPO, OnePlus and
// realme phones: an auth token signed with the app's master secret, then one unicast
// notification per device. OPPO Push sends notifications only; a data-only message is
// refused without a request, so the phone's next identity (FCM) carries it.
package oppo

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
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
	"unicode/utf8"

	"github.com/rezify-labs/rezify/internal/pipeline"
	"github.com/rezify-labs/rezify/internal/provider"
	"github.com/rezify-labs/rezify/internal/provider/tokens"
)

// Hosts are OPPO Push's servers by region.
var Hosts = map[string]string{
	"china":  "https://api.push.oppomobile.com",
	"global": "https://api-intl.push.oppomobile.com",
}

// Options configures the sender; tests point it at the fake OPPO.
type Options struct {
	Endpoint string // overrides the region's host
	Client   *http.Client
	Now      func() time.Time
}

// Credential is an OPPO Push app's server keys.
type Credential struct {
	AppKey       string `json:"app_key"`
	MasterSecret string `json:"master_secret"`
	Region       string `json:"region"`     // china or global
	ChannelID    string `json:"channel_id"` // the app's notification channel: OPPO requires one from Android 9
}

var (
	keyRE     = regexp.MustCompile(`^[\x21-\x7e]{1,256}$`)
	channelRE = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,64}$`)
)

// Parse checks a credential file.
func Parse(b []byte) (Credential, error) {
	var c Credential
	if err := json.Unmarshal(b, &c); err != nil {
		return c, errors.New(`oppo: the credential must be JSON: {"app_key","master_secret","region","channel_id"}`)
	}
	switch {
	case !keyRE.MatchString(c.AppKey) || !keyRE.MatchString(c.MasterSecret):
		return c, errors.New("oppo: app_key and master_secret must be 1 to 256 printable characters, without spaces")
	case Hosts[c.Region] == "":
		return c, errors.New("oppo: region must be china or global")
	case !channelRE.MatchString(c.ChannelID):
		return c, errors.New("oppo: channel_id must be the app's notification channel id (up to 64 letters, digits, '_', '.' or '-'); OPPO requires one from Android 9")
	}
	return c, nil
}

// Fingerprint names a credential for people without revealing it.
func Fingerprint(c Credential) string { return "app key " + c.AppKey + ", region " + c.Region }

// New returns a factory for OPPO senders.
func New(o Options) provider.Factory {
	if o.Client == nil {
		o.Client = provider.Client()
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	return func(credential []byte) (provider.Sender, error) {
		c, err := Parse(credential)
		if err != nil {
			return nil, err
		}
		host := o.Endpoint
		if host == "" {
			host = Hosts[c.Region]
		}
		s := &sender{o: o, c: c, host: host}
		s.tokens = &tokens.Cache{Mint: s.mint, Now: o.Now}
		return s, nil
	}
}

type sender struct {
	o      Options
	c      Credential
	host   string
	tokens *tokens.Cache
	trust  provider.Trust // 10000 is a gone token only once the credential has delivered
	paused atomic.Int64   // unix seconds: past the daily limit, no sends until then
}

// Answer codes that change what Rezify does.
const (
	codeInvalidToken = 11
	codeMissingToken = 29
	codeInvalidRegID = 10000
	codeDailyLimit   = 33 // OPPO's daily limit for the app: wait for the next day
)

var (
	retryableCodes  = []int{-1, -2, 13}
	credentialCodes = []int{14, 15, 16, 17, 28, 30}
)

type answer struct {
	Code int `json:"code"`
	Data struct {
		AuthToken string `json:"auth_token"`
		MessageID string `json:"messageId"`
	} `json:"data"`
}

func (s *sender) post(ctx context.Context, path string, form url.Values, token string) (reply, error) {
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, s.host+path, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if token != "" {
		req.Header.Set("auth_token", token)
	}
	resp, err := s.o.Client.Do(req)
	if err != nil {
		return reply{}, err
	}
	defer func() { _ = resp.Body.Close() }()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	r := reply{status: resp.StatusCode, retryAfter: resp.Header.Get("Retry-After")}
	r.ok = json.Unmarshal(raw, &r.a) == nil
	return r, nil
}

// reply is a read and closed answer.
type reply struct {
	status     int
	retryAfter string
	a          answer
	ok         bool
}

// mint asks for an auth token: sha256(app_key + timestamp + master_secret), valid a day.
func (s *sender) mint(ctx context.Context) (string, time.Time, error) {
	now := s.o.Now()
	ts := strconv.FormatInt(now.UnixMilli(), 10)
	sum := sha256.Sum256([]byte(s.c.AppKey + ts + s.c.MasterSecret))
	rp, err := s.post(ctx, "/server/v1/auth", url.Values{"app_key": {s.c.AppKey}, "timestamp": {ts}, "sign": {hex.EncodeToString(sum[:])}}, "")
	switch {
	case err != nil:
		return "", time.Time{}, err
	case rp.status != http.StatusOK || !rp.ok:
		return "", time.Time{}, fmt.Errorf("oppo: auth answered %d", rp.status)
	case slices.Contains(credentialCodes, rp.a.Code):
		return "", time.Time{}, tokens.ErrRefused
	case rp.a.Code != 0 || rp.a.Data.AuthToken == "":
		return "", time.Time{}, fmt.Errorf("oppo: auth answered code %d", rp.a.Code)
	}
	return rp.a.Data.AuthToken, now.Add(24 * time.Hour), nil
}

// messageID names one notification to one device. OPPO sends an app_message_id once,
// so it must name the device as well, or a broadcast would reach only one phone. It is
// hashed: the token stays out of it.
func messageID(t provider.Target) string {
	sum := sha256.Sum256([]byte(t.CollapseID + "\x00" + t.Token))
	return hex.EncodeToString(sum[:16])
}

type notification struct {
	AppMessageID     string `json:"app_message_id"` // OPPO sends one id once
	Style            int    `json:"style"`
	Title            string `json:"title"`
	Content          string `json:"content"`
	ClickActionType  int    `json:"click_action_type"` // 0: open the app
	ActionParameters string `json:"action_parameters,omitempty"`
	OffLine          bool   `json:"off_line"`
	OffLineTTL       int    `json:"off_line_ttl"`
	ChannelID        string `json:"channel_id,omitempty"`
	NotifyID         int32  `json:"notify_id"`
}

func (s *sender) message(t provider.Target, m pipeline.Message) string {
	title, body := m.Title, m.Body
	if title == "" {
		title = body
	}
	if body == "" {
		body = title
	}
	// The standard style shows 50 characters of text; the long-text style 128.
	n := notification{
		AppMessageID: messageID(t), Style: 1, Title: provider.Shorten(title, 50), Content: body,
		OffLine: true, OffLineTTL: 86400, ChannelID: s.c.ChannelID, NotifyID: provider.NotifyID(t.CollapseID),
	}
	if utf8.RuneCountInString(body) > 50 {
		n.Style, n.Content = 2, provider.Shorten(body, 128)
	}
	if len(m.Data) > 0 {
		d, _ := json.Marshal(m.Data)
		n.ActionParameters = string(d)
	}
	b, _ := json.Marshal(map[string]any{"target_type": 2, "target_value": t.Token, "notification": n})
	return string(b)
}

// Send implements provider.Sender.
func (s *sender) Send(ctx context.Context, t provider.Target, m pipeline.Message) provider.Result {
	if m.Title == "" && m.Body == "" {
		return provider.Result{Class: provider.BadRequest, Detail: "oppo sends notifications only"}
	}
	if until := time.Unix(s.paused.Load(), 0); s.o.Now().Before(until) {
		return provider.Result{Class: provider.Retryable, RetryAfter: until.Sub(s.o.Now()), Detail: "oppo: past the daily limit"}
	}
	if !provider.SingleToken(t.Token) {
		return provider.Result{Class: provider.Invalid, Detail: "oppo: not a single registration id"}
	}
	access, minted, err := s.tokens.Get(ctx)
	if errors.Is(err, tokens.ErrRefused) {
		return provider.Result{Class: provider.Credential, Detail: "oppo: the app key was refused"}
	}
	if err != nil {
		return provider.Result{Class: provider.Retryable, Detail: "auth token unavailable"}
	}
	rp, err := s.post(ctx, "/server/v1/message/notification/unicast",
		url.Values{"message": {s.message(t, m)}, "auth_token": {access}}, access)
	if err != nil {
		return provider.Result{Class: provider.Retryable, Detail: "request failed"}
	}
	detail := "oppo " + strconv.Itoa(rp.status) + " " + strconv.Itoa(rp.a.Code)
	switch {
	case rp.status == http.StatusTooManyRequests || rp.status >= 500:
		return provider.Result{Class: provider.Retryable, RetryAfter: provider.RetryAfter(rp.retryAfter), Detail: detail}
	case rp.status != http.StatusOK || !rp.ok:
		return provider.Result{Class: provider.BadRequest, Detail: detail}
	case rp.a.Code == 0:
		s.trust.Delivered()
		return provider.Result{Class: provider.Sent, MessageID: rp.a.Data.MessageID}
	case rp.a.Code == codeDailyLimit:
		// The app's own quota: no device causes it. Calls past it count against the app.
		until := provider.NextMidnightInChina(s.o.Now())
		s.paused.Store(until.Unix())
		return provider.Result{Class: provider.Retryable, RetryAfter: until.Sub(s.o.Now()), Detail: detail}
	case rp.a.Code == codeInvalidRegID:
		return s.trust.Gone(detail)
	case rp.a.Code == codeInvalidToken || rp.a.Code == codeMissingToken:
		return s.tokens.Refused(access, minted, s.trust.Trusted(), detail)
	case slices.Contains(credentialCodes, rp.a.Code):
		return provider.Result{Class: provider.Credential, Detail: detail}
	case slices.Contains(retryableCodes, rp.a.Code):
		return provider.Result{Class: provider.Retryable, Detail: detail}
	default:
		return provider.Result{Class: provider.BadRequest, Detail: detail}
	}
}
