package cli

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/rezify-labs/rezify/internal/httpserver"
	"github.com/rezify-labs/rezify/internal/secrets"
)

func TestRunServerServesUntilCancelled(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	quiet := slog.New(slog.DiscardHandler)
	srv := httpserver.New(httpserver.Options{Addr: ln.Addr().String(), Logger: quiet})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- runServer(ctx, srv, ln, 5*time.Second, quiet) }()

	req, _ := http.NewRequestWithContext(context.Background(), http.MethodGet, "http://"+ln.Addr().String()+"/healthz", nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("healthz = %d", resp.StatusCode)
	}

	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("runServer returned %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("server did not stop")
	}
}

func TestServeRejectsBadConfig(t *testing.T) {
	t.Setenv("REZIFY_QUEUE_DRIVER", "bogus")
	err := Run(context.Background(), []string{"serve"}, io.Discard, io.Discard)
	if err == nil || !strings.Contains(err.Error(), "REZIFY_QUEUE_DRIVER") {
		t.Fatalf("err = %v", err)
	}
}

func TestServeNeedsAPIRole(t *testing.T) {
	t.Setenv("REZIFY_QUEUE_DRIVER", "memory")
	err := Run(context.Background(), []string{"serve", "--roles", "worker"}, io.Discard, io.Discard)
	if err == nil || !strings.Contains(err.Error(), "api role") {
		t.Fatalf("err = %v", err)
	}
}

func TestMigrateNeedsDatabaseURL(t *testing.T) {
	t.Setenv("REZIFY_QUEUE_DRIVER", "memory")
	t.Setenv("REZIFY_MIGRATION_DATABASE_URL", "")
	err := Run(context.Background(), []string{"migrate"}, io.Discard, io.Discard)
	if err == nil || !strings.Contains(err.Error(), "REZIFY_MIGRATION_DATABASE_URL") {
		t.Fatalf("err = %v", err)
	}
}

func TestKeysGenerate(t *testing.T) {
	var out bytes.Buffer
	if err := Run(context.Background(), []string{"keys", "generate"}, &out, io.Discard); err != nil {
		t.Fatal(err)
	}
	if _, err := secrets.ParseKeyRing("1:" + strings.TrimSpace(out.String())); err != nil {
		t.Fatalf("generated key is not usable: %v", err)
	}
}

func TestKeysRotateNeedsConfig(t *testing.T) {
	t.Setenv("REZIFY_QUEUE_DRIVER", "memory")
	t.Setenv("REZIFY_DATABASE_URL", "")
	err := Run(context.Background(), []string{"keys", "rotate"}, io.Discard, io.Discard)
	if err == nil || !strings.Contains(err.Error(), "REZIFY_MASTER_KEYS") {
		t.Fatalf("err = %v", err)
	}
}
