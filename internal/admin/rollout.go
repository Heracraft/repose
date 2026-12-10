package admin

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"flag"
	"fmt"
	"sort"
	"strconv"
	"time"

	"github.com/heracraft/repose/internal/api/hostupdate"
	"github.com/heracraft/repose/internal/api/store"
	"github.com/heracraft/repose/internal/hostrollout"
)

// ChannelKeySecret is the platform secret that holds the rollout channel
// key's private half (DECISIONS I-2064), sealed like the CA's.
const ChannelKeySecret = "hostd_channel_key"

// rolloutLockID serializes concurrent `repose-admin rollout` mutations in
// Postgres so two operators cannot mint conflicting channels with the same seq.
const rolloutLockID int64 = 0x726f6c6c6f7574 // "rollout"

// rolloutCmd is `repose-admin rollout` (DECISIONS I-2064): it signs the
// channel every owned host's repose-hostd-update obeys and stores it where
// GET /v1/public/hostd-channel serves it. Every change is a new file with
// the next seq, audited.
//
//	rollout init                                     make the channel key; print its public half
//	rollout pubkey                                   print the channel key's public half
//	rollout show                                     the channel, owned hosts by version, and 7-day refusals
//	rollout start VERSION [--percent 5] [--previous V] [--security]
//	rollout promote --percent N                      raise the target's share
//	rollout halt | resume                            stop every update / undo halt
//	rollout revert [--security]                      every host back to previous
//	rollout floor VERSION                            the oldest version a host may go back to
func (e *Env) rolloutCmd(ctx context.Context, args []string) error {
	if len(args) == 0 {
		return ErrUsage
	}
	if err := e.connect(ctx); err != nil {
		return err
	}
	switch args[0] {
	case "init":
		return e.rolloutInit(ctx)
	case "pubkey":
		return e.rolloutPubkey(ctx)
	case "show":
		return e.rolloutShow(ctx)
	}
	tx, err := e.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, "select pg_advisory_xact_lock($1)", rolloutLockID); err != nil {
		return err
	}
	cur, have, err := currentChannel(ctx, tx)
	if err != nil {
		return err
	}
	next := cur
	switch args[0] {
	case "start":
		fs := flag.NewFlagSet("rollout start", flag.ContinueOnError)
		fs.SetOutput(e.Stderr)
		percent := fs.Int("percent", 5, "the share of owned hosts that take it first (1 to 100)")
		previous := fs.String("previous", "", "what every other host runs (default: the current channel's, or its target once at 100)")
		security := fs.Bool("security", false, "a security release: an owner's hold does not keep it off")
		version, rest := splitPositional(args[1:], map[string]bool{"-percent": true, "--percent": true, "-previous": true, "--previous": true})
		if err := fs.Parse(rest); err != nil || version == "" || fs.NArg() > 0 || *percent < 1 || *percent > 100 {
			return fmt.Errorf("%w: rollout start VERSION [--percent 1..100] [--previous V] [--security]", ErrUsage)
		}
		prev := *previous
		if prev == "" && have {
			prev = cur.Previous
			if cur.Percent == 100 && !cur.Halt {
				prev = cur.Target
			}
		}
		if prev == "" {
			return fmt.Errorf("%w: the first rollout needs --previous, the version every host runs now", ErrUsage)
		}
		next.Target, next.Percent, next.Previous, next.Security, next.Halt = version, *percent, prev, *security, false
		if next.Floor == "" {
			next.Floor = prev
		}
		if hostrollout.CompareVersions(prev, next.Floor) < 0 {
			return fmt.Errorf("previous %s is below the floor %s, which hosts never go under", prev, next.Floor)
		}
	case "promote":
		fs := flag.NewFlagSet("rollout promote", flag.ContinueOnError)
		fs.SetOutput(e.Stderr)
		percent := fs.Int("percent", 0, "the new share, above the current one")
		if err := fs.Parse(args[1:]); err != nil || fs.NArg() > 0 || !have || *percent <= cur.Percent || *percent > 100 {
			return fmt.Errorf("%w: rollout promote --percent N, above the channel's %d and at most 100", ErrUsage, cur.Percent)
		}
		if cur.Halt {
			return errors.New("the rollout is halted; run `repose-admin rollout resume` before promoting")
		}
		next.Percent = *percent
	case "halt", "resume":
		if len(args) != 1 {
			return fmt.Errorf("%w: rollout %s", ErrUsage, args[0])
		}
		if !have {
			return errors.New("no channel is published; rollout start makes one")
		}
		next.Halt = args[0] == "halt"
	case "revert":
		fs := flag.NewFlagSet("rollout revert", flag.ContinueOnError)
		fs.SetOutput(e.Stderr)
		security := fs.Bool("security", false, "also revert hosts with an active owner update hold")
		if err := fs.Parse(args[1:]); err != nil || fs.NArg() > 0 {
			return fmt.Errorf("%w: rollout revert [--security]", ErrUsage)
		}
		if !have {
			return errors.New("no channel is published; rollout start makes one")
		}
		// Revert moves every host back to previous; pass --security to
		// also pull back hosts that have an active owner update hold.
		next.Target, next.Percent, next.Security, next.Halt = cur.Previous, 100, *security, false
	case "floor":
		if !have || len(args) != 2 {
			return fmt.Errorf("%w: rollout floor VERSION", ErrUsage)
		}
		if !hostrollout.ValidVersion(args[1]) {
			return fmt.Errorf("%w: invalid version %q", ErrUsage, args[1])
		}
		if cur.Floor != "" && hostrollout.CompareVersions(args[1], cur.Floor) < 0 {
			return fmt.Errorf("cannot lower the floor from %s to %s; hosts keep the highest floor they have seen", cur.Floor, args[1])
		}
		next.Floor = args[1]
	default:
		return fmt.Errorf("%w: rollout init | pubkey | show | start | promote | halt | resume | revert | floor", ErrUsage)
	}
	next.Seq = cur.Seq + 1
	next.SignedAt = time.Now().Unix()
	next.Signature = ""
	b, err := e.signChannel(ctx, next)
	if err != nil {
		return err
	}
	if err := store.SetSetting(ctx, tx, hostupdate.ChannelSetting, string(b)); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return err
	}
	detail := map[string]any{"seq": next.Seq, "target": next.Target, "percent": next.Percent, "previous": next.Previous, "floor": next.Floor, "halt": next.Halt, "security": next.Security}
	if _, err := e.audited(ctx, "rollout_"+args[0], "hostd_channel", detail); err != nil {
		return err
	}
	e.printChannel(next)
	return nil
}

// splitPositional extracts one positional argument whether it appears
// before or after flags, returning the positional value and the remaining
// flags/args for FlagSet.Parse.
func splitPositional(args []string, takesVal map[string]bool) (string, []string) {
	var pos string
	var rest []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			rest = append(rest, args[i:]...)
			break
		}
		if len(a) > 0 && a[0] == '-' {
			rest = append(rest, a)
			if takesVal[a] && i+1 < len(args) {
				i++
				rest = append(rest, args[i])
			}
			continue
		}
		if pos == "" {
			pos = a
		} else {
			rest = append(rest, a)
		}
	}
	return pos, rest
}

func currentChannel(ctx context.Context, q store.Querier) (hostrollout.Channel, bool, error) {
	v, err := store.Setting(ctx, q, hostupdate.ChannelSetting)
	if err != nil || v == "" {
		return hostrollout.Channel{}, false, err
	}
	var c hostrollout.Channel
	if err := json.Unmarshal([]byte(v), &c); err != nil {
		return hostrollout.Channel{}, false, fmt.Errorf("the stored channel: %w", err)
	}
	return c, true, nil
}

func (e *Env) channelKey(ctx context.Context) (*ecdsa.PrivateKey, error) {
	sec, err := e.secretsStore(ctx)
	if err != nil {
		return nil, err
	}
	b, err := sec.GetPlatform(ctx, ChannelKeySecret)
	if err != nil || len(b) == 0 {
		return nil, errors.New("no channel key; run `repose-admin rollout init` first")
	}
	blk, _ := pem.Decode(b)
	if blk == nil {
		return nil, errors.New("the channel key is not PEM")
	}
	k, err := x509.ParsePKCS8PrivateKey(blk.Bytes)
	if err != nil {
		return nil, err
	}
	ek, ok := k.(*ecdsa.PrivateKey)
	if !ok {
		return nil, errors.New("the channel key is not ECDSA")
	}
	return ek, nil
}

// signChannel signs c and checks the result against the key's public
// half, so a file no host would accept is never stored.
func (e *Env) signChannel(ctx context.Context, c hostrollout.Channel) ([]byte, error) {
	k, err := e.channelKey(ctx)
	if err != nil {
		return nil, err
	}
	b, err := hostrollout.Sign(c, k)
	if err != nil {
		return nil, err
	}
	pub, err := hostrollout.PublicPEM(k)
	if err != nil {
		return nil, err
	}
	if _, err := hostrollout.Parse(b, pub); err != nil {
		return nil, fmt.Errorf("the signed channel does not verify: %w", err)
	}
	return b, nil
}

func (e *Env) rolloutInit(ctx context.Context) error {
	sec, err := e.secretsStore(ctx)
	if err != nil {
		return err
	}
	if b, err := sec.GetPlatform(ctx, ChannelKeySecret); err == nil && len(b) > 0 {
		return errors.New("the channel key exists; a new one would make every host refuse the channel until it carries the new public half")
	}
	k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return err
	}
	der, err := x509.MarshalPKCS8PrivateKey(k)
	if err != nil {
		return err
	}
	if err := sec.PutPlatform(ctx, ChannelKeySecret, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})); err != nil {
		return err
	}
	pub, err := hostrollout.PublicPEM(k)
	if err != nil {
		return err
	}
	if _, err := e.audited(ctx, "rollout_init", "hostd_channel", nil); err != nil {
		return err
	}
	_, _ = fmt.Fprintf(e.Stdout, "%s\nPut this in internal/hostrollout/key.go (ChannelPubKeyPEM) and images/hostd-bundle/host/etc/repose/channel.pub, and release hostd with it.\n", pub)
	return nil
}

func (e *Env) rolloutPubkey(ctx context.Context) error {
	k, err := e.channelKey(ctx)
	if err != nil {
		return err
	}
	pub, err := hostrollout.PublicPEM(k)
	if err != nil {
		return err
	}
	_, _ = fmt.Fprint(e.Stdout, pub)
	return nil
}

func (e *Env) rolloutShow(ctx context.Context) error {
	c, have, err := currentChannel(ctx, e.pool)
	if err != nil {
		return err
	}
	if have {
		e.printChannel(c)
	} else {
		_, _ = fmt.Fprintln(e.Stdout, "channel: none (hosts take the newest hostd release)")
	}
	rows, err := e.pool.Query(ctx, `select coalesce(hostd_version, 'unknown'), count(*),
		count(*) filter (where update_outcome in ('rolled_back','selftest_failed') and update_at > now() - interval '7 days'),
		count(*) filter (where update_hold_until > now())
		from hosts where owner_account_id is not null and state in ('ready','draining','unreachable') group by 1`)
	if err != nil {
		return err
	}
	defer rows.Close()
	type verRow struct {
		v               string
		n, refused, hld int64
	}
	var vrows []verRow
	for rows.Next() {
		var r verRow
		if err := rows.Scan(&r.v, &r.n, &r.refused, &r.hld); err != nil {
			return err
		}
		vrows = append(vrows, r)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	sort.Slice(vrows, func(i, j int) bool {
		a, b := vrows[i].v, vrows[j].v
		va, vb := hostrollout.ValidVersion(a), hostrollout.ValidVersion(b)
		if va && vb {
			return hostrollout.CompareVersions(a, b) < 0
		}
		if va != vb {
			return va
		}
		return a < b
	})
	out := [][]string{{"VERSION", "HOSTS", "REFUSED (7 DAYS)", "HELD"}}
	for _, r := range vrows {
		out = append(out, []string{r.v, strconv.FormatInt(r.n, 10), strconv.FormatInt(r.refused, 10), strconv.FormatInt(r.hld, 10)})
	}
	e.table(out)

	refRows, err := e.pool.Query(ctx, `select coalesce(update_version, 'unknown'), update_outcome, count(*)
		from hosts where owner_account_id is not null and state in ('ready','draining','unreachable')
		and update_outcome in ('rolled_back','selftest_failed') and update_at > now() - interval '7 days'
		group by 1, 2`)
	if err != nil {
		return err
	}
	defer refRows.Close()
	type refRow struct {
		v, outcome string
		n          int64
	}
	var refs []refRow
	for refRows.Next() {
		var r refRow
		if err := refRows.Scan(&r.v, &r.outcome, &r.n); err != nil {
			return err
		}
		refs = append(refs, r)
	}
	if err := refRows.Err(); err != nil {
		return err
	}
	if len(refs) > 0 {
		sort.Slice(refs, func(i, j int) bool {
			if c := hostrollout.CompareVersions(refs[i].v, refs[j].v); c != 0 {
				return c < 0
			}
			return refs[i].outcome < refs[j].outcome
		})
		_, _ = fmt.Fprintln(e.Stdout)
		rt := [][]string{{"REFUSED VERSION", "OUTCOME", "HOSTS"}}
		for _, r := range refs {
			rt = append(rt, []string{r.v, r.outcome, strconv.FormatInt(r.n, 10)})
		}
		e.table(rt)
	}
	return nil
}

func (e *Env) printChannel(c hostrollout.Channel) {
	state := "rolling"
	switch {
	case c.Halt:
		state = "halted"
	case c.Percent == 100:
		state = "complete"
	}
	sec := ""
	if c.Security {
		sec = " (security)"
	}
	_, _ = fmt.Fprintf(e.Stdout, "channel: seq %d, %s\ntarget:   %s%s on %d%% of owned hosts\nprevious: %s\nfloor:    %s\nsigned:   %s\n",
		c.Seq, state, c.Target, sec, c.Percent, c.Previous, c.Floor, time.Unix(c.SignedAt, 0).UTC().Format(time.RFC3339))
}
