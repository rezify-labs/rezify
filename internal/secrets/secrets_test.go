package secrets

import (
	"bytes"
	"errors"
	"strings"
	"testing"
)

func ring(t *testing.T, spec string) *KeyRing {
	t.Helper()
	r, err := ParseKeyRing(spec)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

var (
	k1 = GenerateKey()
	k2 = GenerateKey()
)

func TestSealOpenRoundTrip(t *testing.T) {
	r := ring(t, "1:"+k1)
	secret := []byte(`{"type":"service_account","private_key":"-----BEGIN PRIVATE KEY-----..."}`)
	sealed, err := r.Seal(secret, []byte("cred-1"))
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(sealed, []byte("private_key")) {
		t.Fatal("sealed blob contains plaintext")
	}
	got, err := r.Open(sealed, []byte("cred-1"))
	if err != nil || !bytes.Equal(got, secret) {
		t.Fatalf("Open = %q, %v", got, err)
	}
}

func TestSealIsRandomized(t *testing.T) {
	r := ring(t, "1:"+k1)
	a, _ := r.Seal([]byte("same"), nil)
	b, _ := r.Seal([]byte("same"), nil)
	if bytes.Equal(a, b) {
		t.Fatal("two seals of the same plaintext are identical; data keys or nonces are reused")
	}
}

// A blob copied onto another row (another credential, another environment) must not open.
func TestWrongAADFails(t *testing.T) {
	r := ring(t, "1:"+k1)
	sealed, _ := r.Seal([]byte("fcm secret"), []byte("env-A|cred-1"))
	if _, err := r.Open(sealed, []byte("env-B|cred-1")); !errors.Is(err, ErrDecrypt) {
		t.Fatalf("Open with another row's AAD: err = %v, want ErrDecrypt", err)
	}
}

func TestTamperingFails(t *testing.T) {
	r := ring(t, "1:"+k1)
	sealed, _ := r.Seal([]byte("apns key"), []byte("aad"))
	for i := range sealed {
		if i < 8 {
			continue // header: version changes are covered by TestUnknownVersion
		}
		bad := bytes.Clone(sealed)
		bad[i] ^= 0x01
		if _, err := r.Open(bad, []byte("aad")); err == nil {
			t.Fatalf("flipping byte %d went unnoticed", i)
		}
	}
}

func TestUnknownVersion(t *testing.T) {
	sealed, _ := ring(t, "1:"+k1).Seal([]byte("x"), nil)
	if _, err := ring(t, "2:"+k2).Open(sealed, nil); !errors.Is(err, ErrUnknownKeyVersion) {
		t.Fatalf("err = %v, want ErrUnknownKeyVersion", err)
	}
}

func TestRotation(t *testing.T) {
	old := ring(t, "1:"+k1)
	sealed, _ := old.Seal([]byte("rotate me"), []byte("aad"))

	both := ring(t, "2:"+k2+",1:"+k1) // first entry is the current key
	if both.Current() != 2 {
		t.Fatalf("current = %d, want 2", both.Current())
	}
	rewrapped, changed, err := both.Rewrap(sealed, []byte("aad"))
	if err != nil || !changed {
		t.Fatalf("Rewrap: changed=%v err=%v", changed, err)
	}
	if v, _ := KeyVersion(rewrapped); v != 2 {
		t.Fatalf("rewrapped under version %d, want 2", v)
	}
	if _, changed, _ := both.Rewrap(rewrapped, []byte("aad")); changed {
		t.Fatal("rewrapping a current blob should be a no-op")
	}
	onlyNew := ring(t, "2:"+k2) // the old key can be retired after rotation
	got, err := onlyNew.Open(rewrapped, []byte("aad"))
	if err != nil || string(got) != "rotate me" {
		t.Fatalf("Open after rotation = %q, %v", got, err)
	}
	if _, _, err := both.Rewrap(sealed, []byte("wrong")); !errors.Is(err, ErrDecrypt) {
		t.Fatalf("Rewrap must verify AAD: err = %v", err)
	}
}

func TestParseKeyRingRejectsBadSpecs(t *testing.T) {
	short := "AAAA"
	for _, spec := range []string{
		"",
		"1:" + short,           // not 32 bytes
		"0:" + k1,              // version must be positive
		"x:" + k1,              // version must be a number
		"1:" + k1 + ",1:" + k2, // duplicate version
		"1:not-base64!!",       // bad encoding
		k1,                     // missing version
		"1:" + k1 + ",2:" + k1, // the same key under two versions
		"2147483648:" + k1,     // does not fit the integer column
	} {
		_, err := ParseKeyRing(spec)
		if err == nil {
			t.Errorf("spec %q accepted", spec)
			continue
		}
		if strings.Contains(err.Error(), k1) || strings.Contains(err.Error(), k2) {
			t.Errorf("error for %q leaks key material: %v", spec, err)
		}
	}
}

func FuzzOpenNeverPanics(f *testing.F) {
	r, _ := ParseKeyRing("1:" + k1)
	good, _ := r.Seal([]byte("seed"), nil)
	f.Add(good)
	f.Add([]byte{})
	f.Add([]byte("rzs1"))
	f.Fuzz(func(t *testing.T, b []byte) {
		_, _ = r.Open(b, nil)
	})
}

// GCM breaks if a nonce repeats under the same key. Every data key is new, but the master
// key wraps them all, so its nonces must never repeat.
func TestMasterKeyNoncesNeverRepeat(t *testing.T) {
	r := ring(t, "1:"+k1)
	seen := map[string]bool{}
	for range 2000 {
		s, _ := r.Seal([]byte("x"), nil)
		p, err := parse(s)
		if err != nil {
			t.Fatal(err)
		}
		if seen[string(p.dekNonce)] {
			t.Fatal("master-key nonce repeated")
		}
		seen[string(p.dekNonce)] = true
	}
}
