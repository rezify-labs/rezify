// Package secrets seals provider credentials with envelope encryption.
//
// Every secret gets its own random 256-bit data key and is encrypted with AES-256-GCM.
// The data key is then encrypted ("wrapped") with a versioned master key from the
// KeyRing. Rotating the master key re-wraps only the small data keys; the secrets
// themselves are never decrypted to disk or re-encrypted.
//
// Callers pass associated data (AAD) naming the row a secret belongs to. A sealed blob
// copied onto another row, or another environment, then fails to open.
//
// Sealed layout: "rzs1" | key version (uint32, big endian) | data-key nonce (12) |
// wrapped data key (48) | data nonce (12) | ciphertext with tag.
package secrets

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"strconv"
	"strings"
)

const (
	magic      = "rzs1"
	keyLen     = 32
	nonceLen   = 12
	tagLen     = 16
	wrappedLen = keyLen + tagLen
	headerLen  = len(magic) + 4
	minSealed  = headerLen + nonceLen + wrappedLen + nonceLen + tagLen
)

// Errors never contain key material or plaintext.
var (
	ErrDecrypt           = errors.New("secrets: cannot decrypt (wrong key, wrong context or tampered data)")
	ErrUnknownKeyVersion = errors.New("secrets: sealed with a master key version that is not configured")
	ErrMalformed         = errors.New("secrets: malformed sealed data")
)

// KeyRing holds the master keys. The first configured key is the one new secrets use;
// older versions stay only so existing secrets can be opened and re-wrapped.
type KeyRing struct {
	current uint32
	keys    map[uint32]cipher.AEAD
}

// GenerateKey returns a new random master key in the form ParseKeyRing expects.
func GenerateKey() string {
	return base64.StdEncoding.EncodeToString(random(keyLen))
}

// ParseKeyRing reads "<version>:<base64 key>[,<version>:<base64 key>...]", current first,
// for example "2:NEWKEY,1:OLDKEY" during a rotation.
func ParseKeyRing(spec string) (*KeyRing, error) {
	spec = strings.TrimSpace(spec)
	if spec == "" {
		return nil, errors.New("secrets: no master keys configured")
	}
	r := &KeyRing{keys: map[uint32]cipher.AEAD{}}
	seen := map[string]bool{}
	for i, part := range strings.Split(spec, ",") {
		vs, b64, ok := strings.Cut(strings.TrimSpace(part), ":")
		if !ok {
			return nil, fmt.Errorf("secrets: master key entry %d must look like <version>:<base64 key>", i+1)
		}
		v64, err := strconv.ParseUint(vs, 10, 31) // stored as a PostgreSQL integer
		if err != nil || v64 == 0 {
			return nil, fmt.Errorf("secrets: master key entry %d needs a positive integer version", i+1)
		}
		v := uint32(v64)
		key, err := base64.StdEncoding.DecodeString(b64)
		if err != nil || len(key) != keyLen {
			return nil, fmt.Errorf("secrets: master key version %d must be %d random bytes in base64", v, keyLen)
		}
		if _, dup := r.keys[v]; dup {
			return nil, fmt.Errorf("secrets: master key version %d appears twice", v)
		}
		if seen[string(key)] {
			return nil, fmt.Errorf("secrets: master key version %d reuses another version's key", v)
		}
		seen[string(key)] = true
		r.keys[v] = newAEAD(key)
		if i == 0 {
			r.current = v
		}
	}
	return r, nil
}

// Current is the master key version new secrets are sealed with.
func (r *KeyRing) Current() uint32 { return r.current }

// Seal encrypts plaintext for the row named by aad.
func (r *KeyRing) Seal(plaintext, aad []byte) ([]byte, error) {
	dek := random(keyLen)
	defer clear(dek)
	out := make([]byte, 0, minSealed+len(plaintext))
	out = append(out, magic...)
	out = binary.BigEndian.AppendUint32(out, r.current)
	out = r.wrap(out, r.current, dek, aad)
	nonce := random(nonceLen)
	out = append(out, nonce...)
	return newAEAD(dek).Seal(out, nonce, plaintext, aad), nil
}

// Open decrypts a sealed secret for the row named by aad.
func (r *KeyRing) Open(sealed, aad []byte) ([]byte, error) {
	p, err := parse(sealed)
	if err != nil {
		return nil, err
	}
	dek, err := r.unwrap(p, aad)
	if err != nil {
		return nil, err
	}
	defer clear(dek)
	plaintext, err := newAEAD(dek).Open(nil, p.dataNonce, p.ciphertext, aad)
	if err != nil {
		return nil, ErrDecrypt
	}
	return plaintext, nil
}

// Rewrap re-encrypts the data key under the current master key. It reports false when
// the secret already uses the current key. The secret itself is never decrypted.
func (r *KeyRing) Rewrap(sealed, aad []byte) ([]byte, bool, error) {
	p, err := parse(sealed)
	if err != nil {
		return nil, false, err
	}
	dek, err := r.unwrap(p, aad) // also proves the AAD matches before anything is rewritten
	if err != nil {
		return nil, false, err
	}
	defer clear(dek)
	if p.version == r.current {
		return sealed, false, nil
	}
	out := make([]byte, 0, len(sealed))
	out = append(out, magic...)
	out = binary.BigEndian.AppendUint32(out, r.current)
	out = r.wrap(out, r.current, dek, aad)
	out = append(out, p.dataNonce...)
	out = append(out, p.ciphertext...)
	return out, true, nil
}

// KeyVersion reports which master key version sealed a secret.
func KeyVersion(sealed []byte) (uint32, error) {
	p, err := parse(sealed)
	if err != nil {
		return 0, err
	}
	return p.version, nil
}

type parsed struct {
	version    uint32
	dekNonce   []byte
	wrapped    []byte
	dataNonce  []byte
	ciphertext []byte
}

func parse(sealed []byte) (parsed, error) {
	if len(sealed) < minSealed || string(sealed[:len(magic)]) != magic {
		return parsed{}, ErrMalformed
	}
	b := sealed[len(magic):]
	p := parsed{version: binary.BigEndian.Uint32(b)}
	b = b[4:]
	p.dekNonce, b = b[:nonceLen], b[nonceLen:]
	p.wrapped, b = b[:wrappedLen], b[wrappedLen:]
	p.dataNonce, p.ciphertext = b[:nonceLen], b[nonceLen:]
	return p, nil
}

// The data key's AAD binds it to both the master key version and the row.
func dekAAD(version uint32, aad []byte) []byte {
	b := binary.BigEndian.AppendUint32([]byte("rezify-dek-"), version)
	return append(b, aad...)
}

func (r *KeyRing) wrap(out []byte, version uint32, dek, aad []byte) []byte {
	nonce := random(nonceLen)
	out = append(out, nonce...)
	return r.keys[version].Seal(out, nonce, dek, dekAAD(version, aad))
}

func (r *KeyRing) unwrap(p parsed, aad []byte) ([]byte, error) {
	kek, ok := r.keys[p.version]
	if !ok {
		return nil, ErrUnknownKeyVersion
	}
	dek, err := kek.Open(nil, p.dekNonce, p.wrapped, dekAAD(p.version, aad))
	if err != nil {
		return nil, ErrDecrypt
	}
	return dek, nil
}

func newAEAD(key []byte) cipher.AEAD {
	block, err := aes.NewCipher(key)
	if err != nil {
		panic("secrets: AES key must be 32 bytes") // lengths are checked before this point
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		panic("secrets: GCM unavailable")
	}
	return aead
}

func random(n int) []byte {
	b := make([]byte, n)
	_, _ = rand.Read(b) // crypto/rand never fails on supported platforms
	return b
}
