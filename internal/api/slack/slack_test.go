package slack

import (
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
)

func TestVerify(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	body := []byte("payload=%7B%7D")
	ts, sig := Sign("s3cret", now, body)
	if err := Verify("s3cret", ts, sig, body, now.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	for name, c := range map[string]struct {
		secret, ts, sig string
		body            []byte
		at              time.Time
		want            error
	}{
		"other secret": {"other", ts, sig, body, now, ErrBadSignature},
		"body changed": {"s3cret", ts, sig, []byte("payload=x"), now, ErrBadSignature},
		"old":          {"s3cret", ts, sig, body, now.Add(6 * time.Minute), ErrStale},
		"future":       {"s3cret", ts, sig, body, now.Add(-6 * time.Minute), ErrStale},
		"no signature": {"s3cret", ts, "", body, now, ErrNoSignature},
		"no secret":    {"", ts, sig, body, now, ErrNoSignature},
		"bad stamp":    {"s3cret", "x", sig, body, now, ErrBadSignature},
	} {
		if err := Verify(c.secret, c.ts, c.sig, c.body, c.at); err != c.want {
			t.Errorf("%s: %v, want %v", name, err, c.want)
		}
	}
}

func TestState(t *testing.T) {
	c := Config{ClientID: "1.2", ClientSecret: "cs", SigningSecret: "ss", APIBase: "https://api.test/"}
	u := uuid.New()
	now := time.Unix(1_800_000_000, 0)
	st := c.State(u, now)
	if got, err := c.VerifyState(st, now.Add(14*time.Minute)); err != nil || got != u {
		t.Fatalf("%v %v", got, err)
	}
	if _, err := c.VerifyState(st, now.Add(16*time.Minute)); err != ErrState {
		t.Fatalf("expired: %v", err)
	}
	other := Config{ClientSecret: "another"}
	if _, err := other.VerifyState(st, now); err != ErrState {
		t.Fatalf("another app's key: %v", err)
	}
	p, sig, _ := strings.Cut(st, ".")
	if _, err := c.VerifyState(sig+"."+p, now); err != ErrState {
		t.Fatalf("swapped: %v", err)
	}
	if c.RedirectURL() != "https://api.test/v1/slack/oauth" {
		t.Fatal(c.RedirectURL())
	}
	if !strings.Contains(c.InstallURL(u, now), "scope=chat%3Awrite%2Cchat%3Awrite.public%2Cim%3Awrite") {
		t.Fatal(c.InstallURL(u, now))
	}
}

func TestBroken(t *testing.T) {
	for code, want := range map[string]bool{"invalid_auth": true, "account_inactive": true, "channel_not_found": true, "token_revoked": true, "ratelimited": false, "msg_too_long": false} {
		if Broken(&APIError{Method: "chat.postMessage", Code: code}) != want {
			t.Errorf("%s", code)
		}
	}
}
