// Package vivo sends through vivo Push: an auth token signed with the app secret (MD5,
// vivo's scheme), then one notification per device. vivo Push sends notifications
// only; a data-only message is refused without a request, so the phone's next identity
// (FCM) carries it.
package vivo

import (
	"bytes"
	"context"
	"crypto/md5" //nolint:gosec // vivo's signature scheme; it signs a request, it protects nothing at rest
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"sync/atomic"
	"time"

	"github.com/rezify-labs/rezify/internal/pipeline"
	"github.com/rezify-labs/rezify/internal/provider"
	"github.com/rezify-labs/rezify/internal/provider/tokens"
)

// DefaultEndpoint is vivo Push's server.
const DefaultEndpoint = "https://api-push.vivo.com.cn"

// tokenLife is how long an auth token is used. vivo issues them for a day and asks
// senders to renew every one to two hours.
const tokenLife = time.Hour

// Options configures the sender; tests point it at the fake vivo.
type Options struct {
	Endpoint string
	Client   *http.Client
	Now      func() time.Time
}

// Credential is a vivo Push app's server keys.
type Credential struct {
	AppID     string `json:"app_id"`
	AppKey    string `json:"app_key"`
	AppSecret string `json:"app_secret"`
	// SystemCategory is the category vivo approved for the app's system messages, such
	// as ACCOUNT or ORDER; transactional notifications are sent as system messages with
	// it. Without one, every notification is an operational message.
	SystemCategory string `json:"system_category,omitempty"`
}

var (
	idRE       = regexp.MustCompile(`^[0-9]{1,18}$`)
	keyRE      = regexp.MustCompile(`^[\x21-\x7e]{1,256}$`)
	categoryRE = regexp.MustCompile(`^[A-Z_]{1,32}$`)
)

// Parse checks a credential file.
func Parse(b []byte) (Credential, error) {
	var c Credential
	if err := json.Unmarshal(b, &c); err != nil {
		return c, errors.New(`vivo: the credential must be JSON: {"app_id","app_key","app_secret"}`)
	}
	switch {
	case !idRE.MatchString(c.AppID):
		return c, errors.New("vivo: app_id must be the numeric id vivo's console shows")
	case !keyRE.MatchString(c.AppKey) || !keyRE.MatchString(c.AppSecret):
		return c, errors.New("vivo: app_key and app_secret must be 1 to 256 printable characters, without spaces")
	case c.SystemCategory != "" && !categoryRE.MatchString(c.SystemCategory):
		return c, errors.New("vivo: system_category must be one of vivo's categories, such as ACCOUNT")
	}
	return c, nil
}

// Fingerprint names a credential for people without revealing it.
func Fingerprint(c Credential) string { return "app " + c.AppID + ", key " + c.AppKey }

// New returns a factory for vivo senders.
func New(o Options) provider.Factory {
	if o.Endpoint == "" {
		o.Endpoint = DefaultEndpoint
	}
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
		id, _ := strconv.ParseInt(c.AppID, 10, 64)
		s := &sender{o: o, c: c, appID: id}
		// vivo allows 10,000 auth calls a day: a failing auth endpoint is asked once a minute.
		s.tokens = &tokens.Cache{Mint: s.mint, Now: o.Now, FailedFor: time.Minute}
		return s, nil
	}
}

type sender struct {
	o      Options
	c      Credential
	appID  int64
	tokens *tokens.Cache
	trust  provider.Trust // a gone regId is trusted only once the credential has delivered
	paused atomic.Int64   // unix seconds: past the daily total, no sends until then
}

// Answer codes that change what Rezify does.
const (
	codeAuth      = 10000
	codeGone      = 10302
	codeDuplicate = 10303 // the requestId was accepted before
	codeDailyMax  = 10070 // the app's daily total: vivo lowers the quota of apps that keep calling
)

var retryableCodes = []int{10040, 10072, 10102, 10110}

type answer struct {
	Result      int    `json:"result"`
	AuthToken   string `json:"authToken"`
	TaskID      string `json:"taskId"`
	InvalidUser *struct {
		Status int `json:"status"` // 1: not in this app, 2: uninstalled or notifications off, 3: offline 90 days
	} `json:"invalidUser"`
}

func (s *sender) post(ctx context.Context, path string, body any, token string) (reply, error) {
	b, _ := json.Marshal(body)
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, s.o.Endpoint+path, bytes.NewReader(b))
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("authToken", token)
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

// mint asks for an auth token: md5(appId + appKey + timestamp + appSecret), lower-case hex.
func (s *sender) mint(ctx context.Context) (string, time.Time, error) {
	now := s.o.Now()
	ts := now.UnixMilli()
	sum := md5.Sum([]byte(s.c.AppID + s.c.AppKey + strconv.FormatInt(ts, 10) + s.c.AppSecret)) //nolint:gosec // vivo's scheme
	rp, err := s.post(ctx, "/message/auth", map[string]any{
		"appId": s.appID, "appKey": s.c.AppKey, "timestamp": ts, "sign": hex.EncodeToString(sum[:]),
	}, "")
	switch {
	case err != nil:
		return "", time.Time{}, err
	case rp.status != http.StatusOK || !rp.ok || slices.Contains(retryableCodes, rp.a.Result):
		return "", time.Time{}, fmt.Errorf("vivo: auth answered %d, result %d", rp.status, rp.a.Result)
	case rp.a.Result != 0 || rp.a.AuthToken == "":
		return "", time.Time{}, tokens.ErrRefused
	}
	return rp.a.AuthToken, now.Add(tokenLife), nil
}

// requestID names one notification to one device. vivo refuses an id it has accepted
// before, so a retried copy is not shown twice. It is hashed: the token stays out of it.
func requestID(t provider.Target) string {
	sum := sha256.Sum256([]byte(t.CollapseID + "\x00" + t.Token))
	return hex.EncodeToString(sum[:16])
}

func (s *sender) message(t provider.Target, m pipeline.Message) map[string]any {
	title, body := m.Title, m.Body
	if title == "" {
		title = body
	}
	if body == "" {
		body = title
	}
	msg := map[string]any{
		"appId": s.appID, "regId": t.Token, "notifyType": 4, // sound and vibration
		// vivo counts a non-ASCII character as two: 40 units of title, 100 of content.
		"title": provider.ShortenWidth(title, 40), "content": provider.ShortenWidth(body, 100),
		"timeToLive": 86400, "skipType": 1, "networkType": -1, // open the app; any network
		"classification": 0, "requestId": requestID(t), "notifyId": provider.NotifyID(t.CollapseID), "pushMode": 0,
	}
	if t.Transactional && s.c.SystemCategory != "" {
		msg["classification"], msg["category"] = 1, s.c.SystemCategory
	}
	if len(m.Data) > 0 {
		msg["clientCustomMap"] = m.Data
	}
	return msg
}

// Send implements provider.Sender.
func (s *sender) Send(ctx context.Context, t provider.Target, m pipeline.Message) provider.Result {
	if m.Title == "" && m.Body == "" {
		return provider.Result{Class: provider.BadRequest, Detail: "vivo sends notifications only"}
	}
	if !provider.SingleToken(t.Token) {
		return provider.Result{Class: provider.Invalid, Detail: "vivo: not a single regId"}
	}
	if until := time.Unix(s.paused.Load(), 0); s.o.Now().Before(until) {
		return provider.Result{Class: provider.Retryable, RetryAfter: until.Sub(s.o.Now()), Detail: "vivo: past the daily total"}
	}
	access, minted, err := s.tokens.Get(ctx)
	if errors.Is(err, tokens.ErrRefused) {
		return provider.Result{Class: provider.Credential, Detail: "vivo: the app key was refused"}
	}
	if err != nil {
		return provider.Result{Class: provider.Retryable, Detail: "auth token unavailable"}
	}
	rp, err := s.post(ctx, "/message/send", s.message(t, m), access)
	if err != nil {
		return provider.Result{Class: provider.Retryable, Detail: "request failed"}
	}
	detail := "vivo " + strconv.Itoa(rp.status) + " " + strconv.Itoa(rp.a.Result)
	switch {
	case rp.status == http.StatusTooManyRequests || rp.status >= 500:
		return provider.Result{Class: provider.Retryable, RetryAfter: provider.RetryAfter(rp.retryAfter), Detail: detail}
	case rp.status != http.StatusOK || !rp.ok:
		return provider.Result{Class: provider.BadRequest, Detail: detail}
	case rp.a.Result == 0 && rp.a.InvalidUser != nil:
		detail += " invalid user " + strconv.Itoa(rp.a.InvalidUser.Status)
		// 1 is also how another app's credential answers; 2 includes notifications turned
		// off, which the app's next registration undoes (it reactivates the device).
		if st := rp.a.InvalidUser.Status; st >= 1 && st <= 3 {
			return s.trust.Gone(detail)
		}
		return provider.Result{Class: provider.BadRequest, Detail: detail}
	case rp.a.Result == 0:
		s.trust.Delivered()
		return provider.Result{Class: provider.Sent, MessageID: rp.a.TaskID}
	case rp.a.Result == codeDuplicate:
		return provider.Result{Class: provider.Sent, MessageID: "duplicate"}
	case rp.a.Result == codeDailyMax:
		until := provider.NextMidnightInChina(s.o.Now())
		s.paused.Store(until.Unix())
		return provider.Result{Class: provider.Retryable, RetryAfter: until.Sub(s.o.Now()), Detail: detail}
	case rp.a.Result == codeGone:
		return s.trust.Gone(detail)
	case rp.a.Result == codeAuth:
		return s.tokens.Refused(access, minted, s.trust.Trusted(), detail)
	case slices.Contains(retryableCodes, rp.a.Result):
		return provider.Result{Class: provider.Retryable, Detail: detail}
	default:
		return provider.Result{Class: provider.BadRequest, Detail: detail}
	}
}
