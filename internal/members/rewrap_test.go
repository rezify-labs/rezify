package members_test

import (
	"context"
	"testing"

	"github.com/google/uuid"

	"github.com/rezify-labs/rezify/internal/members"
	"github.com/rezify-labs/rezify/internal/secrets"
	"github.com/rezify-labs/rezify/internal/store/db"
	"github.com/rezify-labs/rezify/internal/store/storetest"
)

func TestRewrapTOTP(t *testing.T) {
	st := storetest.Get(t)
	ctx := context.Background()
	oldKey, newKey := secrets.GenerateKey(), secrets.GenerateKey()
	old, _ := secrets.ParseKeyRing("1:" + oldKey)
	both, _ := secrets.ParseKeyRing("2:" + newKey + ",1:" + oldKey)
	onlyNew, _ := secrets.ParseKeyRing("2:" + newKey)
	h, _ := members.HashPassword("correct horse battery")
	id := uuid.Must(uuid.NewV7())
	sealed, err := old.Seal([]byte("totp secret"), members.TOTPAAD(id))
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Admin(ctx, func(q *db.Queries) error {
		if _, err := q.CreateMember(ctx, db.CreateMemberParams{ID: id, Email: "rw-" + id.String() + "@example.com", PasswordHash: h}); err != nil {
			return err
		}
		v := int32(1)
		_, err := q.SetPendingTOTP(ctx, db.SetPendingTOTPParams{ID: id, TotpSealed: sealed, TotpKeyVersion: &v})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	n, err := members.RewrapTOTP(ctx, st, both, "test")
	if err != nil || n < 1 {
		t.Fatalf("rewrapped %d: %v", n, err)
	}
	var m db.Member
	_ = st.Admin(ctx, func(q *db.Queries) error { m, err = q.GetMember(ctx, id); return err })
	if p, err := onlyNew.Open(m.TotpSealed, members.TOTPAAD(id)); err != nil || string(p) != "totp secret" || *m.TotpKeyVersion != 2 {
		t.Fatalf("after rotation: %q %v, version %d", p, err, *m.TotpKeyVersion)
	}
	if n, err := members.RewrapTOTP(ctx, st, both, "test"); err != nil || n != 0 {
		t.Fatalf("a second run rewrapped %d: %v", n, err)
	}
}
