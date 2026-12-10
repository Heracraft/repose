package hostrollout

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strings"
	"testing"
	"time"
)

func key(t *testing.T) (*ecdsa.PrivateKey, string) {
	t.Helper()
	k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	pub, err := PublicPEM(k)
	if err != nil {
		t.Fatal(err)
	}
	return k, pub
}

func base() Channel {
	return Channel{Seq: 3, Target: "2026.12.10", Percent: 5, Previous: "2026.12.1", Floor: "2026.12.1", SignedAt: 1796680000}
}

func TestSignedChannelVerifiesAndAnyChangeBreaksIt(t *testing.T) {
	k, pub := key(t)
	b, err := Sign(base(), k)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Parse(b, pub); err != nil {
		t.Fatalf("a signed channel does not verify: %v", err)
	}
	for _, edit := range []struct{ from, to string }{
		{`"percent": 5`, `"percent": 100`},
		{`"target": "2026.12.10"`, `"target": "2026.12.11"`},
		{`"floor": "2026.12.1"`, `"floor": "2026.11.1"`},
		{`"halt": false`, `"halt": true`},
		{`"seq": 3`, `"seq": 4`},
	} {
		changed := strings.Replace(string(b), edit.from, edit.to, 1)
		if changed == string(b) {
			t.Fatalf("the edit %q did not apply to %s", edit.from, b)
		}
		if _, err := Parse([]byte(changed), pub); err == nil {
			t.Errorf("a channel with %s verified", edit.to)
		}
	}
	_, other := key(t)
	if _, err := Parse(b, other); err == nil {
		t.Error("a channel verified against another key")
	}
}

func TestChannelShapeIsCheckedBeforeSigning(t *testing.T) {
	k, _ := key(t)
	for name, c := range map[string]Channel{
		"seq 0":            {Seq: 0, Target: "1.2", Previous: "1.1", Floor: "1.1"},
		"percent 101":      {Seq: 1, Target: "1.2", Percent: 101, Previous: "1.1", Floor: "1.1"},
		"target not a ver": {Seq: 1, Target: "latest", Previous: "1.1", Floor: "1.1"},
		"previous < floor": {Seq: 1, Target: "1.2", Previous: "1.0", Floor: "1.1"},
		"target < floor":   {Seq: 1, Target: "1.0", Previous: "1.1", Floor: "1.1"},
	} {
		if _, err := Sign(c, k); err == nil {
			t.Errorf("%s: signed", name)
		}
	}
}

// The bash updater computes the bucket from sha256sum's hex; both must
// agree, or a host would sit in one cohort for the api and another for
// itself.
func TestBucketMatchesTheShellsArithmetic(t *testing.T) {
	seen := map[int]int{}
	for i := 0; i < 2000; i++ {
		id := fmt.Sprintf("00000000-0000-4000-8000-%012d", i)
		sum := sha256.Sum256([]byte("repose-hostd-rollout v1\n" + id))
		fromHex, err := BucketHex(hex.EncodeToString(sum[:]))
		if err != nil {
			t.Fatal(err)
		}
		if b := Bucket(id); b != fromHex || b < 0 || b > 99 {
			t.Fatalf("%s: Bucket %d, BucketHex %d", id, b, fromHex)
		}
		seen[Bucket(id)/10]++
	}
	for decile := 0; decile < 10; decile++ {
		if seen[decile] < 120 || seen[decile] > 280 {
			t.Errorf("decile %d holds %d of 2000 hosts; the buckets are not spread", decile, seen[decile])
		}
	}
	if Bucket("") != 99 {
		t.Errorf("a host with no id is bucket %d, want 99", Bucket(""))
	}
}

// hostIn finds a host id whose bucket is below (in) or at or above (out)
// percent.
func hostIn(t *testing.T, percent int, in bool) string {
	t.Helper()
	for i := 0; i < 10000; i++ {
		id := fmt.Sprintf("host-%d", i)
		if (Bucket(id) < percent) == in {
			return id
		}
	}
	t.Fatal("no host id found")
	return ""
}

func TestDecide(t *testing.T) {
	now := time.Unix(1796680000, 0)
	c := base()
	inside, outside := hostIn(t, c.Percent, true), hostIn(t, c.Percent, false)
	cases := []struct {
		name    string
		c       func(Channel) Channel
		host    string
		current string
		local   Local
		force   bool
		event   string
		want    string
		down    bool
	}{
		{name: "inside the percent takes the target", host: inside, current: "2026.12.1", event: "install", want: "2026.12.10"},
		{name: "outside stays on previous", host: outside, current: "2026.12.1", event: "current"},
		{name: "outside behind previous moves to it", host: outside, current: "2026.11.30", local: Local{Floor: "2026.11.1"}, event: "install", want: "2026.12.1"},
		{name: "already on target", host: inside, current: "2026.12.10", event: "current"},
		{name: "halt holds everything", c: func(c Channel) Channel { c.Halt = true; return c }, host: inside, current: "2026.12.1", event: "halted"},
		{name: "percent lowered moves a host back", c: func(c Channel) Channel { c.Percent = 0; return c }, host: inside, current: "2026.12.10", event: "install", want: "2026.12.1", down: true},
		{name: "revert names an older target", c: func(c Channel) Channel { c.Target = "2026.12.1"; c.Percent = 100; return c }, host: inside, current: "2026.12.10", event: "install", want: "2026.12.1", down: true},
		{name: "an older seq is refused", host: inside, current: "2026.12.1", local: Local{Seq: 4}, event: "stale_seq"},
		{name: "the kept floor wins over a lower one", host: outside, current: "2026.12.10", local: Local{Floor: "2026.12.5"}, event: "below_floor"},
		{name: "a version this host rolled back from is skipped", host: inside, current: "2026.12.1", local: Local{Bad: map[string]bool{"2026.12.10": true}}, event: "bad_version"},
		{name: "force installs a bad version", host: inside, current: "2026.12.1", local: Local{Bad: map[string]bool{"2026.12.10": true}}, force: true, event: "install", want: "2026.12.10"},
		{name: "an owner's hold keeps the target off", host: inside, current: "2026.12.1", local: Local{HoldUntil: now.Add(time.Hour)}, event: "held"},
		{name: "an expired hold does not", host: inside, current: "2026.12.1", local: Local{HoldUntil: now.Add(-time.Hour)}, event: "install", want: "2026.12.10"},
		{name: "a security target ignores the hold", c: func(c Channel) Channel { c.Security = true; return c }, host: inside, current: "2026.12.1", local: Local{HoldUntil: now.Add(time.Hour)}, event: "install", want: "2026.12.10"},
		{name: "an unknown running version installs", host: inside, current: "dev", event: "install", want: "2026.12.10"},
		{name: "force reinstalls when already on target", host: inside, current: "2026.12.10", force: true, event: "install", want: "2026.12.10"},
		{name: "halt still installs previous on a fresh host", c: func(c Channel) Channel { c.Halt = true; return c }, host: inside, current: "", event: "install", want: "2026.12.1"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ch := c
			if tc.c != nil {
				ch = tc.c(c)
			}
			d := Decide(ch, tc.host, tc.current, tc.local, now, tc.force)
			if d.Event != tc.event || d.Want != tc.want || d.Downgrade != tc.down {
				t.Fatalf("got event=%s want=%q downgrade=%v, want event=%s want=%q downgrade=%v", d.Event, d.Want, d.Downgrade, tc.event, tc.want, tc.down)
			}
		})
	}
}

func TestDecideKeepsTheHighestSeqAndFloor(t *testing.T) {
	c := base()
	d := Decide(c, "h", "2026.12.1", Local{Seq: 2, Floor: "2026.11.1"}, time.Now(), false)
	if d.Seq != 3 || d.Floor != "2026.12.1" {
		t.Fatalf("kept seq=%d floor=%s, want 3 and 2026.12.1", d.Seq, d.Floor)
	}
	d = Decide(c, "h", "2026.12.1", Local{Seq: 2, Floor: "2026.12.5"}, time.Now(), false)
	if d.Floor != "2026.12.5" {
		t.Fatalf("a lower floor replaced the kept one: %s", d.Floor)
	}
}

func TestBucketHexShortInputAndValidOutcome(t *testing.T) {
	if _, err := BucketHex("abc"); err == nil {
		t.Fatal("BucketHex accepted short input instead of error")
	}
	for _, ok := range []string{"updated", "rolled_back", "selftest_failed"} {
		if !ValidOutcome(ok) {
			t.Errorf("ValidOutcome(%q) = false", ok)
		}
	}
	for _, bad := range []string{"", "pwned", "UPDATED", "rolled_back\n"} {
		if ValidOutcome(bad) {
			t.Errorf("ValidOutcome(%q) = true", bad)
		}
	}
}
