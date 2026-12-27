package previewtoken

import (
	"bytes"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"
)

func testKey() []byte {
	b := make([]byte, 32)
	for i := range b {
		b[i] = byte(i + 1)
	}
	return b
}

func validClaims() Claims {
	return Claims{
		ProjectID: "0193f0c8-2c5a-7000-8000-000000001234",
		Login:     "todo-app.alice",
		GuestIP:   "10.64.1.25",
		Port:      3000,
	}
}

func TestParseKey(t *testing.T) {
	raw32 := testKey()
	raw48 := append(testKey(), testKey()[:16]...)

	cases := []struct {
		name    string
		in      string
		want    []byte
		wantErr error
	}{
		{"empty", "", nil, ErrUnconfigured},
		{"whitespace only", "  \t\n ", nil, ErrUnconfigured},
		{"hex 32B", hex.EncodeToString(raw32), raw32, nil},
		{"hex 32B with newline", "  " + hex.EncodeToString(raw32) + "\n", raw32, nil},
		{"hex 48B", hex.EncodeToString(raw48), raw48, nil},
		{"base64 std 32B", base64.StdEncoding.EncodeToString(raw32), raw32, nil},
		{"base64 raw std 32B", base64.RawStdEncoding.EncodeToString(raw32), raw32, nil},
		{"base64 url 32B", base64.URLEncoding.EncodeToString(raw32), raw32, nil},
		{"base64 raw url 32B", base64.RawURLEncoding.EncodeToString(raw32), raw32, nil},
		{"base64 url 48B", base64.RawURLEncoding.EncodeToString(raw48), raw48, nil},
		{"too short hex", hex.EncodeToString(raw32[:31]), nil, ErrInvalidKey},
		{"too short base64", base64.StdEncoding.EncodeToString(raw32[:31]), nil, ErrInvalidKey},
		{"garbage", "not-a-valid-key!!!", nil, ErrInvalidKey},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := ParseKey(tc.in)
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("ParseKey() err = %v, want %v", err, tc.wantErr)
			}
			if tc.wantErr == nil && !bytes.Equal(got, tc.want) {
				t.Fatalf("ParseKey() = %x, want %x", got, tc.want)
			}
		})
	}
}

func TestIsExcludedPort(t *testing.T) {
	excluded := []int{-1, 0, 22, 80, 443, 1023, 5353, 5355, 5900, 6080, 6081, 9224, 9225, 9226, 9227, 9228, 65536, 70000}
	for _, p := range excluded {
		if !IsExcludedPort(p) || IsPortAllowed(p) {
			t.Errorf("port %d: expected excluded", p)
		}
	}
	allowed := []int{1024, 3000, 4173, 5173, 8000, 8080, 9223, 9229, 65535}
	for _, p := range allowed {
		if IsExcludedPort(p) || !IsPortAllowed(p) {
			t.Errorf("port %d: expected allowed", p)
		}
	}
}

func TestNewSignerDefensiveCopyAndMinLength(t *testing.T) {
	if _, err := NewSigner(make([]byte, MinKeyBytes-1)); !errors.Is(err, ErrInvalidKey) {
		t.Fatalf("short key err = %v, want ErrInvalidKey", err)
	}

	k := testKey()
	s, err := NewSigner(k)
	if err != nil {
		t.Fatal(err)
	}
	// Mutate caller slice; signer must be unaffected.
	for i := range k {
		k[i] = 0
	}
	tok, exp, err := s.Sign(validClaims(), 5*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	got, err := s.Verify(tok, exp.Add(-time.Second))
	if err != nil {
		t.Fatalf("Verify after caller key mutation failed: %v", err)
	}
	if got.Port != 3000 {
		t.Fatalf("got port %d, want 3000", got.Port)
	}
}

func TestSignAndVerifyRoundTrip(t *testing.T) {
	s, err := NewSigner(testKey())
	if err != nil {
		t.Fatal(err)
	}

	claims := validClaims()
	tok, exp, err := s.Sign(claims, 0) // defaults to DefaultTTL
	if err != nil {
		t.Fatal(err)
	}
	if strings.ContainsRune(tok, '=') {
		t.Fatalf("token contains padding: %q", tok)
	}
	parts := strings.Split(tok, ".")
	if len(parts) != 3 || parts[0] != Version {
		t.Fatalf("unexpected token format: %q", tok)
	}
	if len(parts[2]) != 43 {
		t.Fatalf("sig len = %d, want 43", len(parts[2]))
	}

	remaining := time.Until(exp)
	if remaining < DefaultTTL-5*time.Second || remaining > DefaultTTL+5*time.Second {
		t.Fatalf("default ttl expiry delta = %v, want ~%v", remaining, DefaultTTL)
	}

	got, err := s.Verify(tok, time.Time{})
	if err != nil {
		t.Fatalf("Verify failed: %v", err)
	}
	if got.ProjectID != claims.ProjectID || got.Login != claims.Login || got.GuestIP != claims.GuestIP || got.Port != claims.Port || got.Exp != exp.Unix() {
		t.Fatalf("got claims %+v, want %+v (exp %d)", got, claims, exp.Unix())
	}

	// Exact MaxTTL succeeds; > MaxTTL fails.
	if _, _, err := s.Sign(claims, MaxTTL); err != nil {
		t.Fatalf("Sign(MaxTTL) failed: %v", err)
	}
	if _, _, err := s.Sign(claims, MaxTTL+time.Second); !errors.Is(err, ErrTTLTooLong) {
		t.Fatalf("Sign(>MaxTTL) err = %v, want ErrTTLTooLong", err)
	}
}

func TestVerifyRejectsTamperingVersionAndExpiry(t *testing.T) {
	s, err := NewSigner(testKey())
	if err != nil {
		t.Fatal(err)
	}
	otherKey := testKey()
	otherKey[0] ^= 0xff
	otherSigner, err := NewSigner(otherKey)
	if err != nil {
		t.Fatal(err)
	}

	tok, exp, err := s.Sign(validClaims(), 10*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	parts := strings.Split(tok, ".")

	// Tampered payload
	badPayload := []byte(parts[1])
	if badPayload[0] == 'A' {
		badPayload[0] = 'B'
	} else {
		badPayload[0] = 'A'
	}
	if _, err := s.Verify(parts[0]+"."+string(badPayload)+"."+parts[2], exp.Add(-time.Minute)); !errors.Is(err, ErrInvalidToken) {
		t.Fatalf("tampered payload err = %v, want ErrInvalidToken", err)
	}

	// Tampered signature
	badSig := []byte(parts[2])
	if badSig[0] == 'A' {
		badSig[0] = 'B'
	} else {
		badSig[0] = 'A'
	}
	if _, err := s.Verify(parts[0]+"."+parts[1]+"."+string(badSig), exp.Add(-time.Minute)); !errors.Is(err, ErrInvalidToken) {
		t.Fatalf("tampered sig err = %v, want ErrInvalidToken", err)
	}

	// Wrong key
	if _, err := otherSigner.Verify(tok, exp.Add(-time.Minute)); !errors.Is(err, ErrInvalidToken) {
		t.Fatalf("wrong key err = %v, want ErrInvalidToken", err)
	}

	// Wrong version even with valid MAC
	v2Input := "v2." + parts[1]
	v2Sig := base64.RawURLEncoding.EncodeToString(computeMAC(testKey(), v2Input))
	if _, err := s.Verify(v2Input+"."+v2Sig, exp.Add(-time.Minute)); !errors.Is(err, ErrInvalidToken) {
		t.Fatalf("wrong version err = %v, want ErrInvalidToken", err)
	}

	// Structural malformed tokens
	for _, bad := range []string{"", "v1", "v1.abc", "v1..sig", "v1.abc.", tok + ".extra", strings.Repeat("a", maxTokenBytes+1)} {
		if _, err := s.Verify(bad, exp.Add(-time.Minute)); !errors.Is(err, ErrInvalidToken) {
			t.Errorf("Verify(%q) err = %v, want ErrInvalidToken", bad[:min(len(bad), 20)], err)
		}
	}

	// Expiry boundary: valid at exp-1s, expired at exp and exp+1s
	if _, err := s.Verify(tok, exp.Add(-time.Second)); err != nil {
		t.Fatalf("Verify at exp-1s failed: %v", err)
	}
	if _, err := s.Verify(tok, exp); !errors.Is(err, ErrExpired) {
		t.Fatalf("Verify at exact exp err = %v, want ErrExpired", err)
	}
	if _, err := s.Verify(tok, exp.Add(time.Second)); !errors.Is(err, ErrExpired) {
		t.Fatalf("Verify at exp+1s err = %v, want ErrExpired", err)
	}

	// VerifyAllowExpired accepts valid-MAC expired token and still rejects tampered or wrong-key tokens.
	gotExpired, err := s.VerifyAllowExpired(tok)
	if err != nil {
		t.Fatalf("VerifyAllowExpired(valid expired) err = %v", err)
	}
	if gotExpired.ProjectID != validClaims().ProjectID || gotExpired.Port != 3000 {
		t.Fatalf("VerifyAllowExpired claims = %+v", gotExpired)
	}
	if _, err := otherSigner.VerifyAllowExpired(tok); !errors.Is(err, ErrInvalidToken) {
		t.Fatalf("VerifyAllowExpired(wrong key) err = %v, want ErrInvalidToken", err)
	}
	if _, err := s.VerifyAllowExpired(parts[0] + "." + parts[1] + "." + string(badSig)); !errors.Is(err, ErrInvalidToken) {
		t.Fatalf("VerifyAllowExpired(tampered sig) err = %v, want ErrInvalidToken", err)
	}
}

func TestSignAndVerifyRejectInvalidClaims(t *testing.T) {
	key := testKey()
	s, err := NewSigner(key)
	if err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		name    string
		mutate  func(*Claims)
		wantErr error
	}{
		{"empty project_id", func(c *Claims) { c.ProjectID = "" }, ErrInvalidClaim},
		{"bad uuid", func(c *Claims) { c.ProjectID = "not-a-uuid" }, ErrInvalidClaim},
		{"nil uuid", func(c *Claims) { c.ProjectID = "00000000-0000-0000-0000-000000000000" }, ErrInvalidClaim},
		{"uppercase non-canonical uuid", func(c *Claims) { c.ProjectID = strings.ToUpper(c.ProjectID) }, ErrInvalidClaim},
		{"empty login", func(c *Claims) { c.Login = "" }, ErrInvalidClaim},
		{"long login", func(c *Claims) { c.Login = strings.Repeat("a", 129) }, ErrInvalidClaim},
		{"login with space", func(c *Claims) { c.Login = "a b" }, ErrInvalidClaim},
		{"login with colon", func(c *Claims) { c.Login = "a.b:22" }, ErrInvalidClaim},
		{"login with slash", func(c *Claims) { c.Login = "a/b" }, ErrInvalidClaim},
		{"login with backslash", func(c *Claims) { c.Login = `a\b` }, ErrInvalidClaim},
		{"login with control", func(c *Claims) { c.Login = "a\nb" }, ErrInvalidClaim},
		{"guest ip outside subnet", func(c *Claims) { c.GuestIP = "10.255.255.1" }, ErrInvalidClaim},
		{"guest ip loopback", func(c *Claims) { c.GuestIP = "127.0.0.1" }, ErrInvalidClaim},
		{"guest ip ipv6", func(c *Claims) { c.GuestIP = "::1" }, ErrInvalidClaim},
		{"port below 1024", func(c *Claims) { c.Port = 80 }, ErrPortExcluded},
		{"port reserved vnc", func(c *Claims) { c.Port = 5900 }, ErrPortExcluded},
		{"port reserved view", func(c *Claims) { c.Port = 6081 }, ErrPortExcluded},
		{"port reserved browser", func(c *Claims) { c.Port = 9228 }, ErrPortExcluded},
		{"port above 65535", func(c *Claims) { c.Port = 70000 }, ErrPortExcluded},
	}

	now := time.Now().UTC()
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c := validClaims()
			tc.mutate(&c)
			if _, _, err := s.Sign(c, 5*time.Minute); !errors.Is(err, tc.wantErr) {
				t.Errorf("Sign err = %v, want %v", err, tc.wantErr)
			}

			// Also craft a validly MAC'd token with the bad claims and confirm Verify rejects it too.
			c.Exp = now.Add(5 * time.Minute).Unix()
			raw, err := json.Marshal(c)
			if err != nil {
				t.Fatal(err)
			}
			input := Version + "." + base64.RawURLEncoding.EncodeToString(raw)
			sig := base64.RawURLEncoding.EncodeToString(computeMAC(key, input))
			if _, err := s.Verify(input+"."+sig, now); !errors.Is(err, tc.wantErr) {
				t.Errorf("Verify crafted bad-claim token err = %v, want %v", err, tc.wantErr)
			}
		})
	}
}

func TestNilSignerUnconfigured(t *testing.T) {
	var s *Signer
	if _, _, err := s.Sign(validClaims(), time.Minute); !errors.Is(err, ErrUnconfigured) {
		t.Fatalf("nil Sign err = %v, want ErrUnconfigured", err)
	}
	if _, err := s.Verify("v1.a.b", time.Now()); !errors.Is(err, ErrUnconfigured) {
		t.Fatalf("nil Verify err = %v, want ErrUnconfigured", err)
	}
}
