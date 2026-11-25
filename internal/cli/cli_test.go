package cli

import (
	"bytes"
	"context"
	"io"
	"strings"
	"testing"
)

func TestRunVersion(t *testing.T) {
	var out bytes.Buffer
	if err := Run(context.Background(), []string{"version"}, &out, io.Discard); err != nil {
		t.Fatalf("version: %v", err)
	}
	if !strings.HasPrefix(out.String(), "rezify dev (") {
		t.Fatalf("version output = %q", out.String())
	}
}

func TestRunRejectsUnknownCommand(t *testing.T) {
	err := Run(context.Background(), []string{"nope"}, io.Discard, io.Discard)
	if err == nil || !strings.Contains(err.Error(), `"nope"`) {
		t.Fatalf("err = %v, want unknown command error", err)
	}
}

func TestRunWithoutCommandFails(t *testing.T) {
	if err := Run(context.Background(), nil, io.Discard, io.Discard); err == nil {
		t.Fatal("want error when no command is given")
	}
}
