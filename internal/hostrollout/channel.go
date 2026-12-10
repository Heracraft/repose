// Package hostrollout is the signed rollout channel an owned host's
// repose-hostd-update obeys (DECISIONS I-2064): which hostd version each
// host should run, so a release reaches a slice of owned hosts before the
// rest and the operator can hold it or move the fleet back.
//
// The channel is one small JSON file the api serves at
// GET /v1/public/hostd-channel, signed with the channel key. The channel
// key is not the release key: it can only name versions the release key
// already signed (each install still checks the release manifest), so a
// stolen channel key can hold the fleet or move it between released
// versions at or above the floor, and nothing more. Every host keeps the
// highest floor it has seen, so a later file cannot lower it.
//
// The Linux updater (images/hostd-bundle/host/bin/repose-hostd-update)
// implements the same rules in bash; updater_test.go runs both against the
// same channels.
package hostrollout

import (
	"crypto/ecdsa"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// Channel is channel.json. Signature covers SignedText, which lists every
// field a host acts on, one a line, so no JSON canonical form is needed
// (the rule I-1496 set for manifests).
type Channel struct {
	// Seq grows by one with every file the operator signs; a host refuses
	// a file older than one it has read, so an old file cannot be replayed.
	Seq int64 `json:"seq"`
	// Target is the version being rolled out, Percent the share of owned
	// hosts (0..100, by Bucket) that run it.
	Target  string `json:"target"`
	Percent int    `json:"percent"`
	// Previous is what every host outside the Percent runs: the last
	// version that reached 100.
	Previous string `json:"previous"`
	// Floor is the oldest version a host may be moved back to.
	Floor string `json:"floor"`
	// Halt stops every update, back or forward.
	Halt bool `json:"halt"`
	// Security marks Target as a security release: an owner's hold does
	// not keep it off their host (DECISIONS I-2066).
	Security bool `json:"security"`
	// SignedAt is when the operator signed it, for `rollout show`; hosts
	// do not act on it.
	SignedAt  int64  `json:"signed_at"`
	Signature string `json:"signature"`
}

var versionRe = regexp.MustCompile(`^[0-9]+(\.[0-9]+)*$`)

// ValidVersion is a dotted numeric version of at most 64 bytes.
func ValidVersion(v string) bool { return len(v) <= 64 && versionRe.MatchString(v) }

// ValidOutcome reports whether s is one of the three update outcomes
// repose-hostd-update writes to last-result.json (DECISIONS I-2065).
func ValidOutcome(s string) bool {
	switch s {
	case "updated", "rolled_back", "selftest_failed":
		return true
	default:
		return false
	}
}

func b01(b bool) int {
	if b {
		return 1
	}
	return 0
}

// SignedText is what the signature covers.
func (c Channel) SignedText() string {
	return fmt.Sprintf("repose-hostd-channel v1\nseq %d\ntarget %s\npercent %d\nprevious %s\nfloor %s\nhalt %d\nsecurity %d\nsigned_at %d\n",
		c.Seq, c.Target, c.Percent, c.Previous, c.Floor, b01(c.Halt), b01(c.Security), c.SignedAt)
}

// Check is the shape every channel has before it is signed or read.
func (c Channel) Check() error {
	switch {
	case c.Seq < 1:
		return errors.New("channel: seq must be 1 or more")
	case !ValidVersion(c.Target):
		return fmt.Errorf("channel: target %q", c.Target)
	case !ValidVersion(c.Previous):
		return fmt.Errorf("channel: previous %q", c.Previous)
	case !ValidVersion(c.Floor):
		return fmt.Errorf("channel: floor %q", c.Floor)
	case c.Percent < 0 || c.Percent > 100:
		return fmt.Errorf("channel: percent %d", c.Percent)
	case CompareVersions(c.Previous, c.Floor) < 0:
		return fmt.Errorf("channel: previous %s is below the floor %s", c.Previous, c.Floor)
	case CompareVersions(c.Target, c.Floor) < 0:
		return fmt.Errorf("channel: target %s is below the floor %s", c.Target, c.Floor)
	}
	return nil
}

// Parse reads a channel and checks its signature against pubPEM. Nothing
// in a channel that fails is used.
func Parse(b []byte, pubPEM string) (Channel, error) {
	var c Channel
	if err := json.Unmarshal(b, &c); err != nil {
		return Channel{}, fmt.Errorf("channel: %w", err)
	}
	if err := c.Check(); err != nil {
		return Channel{}, err
	}
	sig, err := base64.StdEncoding.DecodeString(c.Signature)
	if err != nil {
		return Channel{}, errors.New("channel: signature encoding")
	}
	pub, err := ParsePublicKey(pubPEM)
	if err != nil {
		return Channel{}, err
	}
	sum := sha256.Sum256([]byte(c.SignedText()))
	if !ecdsa.VerifyASN1(pub, sum[:], sig) {
		return Channel{}, errors.New("channel: the signature does not verify against the channel key")
	}
	return c, nil
}

// Sign checks c, sets its signature with key and returns the file.
func Sign(c Channel, key *ecdsa.PrivateKey) ([]byte, error) {
	if err := c.Check(); err != nil {
		return nil, err
	}
	sum := sha256.Sum256([]byte(c.SignedText()))
	sig, err := ecdsa.SignASN1(rand.Reader, key, sum[:])
	if err != nil {
		return nil, err
	}
	c.Signature = base64.StdEncoding.EncodeToString(sig)
	return json.MarshalIndent(c, "", "  ")
}

// ParsePublicKey reads a PEM ECDSA public key.
func ParsePublicKey(s string) (*ecdsa.PublicKey, error) {
	blk, _ := pem.Decode([]byte(s))
	if blk == nil {
		return nil, errors.New("channel key: no PEM block")
	}
	k, err := x509.ParsePKIXPublicKey(blk.Bytes)
	if err != nil {
		return nil, fmt.Errorf("channel key: %w", err)
	}
	pub, ok := k.(*ecdsa.PublicKey)
	if !ok {
		return nil, errors.New("channel key: not ECDSA")
	}
	return pub, nil
}

// PublicPEM is key's public half as PEM.
func PublicPEM(key *ecdsa.PrivateKey) (string, error) {
	der, err := x509.MarshalPKIXPublicKey(&key.PublicKey)
	if err != nil {
		return "", err
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der})), nil
}

// CompareVersions orders dotted numeric versions as `sort -V` does for
// them: -1, 0 or 1. A missing part is 0.
func CompareVersions(a, b string) int {
	pa, pb := strings.Split(a, "."), strings.Split(b, ".")
	for i := 0; i < len(pa) || i < len(pb); i++ {
		var x, y uint64
		if i < len(pa) {
			x, _ = strconv.ParseUint(pa[i], 10, 64)
		}
		if i < len(pb) {
			y, _ = strconv.ParseUint(pb[i], 10, 64)
		}
		switch {
		case x < y:
			return -1
		case x > y:
			return 1
		}
	}
	return 0
}

// Bucket places a host in 0..99. It is the first four bytes of
// sha256("repose-hostd-rollout v1\n" + hostID), big-endian, mod 100; the
// bash updater computes the same from sha256sum. A host with no id yet
// (not registered) is 99, the last to move.
func Bucket(hostID string) int {
	if hostID == "" {
		return 99
	}
	sum := sha256.Sum256([]byte("repose-hostd-rollout v1\n" + hostID))
	return int(binary.BigEndian.Uint32(sum[:4]) % 100)
}

// BucketHex is the same as Bucket, from the sha256 hex a shell computes.
func BucketHex(sumHex string) (int, error) {
	if len(sumHex) < 8 {
		return 0, fmt.Errorf("bucket hex: need at least 8 hex characters, got %d", len(sumHex))
	}
	b, err := hex.DecodeString(sumHex[:8])
	if err != nil {
		return 0, err
	}
	return int(binary.BigEndian.Uint32(b) % 100), nil
}

// Local is what a host keeps between runs (the update state directory).
type Local struct {
	// Seq is the highest channel seq read; Floor the highest floor.
	Seq   int64
	Floor string
	// Bad lists versions this host rolled back from; it never installs
	// them again unless forced.
	Bad map[string]bool
	// HoldUntil is the owner's hold (DECISIONS I-2066); zero is none.
	HoldUntil time.Time
}

// Decision is what one run does.
type Decision struct {
	// Want is the version to install; "" is nothing to do.
	Want string
	// Event is the log word for the outcome: install, current, halted,
	// held, bad_version, below_floor, stale_seq.
	Event string
	// Downgrade is set when Want is older than the running version.
	Downgrade bool
	// Seq and Floor are what the host keeps after this run.
	Seq   int64
	Floor string
}

// Decide picks what a host runs from a verified channel. current is the
// running version ("" or "dev" when unknown), force installs a bad
// version again and ignores a hold.
func Decide(c Channel, hostID, current string, l Local, now time.Time, force bool) Decision {
	d := Decision{Seq: l.Seq, Floor: l.Floor}
	if c.Seq < l.Seq {
		d.Event = "stale_seq"
		return d
	}
	d.Seq = c.Seq
	if d.Floor == "" || CompareVersions(c.Floor, d.Floor) > 0 {
		d.Floor = c.Floor
	}
	if c.Halt && current != "" {
		d.Event = "halted"
		return d
	}
	want := c.Previous
	if !c.Halt && Bucket(hostID) < c.Percent {
		want = c.Target
	}
	known := current != "" && current != "dev"
	if !force && known && CompareVersions(want, current) == 0 {
		d.Event = "current"
		return d
	}
	if CompareVersions(want, d.Floor) < 0 {
		d.Event = "below_floor"
		return d
	}
	if l.Bad[want] && !force {
		d.Event = "bad_version"
		return d
	}
	security := c.Security && want == c.Target
	if !force && !security && !l.HoldUntil.IsZero() && now.Before(l.HoldUntil) {
		d.Event = "held"
		return d
	}
	d.Want = want
	d.Event = "install"
	d.Downgrade = known && CompareVersions(want, current) < 0
	return d
}
