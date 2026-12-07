// Package config loads Rezify's settings from REZIFY_* environment variables.
package config

import (
	"errors"
	"log/slog"
	"net"
	"net/netip"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"golang.org/x/net/idna"

	"github.com/rezify-labs/rezify/internal/clientip"
	"github.com/rezify-labs/rezify/internal/ratelimit"
	"github.com/rezify-labs/rezify/internal/secrets"
)

// QueueDriver selects the queue implementation (see internal/queue).
type QueueDriver string

// Supported queue drivers. memory loses jobs on restart and is meant for tests and local runs.
const (
	QueueRedis  QueueDriver = "redis"
	QueueMemory QueueDriver = "memory"
)

// Config is the validated process configuration.
type Config struct {
	HTTPAddr        string
	LogLevel        slog.Level
	QueueDriver     QueueDriver
	RedisURL        string
	DatabaseURL     string // runtime role; optional until the API needs it
	MigrationURL    string // owner role, used only by `rezify migrate`
	MasterKeys      *secrets.KeyRing
	ShutdownTimeout time.Duration
	TLS             TLS
	TrustedProxies  []netip.Prefix // proxies whose X-Forwarded-For is believed
	RateLimits      RateLimits
	// Open inbox streams per process, and per client address of it.
	RealtimeMaxStreams      int
	RealtimeMaxStreamsPerIP int
	// TestProviderURL points every HTTP push provider at a fake (load tests). It is
	// loopback-only, so device tokens can never be sent to another host.
	TestProviderURL string
	// WebhookAllowPrivate lets webhook endpoints use plain http and private addresses:
	// local development and tests only (REZIFY_WEBHOOK_ALLOW_PRIVATE=true).
	WebhookAllowPrivate bool
}

// RateLimits are the API's request limits. A zero Limit is switched off.
type RateLimits struct {
	PerIP        ratelimit.Limit // every API request, before authentication
	AuthFailures ratelimit.Limit // failed authentications per client address
	PerKey       ratelimit.Limit // every request, per API key
	PerDevice    ratelimit.Limit // client SDK calls, per push token
	Inbox        ratelimit.Limit // in-app inbox calls, per subscriber

	// Client SDK calls have their own address limits: phones share addresses behind
	// carrier NAT, so these are looser, and they never lock out the server API.
	ClientPerIP        ratelimit.Limit
	ClientAuthFailures ratelimit.Limit
	ClientPerEnv       ratelimit.Limit // one app's client calls from every address

	// Dashboard limits. Failed sign-ins are counted per address and per account.
	DashboardPerIP           ratelimit.Limit
	DashboardLoginFailures   ratelimit.Limit
	DashboardMemberFailures  ratelimit.Limit
	DashboardAccountFailures ratelimit.Limit
	DashboardTestSends       ratelimit.Limit
}

// TLS modes.
const (
	TLSOff  = "off"  // plain HTTP: only on loopback, or behind a TLS proxy
	TLSFile = "file" // certificate and key from files, reloaded when they change
	TLSACME = "acme" // certificates from an ACME CA (Let's Encrypt by default)
)

// TLS configures how Rezify encrypts its own traffic.
type TLS struct {
	Mode          string
	CertFile      string
	KeyFile       string
	Domains       []string
	ACMEEmail     string
	ACMEDirectory string
	BehindProxy   bool
}

// Load reads settings through getenv and reports every problem at once, so an operator
// fixes the whole file in one pass. Messages name the variable, never its value,
// because values such as REZIFY_REDIS_URL can hold passwords.
func Load(getenv func(string) string) (Config, error) {
	c := Config{
		HTTPAddr:        "127.0.0.1:8080", // listening wider needs TLS or a declared proxy
		LogLevel:        slog.LevelInfo,
		QueueDriver:     QueueRedis,
		ShutdownTimeout: 30 * time.Second,

		RealtimeMaxStreams:      20_000,
		RealtimeMaxStreamsPerIP: 1000,

		RateLimits: RateLimits{
			PerIP:        ratelimit.Limit{Rate: 2000, Burst: 4000},
			AuthFailures: ratelimit.Limit{Rate: 2, Burst: 20},
			PerKey:       ratelimit.Limit{Rate: 1000, Burst: 2000},
			PerDevice:    ratelimit.Limit{Rate: 0.2, Burst: 10},
			Inbox:        ratelimit.Limit{Rate: 1, Burst: 30},

			ClientPerIP:        ratelimit.Limit{Rate: 10, Burst: 100},
			ClientAuthFailures: ratelimit.Limit{Rate: 10, Burst: 100},
			ClientPerEnv:       ratelimit.Limit{Rate: 1000, Burst: 10_000},

			DashboardPerIP:           ratelimit.Limit{Rate: 20, Burst: 200},
			DashboardLoginFailures:   ratelimit.Limit{Rate: 0.1, Burst: 10}, // 6 a minute after 10
			DashboardMemberFailures:  ratelimit.Limit{Rate: 0.02, Burst: 5}, // per account and address: about 1 a minute after 5
			DashboardAccountFailures: ratelimit.Limit{Rate: 0.2, Burst: 50}, // failures per account: 12 a minute after 50
			DashboardTestSends:       ratelimit.Limit{Rate: 0.2, Burst: 10}, // 12 a minute after 10
		},
	}
	var errs []error

	if v := getenv("REZIFY_HTTP_ADDR"); v != "" {
		c.HTTPAddr = v
	}
	if v := getenv("REZIFY_LOG_LEVEL"); v != "" {
		if err := c.LogLevel.UnmarshalText([]byte(v)); err != nil {
			errs = append(errs, errors.New("REZIFY_LOG_LEVEL must be debug, info, warn or error"))
		}
	}
	if v := getenv("REZIFY_QUEUE_DRIVER"); v != "" {
		switch QueueDriver(v) {
		case QueueRedis, QueueMemory:
			c.QueueDriver = QueueDriver(v)
		default:
			errs = append(errs, errors.New("REZIFY_QUEUE_DRIVER must be redis or memory"))
		}
	}
	c.RedisURL = getenv("REZIFY_REDIS_URL")
	if c.RedisURL != "" {
		u, err := url.Parse(c.RedisURL)
		if err != nil || (u.Scheme != "redis" && u.Scheme != "rediss") {
			errs = append(errs, errors.New("REZIFY_REDIS_URL must be a redis:// or rediss:// URL"))
		}
	}
	if c.QueueDriver == QueueRedis && c.RedisURL == "" {
		errs = append(errs, errors.New("REZIFY_REDIS_URL is required when REZIFY_QUEUE_DRIVER is redis"))
	}
	switch v := getenv("REZIFY_WEBHOOK_ALLOW_PRIVATE"); v {
	case "", "false":
	case "true":
		c.WebhookAllowPrivate = true
	default:
		errs = append(errs, errors.New("REZIFY_WEBHOOK_ALLOW_PRIVATE must be true or false"))
	}
	if v := getenv("REZIFY_TEST_PROVIDER_URL"); v != "" {
		if loopbackURL(v) {
			c.TestProviderURL = strings.TrimSuffix(v, "/")
		} else {
			errs = append(errs, errors.New("REZIFY_TEST_PROVIDER_URL must be http://127.0.0.1:PORT, http://localhost:PORT or http://[::1]:PORT (fake providers only)"))
		}
	}
	c.DatabaseURL = getenv("REZIFY_DATABASE_URL")
	c.MigrationURL = getenv("REZIFY_MIGRATION_DATABASE_URL")
	for name, v := range map[string]string{"REZIFY_DATABASE_URL": c.DatabaseURL, "REZIFY_MIGRATION_DATABASE_URL": c.MigrationURL} {
		if v == "" {
			continue
		}
		if u, err := url.Parse(v); err != nil || (u.Scheme != "postgres" && u.Scheme != "postgresql") {
			errs = append(errs, errors.New(name+" must be a postgres:// or postgresql:// URL"))
		}
	}
	if ring, err := loadMasterKeys(getenv); err != nil {
		errs = append(errs, err)
	} else {
		c.MasterKeys = ring
	}
	c.TLS, errs = loadTLS(getenv, c, errs)
	errs = loadProxiesAndLimits(getenv, &c, errs)
	if v := getenv("REZIFY_SHUTDOWN_TIMEOUT"); v != "" {
		d, err := time.ParseDuration(v)
		if err != nil || d <= 0 {
			errs = append(errs, errors.New("REZIFY_SHUTDOWN_TIMEOUT must be a positive duration such as 30s"))
		} else {
			c.ShutdownTimeout = d
		}
	}
	return c, errors.Join(errs...)
}

// loadMasterKeys reads the master key ring from REZIFY_MASTER_KEYS or, better for
// production, from the file named by REZIFY_MASTER_KEYS_FILE (for example a mounted
// Kubernetes secret). It returns nil when neither is set. Errors never contain key material.
func loadMasterKeys(getenv func(string) string) (*secrets.KeyRing, error) {
	inline, file := getenv("REZIFY_MASTER_KEYS"), getenv("REZIFY_MASTER_KEYS_FILE")
	spec := inline
	switch {
	case inline != "" && file != "":
		return nil, errors.New("set REZIFY_MASTER_KEYS or REZIFY_MASTER_KEYS_FILE, not both")
	case file != "":
		b, err := os.ReadFile(file) //nolint:gosec // the operator chooses this path
		if err != nil {
			return nil, errors.New("REZIFY_MASTER_KEYS_FILE cannot be read")
		}
		spec = strings.TrimSpace(string(b))
	case inline == "":
		return nil, nil
	}
	ring, err := secrets.ParseKeyRing(spec)
	if err != nil {
		return nil, errors.New("REZIFY_MASTER_KEYS: " + strings.TrimPrefix(err.Error(), "secrets: "))
	}
	return ring, nil
}

// loadTLS reads REZIFY_TLS_* and refuses to serve plain HTTP beyond this machine unless
// the operator declares a TLS proxy in front: otherwise API keys would cross the network
// in clear text.
func loadTLS(getenv func(string) string, c Config, errs []error) (TLS, []error) {
	t := TLS{
		Mode:          strings.ToLower(getenv("REZIFY_TLS_MODE")),
		CertFile:      getenv("REZIFY_TLS_CERT_FILE"),
		KeyFile:       getenv("REZIFY_TLS_KEY_FILE"),
		ACMEEmail:     getenv("REZIFY_TLS_ACME_EMAIL"),
		ACMEDirectory: getenv("REZIFY_TLS_ACME_DIRECTORY"),
		BehindProxy:   getenv("REZIFY_TLS_BEHIND_PROXY") == "true",
	}
	if t.Mode == "" {
		t.Mode = TLSOff
	}
	for _, d := range strings.Split(getenv("REZIFY_TLS_DOMAINS"), ",") {
		if d = strings.TrimSpace(d); d != "" {
			t.Domains = append(t.Domains, d)
		}
	}
	switch t.Mode {
	case TLSOff:
		if !t.BehindProxy && !loopbackOnly(c.HTTPAddr) {
			errs = append(errs, errors.New("REZIFY_HTTP_ADDR listens beyond this machine without TLS: set REZIFY_TLS_MODE to file or acme, or REZIFY_TLS_BEHIND_PROXY=true if a TLS proxy is in front"))
		}
	case TLSFile:
		if t.CertFile == "" || t.KeyFile == "" {
			errs = append(errs, errors.New("REZIFY_TLS_MODE=file needs REZIFY_TLS_CERT_FILE and REZIFY_TLS_KEY_FILE"))
		}
	case TLSACME:
		if len(t.Domains) == 0 {
			errs = append(errs, errors.New("REZIFY_TLS_MODE=acme needs REZIFY_TLS_DOMAINS"))
		}
		for _, d := range t.Domains {
			if !validDomain(d) {
				errs = append(errs, errors.New("REZIFY_TLS_DOMAINS takes plain public host names such as push.example.com (no wildcards, IPs, ports, trailing dots or underscores)"))
				break
			}
		}
		if getenv("REZIFY_TLS_ACME_ACCEPT_TOS") != "true" {
			errs = append(errs, errors.New("REZIFY_TLS_MODE=acme needs REZIFY_TLS_ACME_ACCEPT_TOS=true: you must accept the CA's terms of service"))
		}
		if c.DatabaseURL == "" || c.MasterKeys == nil {
			errs = append(errs, errors.New("REZIFY_TLS_MODE=acme stores certificates in the database, sealed: it needs REZIFY_DATABASE_URL and REZIFY_MASTER_KEYS"))
		}
		if t.ACMEDirectory != "" {
			if u, err := url.Parse(t.ACMEDirectory); err != nil || u.Scheme != "https" {
				errs = append(errs, errors.New("REZIFY_TLS_ACME_DIRECTORY must be an https:// URL"))
			}
		}
	default:
		errs = append(errs, errors.New("REZIFY_TLS_MODE must be off, file or acme"))
	}
	return t, errs
}

// loadProxiesAndLimits reads REZIFY_TRUSTED_PROXIES and REZIFY_RATE_LIMIT_*.
func loadProxiesAndLimits(getenv func(string) string, c *Config, errs []error) []error {
	switch v := strings.TrimSpace(getenv("REZIFY_TRUSTED_PROXIES")); v {
	case "":
		if c.TLS.BehindProxy {
			errs = append(errs, errors.New("REZIFY_TLS_BEHIND_PROXY=true needs REZIFY_TRUSTED_PROXIES: the proxy's addresses or CIDR ranges, so each client is limited by its own address and not the proxy's (use none if the proxy keeps client addresses, as a TCP load balancer does)"))
		}
	case "none":
	default:
		p, err := clientip.ParseTrusted(v)
		if err != nil {
			errs = append(errs, errors.New("REZIFY_TRUSTED_PROXIES: "+err.Error()))
		}
		c.TrustedProxies = p
	}
	for name, l := range map[string]*ratelimit.Limit{
		"REZIFY_RATE_LIMIT_PER_IP":        &c.RateLimits.PerIP,
		"REZIFY_RATE_LIMIT_AUTH_FAILURES": &c.RateLimits.AuthFailures,
		"REZIFY_RATE_LIMIT_PER_KEY":       &c.RateLimits.PerKey,
		"REZIFY_RATE_LIMIT_PER_DEVICE":    &c.RateLimits.PerDevice,
		"REZIFY_RATE_LIMIT_INBOX":         &c.RateLimits.Inbox,

		"REZIFY_RATE_LIMIT_CLIENT_PER_IP":        &c.RateLimits.ClientPerIP,
		"REZIFY_RATE_LIMIT_CLIENT_AUTH_FAILURES": &c.RateLimits.ClientAuthFailures,
		"REZIFY_RATE_LIMIT_CLIENT_PER_ENV":       &c.RateLimits.ClientPerEnv,

		"REZIFY_RATE_LIMIT_DASHBOARD_PER_IP":           &c.RateLimits.DashboardPerIP,
		"REZIFY_RATE_LIMIT_DASHBOARD_LOGIN_FAILURES":   &c.RateLimits.DashboardLoginFailures,
		"REZIFY_RATE_LIMIT_DASHBOARD_MEMBER_FAILURES":  &c.RateLimits.DashboardMemberFailures,
		"REZIFY_RATE_LIMIT_DASHBOARD_ACCOUNT_FAILURES": &c.RateLimits.DashboardAccountFailures,
		"REZIFY_RATE_LIMIT_DASHBOARD_TEST_SENDS":       &c.RateLimits.DashboardTestSends,
	} {
		v := getenv(name)
		if v == "" {
			continue
		}
		parsed, ok := parseLimit(v)
		if !ok {
			errs = append(errs, errors.New(name+" must be RATE,BURST (requests per second from 0.001 to 100000, then the largest burst, at most a day's worth of requests), such as 100,200, or off"))
			continue
		}
		*l = parsed
	}
	for name, n := range map[string]*int{
		"REZIFY_REALTIME_MAX_STREAMS":        &c.RealtimeMaxStreams,
		"REZIFY_REALTIME_MAX_STREAMS_PER_IP": &c.RealtimeMaxStreamsPerIP,
	} {
		v := strings.TrimSpace(getenv(name))
		if v == "" {
			continue
		}
		parsed, err := strconv.Atoi(v)
		if err != nil || parsed < 1 || parsed > 1_000_000 {
			errs = append(errs, errors.New(name+" must be a number from 1 to 1000000"))
			continue
		}
		*n = parsed
	}
	return errs
}

// parseLimit reads "RATE,BURST" or "off".
func parseLimit(v string) (ratelimit.Limit, bool) {
	if strings.TrimSpace(v) == "off" {
		return ratelimit.Limit{}, true
	}
	r, b, ok := strings.Cut(v, ",")
	if !ok {
		return ratelimit.Limit{}, false
	}
	rate, err1 := strconv.ParseFloat(strings.TrimSpace(r), 64)
	burst, err2 := strconv.Atoi(strings.TrimSpace(b))
	l := ratelimit.Limit{Rate: rate, Burst: burst}
	return l, err1 == nil && err2 == nil && l.Valid()
}

// validDomain accepts names an ACME CA can issue for and autocert will serve: lower-case
// ASCII (IDNA round-trip), at least two labels, not an IP, short enough that autocert's
// "+token" and "+rsa" cache names fit their column.
func validDomain(d string) bool {
	ascii, err := idna.Lookup.ToASCII(d)
	return err == nil && ascii == strings.ToLower(d) && strings.Contains(d, ".") &&
		!strings.HasSuffix(d, ".") && net.ParseIP(d) == nil && len(d) <= 240
}

// loopbackOnly reports whether addr accepts connections from this machine only.
func loopbackOnly(addr string) bool {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return false
	}
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// loopbackURL reports whether v is a bare http URL on a loopback host.
func loopbackURL(v string) bool {
	u, err := url.Parse(v)
	if err != nil || u.Scheme != "http" || u.User != nil || (u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.Fragment != "" {
		return false
	}
	if u.Hostname() == "localhost" {
		return true
	}
	a, err := netip.ParseAddr(u.Hostname())
	return err == nil && a.IsLoopback()
}
