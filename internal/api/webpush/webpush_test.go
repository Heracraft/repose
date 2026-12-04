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
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

func b64(t *testing.T, s string) []byte {
	t.Helper()
	b, err := base64.RawURLEncoding.DecodeString(s)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// RFC 8291 Appendix A: the example's keys and salt give the example's
// message byte for byte. Every value here is the RFC's published example,
// not a credential; `ggignore` keeps GitGuardian from flagging it.
func TestRFC8291Example(t *testing.T) {
	as, err := ecdh.P256().NewPrivateKey(b64(t, "yfWPiYE-n46HLnH0KqZOF1fJJU3MYrct3AELtAQ-oRw")) // ggignore: RFC 8291 Appendix A test vector
	if err != nil {
		t.Fatal(err)
	}
	sub := Subscription{
		Endpoint: "https://push.example.net/push/JzLQ3raZJfFBR0aqvOMsLrt54w4rJUsV",                          // ggignore: RFC 8291 Appendix A test vector
		P256dh:   "BCVxsr7N_eNgVRqvHtD0zTZsEc6-VV-JvLexhqUzORcxaOzi6-AYWXvTBHm4bjyPjs7Vd8pZGH6SRpkNtoIAiw4", // ggignore: RFC 8291 Appendix A test vector
		Auth:     "BTBZMqHH6r4Tts7J_aSIgg",                                                                  // ggignore: RFC 8291 Appendix A test vector
	}
	got, err := encrypt(sub, []byte("When I grow up, I want to be a watermelon"), as, b64(t, "DGv6ra1nlYgDCS1FRnbzlw")) // ggignore: RFC 8291 Appendix A test vector
	if err != nil {
		t.Fatal(err)
	}
	want := "DGv6ra1nlYgDCS1FRnbzlwAAEABBBP4z9KsN6nGRTbVYI_c7VJSPQTBtkgcy27mlmlMoZIIgDll6e3vCYLocInmYWAmS6TlzAC8wEqKK6PBru3jl7A_yl95bQpu6cVPTpK4Mqgkf1CXztLVBSt2Ks3oZwbuwXPXLWyouBWLVWGNWQexSgSxsj_Qulcy4a-fN" // ggignore: RFC 8291 Appendix A test vector
	if g := base64.RawURLEncoding.EncodeToString(got); g != want {
		t.Fatalf("body\n got %s\nwant %s", g, want)
	}
}

// decrypt is the browser's side of RFC 8291, for the round trip.
func decrypt(t *testing.T, ua *ecdh.PrivateKey, auth, body []byte) []byte {
	t.Helper()
	salt, rs, idlen := body[:16], binary.BigEndian.Uint32(body[16:20]), int(body[20])
	if rs != recordSize || idlen != 65 {
		t.Fatalf("header rs %d idlen %d", rs, idlen)
	}
	asPub, err := ecdh.P256().NewPublicKey(body[21 : 21+idlen])
	if err != nil {
		t.Fatal(err)
	}
	shared, _ := ua.ECDH(asPub)
	info := append(append([]byte("WebPush: info\x00"), ua.PublicKey().Bytes()...), asPub.Bytes()...)
	prkKey, _ := hkdf.Extract(sha256.New, shared, auth)
	ikm, _ := hkdf.Expand(sha256.New, prkKey, string(info), 32)
	prk, _ := hkdf.Extract(sha256.New, ikm, salt)
	cek, _ := hkdf.Expand(sha256.New, prk, "Content-Encoding: aes128gcm\x00", 16)
	nonce, _ := hkdf.Expand(sha256.New, prk, "Content-Encoding: nonce\x00", 12)
	block, _ := aes.NewCipher(cek)
	gcm, _ := cipher.NewGCM(block)
	plain, err := gcm.Open(nil, nonce, body[21+idlen:], nil)
	if err != nil {
		t.Fatal(err)
	}
	if plain[len(plain)-1] != 0x02 {
		t.Fatal("no last-record delimiter")
	}
	return plain[:len(plain)-1]
}

func newBrowser(t *testing.T, endpoint string) (Subscription, *ecdh.PrivateKey, []byte) {
	t.Helper()
	ua, err := ecdh.P256().GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	auth := make([]byte, 16)
	_, _ = rand.Read(auth)
	return Subscription{Endpoint: endpoint, P256dh: base64.RawURLEncoding.EncodeToString(ua.PublicKey().Bytes()), Auth: base64.RawURLEncoding.EncodeToString(auth)}, ua, auth
}

func newKeys(t *testing.T) *Keys {
	t.Helper()
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := priv.Bytes()
	k, err := ParseKey(base64.RawURLEncoding.EncodeToString(raw))
	if err != nil {
		t.Fatal(err)
	}
	return k
}

// Send posts what the browser can open, signed for the push service's
// origin with the platform's key; 404 and 410 are ErrGone.
func TestSendRoundTrip(t *testing.T) {
	keys := newKeys(t)
	var got []byte
	var hdr http.Header
	status := http.StatusCreated
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hdr = r.Header.Clone()
		got, _ = io.ReadAll(r.Body)
		w.WriteHeader(status)
	}))
	defer srv.Close()
	sub, ua, auth := newBrowser(t, srv.URL+"/push/abc")
	s := &Sender{Keys: keys, Subject: "https://repose.run", HTTP: srv.Client()}
	msg := []byte(`{"title":"todo-app: claude is done"}`)
	if err := s.Send(context.Background(), sub, msg, time.Hour, UrgencyHigh); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(decrypt(t, ua, auth, got), msg) {
		t.Fatal("the browser cannot read the message")
	}
	if hdr.Get("Content-Encoding") != "aes128gcm" || hdr.Get("TTL") != "3600" || hdr.Get("Urgency") != "high" {
		t.Fatalf("headers %v", hdr)
	}
	// The VAPID token verifies with the public key the browser was given.
	a := hdr.Get("Authorization")
	tok, k, ok := strings.Cut(strings.TrimPrefix(a, "vapid t="), ", k=")
	if !ok || k != keys.Public {
		t.Fatalf("authorization %q", a)
	}
	pubRaw := b64(t, k)
	pub, err := ecdsa.ParseUncompressedPublicKey(elliptic.P256(), pubRaw)
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := jwt.Parse(tok, func(*jwt.Token) (any, error) { return pub, nil }, jwt.WithValidMethods([]string{"ES256"}))
	if err != nil {
		t.Fatal(err)
	}
	if aud, _ := parsed.Claims.GetAudience(); len(aud) != 1 || aud[0] != srv.URL {
		t.Fatalf("aud %v, want %s", aud, srv.URL)
	}
	for _, code := range []int{http.StatusNotFound, http.StatusGone} {
		status = code
		if err := s.Send(context.Background(), sub, msg, time.Hour, UrgencyNormal); !errors.Is(err, ErrGone) {
			t.Fatalf("%d: %v", code, err)
		}
	}
	status = http.StatusTooManyRequests
	var se *StatusError
	if err := s.Send(context.Background(), sub, msg, time.Hour, UrgencyNormal); !errors.As(err, &se) || se.Status != 429 {
		t.Fatalf("429: %v", err)
	}
}

func TestParseKeyAndCheckSubscription(t *testing.T) {
	if _, err := ParseKey("not base64 !!"); err == nil {
		t.Fatal("garbage accepted")
	}
	if _, err := ParseKey(base64.RawURLEncoding.EncodeToString(make([]byte, 31))); err == nil {
		t.Fatal("31 bytes accepted")
	}
	sub, _, _ := newBrowser(t, "https://fcm.googleapis.com/fcm/send/x")
	if err := CheckSubscription(sub); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []Subscription{
		{Endpoint: "http://fcm.googleapis.com/x", P256dh: sub.P256dh, Auth: sub.Auth},
		{Endpoint: sub.Endpoint, P256dh: "AAAA", Auth: sub.Auth},
		{Endpoint: sub.Endpoint, P256dh: sub.P256dh, Auth: "AAAA"},
	} {
		if CheckSubscription(bad) == nil {
			t.Fatalf("accepted %+v", bad)
		}
	}
	if _, err := Encrypt(sub, make([]byte, MaxPayload+1)); err == nil {
		t.Fatal("an oversize payload was sealed")
	}
}
