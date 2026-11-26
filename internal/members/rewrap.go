package members

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/google/uuid"

	"github.com/rezify-labs/rezify/internal/secrets"
	"github.com/rezify-labs/rezify/internal/store"
	"github.com/rezify-labs/rezify/internal/store/db"
)

// TOTPAAD binds a sealed TOTP secret to its member, so a blob copied to another member
// does not open.
func TOTPAAD(member uuid.UUID) []byte { return []byte("member-totp:" + member.String()) }

// ErrIncomplete reports TOTP secrets that would not open and were left as they were.
var ErrIncomplete = errors.New("some TOTP secrets could not be opened and were not re-wrapped")

// RewrapTOTP moves every member's TOTP secret onto the current master key, a page at a
// time, and returns how many changed. Each update applies only if the row still holds
// what was read, so a new enrolment meanwhile is never overwritten.
func RewrapTOTP(ctx context.Context, st *store.Store, keys *secrets.KeyRing, actor string) (int, error) {
	current := int32(keys.Current()) //nolint:gosec // versions are small positive integers
	total, failed := 0, 0
	after := uuid.Nil
	for {
		var rows []db.ListMembersNeedingTOTPRewrapRow
		done := 0
		err := st.Admin(ctx, func(q *db.Queries) error {
			var err error
			done = 0
			rows, err = q.ListMembersNeedingTOTPRewrap(ctx, db.ListMembersNeedingTOTPRewrapParams{CurrentVersion: current, AfterID: after})
			if err != nil {
				return err
			}
			for _, r := range rows {
				sealed, changed, err := keys.Rewrap(r.TotpSealed, TOTPAAD(r.ID))
				if err != nil {
					failed++
					continue
				}
				if !changed {
					continue
				}
				n, err := q.RewrapMemberTOTP(ctx, db.RewrapMemberTOTPParams{ID: r.ID, TotpSealed: sealed, TotpKeyVersion: &current, OldSealed: r.TotpSealed})
				if err != nil {
					return err
				}
				done += int(n)
			}
			if done == 0 {
				return nil
			}
			meta, _ := json.Marshal(map[string]any{"rewrapped_totp_secrets": done, "to_version": current})
			return q.AppendAudit(ctx, db.AppendAuditParams{
				ID: uuid.Must(uuid.NewV7()), ActorType: "system", ActorID: actor,
				Action: "master_key.rotated", Target: "master_key", Meta: meta,
			})
		})
		if err != nil {
			return total, err
		}
		total += done
		if len(rows) == 0 {
			break
		}
		after = rows[len(rows)-1].ID
	}
	if failed > 0 {
		return total, ErrIncomplete
	}
	return total, nil
}
