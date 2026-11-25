// Package config loads Rezify's settings from REZIFY_* environment variables.
package config

import (
	"errors"
	"log/slog"
	"net/url"
	"os"
	"strings"
	"time"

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
}

// Load reads settings through getenv and reports every problem at once, so an operator
// fixes the whole file in one pass. Messages name the variable, never its value,
// because values such as REZIFY_REDIS_URL can hold passwords.
func Load(getenv func(string) string) (Config, error) {
	c := Config{
		HTTPAddr:        ":8080",
		LogLevel:        slog.LevelInfo,
		QueueDriver:     QueueRedis,
		ShutdownTimeout: 30 * time.Second,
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
