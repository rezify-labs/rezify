package config

import (
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/rezify-labs/rezify/internal/secrets"
)

func env(m map[string]string) func(string) string {
	return func(k string) string { return m[k] }
}

func TestDefaultsWithMemoryDriver(t *testing.T) {
	c, err := Load(env(map[string]string{"REZIFY_QUEUE_DRIVER": "memory"}))
	if err != nil {
		t.Fatal(err)
	}
	if c.HTTPAddr != "127.0.0.1:8080" || c.LogLevel != slog.LevelInfo || c.QueueDriver != QueueMemory || c.ShutdownTimeout != 30*time.Second {
		t.Fatalf("unexpected defaults: %+v", c)
	}
}

func TestRedisDriverNeedsURL(t *testing.T) {
	_, err := Load(env(nil))
	if err == nil || !strings.Contains(err.Error(), "REZIFY_REDIS_URL") {
		t.Fatalf("err = %v, want REZIFY_REDIS_URL error", err)
	}
}

func TestValidRedisConfig(t *testing.T) {
	c, err := Load(env(map[string]string{
		"REZIFY_REDIS_URL":        "rediss://:pw@redis.internal:6380/0",
		"REZIFY_LOG_LEVEL":        "debug",
		"REZIFY_HTTP_ADDR":        "127.0.0.1:9000",
		"REZIFY_SHUTDOWN_TIMEOUT": "45s",
	}))
	if err != nil {
		t.Fatal(err)
	}
	if c.QueueDriver != QueueRedis || c.LogLevel != slog.LevelDebug || c.HTTPAddr != "127.0.0.1:9000" || c.ShutdownTimeout != 45*time.Second {
		t.Fatalf("unexpected config: %+v", c)
	}
}

func TestReportsEveryProblemAtOnce(t *testing.T) {
	_, err := Load(env(map[string]string{
		"REZIFY_LOG_LEVEL":        "loud",
		"REZIFY_QUEUE_DRIVER":     "kafka",
		"REZIFY_SHUTDOWN_TIMEOUT": "-1s",
	}))
	if err == nil {
		t.Fatal("want error")
	}
	for _, name := range []string{"REZIFY_LOG_LEVEL", "REZIFY_QUEUE_DRIVER", "REZIFY_SHUTDOWN_TIMEOUT"} {
		if !strings.Contains(err.Error(), name) {
			t.Errorf("error does not mention %s: %v", name, err)
		}
	}
}

func TestErrorsNeverEchoSecrets(t *testing.T) {
	_, err := Load(env(map[string]string{"REZIFY_REDIS_URL": "http://:s3cret-pass@host:6379"}))
	if err == nil {
		t.Fatal("want error for non-redis scheme")
	}
	if strings.Contains(err.Error(), "s3cret-pass") {
		t.Fatalf("error leaks the secret: %v", err)
	}
}

func TestDatabaseURLValidation(t *testing.T) {
	c, err := Load(env(map[string]string{"REZIFY_QUEUE_DRIVER": "memory", "REZIFY_DATABASE_URL": "postgres://rezify:pw@db:5432/rezify"}))
	if err != nil || c.DatabaseURL == "" {
		t.Fatalf("valid URL rejected: %v", err)
	}
	_, err = Load(env(map[string]string{"REZIFY_QUEUE_DRIVER": "memory", "REZIFY_DATABASE_URL": "mysql://u:hunter2@db/x"}))
	if err == nil || !strings.Contains(err.Error(), "REZIFY_DATABASE_URL") || strings.Contains(err.Error(), "hunter2") {
		t.Fatalf("err = %v", err)
	}
}

func TestMasterKeys(t *testing.T) {
	key := secrets.GenerateKey()
	c, err := Load(env(map[string]string{"REZIFY_QUEUE_DRIVER": "memory", "REZIFY_MASTER_KEYS": "3:" + key}))
	if err != nil || c.MasterKeys == nil || c.MasterKeys.Current() != 3 {
		t.Fatalf("inline keys: %v", err)
	}
	file := filepath.Join(t.TempDir(), "keys")
	if err := os.WriteFile(file, []byte("4:"+key+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	c, err = Load(env(map[string]string{"REZIFY_QUEUE_DRIVER": "memory", "REZIFY_MASTER_KEYS_FILE": file}))
	if err != nil || c.MasterKeys.Current() != 4 {
		t.Fatalf("keys file: %v", err)
	}
	for name, e := range map[string]map[string]string{
		"both set":     {"REZIFY_MASTER_KEYS": "1:" + key, "REZIFY_MASTER_KEYS_FILE": file},
		"short key":    {"REZIFY_MASTER_KEYS": "1:" + key[:20]},
		"missing file": {"REZIFY_MASTER_KEYS_FILE": filepath.Join(t.TempDir(), "nope")},
	} {
		e["REZIFY_QUEUE_DRIVER"] = "memory"
		_, err := Load(env(e))
		if err == nil {
			t.Errorf("%s: accepted", name)
			continue
		}
		if strings.Contains(err.Error(), key[:20]) {
			t.Errorf("%s: error leaks key material: %v", name, err)
		}
	}
}

func TestTLSModes(t *testing.T) {
	key := secrets.GenerateKey()
	base := func(extra map[string]string) map[string]string {
		m := map[string]string{"REZIFY_QUEUE_DRIVER": "memory"}
		for k, v := range extra {
			m[k] = v
		}
		return m
	}
	ok := map[string]map[string]string{
		"default loopback":      {},
		"public behind a proxy": {"REZIFY_HTTP_ADDR": ":8080", "REZIFY_TLS_BEHIND_PROXY": "true", "REZIFY_TRUSTED_PROXIES": "10.0.0.0/8"},
		"file":                  {"REZIFY_HTTP_ADDR": ":443", "REZIFY_TLS_MODE": "file", "REZIFY_TLS_CERT_FILE": "c", "REZIFY_TLS_KEY_FILE": "k"},
		"acme":                  {"REZIFY_HTTP_ADDR": ":443", "REZIFY_TLS_MODE": "acme", "REZIFY_TLS_DOMAINS": "push.example.com", "REZIFY_TLS_ACME_ACCEPT_TOS": "true", "REZIFY_DATABASE_URL": "postgres://u@h/d", "REZIFY_MASTER_KEYS": "1:" + key},
		"ipv6 loopback":         {"REZIFY_HTTP_ADDR": "[::1]:8080"},
		"localhost":             {"REZIFY_HTTP_ADDR": "localhost:8080"},
	}
	for name, e := range ok {
		if _, err := Load(env(base(e))); err != nil {
			t.Errorf("%s rejected: %v", name, err)
		}
	}
	bad := map[string]map[string]string{
		"plain on all interfaces":   {"REZIFY_HTTP_ADDR": ":8080"},
		"plain on a public ip":      {"REZIFY_HTTP_ADDR": "203.0.113.5:8080"},
		"file without key":          {"REZIFY_TLS_MODE": "file", "REZIFY_TLS_CERT_FILE": "c"},
		"acme without tos":          {"REZIFY_TLS_MODE": "acme", "REZIFY_TLS_DOMAINS": "a.example", "REZIFY_DATABASE_URL": "postgres://u@h/d", "REZIFY_MASTER_KEYS": "1:" + key},
		"acme without database":     {"REZIFY_TLS_MODE": "acme", "REZIFY_TLS_DOMAINS": "a.example", "REZIFY_TLS_ACME_ACCEPT_TOS": "true"},
		"acme wildcard":             {"REZIFY_TLS_MODE": "acme", "REZIFY_TLS_DOMAINS": "*.example.com", "REZIFY_TLS_ACME_ACCEPT_TOS": "true", "REZIFY_DATABASE_URL": "postgres://u@h/d", "REZIFY_MASTER_KEYS": "1:" + key},
		"acme plain-http directory": {"REZIFY_TLS_MODE": "acme", "REZIFY_TLS_DOMAINS": "a.example", "REZIFY_TLS_ACME_ACCEPT_TOS": "true", "REZIFY_DATABASE_URL": "postgres://u@h/d", "REZIFY_MASTER_KEYS": "1:" + key, "REZIFY_TLS_ACME_DIRECTORY": "http://ca.local/dir"},
		"unknown mode":              {"REZIFY_TLS_MODE": "ssl"},
	}
	for name, e := range bad {
		if _, err := Load(env(base(e))); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
}

func TestTrustedProxies(t *testing.T) {
	base := map[string]string{"REZIFY_QUEUE_DRIVER": "memory", "REZIFY_HTTP_ADDR": ":8080", "REZIFY_TLS_BEHIND_PROXY": "true"}
	with := func(v string) map[string]string {
		m := map[string]string{"REZIFY_TRUSTED_PROXIES": v}
		for k, x := range base {
			m[k] = x
		}
		return m
	}
	if _, err := Load(env(base)); err == nil || !strings.Contains(err.Error(), "REZIFY_TRUSTED_PROXIES") {
		t.Fatalf("behind a proxy without trusted proxies: err = %v", err)
	}
	c, err := Load(env(with("10.0.0.0/8, 192.168.1.1")))
	if err != nil || len(c.TrustedProxies) != 2 {
		t.Fatalf("trusted proxies = %v, %v", c.TrustedProxies, err)
	}
	if c, err := Load(env(with("none"))); err != nil || len(c.TrustedProxies) != 0 {
		t.Fatalf("none = %v, %v", c.TrustedProxies, err)
	}
	for _, bad := range []string{"0.0.0.0/0", "10.0.0.0/8,proxy.internal"} {
		if _, err := Load(env(with(bad))); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}

func TestRateLimits(t *testing.T) {
	c, err := Load(env(map[string]string{"REZIFY_QUEUE_DRIVER": "memory"}))
	if err != nil {
		t.Fatal(err)
	}
	if !c.RateLimits.PerIP.Valid() || !c.RateLimits.AuthFailures.Valid() || !c.RateLimits.PerKey.Valid() || !c.RateLimits.PerDevice.Valid() ||
		!c.RateLimits.ClientPerIP.Valid() || !c.RateLimits.ClientAuthFailures.Valid() || !c.RateLimits.ClientPerEnv.Valid() ||
		!c.RateLimits.DashboardPerIP.Valid() || !c.RateLimits.DashboardLoginFailures.Valid() || !c.RateLimits.DashboardMemberFailures.Valid() {
		t.Fatalf("defaults leave a limit off: %+v", c.RateLimits)
	}
	c, err = Load(env(map[string]string{
		"REZIFY_QUEUE_DRIVER":             "memory",
		"REZIFY_RATE_LIMIT_PER_IP":        "off",
		"REZIFY_RATE_LIMIT_AUTH_FAILURES": " 0.5 , 10 ",
		"REZIFY_RATE_LIMIT_PER_KEY":       "300,600",
		"REZIFY_RATE_LIMIT_PER_DEVICE":    "1,3",

		"REZIFY_RATE_LIMIT_CLIENT_PER_ENV": "50,500",
	}))
	if err != nil {
		t.Fatal(err)
	}
	if c.RateLimits.PerIP.Valid() || c.RateLimits.AuthFailures.Rate != 0.5 || c.RateLimits.AuthFailures.Burst != 10 || c.RateLimits.PerKey.Rate != 300 || c.RateLimits.PerKey.Burst != 600 || c.RateLimits.PerDevice.Burst != 3 || c.RateLimits.ClientPerEnv.Burst != 500 {
		t.Fatalf("parsed limits = %+v", c.RateLimits)
	}
	for _, bad := range []string{"100", "0,10", "10,0", "-1,5", "abc,5", "10,5.5", "NaN,5", "Inf,5", "1e9,5", "10,100000000", "1e-10,1", "200000,1", "0.001,87"} {
		if _, err := Load(env(map[string]string{"REZIFY_QUEUE_DRIVER": "memory", "REZIFY_RATE_LIMIT_PER_KEY": bad})); err == nil || !strings.Contains(err.Error(), "REZIFY_RATE_LIMIT_PER_KEY") {
			t.Errorf("%q: err = %v", bad, err)
		}
	}
}

// The test provider URL points every HTTP provider at a fake. It must be loopback, so a
// misconfigured install cannot send device tokens to another host.
func TestTestProviderURLIsLoopbackOnly(t *testing.T) {
	for v, ok := range map[string]bool{
		"http://127.0.0.1:9005": true, "http://localhost:9005": true, "http://[::1]:9005": true, "http://127.0.0.1:9005/": true,
		"http://10.0.0.5:9005": false, "https://fakes.example.org": false, "ftp://127.0.0.1": false,
		"http://127.0.0.1:9005/path": false, "http://user@127.0.0.1:9005": false, "not a url": false,
		"http://localhost.evil.com:9005": false, "http://127.0.0.1.nip.io:9005": false,
	} {
		c, err := Load(env(map[string]string{"REZIFY_QUEUE_DRIVER": "memory", "REZIFY_TEST_PROVIDER_URL": v}))
		if ok && (err != nil || c.TestProviderURL != strings.TrimSuffix(v, "/")) {
			t.Errorf("%s refused: %v", v, err)
		}
		if !ok && err == nil {
			t.Errorf("%s accepted", v)
		}
		if err != nil && strings.Contains(err.Error(), v) {
			t.Errorf("error echoes the value: %v", err)
		}
	}
	if c, _ := Load(env(map[string]string{"REZIFY_QUEUE_DRIVER": "memory"})); c.TestProviderURL != "" {
		t.Fatal("set by default")
	}
}

func TestWebhookAllowPrivate(t *testing.T) {
	for v, want := range map[string]bool{"": false, "false": false, "true": true} {
		c, err := Load(env(map[string]string{"REZIFY_QUEUE_DRIVER": "memory", "REZIFY_WEBHOOK_ALLOW_PRIVATE": v}))
		if err != nil || c.WebhookAllowPrivate != want {
			t.Errorf("%q: %v, %v; want %v", v, c.WebhookAllowPrivate, err, want)
		}
	}
	if _, err := Load(env(map[string]string{"REZIFY_QUEUE_DRIVER": "memory", "REZIFY_WEBHOOK_ALLOW_PRIVATE": "yes"})); err == nil || !strings.Contains(err.Error(), "REZIFY_WEBHOOK_ALLOW_PRIVATE") {
		t.Fatalf("an invalid value: %v", err)
	}
}

func TestRealtimeLimits(t *testing.T) {
	load := func(v string) (Config, error) {
		return Load(func(k string) string {
			return map[string]string{"REZIFY_QUEUE_DRIVER": "memory", "REZIFY_REALTIME_MAX_STREAMS": v}[k]
		})
	}
	if c, err := load(""); err != nil || c.RealtimeMaxStreams != 20_000 || c.RealtimeMaxStreamsPerIP != 1000 {
		t.Errorf("defaults %d %d %v", c.RealtimeMaxStreams, c.RealtimeMaxStreamsPerIP, err)
	}
	if c, err := load("50000"); err != nil || c.RealtimeMaxStreams != 50_000 {
		t.Errorf("%d %v", c.RealtimeMaxStreams, err)
	}
	for _, v := range []string{"0", "-1", "x", "1000001"} {
		if _, err := load(v); err == nil || strings.Contains(err.Error(), v+" ") {
			t.Errorf("%s: %v", v, err)
		}
	}
}
