// Package webpush sends a notification to a browser through its push
// service (DECISIONS I-1926): the payload encrypted to the browser's key
// as RFC 8291 says (aes128gcm), and the request signed with the
// platform's VAPID key as RFC 8292 says. The push service sees only
// ciphertext; the browser that subscribed is the only one that reads it.
//
// The standard library does the cryptography (crypto/ecdh, crypto/hkdf,
// crypto/aes) and golang-jwt, already a dependency, signs the VAPID token.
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
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

// MaxPayload is the most plaintext one message carries. A push service
// takes 4096 bytes of body, and the aes128gcm header (86 bytes), the
// delimiter and the tag (17) come out of that.
const MaxPayload = 3993

// recordSize is the aes128gcm record size the header states; one record
// holds the whole message.
const recordSize = 4096

// Keys is the platform's VAPID key pair.
type Keys struct {
	priv *ecdsa.PrivateKey
	// Public is the public key as the browser's applicationServerKey
	// takes it: the uncompressed P-256 point, base64url without padding.
	Public string
}

// ParseKey reads a VAPID private key: the 32-byte P-256 scalar in
// base64url, padded or not, as `npx web-push generate-vapid-keys` prints
// it.
func ParseKey(s string) (*Keys, error) {
	b, err := decode64(strings.TrimSpace(s))
	if err != nil {
		return nil, errors.New("webpush: the VAPID private key is not base64url")
	}
	if len(b) != 32 {
		return nil, fmt.Errorf("webpush: the VAPID private key is %d bytes, want 32", len(b))
	}
	priv, err := ecdsa.ParseRawPrivateKey(elliptic.P256(), b)
	if err != nil {
		return nil, errors.New("webpush: the VAPID private key is not a P-256 key")
	}
	pub, err := priv.PublicKey.Bytes()
	if err != nil {
		return nil, err
	}
	return &Keys{priv: priv, Public: base64.RawURLEncoding.EncodeToString(pub)}, nil
}

// decode64 reads base64url or standard base64, padded or not: browsers
// give keys as base64url, and some libraries print the standard alphabet.
func decode64(s string) ([]byte, error) {
	s = strings.TrimRight(s, "=")
	if b, err := base64.RawURLEncoding.DecodeString(s); err == nil {
		return b, nil
	}
	return base64.RawStdEncoding.DecodeString(s)
}

// Subscription is one browser's PushSubscription: where to send, and the
// two keys the payload is encrypted to.
type Subscription struct {
	Endpoint string
	P256dh   string // base64url, the browser's uncompressed P-256 point
	Auth     string // base64url, 16 bytes
}

// CheckSubscription refuses a subscription the sender could not use: an
// endpoint that is not https, or keys of the wrong shape.
func CheckSubscription(s Subscription) error {
	u, err := url.Parse(s.Endpoint)
	if err != nil || u.Scheme != "https" || u.Host == "" || len(s.Endpoint) > 1024 {
		return errors.New("endpoint must be an https URL of at most 1024 characters")
	}
	pub, err := decode64(s.P256dh)
	if err != nil {
		return errors.New("keys.p256dh is not base64url")
	}
	if _, err := ecdh.P256().NewPublicKey(pub); err != nil {
		return errors.New("keys.p256dh is not a P-256 public key")
	}
	auth, err := decode64(s.Auth)
	if err != nil || len(auth) != 16 {
		return errors.New("keys.auth is not 16 bytes of base64url")
	}
	return nil
}

// Encrypt seals payload for the subscription's browser (RFC 8291 §3).
func Encrypt(s Subscription, payload []byte) ([]byte, error) {
	as, err := ecdh.P256().GenerateKey(rand.Reader)
	if err != nil {
		return nil, err
	}
	salt := make([]byte, 16)
	if _, err := io.ReadFull(rand.Reader, salt); err != nil {
		return nil, err
	}
	return encrypt(s, payload, as, salt)
}

// encrypt is Encrypt with the sender's key and the salt given, so the
// RFC's own example can be checked byte for byte.
func encrypt(s Subscription, payload []byte, as *ecdh.PrivateKey, salt []byte) ([]byte, error) {
	if len(payload) > MaxPayload {
		return nil, fmt.Errorf("webpush: payload is %d bytes, at most %d", len(payload), MaxPayload)
	}
	uaRaw, err := decode64(s.P256dh)
	if err != nil {
		return nil, err
	}
	ua, err := ecdh.P256().NewPublicKey(uaRaw)
	if err != nil {
		return nil, err
	}
	authSecret, err := decode64(s.Auth)
	if err != nil {
		return nil, err
	}
	shared, err := as.ECDH(ua)
	if err != nil {
		return nil, err
	}
	asPub := as.PublicKey().Bytes()
	// IKM = HKDF(auth_secret, ecdh_secret, "WebPush: info" || 0 || ua || as, 32)
	keyInfo := append(append([]byte("WebPush: info\x00"), uaRaw...), asPub...)
	prkKey, err := hkdf.Extract(sha256.New, shared, authSecret)
	if err != nil {
		return nil, err
	}
	ikm, err := hkdf.Expand(sha256.New, prkKey, string(keyInfo), 32)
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
	block, err := aes.NewCipher(cek)
	if err != nil {
		return nil, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	// One record, the last: the payload and the 0x02 delimiter, no padding.
	plain := append(append([]byte{}, payload...), 0x02)
	var out bytes.Buffer
	out.Write(salt)
	_ = binary.Write(&out, binary.BigEndian, uint32(recordSize))
	out.WriteByte(byte(len(asPub)))
	out.Write(asPub)
	out.Write(gcm.Seal(nil, nonce, plain, nil))
	return out.Bytes(), nil
}

// Authorization is the VAPID header for a request to endpoint (RFC 8292
// §3): a JWT for the push service's origin, valid 12 hours, naming
// subject, which is a mailto: or an https URL the push service can reach
// the sender at.
func (k *Keys) Authorization(endpoint, subject string, now time.Time) (string, error) {
	u, err := url.Parse(endpoint)
	if err != nil || u.Host == "" {
		return "", errors.New("webpush: bad endpoint")
	}
	tok := jwt.NewWithClaims(jwt.SigningMethodES256, jwt.MapClaims{
		"aud": u.Scheme + "://" + u.Host,
		"exp": now.Add(12 * time.Hour).Unix(),
		"sub": subject,
	})
	signed, err := tok.SignedString(k.priv)
	if err != nil {
		return "", err
	}
	return "vapid t=" + signed + ", k=" + k.Public, nil
}

// Urgency is the push service's delivery hint (RFC 8030 §5.3).
type Urgency string

// The two urgencies the platform sends: a question is high, the rest
// normal.
const (
	UrgencyNormal Urgency = "normal"
	UrgencyHigh   Urgency = "high"
)

// Sender posts messages to push services.
type Sender struct {
	Keys    *Keys
	Subject string
	HTTP    *http.Client
	Now     func() time.Time
}

// ErrGone is a subscription the push service no longer knows (404 or
// 410): the browser unsubscribed, or its data was cleared. The caller
// deletes it.
var ErrGone = errors.New("webpush: subscription gone")

// StatusError is any other refusal, with the push service's status.
type StatusError struct{ Status int }

func (e *StatusError) Error() string {
	return "webpush: the push service answered " + strconv.Itoa(e.Status)
}

// Send encrypts payload for s and posts it. ttl is how long the push
// service keeps it for a browser that is offline.
func (p *Sender) Send(ctx context.Context, s Subscription, payload []byte, ttl time.Duration, urgency Urgency) error {
	body, err := Encrypt(s, payload)
	if err != nil {
		return err
	}
	now := time.Now
	if p.Now != nil {
		now = p.Now
	}
	auth, err := p.Keys.Authorization(s.Endpoint, p.Subject, now())
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.Endpoint, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/octet-stream")
	req.Header.Set("Content-Encoding", "aes128gcm")
	req.Header.Set("TTL", strconv.Itoa(int(ttl.Seconds())))
	req.Header.Set("Urgency", string(urgency))
	req.Header.Set("Authorization", auth)
	hc := p.HTTP
	if hc == nil {
		hc = http.DefaultClient
	}
	resp, err := hc.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	switch {
	case resp.StatusCode == http.StatusNotFound, resp.StatusCode == http.StatusGone:
		return ErrGone
	case resp.StatusCode < 200 || resp.StatusCode > 299:
		return &StatusError{Status: resp.StatusCode}
	}
	return nil
}
