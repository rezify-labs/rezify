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
	if c.HTTPAddr != ":8080" || c.LogLevel != slog.LevelInfo || c.QueueDriver != QueueMemory || c.ShutdownTimeout != 30*time.Second {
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
