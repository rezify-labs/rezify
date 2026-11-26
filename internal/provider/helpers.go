package provider

import (
	"errors"
	"hash/fnv"
	"net/http"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
)

// Trust records a credential's deliveries. Several providers answer "token not found"
// both for a gone token and, for every device, when the credential belongs to another
// app. Before the credential has delivered, such an answer cannot be told from a setup
// mistake, so it must not deactivate devices. After, it is trusted only while
// deliveries keep up with gone answers: with another app's credential, one real token
// of that app (anyone can register one) would otherwise unlock every deactivation.
type Trust struct {
	delivered atomic.Int64
	gone      atomic.Int64 // gone answers since the first delivery
}

// Delivered records a delivery through the credential.
func (t *Trust) Delivered() { t.delivered.Add(1) }

// Trusted reports whether the credential has delivered.
func (t *Trust) Trusted() bool { return t.delivered.Load() > 0 }

// Gone classifies a "token not found" answer: invalid while the credential's deliveries
// are at least its gone answers since its first delivery, a bad request otherwise.
func (t *Trust) Gone(detail string) Result {
	if t.delivered.Load() == 0 {
		return Result{Class: BadRequest, Detail: detail + " (not deactivated: this credential has not delivered yet)"}
	}
	if t.gone.Add(1) > t.delivered.Load() {
		return Result{Class: BadRequest, Detail: detail + " (not deactivated: more gone tokens than deliveries)"}
	}
	return Result{Class: Invalid, Detail: detail}
}

// ErrRefusedAddress is how a client that dials only public addresses refuses another:
// the request was never sent, and retrying cannot help.
var ErrRefusedAddress = errors.New("the push server's address is not public")

// Client is an HTTP client for a provider's fixed hosts: a 10 s timeout, and redirects
// never followed, since a 307 would re-send a request (and the secret it may carry) to
// another host.
func Client() *http.Client {
	return &http.Client{Timeout: 10 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}}
}

// RetryAfter reads a Retry-After in seconds, bounded to an hour.
func RetryAfter(v string) time.Duration {
	n, err := strconv.Atoi(strings.TrimSpace(v))
	if err != nil || n <= 0 {
		return 0
	}
	return min(time.Duration(n)*time.Second, time.Hour)
}

// Shorten cuts s to at most n characters (runes), for providers that count characters.
func Shorten(s string, n int) string {
	i := 0
	for j := range s {
		if i == n {
			return s[:j]
		}
		i++
	}
	return s
}

// ShortenWidth cuts s to at most units, counting an ASCII character as one and any
// other as two, as vivo counts its limits.
func ShortenWidth(s string, units int) string {
	n := 0
	for j, r := range s {
		w := 1
		if r > 0x7f {
			w = 2
		}
		if n+w > units {
			return s[:j]
		}
		n += w
	}
	return s
}

// china is Beijing time (no daylight saving), when the vendors' daily quotas reset.
var china = time.FixedZone("CST", 8*3600)

// NextMidnightInChina is the next midnight in Beijing after t.
func NextMidnightInChina(t time.Time) time.Time {
	c := t.In(china)
	return time.Date(c.Year(), c.Month(), c.Day()+1, 0, 0, 0, 0, china)
}

// NotifyID turns a collapse id into the positive 31-bit number some providers use to
// replace a notification already shown.
func NotifyID(collapse string) int32 {
	h := fnv.New32a()
	_, _ = h.Write([]byte(collapse))
	return int32(h.Sum32()%(1<<31-1)) + 1 //nolint:gosec // below 2^31 by the modulo
}

// Code cuts a provider's answer code to a short, log-safe detail.
func Code(s string) string { return Shorten(s, 16) }

// SingleToken reports whether token can name exactly one device. Some providers take a
// list in one field (MiPush splits registration_id on commas), so a registered token
// holding a separator would send one notification to every device it lists.
func SingleToken(token string) bool {
	return token != "" && !strings.ContainsFunc(token, func(r rune) bool {
		return r == ',' || r == ';' || r <= ' ' || r >= 0x7f // every vendor token is printable ASCII
	})
}
