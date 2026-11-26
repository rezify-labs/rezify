// Package xiaomi sends through Xiaomi MiPush's server API (/v3/message/regid), the push
// service Xiaomi, Redmi and POCO phones keep alive. The app secret authenticates each
// request; there is no access token.
//
// MiPush runs separate servers per region, and a device's token works only on its
// region's server, so the credential names the region of the app's users.
package xiaomi

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/rezify-labs/rezify/internal/pipeline"
	"github.com/rezify-labs/rezify/internal/provider"
)

// Hosts are MiPush's servers by region.
var Hosts = map[string]string{
	"china":  "https://api.xmpush.xiaomi.com",
	"global": "https://sgp-api.xmpush.global.xiaomi.com", // every region below excepted
	"europe": "https://fr-api.xmpush.global.xiaomi.com",  // the EEA and the UK
	"russia": "https://ru-api.xmpush.global.xiaomi.com",
	"india":  "https://idmb-api.xmpush.global.xiaomi.com",
}

// Options configures the sender; tests point it at the fake MiPush.
type Options struct {
	Endpoint string // overrides the region's host
	Client   *http.Client
	Now      func() time.Time
}

// Credential is a MiPush app's server secret.
type Credential struct {
	AppSecret   string `json:"app_secret"`
	PackageName string `json:"package_name"`
	Region      string `json:"region"`               // china, global, europe, russia or india
	ChannelID   string `json:"channel_id,omitempty"` // a notification channel registered with Xiaomi
}

var (
	secretRE  = regexp.MustCompile(`^[\x21-\x7e]{1,256}$`)
	packageRE = regexp.MustCompile(`^[a-zA-Z][a-zA-Z0-9_]*(\.[a-zA-Z][a-zA-Z0-9_]*)+$`)
	channelRE = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,64}$`)
)

// Parse checks a credential file.
func Parse(b []byte) (Credential, error) {
	var c Credential
	if err := json.Unmarshal(b, &c); err != nil {
		return c, errors.New(`xiaomi: the credential must be JSON: {"app_secret","package_name","region"}`)
	}
	switch {
	case !secretRE.MatchString(c.AppSecret):
		return c, errors.New("xiaomi: app_secret must be 1 to 256 printable characters, without spaces")
	case len(c.PackageName) > 255 || !packageRE.MatchString(c.PackageName):
		return c, errors.New("xiaomi: package_name must be the app's Android package, such as com.example.app")
	case Hosts[c.Region] == "":
		return c, errors.New("xiaomi: region must be china, global, europe, russia or india")
	case c.ChannelID != "" && !channelRE.MatchString(c.ChannelID):
		return c, errors.New("xiaomi: channel_id must be up to 64 letters, digits, '_', '.' or '-'")
	}
	return c, nil
}

// Fingerprint names a credential for people without revealing it.
func Fingerprint(c Credential) string { return "package " + c.PackageName + ", region " + c.Region }

// New returns a factory for MiPush senders.
func New(o Options) provider.Factory {
	if o.Client == nil {
		o.Client = provider.Client() // no redirects: every request carries the secret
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
		return &sender{o: o, c: c, url: host + "/v3/message/regid"}, nil
	}
}

type sender struct {
	o     Options
	c     Credential
	url   string
	trust provider.Trust // 20301 is a gone token only once the credential has delivered

	mu      sync.Mutex
	refused time.Time // a never-delivered app secret was refused: fail fast for a minute
}

// Answer codes that change what Rezify does.
const (
	codeAuth          = 21301
	codeInvalidTarget = 20301
)

var (
	retryableCodes  = []int64{10001, 10002, 10003, 10009, 10022, 10023, 10024, 10027, 22101}
	credentialCodes = []int64{10004, 10005, 10014, 10026, 22000, 22001, 22002, 22004, 22006, 22007, 22008, 22021, 22022}
)

func (s *sender) form(t provider.Target, m pipeline.Message) url.Values {
	f := url.Values{
		"registration_id":         {t.Token},
		"restricted_package_name": {s.c.PackageName},
		"time_to_live":            {"86400000"},
		"notify_id":               {strconv.Itoa(int(provider.NotifyID(t.CollapseID)))},
	}
	if len(m.Data) > 0 {
		d, _ := json.Marshal(m.Data)
		f.Set("payload", string(d))
	}
	if m.Title == "" && m.Body == "" {
		f.Set("pass_through", "1") // a data message for the app
		return f
	}
	title, body := m.Title, m.Body
	if title == "" {
		title = body
	}
	if body == "" {
		body = title
	}
	// MiPush refuses a title over 50 or a description over 128 characters.
	f.Set("pass_through", "0")
	f.Set("notify_type", "-1")
	f.Set("title", provider.Shorten(title, 50))
	f.Set("description", provider.Shorten(body, 128))
	f.Set("extra.notify_effect", "1") // open the app
	if s.c.ChannelID != "" {
		f.Set("extra.channel_id", s.c.ChannelID)
	}
	return f
}

// Send implements provider.Sender.
func (s *sender) Send(ctx context.Context, t provider.Target, m pipeline.Message) provider.Result {
	if !provider.SingleToken(t.Token) {
		// MiPush splits registration_id on commas: such a token would reach every device
		// it lists. No real registration id holds one.
		return provider.Result{Class: provider.Invalid, Detail: "xiaomi: not a single registration id"}
	}
	s.mu.Lock()
	refused := !s.refused.IsZero() && s.o.Now().Sub(s.refused) < time.Minute
	s.mu.Unlock()
	if refused {
		return provider.Result{Class: provider.Credential, Detail: "xiaomi 21301 the app secret was refused"}
	}
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, s.url, strings.NewReader(s.form(t, m).Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded;charset=UTF-8")
	req.Header.Set("Authorization", "key="+s.c.AppSecret)
	resp, err := s.o.Client.Do(req)
	if err != nil {
		return provider.Result{Class: provider.Retryable, Detail: "request failed"}
	}
	defer func() { _ = resp.Body.Close() }()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	var a struct {
		Code    int64  `json:"code"`
		TraceID string `json:"trace_id"`
		Data    struct {
			ID        string `json:"id"`
			BadRegIDs string `json:"bad_regids"`
		} `json:"data"`
	}
	parsed := json.Unmarshal(raw, &a) == nil
	detail := "xiaomi " + strconv.Itoa(resp.StatusCode) + " " + strconv.FormatInt(a.Code, 10)
	switch {
	case resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500:
		return provider.Result{Class: provider.Retryable, RetryAfter: provider.RetryAfter(resp.Header.Get("Retry-After")), Detail: detail}
	case resp.StatusCode != http.StatusOK || !parsed:
		return provider.Result{Class: provider.BadRequest, Detail: detail}
	case a.Code == 0 && slices.Contains(strings.Split(a.Data.BadRegIDs, ","), t.Token):
		return s.trust.Gone(detail + " bad_regids")
	case a.Code == 0:
		s.trust.Delivered()
		id := a.Data.ID
		if id == "" {
			id = a.TraceID
		}
		return provider.Result{Class: provider.Sent, MessageID: id}
	case a.Code == codeInvalidTarget:
		return s.trust.Gone(detail)
	case a.Code == codeAuth:
		// Only a secret that has never delivered is refused for every send: once it has,
		// the answer may be about this device, and anyone can register one.
		if !s.trust.Trusted() {
			s.mu.Lock()
			s.refused = s.o.Now()
			s.mu.Unlock()
		}
		return provider.Result{Class: provider.Credential, Detail: detail}
	case slices.Contains(credentialCodes, a.Code):
		return provider.Result{Class: provider.Credential, Detail: detail}
	case slices.Contains(retryableCodes, a.Code):
		return provider.Result{Class: provider.Retryable, Detail: detail}
	default:
		return provider.Result{Class: provider.BadRequest, Detail: detail}
	}
}
