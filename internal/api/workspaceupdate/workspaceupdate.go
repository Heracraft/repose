// Package workspaceupdate is the api's half of zero-restart repose-workspace
// binary hot-swaps (DECISIONS I-2096).
//
// `repose-admin workspace publish` validates a signed manifest-workspace.json
// and stores the active rollout in Postgres settings (`workspace_rollout`),
// then notifies api-grpc via LISTEN/NOTIFY. On every HostStream Hello and on
// each publish/rollback notification, api-grpc pushes Command.SetWorkspaceBinary
// to connected hosts advertising "workspace_swap" in Hello.features whose
// rollout bucket matches.
package workspaceupdate

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/heracraft/repose/internal/api/store"
	"github.com/heracraft/repose/internal/db"
	hostdv1 "github.com/heracraft/repose/internal/gen/hostd/v1"
	"github.com/heracraft/repose/internal/hostrollout"
	"github.com/heracraft/repose/internal/obs"
	wsmanifest "github.com/heracraft/repose/internal/workspaceupdate"
)

const (
	// RolloutSetting is the Postgres settings key storing the active workspace rollout JSON.
	RolloutSetting = "workspace_rollout"

	// NotifyChannel wakes api-grpc's delivery loop after a publish/rollback.
	NotifyChannel = "repose_workspace_rollout"

	// CmdPrefix prefixes SetWorkspaceBinary command IDs so OnResult routes them here.
	CmdPrefix = "workspace-swap-"

	// FeatureWorkspaceSwap mirrors workspaceupdate.FeatureWorkspaceSwap.
	FeatureWorkspaceSwap = wsmanifest.FeatureWorkspaceSwap
)

// Rollout is the active workspace daemon rollout persisted in settings.
type Rollout struct {
	Version        string          `json:"version"`
	ManifestJSON   json.RawMessage `json:"manifest_json"`
	Percent        int             `json:"percent"`
	Security       bool            `json:"security,omitempty"`
	AllowDowngrade bool            `json:"allow_downgrade,omitempty"`
	UpdatedAt      time.Time       `json:"updated_at"`
}

// Key uniquely identifies a rollout payload so delivery skips redundant resends
// on periodic ticks while re-delivering on any change or host reconnect.
func (r Rollout) Key() string {
	sum := sha256.Sum256(r.ManifestJSON)
	return fmt.Sprintf("%s|%t|%t|%s", r.Version, r.Security, r.AllowDowngrade, hex.EncodeToString(sum[:8]))
}

// Eligible reports whether hostID should receive a rollout at percent (0..100).
// Cloud hosts (owned == false) canary first whenever percent > 0; owned hosts
// roll out deterministically by hostrollout.Bucket(hostID) < percent.
func Eligible(hostID uuid.UUID, owned bool, percent int) bool {
	if percent <= 0 {
		return false
	}
	if percent >= 100 {
		return true
	}
	if !owned {
		return true
	}
	return hostrollout.Bucket(hostID.String()) < percent
}

// Load reads the active workspace rollout from settings; returns nil, nil when none is set.
func Load(ctx context.Context, q store.Querier) (*Rollout, error) {
	v, err := store.Setting(ctx, q, RolloutSetting)
	if err != nil || strings.TrimSpace(v) == "" {
		return nil, err
	}
	var r Rollout
	if err := json.Unmarshal([]byte(v), &r); err != nil {
		return nil, fmt.Errorf("workspace rollout setting: %w", err)
	}
	return &r, nil
}

// Save validates the manifest signature and rollout fields, stores RolloutSetting,
// and notifies connected api-grpc replicas via LISTEN/NOTIFY.
func Save(ctx context.Context, q store.Querier, r Rollout, pubPEM string) (*Rollout, error) {
	if r.Percent < 0 || r.Percent > 100 {
		return nil, fmt.Errorf("workspace rollout: percent must be 0..100, got %d", r.Percent)
	}
	if len(r.ManifestJSON) == 0 {
		return nil, errors.New("workspace rollout: manifest_json required")
	}
	m, err := wsmanifest.ParseManifest(r.ManifestJSON, pubPEM)
	if err != nil {
		return nil, err
	}
	r.Version = m.Version
	if r.UpdatedAt.IsZero() {
		r.UpdatedAt = time.Now().UTC()
	}
	b, err := json.Marshal(r)
	if err != nil {
		return nil, err
	}
	if err := store.SetSetting(ctx, q, RolloutSetting, string(b)); err != nil {
		return nil, err
	}
	if _, err := q.Exec(ctx, "select pg_notify($1, '')", NotifyChannel); err != nil {
		return nil, err
	}
	return &r, nil
}

// Sender is hostmgr's Send method.
type Sender interface {
	Send(ctx context.Context, hostID uuid.UUID, cmd *hostdv1.Command) error
}

// Service pushes active workspace rollouts to connected hosts on Hello and publish.
type Service struct {
	Pool      *db.Pool
	Send      Sender
	Log       *slog.Logger
	Interval  time.Duration // periodic reconcile tick; 0 defaults to 1 minute
	PubKeyPEM string        // empty defaults to workspaceupdate.ReleasePubKeyPEM

	mu        sync.Mutex
	delivered map[uuid.UUID]string
}

func (s *Service) log() *slog.Logger {
	if s.Log != nil {
		return s.Log
	}
	return obs.Nop(obs.ComponentAPI)
}

// OnHello immediately pushes the active workspace rollout to a connecting host
// when its Hello.features advertises "workspace_swap" and it matches the rollout bucket.
func (s *Service) OnHello(ctx context.Context, hostID uuid.UUID, h *hostdv1.Hello) {
	if s.Send == nil || !slices.Contains(h.GetFeatures(), FeatureWorkspaceSwap) {
		return
	}
	// Clear cached delivery so a reconnected or restarted hostd always receives the active rollout.
	s.mu.Lock()
	delete(s.delivered, hostID)
	s.mu.Unlock()
	s.deliver(ctx, &hostID)
}

// OnResult handles Command.SetWorkspaceBinary results; returns false for other commands.
func (s *Service) OnResult(_ context.Context, hostID uuid.UUID, r *hostdv1.Result) bool {
	if !strings.HasPrefix(r.GetCommandId(), CmdPrefix) {
		return false
	}
	if !r.GetOk() {
		s.log().Warn("host refused SetWorkspaceBinary", "event", "workspace_rollout",
			"host_id", hostID.String(), "code", r.GetError().GetCode())
		s.mu.Lock()
		delete(s.delivered, hostID)
		s.mu.Unlock()
	}
	return true
}

// Run delivers workspace rollouts on startup, on LISTEN/NOTIFY publish events,
// and on a periodic tick until ctx ends.
func (s *Service) Run(ctx context.Context) {
	kicks := make(chan struct{}, 1)
	go s.listen(ctx, kicks)
	every := s.Interval
	if every <= 0 {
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

func (s *Service) deliver(ctx context.Context, only *uuid.UUID) {
	if s.Send == nil {
		return
	}
	rollout, err := Load(ctx, s.Pool)
	if err != nil {
		s.log().Error("workspace rollout not read", "event", "workspace_rollout", "err", err.Error())
		return
	}
	if rollout == nil || rollout.Percent <= 0 {
		return
	}
	if _, err := wsmanifest.ParseManifest(rollout.ManifestJSON, s.PubKeyPEM); err != nil {
		s.log().Error("stored workspace rollout failed signature check", "event", "workspace_rollout", "err", err.Error())
		return
	}

	rows, err := s.Pool.Query(ctx, `select id, owner_account_id is not null from hosts
		where state in ('ready', 'draining') and $1 = any(features)
		and ($2::uuid is null or id = $2)`,
		FeatureWorkspaceSwap, only)
	if err != nil {
		s.log().Error("workspace rollout hosts not read", "event", "workspace_rollout", "err", err.Error())
		return
	}
	type targetHost struct {
		id    uuid.UUID
		owned bool
	}
	var targets []targetHost
	for rows.Next() {
		var th targetHost
		if rows.Scan(&th.id, &th.owned) == nil {
			targets = append(targets, th)
		}
	}
	rows.Close()

	key := rollout.Key()
	for _, th := range targets {
		if !Eligible(th.id, th.owned, rollout.Percent) {
			continue
		}
		s.mu.Lock()
		already := s.delivered[th.id] == key
		s.mu.Unlock()
		if already {
			continue
		}
		cmd := &hostdv1.Command{
			CommandId: CmdPrefix + uuid.NewString(),
			Cmd: &hostdv1.Command_SetWorkspaceBinary{
				SetWorkspaceBinary: &hostdv1.SetWorkspaceBinary{
					ManifestJson:   append([]byte(nil), rollout.ManifestJSON...),
					Security:       rollout.Security,
					AllowDowngrade: rollout.AllowDowngrade,
				},
			},
		}
		if err := s.Send.Send(ctx, th.id, cmd); err != nil {
			continue // host not connected to this replica; next Hello or tick delivers it
		}
		s.mu.Lock()
		if s.delivered == nil {
			s.delivered = map[uuid.UUID]string{}
		}
		s.delivered[th.id] = key
		s.mu.Unlock()
		s.log().Info("workspace rollout sent to host", "event", "workspace_rollout",
			"host_id", th.id.String(), "version", rollout.Version, "security", rollout.Security)
	}
}

func (s *Service) listen(ctx context.Context, kicks chan<- struct{}) {
	for ctx.Err() == nil {
		conn, err := s.Pool.Acquire(ctx)
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			s.log().Warn("workspace rollout listener could not acquire db conn", "event", "workspace_rollout", "err", err.Error())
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
