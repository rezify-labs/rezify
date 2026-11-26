// Package members holds the cryptography of dashboard login: Argon2id passwords, TOTP
// second factors and session tokens (spec 9.5). It touches no database.
package members

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha1" //nolint:gosec // RFC 6238 TOTP is defined on HMAC-SHA-1, which stays sound as a MAC
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base32"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"time"

	"golang.org/x/crypto/argon2"
)

// Argon2id parameters: RFC 9106's second recommended setting. They are stored in each
// hash, so raising them later leaves old hashes readable.
const (
	argonMemory  = 64 * 1024 // KiB
	argonTime    = 1
	argonThreads = 4
	argonSalt    = 16
	argonKey     = 32

	MinPassword = 12
	MaxPassword = 1024
)

// ErrPassword is returned for a password outside the allowed length.
var ErrPassword = fmt.Errorf("a password must be %d to %d bytes", MinPassword, MaxPassword)

// HashPassword returns an Argon2id hash in PHC string form.
func HashPassword(password string) (string, error) {
	if len(password) < MinPassword || len(password) > MaxPassword {
		return "", ErrPassword
	}
	salt := make([]byte, argonSalt)
	if _, err := rand.Read(salt); err != nil {
		return "", err
	}
	key := argon2.IDKey([]byte(password), salt, argonTime, argonMemory, argonThreads, argonKey)
	b64 := base64.RawStdEncoding
	return fmt.Sprintf("$argon2id$v=%d$m=%d,t=%d,p=%d$%s$%s", argon2.Version, argonMemory, argonTime, argonThreads,
		b64.EncodeToString(salt), b64.EncodeToString(key)), nil
}

// dummyHash is checked when no member has the email, so an unknown address costs the
// same time as a wrong password.
var dummyHash = func() string {
	h, err := HashPassword("rezify-no-such-member-password")
	if err != nil {
		panic(err)
	}
	return h
}()

// CheckDummy spends the time of one password check and always fails.
func CheckDummy(password string) bool {
	CheckPassword(dummyHash, password)
	return false
}

// CheckPassword reports whether password matches hash. Parameters are read from the
// hash but bounded, so a hash planted in the database cannot make a check exhaust
// memory or time.
func CheckPassword(hash, password string) bool {
	parts := strings.Split(hash, "$")
	if len(parts) != 6 || parts[0] != "" || parts[1] != "argon2id" || parts[2] != "v=19" {
		return false
	}
	var m, t uint32
	var p uint8
	if n, err := fmt.Sscanf(parts[3], "m=%d,t=%d,p=%d", &m, &t, &p); err != nil || n != 3 {
		return false
	}
	if m < 8*1024 || m > 256*1024 || t < 1 || t > 10 || p < 1 || p > 16 ||
		parts[3] != fmt.Sprintf("m=%d,t=%d,p=%d", m, t, p) {
		return false
	}
	b64 := base64.RawStdEncoding
	salt, err := b64.DecodeString(parts[4])
	if err != nil || len(salt) < 8 || len(salt) > 64 {
		return false
	}
	want, err := b64.DecodeString(parts[5])
	if err != nil || len(want) < 16 || len(want) > 64 {
		return false
	}
	if len(password) > MaxPassword {
		return false
	}
	got := argon2.IDKey([]byte(password), salt, t, m, p, uint32(len(want))) //nolint:gosec // bounded above
	return subtle.ConstantTimeCompare(got, want) == 1
}

// TOTP (RFC 6238): HMAC-SHA-1, 30-second steps, 6 digits.
const (
	totpStep   = 30
	totpDigits = 6
	totpSecret = 20
)

// NewTOTPSecret returns a random secret and its otpauth:// provisioning URI.
func NewTOTPSecret(issuer, account string) ([]byte, string, error) {
	s := make([]byte, totpSecret)
	if _, err := rand.Read(s); err != nil {
		return nil, "", err
	}
	enc := base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(s)
	v := url.Values{}
	v.Set("secret", enc)
	v.Set("issuer", issuer)
	v.Set("algorithm", "SHA1")
	v.Set("digits", strconv.Itoa(totpDigits))
	v.Set("period", strconv.Itoa(totpStep))
	label := url.PathEscape(issuer) + ":" + url.PathEscape(account)
	return s, "otpauth://totp/" + label + "?" + v.Encode(), nil
}

func totpCode(secret []byte, step uint64) string {
	var msg [8]byte
	binary.BigEndian.PutUint64(msg[:], step)
	mac := hmac.New(sha1.New, secret)
	mac.Write(msg[:])
	sum := mac.Sum(nil)
	off := sum[len(sum)-1] & 0x0f
	v := binary.BigEndian.Uint32(sum[off:off+4]) & 0x7fffffff
	return fmt.Sprintf("%06d", v%1_000_000)
}

// VerifyTOTP checks code against the steps around now. A code is accepted once: steps
// at or before lastStep (the last one accepted) are refused. It returns the step to
// store as the new lastStep.
func VerifyTOTP(secret []byte, code string, now time.Time, lastStep uint64) (uint64, bool) {
	if len(code) != totpDigits {
		return 0, false
	}
	for _, c := range code {
		if c < '0' || c > '9' {
			return 0, false
		}
	}
	cur := uint64(now.Unix() / totpStep) //nolint:gosec // after 1970
	ok, found := 0, uint64(0)
	for _, s := range []uint64{cur - 1, cur, cur + 1} {
		// Every candidate is compared, so timing does not reveal which step matched.
		if subtle.ConstantTimeCompare([]byte(totpCode(secret, s)), []byte(code)) == 1 && s > lastStep {
			ok, found = 1, s
		}
	}
	return found, ok == 1
}

// NewToken returns a random session or CSRF token and the SHA-256 hash to store.
func NewToken() (string, []byte, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", nil, err
	}
	t := base64.RawURLEncoding.EncodeToString(b)
	return t, HashToken(t), nil
}

// HashToken is the stored form of a token.
func HashToken(t string) []byte {
	s := sha256.Sum256([]byte(t))
	return s[:]
}

// ErrEmail is returned for an address Rezify will not store.
var ErrEmail = errors.New("not a valid email address")

// NormalizeEmail trims and lowercases an address and checks its shape. Only the shape:
// there is no email channel yet to prove the address is the member's.
func NormalizeEmail(s string) (string, error) {
	e := strings.ToLower(strings.TrimSpace(s))
	local, domain, ok := strings.Cut(e, "@")
	if !ok || local == "" || domain == "" || strings.Contains(domain, "@") || len(e) > 254 || len(local) > 64 {
		return "", ErrEmail
	}
	for _, r := range e {
		if r <= ' ' || r == 0x7f {
			return "", ErrEmail
		}
	}
	return e, nil
}
