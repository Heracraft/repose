// Package hostupdate is the api's half of owned-host updates (DECISIONS
// I-2064..I-2066): it records each hostd's version and its updater's last
// install from Hello, counts rollbacks, serves the signed rollout channel,
// and delivers the owner's update hold to the host.
//
// The channel itself is signed by `repose-admin rollout` and stored in the
// settings row ChannelSetting; the api never holds the channel key's
// private half in memory and never changes the file it serves.
package hostupdate

import (
	"context"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/prometheus/client_golang/prometheus"

	"github.com/heracraft/repose/internal/api/store"
	"github.com/heracraft/repose/internal/db"
	hostdv1 "github.com/heracraft/repose/internal/gen/hostd/v1"
	"github.com/heracraft/repose/internal/hostrollout"
)

// ChannelSetting is the settings key that holds the signed channel.json.
const ChannelSetting = "hostd_channel"

// FeatureUpdateHold is the Hello feature of a hostd that takes
// SetUpdateHold (hostd's guest.FeatureUpdateHold; the api does not import
// hostd).
const FeatureUpdateHold = "update_hold"

// HoldPrefix starts the command id of every SetUpdateHold, so its Result
// is this package's.
const HoldPrefix = "update-hold-"

// NotifyChannel wakes the delivery loop after a hold changes.
const NotifyChannel = "repose_update_holds"

// MaxHold is the longest hold an owner may set.
const MaxHold = 7 * 24 * time.Hour

// defaultChannelCacheTTL keeps unauthenticated GET /v1/public/hostd-channel
// off Postgres without holding stale channel files for long.
const defaultChannelCacheTTL = 15 * time.Second

// maxFutureReportSkew rejects forged future update_at timestamps that would
// permanently block newer real updates.
const maxFutureReportSkew = 5 * time.Minute

// Sender is hostmgr's Send.
type Sender interface {
	Send(ctx context.Context, hostID uuid.UUID, cmd *hostdv1.Command) error
}

// Service records and delivers. Send and Rollbacks may be nil (the http
// replica, which only stores and notifies).
type Service struct {
	Pool            *db.Pool
	Send            Sender
	Rollbacks       *prometheus.CounterVec // outcome
	Log             *slog.Logger
	Interval        time.Duration // the delivery loop's tick; 0 is a minute
	ChannelCacheTTL time.Duration // <0 disables caching; 0 uses defaultChannelCacheTTL
	FreezeApplyWait time.Duration // <0 disables waiting after SetFreeze; 0 uses defaultFreezeApplyWait

	chanMu   sync.Mutex
	chanAt   time.Time
	chanData []byte
	chanHave bool
}

// InvalidateChannelCache drops the cached channel bytes (tests).
func (s *Service) InvalidateChannelCache() {
	s.chanMu.Lock()
	s.chanAt = time.Time{}
	s.chanData = nil
	s.chanHave = false
	s.chanMu.Unlock()
}

// Channel is the signed channel.json, nil when none is published.
func (s *Service) Channel(ctx context.Context) ([]byte, error) {
	ttl := s.ChannelCacheTTL
	if ttl == 0 {
		ttl = defaultChannelCacheTTL
	}
	if ttl > 0 {
		s.chanMu.Lock()
		if !s.chanAt.IsZero() && time.Since(s.chanAt) < ttl {
			var out []byte
			if s.chanHave {
				out = append([]byte(nil), s.chanData...)
			}
			s.chanMu.Unlock()
			return out, nil
		}
		s.chanMu.Unlock()
	}
	v, err := store.Setting(ctx, s.Pool, ChannelSetting)
	if err != nil {
		return nil, err
	}
	var out []byte
	if v != "" {
		out = []byte(v)
	}
	if ttl > 0 {
		s.chanMu.Lock()
		s.chanAt = time.Now()
		s.chanHave = len(out) > 0
		s.chanData = append([]byte(nil), out...)
		s.chanMu.Unlock()
	}
	return out, nil
}

// recordUpdate stores a host's reported last install (Hello or Heartbeat),
// allowlisting outcomes and rejecting forged far-future timestamps so an
// owned host cannot explode Prometheus cardinality or freeze update_at.
func (s *Service) recordUpdate(ctx context.Context, hostID uuid.UUID, u *hostdv1.UpdateReport) {
	if u == nil || u.At <= 0 {
		return
	}
	outcome := clip(u.Outcome)
	if !hostrollout.ValidOutcome(outcome) {
		return
	}
	if u.At > time.Now().Add(maxFutureReportSkew).Unix() {
		return
	}
	ver := clip(u.Version)
	if ver != "" && ver != "dev" && !hostrollout.ValidVersion(ver) {
		ver = ""
	}
	from := clip(u.From)
	if from != "" && from != "dev" && !hostrollout.ValidVersion(from) {
		from = ""
	}
	var fresh bool
	err := s.Pool.QueryRow(ctx, `update hosts set update_outcome = $2, update_version = $3, update_from = $4, update_at = to_timestamp($5)
		where id = $1 and (update_at is null or update_at < to_timestamp($5)) returning true`,
		hostID, outcome, ver, from, u.At).Scan(&fresh)
	if err == nil && fresh && outcome != "updated" {
		if s.Rollbacks != nil {
			s.Rollbacks.WithLabelValues(outcome).Inc()
		}
		s.Log.Warn("an owned host refused a hostd update", "event", "hostd_update_refused", "host_id", hostID.String(),
			"outcome", outcome, "version", ver, "from", from)
	}
}

// OnHello records the host's version and last install, and what hold the
// host keeps; a hold that differs from the row's is sent by the loop.
func (s *Service) OnHello(ctx context.Context, hostID uuid.UUID, h *hostdv1.Hello) {
	if v := strings.TrimSpace(h.GetHostdVersion()); v != "" && (v == "dev" || hostrollout.ValidVersion(v)) {
		if _, err := s.Pool.Exec(ctx, "update hosts set hostd_version = $2 where id = $1", hostID, v); err != nil {
			s.Log.Error("hostd version not stored", "event", "hostd_update", "host_id", hostID.String(), "err", err.Error())
		}
	}
	s.recordUpdate(ctx, hostID, h.GetLastUpdate())
	if hasFeature(h.GetFeatures(), FeatureUpdateHold) {
		if _, err := s.Pool.Exec(ctx, "update hosts set update_hold_sent = $2 where id = $1", hostID, h.GetUpdateHoldUntil()); err != nil {
			s.Log.Error("update hold not recorded", "event", "update_hold", "host_id", hostID.String(), "err", err.Error())
		}
		s.deliver(ctx, &hostID)
	}
	if hasFeature(h.GetFeatures(), FeatureHostFreeze) {
		s.recordFreeze(ctx, hostID, h.GetFreezeState(), h.GetFreezeChoice(), h.GetFreezeTpm())
		if s.Send != nil {
			s.deliverFreeze(ctx, &hostID)
		}
	}
	if hasFeature(h.GetFeatures(), FeatureHostVoice) {
		s.recordVoice(ctx, hostID, h.GetVoiceState(), h.GetVoiceChoice(), h.GetVoiceModel(), h.GetVoiceReady())
		if s.Send != nil {
			s.deliverVoice(ctx, &hostID)
		}
	}
}

// OnHeartbeat records any newer last-result.json reported on a Heartbeat
// (e.g. selftest_failed, which does not restart hostd, or updated written
// after Hello).
func (s *Service) OnHeartbeat(ctx context.Context, hostID uuid.UUID, hb *hostdv1.Heartbeat) {
	if hb == nil {
		return
	}
	s.recordUpdate(ctx, hostID, hb.GetLastUpdate())
	s.recordFreeze(ctx, hostID, hb.GetFreezeState(), hb.GetFreezeChoice(), hb.GetFreezeTpm())
	s.recordVoice(ctx, hostID, hb.GetVoiceState(), hb.GetVoiceChoice(), hb.GetVoiceModel(), hb.GetVoiceReady())
}

// SetHold stores the owner's hold (nil clears it) and wakes the loop.
func (s *Service) SetHold(ctx context.Context, hostID uuid.UUID, until *time.Time) error {
	if _, err := s.Pool.Exec(ctx, "update hosts set update_hold_until = $2 where id = $1", hostID, until); err != nil {
		return err
	}
	_, err := s.Pool.Exec(ctx, "select pg_notify($1, '')", NotifyChannel)
	return err
}

// OnResult takes a SetUpdateHold's answer; false for any other command.
// When the host refuses or fails to persist the hold, update_hold_sent is
// cleared so the next delivery tick retries it.
func (s *Service) OnResult(ctx context.Context, hostID uuid.UUID, r *hostdv1.Result) bool {
	if isFreezeResult(r) {
		s.onFreezeResult(ctx, hostID, r)
		return true
	}
	if isVoiceResult(r) {
		s.onVoiceResult(ctx, hostID, r)
		return true
	}
	if !strings.HasPrefix(r.GetCommandId(), HoldPrefix) {
		return false
	}
	if !r.GetOk() {
		s.Log.Warn("update hold refused", "event", "update_hold", "host_id", hostID.String(), "code", r.GetError().GetCode())
		if _, err := s.Pool.Exec(ctx, "update hosts set update_hold_sent = null where id = $1", hostID); err != nil {
			s.Log.Error("update hold retry mark failed", "event", "update_hold", "host_id", hostID.String(), "err", err.Error())
		}
	}
	return true
}

// Run delivers holds until ctx ends: at each tick and each notify.
func (s *Service) Run(ctx context.Context) {
	kicks := make(chan struct{}, 1)
	go s.listen(ctx, kicks)
	every := s.Interval
	if every == 0 {
		every = time.Minute
	}
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		s.deliver(ctx, nil)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		case <-kicks:
		}
	}
}

// deliver sends SetUpdateHold to every host advertising FeatureUpdateHold
// (owned hosts and unified --fleet hosts; NixOS fleet hosts do not advertise
// it, DECISIONS I-2595) whose hold differs from what it last reported or was
// sent. An expired hold is 0.
func (s *Service) deliver(ctx context.Context, only *uuid.UUID) {
	if s.Send == nil {
		return
	}
	if only == nil {
		s.deliverFreeze(ctx, nil)
		s.deliverVoice(ctx, nil)
	}
	rows, err := s.Pool.Query(ctx, `select id, case when update_hold_until > now() then extract(epoch from update_hold_until)::bigint else 0 end from hosts
		where state in ('ready','draining') and $1 = any(features)
		and ($2::uuid is null or id = $2)
		and coalesce(update_hold_sent, -1) <> case when update_hold_until > now() then extract(epoch from update_hold_until)::bigint else 0 end`,
		FeatureUpdateHold, only)
	if err != nil {
		s.Log.Error("update holds not read", "event", "update_hold", "err", err.Error())
		return
	}
	type pending struct {
		id    uuid.UUID
		until int64
	}
	var ps []pending
	for rows.Next() {
		var p pending
		if rows.Scan(&p.id, &p.until) == nil {
			ps = append(ps, p)
		}
	}
	rows.Close()
	for _, p := range ps {
		cmd := &hostdv1.Command{CommandId: HoldPrefix + uuid.NewString(), Cmd: &hostdv1.Command_SetUpdateHold{SetUpdateHold: &hostdv1.SetUpdateHold{UntilUnix: p.until}}}
		if err := s.Send.Send(ctx, p.id, cmd); err != nil {
			continue // not connected here; its next Hello or tick sends it
		}
		if _, err := s.Pool.Exec(ctx, "update hosts set update_hold_sent = $2 where id = $1", p.id, p.until); err != nil {
			s.Log.Error("update hold sent but not recorded", "event", "update_hold", "host_id", p.id.String(), "err", err.Error())
		}
	}
}

func (s *Service) listen(ctx context.Context, kicks chan<- struct{}) {
	for ctx.Err() == nil {
		conn, err := s.Pool.Acquire(ctx)
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			s.Log.Warn("update hold listener could not acquire db conn", "event", "update_hold", "err", err.Error())
			select {
			case <-ctx.Done():
				return
			case <-time.After(time.Second):
				continue
			}
		}
		if _, err := conn.Exec(ctx, "listen "+NotifyChannel); err == nil {
			for {
				if _, err := conn.Conn().WaitForNotification(ctx); err != nil {
					break
				}
				select {
				case kicks <- struct{}{}:
				default:
				}
			}
		}
		_ = conn.Conn().Close(context.Background())
		conn.Release()
		select {
		case <-ctx.Done():
		case <-time.After(time.Second):
		}
	}
}

func hasFeature(fs []string, f string) bool {
	for _, x := range fs {
		if x == f {
			return true
		}
	}
	return false
}

// clip keeps a host-sent word to a short, printable length for a row.
func clip(s string) string {
	s = strings.TrimSpace(s)
	if len(s) > 64 {
		s = s[:64]
	}
	return s
}
