package members

import (
	"strings"
	"testing"
	"time"
)

func TestPasswordRoundTrip(t *testing.T) {
	h, err := HashPassword("correct horse battery")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(h, "$argon2id$v=19$m=65536,t=1,p=4$") {
		t.Fatalf("hash %q is not a PHC argon2id string with the chosen parameters", h)
	}
	if !CheckPassword(h, "correct horse battery") {
		t.Fatal("the right password was refused")
	}
	for _, wrong := range []string{"", "correct horse batter", "correct horse battery ", "CORRECT HORSE BATTERY"} {
		if CheckPassword(h, wrong) {
			t.Errorf("wrong password %q accepted", wrong)
		}
	}
	h2, _ := HashPassword("correct horse battery")
	if h == h2 {
		t.Fatal("two hashes of one password are equal: the salt is not random")
	}
}

func TestPasswordLength(t *testing.T) {
	for _, p := range []string{"", "short", strings.Repeat("x", 11), strings.Repeat("x", 1025)} {
		if _, err := HashPassword(p); err == nil {
			t.Errorf("password of %d bytes accepted", len(p))
		}
	}
	if _, err := HashPassword(strings.Repeat("x", 1024)); err != nil {
		t.Errorf("1,024-byte password refused: %v", err)
	}
}

func TestCheckPasswordRefusesMalformedHashes(t *testing.T) {
	good, _ := HashPassword("correct horse battery")
	parts := strings.Split(good, "$")
	for _, h := range []string{
		"", "plain", "$argon2i$v=19$m=65536,t=1,p=4$" + parts[4] + "$" + parts[5],
		"$argon2id$v=18$m=65536,t=1,p=4$" + parts[4] + "$" + parts[5],
		"$argon2id$v=19$m=999999999,t=1,p=4$" + parts[4] + "$" + parts[5], // a planted hash must not exhaust memory
		"$argon2id$v=19$m=65536,t=99,p=4$" + parts[4] + "$" + parts[5],
		"$argon2id$v=19$m=65536,t=1,p=4$!!$" + parts[5],
		"$argon2id$v=19$m=65536,t=1,p=4$" + parts[4] + "$",
	} {
		if CheckPassword(h, "correct horse battery") {
			t.Errorf("malformed hash %q accepted", h)
		}
	}
}

// RFC 6238 appendix B, SHA-1, 8 digits; Rezify uses the last 6 of the same truncation.
func TestTOTPVectors(t *testing.T) {
	secret := []byte("12345678901234567890")
	for _, v := range []struct {
		unix int64
		code string
	}{
		{59, "94287082"}, {1111111109, "07081804"}, {1111111111, "14050471"},
		{1234567890, "89005924"}, {2000000000, "69279037"}, {20000000000, "65353130"},
	} {
		got := totpCode(secret, uint64(v.unix/30)) //nolint:gosec // positive
		if want := v.code[2:]; got != want {
			t.Errorf("t=%d: code %s, want %s", v.unix, got, want)
		}
	}
}

func TestVerifyTOTP(t *testing.T) {
	secret := []byte("12345678901234567890")
	now := time.Unix(1111111111, 0)
	step := uint64(now.Unix() / 30) //nolint:gosec // positive
	if s, ok := VerifyTOTP(secret, totpCode(secret, step), now, 0); !ok || s != step {
		t.Fatalf("current code refused (step %d, %v)", s, ok)
	}
	for _, d := range []int64{-1, 1} {
		at := uint64(int64(step) + d) //nolint:gosec // positive
		if _, ok := VerifyTOTP(secret, totpCode(secret, at), now, 0); !ok {
			t.Errorf("code one step %+d refused", d)
		}
	}
	for _, d := range []int64{-2, 2} {
		at := uint64(int64(step) + d) //nolint:gosec // positive
		if _, ok := VerifyTOTP(secret, totpCode(secret, at), now, 0); ok {
			t.Errorf("code %+d steps away accepted", d)
		}
	}
	// A code works once: a step at or before the last one accepted is refused.
	if _, ok := VerifyTOTP(secret, totpCode(secret, step), now, step); ok {
		t.Error("a used code was accepted again")
	}
	if _, ok := VerifyTOTP(secret, totpCode(secret, step-1), now, step); ok {
		t.Error("an older code was accepted after a newer one")
	}
	for _, c := range []string{"", "12345", "1234567", "abcdef", " 12345"} {
		if _, ok := VerifyTOTP(secret, c, now, 0); ok {
			t.Errorf("malformed code %q accepted", c)
		}
	}
}

func TestNewTOTPSecret(t *testing.T) {
	s, uri, err := NewTOTPSecret("Rezify", "a@example.com")
	if err != nil {
		t.Fatal(err)
	}
	if len(s) != 20 {
		t.Fatalf("secret of %d bytes, want 20", len(s))
	}
	if !strings.HasPrefix(uri, "otpauth://totp/Rezify:a@example.com?") || !strings.Contains(uri, "secret=") ||
		!strings.Contains(uri, "issuer=Rezify") {
		t.Fatalf("provisioning URI %q", uri)
	}
}

func TestTokens(t *testing.T) {
	a, ha, err := NewToken()
	if err != nil {
		t.Fatal(err)
	}
	b, _, _ := NewToken()
	if a == b || len(a) < 40 {
		t.Fatalf("tokens %q %q", a, b)
	}
	if string(HashToken(a)) != string(ha) || string(HashToken(b)) == string(ha) {
		t.Fatal("token hash does not match its token")
	}
}

func TestNormalizeEmail(t *testing.T) {
	if e, err := NormalizeEmail("  Alice@Example.COM "); err != nil || e != "alice@example.com" {
		t.Fatalf("got %q %v", e, err)
	}
	for _, bad := range []string{"", "alice", "@example.com", "alice@", "a b@example.com", "a@b@c", strings.Repeat("a", 250) + "@x.io", "a\x00@x.io"} {
		if _, err := NormalizeEmail(bad); err == nil {
			t.Errorf("email %q accepted", bad)
		}
	}
}
