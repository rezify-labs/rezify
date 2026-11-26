// Package webpush sends Web Push messages (RFC 8030) to browsers: payloads encrypted
// with aes128gcm (RFC 8291) and authenticated with VAPID (RFC 8292), all on the standard
// library.
//
// A device token is the browser's push subscription: its endpoint URL and keys. The
// endpoint is chosen by whoever registers the device, so it is the one place a client
// could point Rezify's servers at an address of its choosing. Endpoints must be https
// on a known push service (AllowedHosts), are checked when registered and again when
// sent to, and redirects are never followed.
package webpush

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdh"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/rezify-labs/rezify/internal/pipeline"
	"github.com/rezify-labs/rezify/internal/provider"
)

// AllowedHosts are the push services browsers subscribe with. An endpoint's host must
// be one of these exactly; "*." stands for one label (letters, digits and hyphens).
var AllowedHosts = []string{
	"fcm.googleapis.com",                // Chrome, Edge on Android, Opera, Samsung Internet
	"updates.push.services.mozilla.com", // Firefox
	"push.services.mozilla.com",
	"web.push.apple.com",   // Safari
	"*.notify.windows.com", // Edge on Windows (wns2-*.notify.windows.com)
}

// maxTokenLen is the longest token the API stores.
const maxTokenLen = 4096

// errHost is a subscription on a host that is not allowed.
var errHost = errors.New("webpush: the subscription's endpoint is not https on a known push service")

// Subscription is a browser's push subscription, as PushSubscription.toJSON() gives it.
type Subscription struct {
	Endpoint string `json:"endpoint"`
	Keys     struct {
		P256DH string `json:"p256dh"`
		Auth   string `json:"auth"`
	} `json:"keys"`
}

var b64 = base64.RawURLEncoding

func decodeB64(s string) ([]byte, error) {
	return b64.DecodeString(strings.TrimRight(s, "="))
}

// allowedEndpoint reports whether u is https on a known push service, with no
// credentials in it, and puts its host in canonical form: lower case, without port 443.
// A host entry matches on port 443; an entry with a port ("127.0.0.1:8443", for tests)
// matches exactly that host and port.
func allowedEndpoint(u *url.URL, hosts []string) bool {
	if u.Scheme != "https" || u.User != nil || u.Hostname() == "" {
		return false
	}
	h, port := strings.ToLower(u.Hostname()), u.Port()
	if port == "443" {
		port = ""
	}
	for _, a := range hosts {
		var ok bool
		switch {
		case strings.Contains(a, ":"):
			ok = port != "" && h+":"+port == a
		case port != "":
		case strings.HasPrefix(a, "*."):
			label, rest, found := strings.Cut(h, ".")
			ok = found && rest == a[2:] && validLabel(label)
		default:
			ok = h == a
		}
		if ok {
			u.Scheme, u.Host = "https", h
			if port != "" {
				u.Host += ":" + port
			}
			return true
		}
	}
	return false
}

func validLabel(l string) bool {
	if l == "" || len(l) > 63 || l[0] == '-' || l[len(l)-1] == '-' {
		return false
	}
	for _, c := range []byte(l) {
		if (c < 'a' || c > 'z') && (c < '0' || c > '9') && c != '-' {
			return false
		}
	}
	return true
}

// uriChars reports whether s holds only characters a URI may (RFC 3986), all ASCII:
// push services' endpoints never need more, and nothing else then needs escaping in JSON.
func uriChars(s string) bool {
	for _, c := range []byte(s) {
		if (c < 'a' || c > 'z') && (c < 'A' || c > 'Z') && (c < '0' || c > '9') && strings.IndexByte("-._~:/?#[]@!$&'()*+,;=%", c) < 0 {
			return false
		}
	}
	return true
}

// Parse checks a subscription token against hosts (AllowedHosts when nil) and returns
// it with its decoded keys.
func Parse(token string, hosts []string) (Subscription, *ecdh.PublicKey, []byte, error) {
	if hosts == nil {
		hosts = AllowedHosts
	}
	var s Subscription
	if err := json.Unmarshal([]byte(token), &s); err != nil {
		return s, nil, nil, errors.New("webpush: the token is not a push subscription (endpoint and keys)")
	}
	if len(s.Endpoint) > 2048 || !uriChars(s.Endpoint) {
		return s, nil, nil, errors.New("webpush: the subscription's endpoint is not a URL")
	}
	u, err := url.Parse(s.Endpoint)
	if err != nil {
		return s, nil, nil, errors.New("webpush: the subscription's endpoint is not a URL")
	}
	if !allowedEndpoint(u, hosts) {
		return s, nil, nil, errHost
	}
	s.Endpoint = u.String()
	pub, err := decodeB64(s.Keys.P256DH)
	if err != nil {
		return s, nil, nil, errors.New("webpush: the subscription's p256dh key is not base64url")
	}
	ua, err := ecdh.P256().NewPublicKey(pub)
	if err != nil {
		return s, nil, nil, errors.New("webpush: the subscription's p256dh key is not a P-256 point")
	}
	auth, err := decodeB64(s.Keys.Auth)
	if err != nil || len(auth) != 16 {
		return s, nil, nil, errors.New("webpush: the subscription's auth secret must be 16 bytes of base64url")
	}
	return s, ua, auth, nil
}

// Normalize checks a subscription token and returns it in one canonical form, so the
// same subscription sent twice is one device, not two.
func Normalize(token string) (string, error) { return NormalizeFor(token, nil, 2048) }

// NormalizeFor is Normalize against hosts (AllowedHosts when nil), with endpoints of at
// most maxEndpoint bytes.
func NormalizeFor(token string, hosts []string, maxEndpoint int) (string, error) {
	s, ua, auth, err := Parse(token, hosts)
	if err != nil {
		return "", err
	}
	if len(s.Endpoint) > maxEndpoint {
		return "", errors.New("webpush: the subscription's endpoint is too long")
	}
	s.Keys.P256DH, s.Keys.Auth = b64.EncodeToString(ua.Bytes()), b64.EncodeToString(auth)
	var b strings.Builder
	e := json.NewEncoder(&b)
	e.SetEscapeHTML(false)
	_ = e.Encode(s)
	n := strings.TrimSuffix(b.String(), "\n")
	if len(n) > maxTokenLen {
		return "", errors.New("webpush: the subscription is too long")
	}
	return n, nil
}

// recordSize is the aes128gcm record size: one record carries the whole message.
const recordSize = 4096

// p256PointLen is the length of an uncompressed P-256 public key, the header's key id.
const p256PointLen = 65

// maxBody is the largest encrypted body push services must accept (RFC 8030 section 7.2).
const maxBody = 4096

// encrypt seals plaintext for one subscription (RFC 8291). asKey and salt are new for
// every message; they are parameters so the RFC's example can be reproduced exactly.
func encrypt(ua *ecdh.PublicKey, auth []byte, asKey *ecdh.PrivateKey, salt, plaintext []byte) ([]byte, error) {
	shared, err := asKey.ECDH(ua)
	if err != nil {
		return nil, err
	}
	asPub := asKey.PublicKey().Bytes()
	info := append(append([]byte("WebPush: info\x00"), ua.Bytes()...), asPub...)
	ikm, err := hkdf.Key(sha256.New, shared, auth, string(info), 32)
	if err != nil {
		return nil, err
	}
	prk, err := hkdf.Extract(sha256.New, ikm, salt)
	if err != nil {
		return nil, err
	}
	cek, err := hkdf.Expand(sha256.New, prk, "Content-Encoding: aes128gcm\x00", 16)
	if err != nil {
		return nil, err
	}
	nonce, err := hkdf.Expand(sha256.New, prk, "Content-Encoding: nonce\x00", 12)
	if err != nil {
		return nil, err
	}
	block, _ := aes.NewCipher(cek)
	gcm, _ := cipher.NewGCM(block)
	header := make([]byte, 0, 16+4+1+p256PointLen)
	header = append(header, salt...)
	header = binary.BigEndian.AppendUint32(header, recordSize)
	header = append(header, p256PointLen)
	header = append(header, asPub...)
	record := append(append([]byte{}, plaintext...), 0x02) // the last (only) record's delimiter
	return gcm.Seal(header, nonce, record, nil), nil
}

// Credential is an environment's VAPID key pair and contact.
type Credential struct {
	PublicKey  string `json:"public_key"`  // base64url, uncompressed P-256 point: the apps' applicationServerKey
	PrivateKey string `json:"private_key"` // base64url, the 32-byte P-256 scalar
	Subject    string `json:"subject"`     // mailto: or https:, for push services to contact you
}

// Generate makes a new VAPID credential.
func Generate(subject string) (Credential, error) {
	if !validSubject(subject) {
		return Credential{}, errors.New("webpush: the subject must be a mailto: or https: URL")
	}
	k, err := ecdh.P256().GenerateKey(rand.Reader)
	if err != nil {
		return Credential{}, err
	}
	return Credential{PublicKey: b64.EncodeToString(k.PublicKey().Bytes()), PrivateKey: b64.EncodeToString(k.Bytes()), Subject: subject}, nil
}

func validSubject(s string) bool {
	u, err := url.Parse(s)
	return err == nil && len(s) <= 256 && (u.Scheme == "mailto" && u.Opaque != "" || u.Scheme == "https" && u.Host != "")
}

// ParseCredential checks a VAPID credential file and returns its signing key.
func ParseCredential(b []byte) (Credential, *ecdsa.PrivateKey, error) {
	var c Credential
	if err := json.Unmarshal(b, &c); err != nil {
		return c, nil, errors.New("webpush: the credential is not JSON with public_key, private_key and subject")
	}
	if !validSubject(c.Subject) {
		return c, nil, errors.New("webpush: the subject must be a mailto: or https: URL")
	}
	raw, err := decodeB64(c.PrivateKey)
	if err != nil {
		return c, nil, errors.New("webpush: private_key is not base64url")
	}
	k, err := ecdsa.ParseRawPrivateKey(elliptic.P256(), raw)
	if err != nil {
		return c, nil, errors.New("webpush: private_key is not a P-256 key")
	}
	own, _ := k.PublicKey.Bytes()
	if pub, err := decodeB64(c.PublicKey); err != nil || !bytes.Equal(pub, own) {
		return c, nil, errors.New("webpush: public_key does not belong to private_key")
	}
	return c, k, nil
}

// Fingerprint names a credential for people: its public key and subject.
func Fingerprint(c Credential) string { return "VAPID key " + c.PublicKey + ", " + c.Subject }

// Options configures the sender; tests point it at the fake push service.
type Options struct {
	AllowedHosts []string // nil: AllowedHosts
	// Hosts, if set, is read at each send instead of AllowedHosts (an admin's list);
	// false means the list is not known yet, and the send is retried.
	Hosts func() ([]string, bool)
	// MaxRetryAfter caps a push service's Retry-After (0: an hour). A job can mix push
	// services, and its retry waits for the longest one.
	MaxRetryAfter time.Duration
	Client        *http.Client
	Now           func() time.Time
}

// New returns a factory for Web Push senders.
func New(o Options) provider.Factory {
	if o.AllowedHosts == nil {
		o.AllowedHosts = AllowedHosts
	}
	if o.Client == nil {
		o.Client = &http.Client{Timeout: 10 * time.Second}
	}
	// Redirects are never followed: they could lead outside the allowed push services.
	c := *o.Client
	c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	o.Client = &c
	if o.Now == nil {
		o.Now = time.Now
	}
	return func(credential []byte) (provider.Sender, error) {
		c, key, err := ParseCredential(credential)
		if err != nil {
			return nil, err
		}
		return &sender{o: o, c: c, key: key, jwts: map[string]vapid{}}, nil
	}
}

type vapid struct {
	jwt     string
	expires time.Time
}

type sender struct {
	o   Options
	c   Credential
	key *ecdsa.PrivateKey

	mu   sync.Mutex
	jwts map[string]vapid // by audience (push service origin)
}

// vapidLife is how long a VAPID token is valid; push services refuse more than 24h.
const vapidLife = 12 * time.Hour

// authorization returns the VAPID header for a push service origin, reusing a token
// until an hour before it expires.
// Signing happens outside the lock, so a renewal never holds up other sends.
func (s *sender) authorization(audience string) (string, error) {
	now := s.o.Now()
	s.mu.Lock()
	v, ok := s.jwts[audience]
	s.mu.Unlock()
	if ok && now.Before(v.expires.Add(-time.Hour)) {
		return v.jwt, nil
	}
	h, _ := json.Marshal(map[string]string{"typ": "JWT", "alg": "ES256"})
	c, _ := json.Marshal(map[string]any{"aud": audience, "exp": now.Add(vapidLife).Unix(), "sub": s.c.Subject})
	unsigned := b64.EncodeToString(h) + "." + b64.EncodeToString(c)
	sum := sha256.Sum256([]byte(unsigned))
	r, sv, err := ecdsa.Sign(rand.Reader, s.key, sum[:])
	if err != nil {
		return "", err
	}
	raw := make([]byte, 64)
	r.FillBytes(raw[:32])
	sv.FillBytes(raw[32:])
	auth := "vapid t=" + unsigned + "." + b64.EncodeToString(raw) + ", k=" + s.c.PublicKey
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.jwts) > 256 { // a few push services, and Windows' WNS servers
		clear(s.jwts)
	}
	s.jwts[audience] = vapid{jwt: auth, expires: now.Add(vapidLife)}
	return auth, nil
}

// payload is what the app's service worker receives.
func payload(m pipeline.Message, notification string) []byte {
	b, _ := json.Marshal(map[string]any{
		"title": m.Title, "body": m.Body, "image": m.ImageURL, "data": m.Data, "notification_id": notification,
	})
	return b
}

// Send implements provider.Sender.
func (s *sender) Send(ctx context.Context, t provider.Target, m pipeline.Message) provider.Result {
	hosts := s.o.AllowedHosts
	if s.o.Hosts != nil {
		var known bool
		if hosts, known = s.o.Hosts(); !known {
			return provider.Result{Class: provider.Retryable, Detail: "the push server list is not loaded yet"}
		}
		if hosts == nil {
			hosts = []string{} // none allowed, not the browsers' defaults
		}
	}
	sub, ua, auth, err := Parse(t.Token, hosts)
	switch {
	case errors.Is(err, errHost):
		// Checked again here, not only at registration. Not invalid: a host missing from
		// the list by mistake must not deactivate every device on it.
		return provider.Result{Class: provider.BadRequest, Detail: "the subscription's push service is not allowed"}
	case err != nil:
		return provider.Result{Class: provider.Invalid, Detail: "the subscription is not usable"}
	}
	u, _ := url.Parse(sub.Endpoint) // canonical: lower-case host, no port 443
	authz, err := s.authorization("https://" + u.Host)
	if err != nil {
		return provider.Result{Class: provider.Credential, Detail: "the VAPID key cannot sign"}
	}
	asKey, err := ecdh.P256().GenerateKey(rand.Reader)
	if err != nil {
		return provider.Result{Class: provider.Retryable, Detail: "no randomness"}
	}
	salt := make([]byte, 16)
	_, _ = rand.Read(salt)
	body, err := encrypt(ua, auth, asKey, salt, payload(m, t.CollapseID))
	if err != nil {
		return provider.Result{Class: provider.Invalid, Detail: "the subscription's key cannot be used"}
	}
	if len(body) > maxBody {
		return provider.Result{Class: provider.BadRequest, Detail: "the message is over web push's 4 KB limit"}
	}
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, sub.Endpoint, bytes.NewReader(body))
	req.Header.Set("Authorization", authz)
	req.Header.Set("Content-Encoding", "aes128gcm")
	req.Header.Set("Content-Type", "application/octet-stream")
	req.Header.Set("TTL", "86400")
	if t.Transactional {
		req.Header.Set("Urgency", "high")
	} else {
		req.Header.Set("Urgency", "normal")
	}
	if topic := strings.ReplaceAll(t.CollapseID, "-", ""); topic != "" && len(topic) <= 32 {
		req.Header.Set("Topic", topic) // a copy sent twice replaces the first while queued
	}
	resp, err := s.o.Client.Do(req)
	if errors.Is(err, provider.ErrRefusedAddress) {
		return provider.Result{Class: provider.BadRequest, Detail: "the push server's address is not public"}
	}
	if err != nil {
		return provider.Result{Class: provider.Retryable, Detail: "request failed"}
	}
	defer func() { _ = resp.Body.Close() }()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 16<<10))
	detail := strconv.Itoa(resp.StatusCode)
	switch {
	case resp.StatusCode >= 200 && resp.StatusCode < 300:
		return provider.Result{Class: provider.Sent, MessageID: resp.Header.Get("Location")}
	case resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusGone:
		return provider.Result{Class: provider.Invalid, Detail: detail}
	case resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500:
		wait := retryAfter(resp.Header.Get("Retry-After"))
		if s.o.MaxRetryAfter > 0 {
			wait = min(wait, s.o.MaxRetryAfter)
		}
		return provider.Result{Class: provider.Retryable, RetryAfter: wait, Detail: detail}
	case resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden:
		// Not remembered for other sends, unlike APNs and FCM: a subscription made with
		// another VAPID key is refused alone, and anyone can register one.
		return provider.Result{Class: provider.Credential, Detail: detail + " (the push service refused the VAPID key for this subscription)"}
	default: // 400, 413, and a redirect, which is never followed
		return provider.Result{Class: provider.BadRequest, Detail: detail}
	}
}

func retryAfter(v string) time.Duration {
	n, err := strconv.Atoi(strings.TrimSpace(v))
	if err != nil || n <= 0 {
		return 0
	}
	return min(time.Duration(n)*time.Second, time.Hour)
}
