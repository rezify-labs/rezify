package cli

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/rezify-labs/rezify/internal/members"
	"github.com/rezify-labs/rezify/internal/store/db"
	"github.com/rezify-labs/rezify/internal/store/storetest"
)

func TestAdminMembers(t *testing.T) {
	st := storetest.Get(t)
	t.Setenv("REZIFY_QUEUE_DRIVER", "memory")
	t.Setenv("REZIFY_DATABASE_URL", storetest.URL(t))
	ctx := context.Background()
	run := func(input string, args ...string) (string, error) {
		var out bytes.Buffer
		stdin = strings.NewReader(input)
		err := Run(ctx, append([]string{"admin"}, args...), &out, &out)
		return out.String(), err
	}
	email := "Owner-" + uuid.NewString() + "@Example.com"
	if _, err := run("short\n", "create-owner", email); err == nil {
		t.Fatal("a short password was accepted")
	}
	out, err := run("correct horse battery\n", "create-owner", email)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out, "correct horse battery") {
		t.Fatal("the password was echoed")
	}
	var m db.Member
	if err := st.Admin(ctx, func(q *db.Queries) error {
		m, err = q.GetMemberByEmail(ctx, strings.ToLower(email))
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if !m.Owner || !members.CheckPassword(m.PasswordHash, "correct horse battery") {
		t.Fatalf("owner %v, password stored %v", m.Owner, members.CheckPassword(m.PasswordHash, "correct horse battery"))
	}
	if _, err := run("correct horse battery\n", "create-owner", email); err == nil {
		t.Fatal("a second member with the same email was created")
	}

	// Recovery: a new password ends every session; reset-totp removes the second factor.
	if err := st.Admin(ctx, func(q *db.Queries) error {
		_, err := q.SetPendingTOTP(ctx, db.SetPendingTOTPParams{ID: m.ID, TotpSealed: []byte("x"), TotpKeyVersion: ptr(int32(1))})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := run("another long password\n", "reset-password", email); err != nil {
		t.Fatal(err)
	}
	if _, err := run("", "reset-totp", email); err != nil {
		t.Fatal(err)
	}
	_ = st.Admin(ctx, func(q *db.Queries) error { m, err = q.GetMember(ctx, m.ID); return err })
	if !members.CheckPassword(m.PasswordHash, "another long password") || m.TotpSealed != nil {
		t.Fatalf("after recovery: password changed %v, TOTP cleared %v", members.CheckPassword(m.PasswordHash, "another long password"), m.TotpSealed == nil)
	}
	if _, err := run("another long password\n", "reset-password", "nobody@example.com"); err == nil {
		t.Fatal("resetting an unknown member succeeded")
	}
}

func ptr[T any](v T) *T { return &v }
