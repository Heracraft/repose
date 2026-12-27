package previewtoken

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/netip"
	"strings"
	"time"
	"unicode"

	"github.com/google/uuid"
)

const (
	Version     = "v1"
	DefaultTTL  = 60 * time.Minute
	MaxTTL      = 60 * time.Minute
	MinKeyBytes = 32

	maxTokenBytes = 4096
)

var (
	ErrUnconfigured = errors.New("previewtoken: signing key not configured")
	ErrInvalidKey   = errors.New("previewtoken: signing key must decode to at least 32 bytes")
	ErrInvalidToken = errors.New("previewtoken: invalid token")
	ErrExpired      = errors.New("previewtoken: token expired")
	ErrInvalidClaim = errors.New("previewtoken: invalid claims")
	ErrPortExcluded = errors.New("previewtoken: port is out of range or reserved by the platform")
	ErrTTLTooLong   = errors.New("previewtoken: ttl exceeds maximum of 60m")
)

var guestSubnet = netip.MustParsePrefix("10.64.0.0/12")

type Claims struct {
	ProjectID string `json:"project_id"` // canonical UUID string
	Login     string `json:"login"`      // "<slug>.<handle>"
	GuestIP   string `json:"guest_ip"`   // IPv4 inside 10.64.0.0/12
	Port      int    `json:"port"`       // 1024..65535, excluding platform ports
	Exp       int64  `json:"exp"`        // Unix seconds UTC
}

// ParseKey accepts hex (>=64 hex chars) or base64/base64url (padded or raw) decoding to >= 32 bytes.
// Empty raw string returns ErrUnconfigured. Fail-closed on anything shorter than 32 bytes.
func ParseKey(raw string) ([]byte, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return nil, ErrUnconfigured
	}
	if len(s)%2 == 0 {
		if b, err := hex.DecodeString(s); err == nil {
			if len(b) < MinKeyBytes {
				return nil, ErrInvalidKey
			}
			return b, nil
		}
	}
	for _, enc := range []*base64.Encoding{
		base64.StdEncoding,
		base64.RawStdEncoding,
		base64.URLEncoding,
		base64.RawURLEncoding,
	} {
		if b, err := enc.DecodeString(s); err == nil && len(b) >= MinKeyBytes {
			return b, nil
		}
	}
	return nil, ErrInvalidKey
}

// IsExcludedPort returns true if port < 1024, port > 65535, or port is a reserved platform port:
// 5353, 5355, 5900, 6080, 6081, 9224, 9225, 9226, 9227, 9228.
func IsExcludedPort(port int) bool {
	if port < 1024 || port > 65535 {
		return true
	}
	switch port {
	case 5353, 5355, 5900, 6080, 6081, 9224, 9225, 9226, 9227, 9228:
		return true
	}
	return false
}

// IsPortAllowed reports whether port is valid for guest app previews.
func IsPortAllowed(port int) bool {
	return !IsExcludedPort(port)
}

type Signer struct {
	key []byte
}

func NewSigner(key []byte) (*Signer, error) {
	if len(key) < MinKeyBytes {
		return nil, ErrInvalidKey
	}
	cp := make([]byte, len(key))
	copy(cp, key)
	return &Signer{key: cp}, nil
}

func (s *Signer) Sign(claims Claims, ttl time.Duration) (string, time.Time, error) {
	if s == nil || len(s.key) < MinKeyBytes {
		return "", time.Time{}, ErrUnconfigured
	}
	if ttl <= 0 {
		ttl = DefaultTTL
	}
	if ttl > MaxTTL {
		return "", time.Time{}, ErrTTLTooLong
	}
	if err := validateClaims(claims); err != nil {
		return "", time.Time{}, err
	}

	exp := time.Now().UTC().Add(ttl).Unix()
	claims.Exp = exp

	payload, err := json.Marshal(claims)
	if err != nil {
		return "", time.Time{}, ErrInvalidClaim
	}
	encodedPayload := base64.RawURLEncoding.EncodeToString(payload)
	signingInput := Version + "." + encodedPayload
	sig := computeMAC(s.key, signingInput)
	encodedSig := base64.RawURLEncoding.EncodeToString(sig)

	return signingInput + "." + encodedSig, time.Unix(exp, 0).UTC(), nil
}

func (s *Signer) Verify(token string, now time.Time) (Claims, error) {
	claims, err := s.verifyMACAndDecode(token)
	if err != nil {
		return Claims{}, err
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	if now.Unix() >= claims.Exp {
		return Claims{}, ErrExpired
	}
	if err := validateClaims(claims); err != nil {
		return Claims{}, err
	}
	return claims, nil
}

// VerifyAllowExpired verifies the token's MAC and claim validity without
// checking expiry. Callers use it only to confirm that an expired Referer
// token belongs to the same (ProjectID, Port) as a freshly minted cookie token
// during silent background refresh (DECISIONS I-2750).
func (s *Signer) VerifyAllowExpired(token string) (Claims, error) {
	claims, err := s.verifyMACAndDecode(token)
	if err != nil {
		return Claims{}, err
	}
	if err := validateClaims(claims); err != nil {
		return Claims{}, err
	}
	return claims, nil
}

func (s *Signer) verifyMACAndDecode(token string) (Claims, error) {
	if s == nil || len(s.key) < MinKeyBytes {
		return Claims{}, ErrUnconfigured
	}
	if token == "" || len(token) > maxTokenBytes {
		return Claims{}, ErrInvalidToken
	}

	version, rest, ok := strings.Cut(token, ".")
	if !ok || version != Version {
		return Claims{}, ErrInvalidToken
	}
	encodedPayload, encodedSig, ok := strings.Cut(rest, ".")
	if !ok || encodedPayload == "" || encodedSig == "" || strings.ContainsRune(encodedSig, '.') {
		return Claims{}, ErrInvalidToken
	}

	sig, err := base64.RawURLEncoding.DecodeString(encodedSig)
	if err != nil || len(sig) != sha256.Size {
		return Claims{}, ErrInvalidToken
	}

	signingInput := version + "." + encodedPayload
	expected := computeMAC(s.key, signingInput)
	if !hmac.Equal(sig, expected) {
		return Claims{}, ErrInvalidToken
	}

	payload, err := base64.RawURLEncoding.DecodeString(encodedPayload)
	if err != nil {
		return Claims{}, ErrInvalidToken
	}

	var claims Claims
	if err := json.Unmarshal(payload, &claims); err != nil {
		return Claims{}, ErrInvalidToken
	}
	if claims.Exp <= 0 {
		return Claims{}, ErrInvalidClaim
	}
	return claims, nil
}

func computeMAC(key []byte, signingInput string) []byte {
	mac := hmac.New(sha256.New, key)
	_, _ = mac.Write([]byte(signingInput))
	return mac.Sum(nil)
}

func validateClaims(c Claims) error {
	if IsExcludedPort(c.Port) {
		return ErrPortExcluded
	}
	parsedUUID, err := uuid.Parse(c.ProjectID)
	if err != nil || parsedUUID == uuid.Nil || parsedUUID.String() != c.ProjectID {
		return ErrInvalidClaim
	}
	if !validLogin(c.Login) {
		return ErrInvalidClaim
	}
	addr, err := netip.ParseAddr(c.GuestIP)
	if err != nil || !addr.Is4() || !guestSubnet.Contains(addr) || addr.String() != c.GuestIP {
		return ErrInvalidClaim
	}
	return nil
}

func validLogin(login string) bool {
	if len(login) == 0 || len(login) > 128 {
		return false
	}
	for _, r := range login {
		if r <= 0x20 || r == 0x7f || r == ':' || r == '/' || r == '\\' || unicode.IsSpace(r) || unicode.IsControl(r) {
			return false
		}
	}
	return true
}
