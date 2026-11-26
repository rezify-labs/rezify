package cli

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/rezify-labs/rezify/internal/members"
	"github.com/rezify-labs/rezify/internal/store"
	"github.com/rezify-labs/rezify/internal/store/db"
)

// stdin is where passwords are read from; tests replace it.
var stdin io.Reader = os.Stdin

// readPassword reads one line. The password never appears in arguments, so it is not
// in shell history or the process list.
func readPassword() (string, error) {
	line, err := bufio.NewReader(io.LimitReader(stdin, members.MaxPassword+2)).ReadString('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return "", err
	}
	return strings.TrimRight(line, "\r\n"), nil
}

var errNoMember = errors.New("no member has this email")

// memberAdmin runs create-owner, reset-password and reset-totp.
func memberAdmin(ctx context.Context, st *store.Store, cmd, rawEmail string, stdout io.Writer) error {
	email, err := members.NormalizeEmail(rawEmail)
	if err != nil {
		return err
	}
	if cmd == "reset-totp" {
		return st.Admin(ctx, func(q *db.Queries) error {
			m, err := memberByEmail(ctx, q, email)
			if err != nil {
				return err
			}
			if _, err := q.ResetMemberTOTP(ctx, m.ID); err != nil {
				return err
			}
			if _, err := q.RevokeMemberSessions(ctx, m.ID); err != nil {
				return err
			}
			if err := memberAudit(ctx, q, "member.totp_reset", m.ID); err != nil {
				return err
			}
			_, err = fmt.Fprintln(stdout, "TOTP removed and sessions ended; the member signs in with their password and can enrol again")
			return err
		})
	}
	if _, err := fmt.Fprintln(stdout, "password (one line on stdin, 12 to 1,024 bytes):"); err != nil {
		return err
	}
	pw, err := readPassword()
	if err != nil {
		return err
	}
	hash, err := members.HashPassword(pw)
	if err != nil {
		return err
	}
	return st.Admin(ctx, func(q *db.Queries) error {
		if cmd == "create-owner" {
			id := uuid.Must(uuid.NewV7())
			if _, err := q.CreateMember(ctx, db.CreateMemberParams{ID: id, Email: email, PasswordHash: hash, Owner: true}); err != nil {
				return fmt.Errorf("create owner (does a member with this email exist?): %w", err)
			}
			if err := memberAudit(ctx, q, "member.created", id); err != nil {
				return err
			}
			_, err := fmt.Fprintf(stdout, "owner %s created\n", id)
			return err
		}
		m, err := memberByEmail(ctx, q, email)
		if err != nil {
			return err
		}
		if _, err := q.SetMemberPassword(ctx, db.SetMemberPasswordParams{ID: m.ID, PasswordHash: hash}); err != nil {
			return err
		}
		if _, err := q.RevokeMemberSessions(ctx, m.ID); err != nil {
			return err
		}
		if err := memberAudit(ctx, q, "member.password_reset", m.ID); err != nil {
			return err
		}
		_, err = fmt.Fprintln(stdout, "password changed and sessions ended")
		return err
	})
}

func memberByEmail(ctx context.Context, q *db.Queries, email string) (db.Member, error) {
	m, err := q.GetMemberByEmail(ctx, email)
	if errors.Is(err, pgx.ErrNoRows) {
		return m, errNoMember
	}
	return m, err
}

func memberAudit(ctx context.Context, q *db.Queries, action string, id uuid.UUID) error {
	return q.AppendAudit(ctx, db.AppendAuditParams{
		ID: uuid.Must(uuid.NewV7()), ActorType: "system", ActorID: "cli",
		Action: action, Target: "member:" + id.String(), Meta: json.RawMessage(`{}`),
	})
}
