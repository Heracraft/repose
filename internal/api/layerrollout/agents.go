package layerrollout

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"google.golang.org/protobuf/proto"

	"github.com/heracraft/repose/internal/api/store"
	"github.com/heracraft/repose/internal/db"
	hostdv1 "github.com/heracraft/repose/internal/gen/hostd/v1"
	"github.com/heracraft/repose/internal/layer"
	"github.com/heracraft/repose/internal/machost"
	"github.com/heracraft/repose/internal/obs"
)

const (
	// AgentSetting is the settings key of the per-agent pack rollout (DECISIONS I-2777).
	AgentSetting = "agent_pack_rollout"
	// AgentNotifyChannel wakes the agent-pack delivery loop after a change.
	AgentNotifyChannel = "repose_agent_pack_rollout"
	// AgentCmdPrefix starts command ids sent by AgentService so OnResult recognizes them.
	AgentCmdPrefix = "agent-pack-"
	// AgentFeature is in Hello.features of a host that accepts SetAgentPacks.
	AgentFeature = "guest_agent_packs"

	// AgentBake is the default canary wait for a per-agent CLI pack before
	// `agent-pack everyone` promotes it without --now.
	AgentBake = 15 * time.Minute
)

// AgentRelease is one signed per-agent pack published for both architectures.
type AgentRelease struct {
	AMD64URL string `json:"amd64_url"`
	ARM64URL string `json:"arm64_url"`
}

// AgentTarget is the rollout state for one canonical coding agent CLI.
type AgentTarget struct {
	Version  string                  `json:"version"`
	Stage    string                  `json:"stage"`
	StageAt  time.Time               `json:"stage_at"`
	Revert   bool                    `json:"revert,omitempty"`
	History  []string                `json:"history,omitempty"`
	Pulled   []string                `json:"pulled,omitempty"`
	Releases map[string]AgentRelease `json:"releases,omitempty"`
}

func (t *AgentTarget) settled() string {
	if t == nil || len(t.History) == 0 {
		return None
	}
	return t.History[len(t.History)-1]
}

func (t *AgentTarget) before() string {
	if t == nil {
		return None
	}
	for _, v := range slices.Backward(t.History) {
		if v != t.Version {
			return v
		}
	}
	return None
}

// AgentRollout holds independent live-update targets per coding agent CLI,
// completely decoupled from the 24-hour core-layer rollout (DECISIONS I-2777).
type AgentRollout struct {
	First  []uuid.UUID             `json:"first,omitempty"`
	Agents map[string]*AgentTarget `json:"agents,omitempty"`
}

// LoadAgents reads the per-agent pack rollout setting.
func LoadAgents(ctx context.Context, q store.Querier) (*AgentRollout, error) {
	v, err := store.Setting(ctx, q, AgentSetting)
	if err != nil {
		return nil, err
	}
	r := &AgentRollout{Agents: map[string]*AgentTarget{}}
	if strings.TrimSpace(v) == "" {
		return r, nil
	}
	if err := json.Unmarshal([]byte(v), r); err != nil {
		return nil, fmt.Errorf("agent pack rollout setting: %w", err)
	}
	if r.Agents == nil {
		r.Agents = map[string]*AgentTarget{}
	}
	return r, nil
}

// ChangeAgents runs f on the per-agent pack rollout under a Postgres advisory
// lock and notifies connected api-grpc replicas.
func ChangeAgents(ctx context.Context, pool *db.Pool, f func(*AgentRollout) error) (*AgentRollout, error) {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, "select pg_advisory_xact_lock(hashtext($1))", AgentSetting); err != nil {
		return nil, err
	}
	r, err := LoadAgents(ctx, tx)
	if err != nil {
		return nil, err
	}
	if err := f(r); err != nil {
		return nil, err
	}
	for name, t := range r.Agents {
		if t == nil {
			delete(r.Agents, name)
			continue
		}
		used := append([]string{t.Version}, t.History...)
		for v := range t.Releases {
			if !slices.Contains(used, v) {
				delete(t.Releases, v)
			}
		}
	}
	b, err := json.Marshal(r)
	if err != nil {
		return nil, err
	}
	if err := store.SetSetting(ctx, tx, AgentSetting, string(b)); err != nil {
		return nil, err
	}
	if _, err := tx.Exec(ctx, "select pg_notify($1, '')", AgentNotifyChannel); err != nil {
		return nil, err
	}
	return r, tx.Commit(ctx)
}

// Publish starts a per-agent pack rollout with the canary accounts.
func (r *AgentRollout) Publish(agent, version string, rel AgentRelease, now time.Time) error {
	if !layer.ValidAgentName(agent) {
		return fmt.Errorf("agent %q", agent)
	}
	if !layer.ValidAgentVersion(version) {
		return fmt.Errorf("version %q", version)
	}
	if len(r.First) == 0 {
		return errors.New("no first accounts are named (agent-pack first HANDLE...)")
	}
	if r.Agents == nil {
		r.Agents = map[string]*AgentTarget{}
	}
	t := r.Agents[agent]
	if t == nil {
		t = &AgentTarget{}
		r.Agents[agent] = t
	}
	if slices.Contains(t.Pulled, version) {
		return fmt.Errorf("%s %s was pulled; publish a newer version", agent, version)
	}
	if settled := t.settled(); settled != None && machost.CompareVersions(version, settled) <= 0 {
		return fmt.Errorf("%s %s is not newer than settled %s", agent, version, settled)
	}
	if t.Releases == nil {
		t.Releases = map[string]AgentRelease{}
	}
	t.Releases[version] = rel
	t.Version, t.Stage, t.StageAt = version, StageFirst, now
	return nil
}

// Everyone promotes a canary per-agent pack to all running machines.
func (r *AgentRollout) Everyone(agent string, skipWait bool, now time.Time) error {
	if !layer.ValidAgentName(agent) {
		return fmt.Errorf("agent %q", agent)
	}
	t := r.Agents[agent]
	if t == nil || t.Version == "" || t.Stage != StageFirst {
		return fmt.Errorf("%s has no pack with the first accounts", agent)
	}
	if !skipWait && now.Sub(t.StageAt) < AgentBake {
		return fmt.Errorf("%s %s has been with first accounts for %s of %s (pass --now to skip)",
			agent, t.Version, now.Sub(t.StageAt).Round(time.Second), AgentBake)
	}
	t.Stage, t.StageAt, t.Revert = StageEveryone, now, false
	t.History = append(t.History, t.Version)
	if len(t.History) > historyKept {
		t.History = t.History[len(t.History)-historyKept:]
	}
	return nil
}

// Pull reverts one agent pack back to its previous settled version (or base).
func (r *AgentRollout) Pull(agent string, now time.Time) error {
	if !layer.ValidAgentName(agent) {
		return fmt.Errorf("agent %q", agent)
	}
	t := r.Agents[agent]
	if t == nil || t.Version == "" || t.Version == None {
		return fmt.Errorf("%s has nothing published", agent)
	}
	bad := t.Version
	t.History = slices.DeleteFunc(t.History, func(v string) bool { return v == bad })
	to := t.settled()
	if !slices.Contains(t.Pulled, bad) {
		t.Pulled = append(t.Pulled, bad)
	}
	if len(t.Pulled) > 50 {
		t.Pulled = t.Pulled[len(t.Pulled)-50:]
	}
	t.Version, t.Stage, t.StageAt, t.Revert = to, StageEveryone, now, true
	return nil
}

func (r *AgentRollout) offered(stage string, account uuid.UUID) bool {
	return stage == StageEveryone || slices.Contains(r.First, account)
}

func (r *AgentRollout) wish(guests map[string]uuid.UUID) *hostdv1.SetAgentPacks {
	out := &hostdv1.SetAgentPacks{}
	names := make([]string, 0, len(r.Agents))
	for name, t := range r.Agents {
		if t != nil && t.Version != "" {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	for _, name := range names {
		t := r.Agents[name]
		w := &hostdv1.AgentPackWish{
			Agent:   name,
			Version: t.Version,
			Revert:  t.Revert,
			Guests:  map[string]string{},
		}
		if t.Stage != StageEveryone {
			w.Version = t.before()
			for gid, acct := range guests {
				if r.offered(t.Stage, acct) {
					w.Guests[gid] = t.Version
				}
			}
		}
		for v, rel := range t.Releases {
			w.Releases = append(w.Releases, &hostdv1.AgentPackRelease{
				Version:  v,
				Amd64Url: rel.AMD64URL,
				Arm64Url: rel.ARM64URL,
			})
		}
		slices.SortFunc(w.Releases, func(a, b *hostdv1.AgentPackRelease) int {
			return strings.Compare(a.Version, b.Version)
		})
		out.Agents = append(out.Agents, w)
	}
	return out
}

// AgentService delivers SetAgentPacks to hosts advertising AgentFeature and
// records GuestAgentPacks reports from Hello and events.
type AgentService struct {
	Pool     *db.Pool
	Send     Sender
	Log      *slog.Logger
	Interval time.Duration // periodic reconcile interval; 0 defaults to 1 minute

	mu      sync.Mutex
	told    map[uuid.UUID]string
	reports map[string]map[string]*hostdv1.GuestAgentPack // guest_id -> agent -> last report
}

func (s *AgentService) log() *slog.Logger {
	if s.Log != nil {
		return s.Log
	}
	return obs.Nop(obs.ComponentAPI)
}

// OnHello records per-agent pack reports from Hello and pushes current wishes.
func (s *AgentService) OnHello(ctx context.Context, hostID uuid.UUID, h *hostdv1.Hello) {
	for _, g := range h.GetGuests() {
		if g.GetAgentPacks() != nil {
			s.record(hostID, g.GetAgentPacks())
		}
	}
	if s.Send == nil || !slices.Contains(h.GetFeatures(), AgentFeature) {
		return
	}
	s.forget(hostID)
	s.deliver(ctx, &hostID)
}

// OnEvent records a GuestAgentPacks event; returns false for all other events.
func (s *AgentService) OnEvent(_ context.Context, hostID uuid.UUID, ev *hostdv1.Event) bool {
	p := ev.GetGuestAgentPacks()
	if p == nil {
		return false
	}
	s.record(hostID, p)
	return true
}

// OnResult handles results of SetAgentPacks commands; returns false for others.
func (s *AgentService) OnResult(_ context.Context, hostID uuid.UUID, r *hostdv1.Result) bool {
	if !strings.HasPrefix(r.GetCommandId(), AgentCmdPrefix) {
		return false
	}
	if !r.GetOk() {
		s.log().Warn("host refused SetAgentPacks", "event", "agent_pack_rollout", "host_id", hostID.String(), "code", r.GetError().GetCode())
		s.forget(hostID)
	}
	return true
}

func (s *AgentService) forget(hostID uuid.UUID) {
	s.mu.Lock()
	delete(s.told, hostID)
	s.mu.Unlock()
}

func (s *AgentService) record(hostID uuid.UUID, p *hostdv1.GuestAgentPacks) {
	gid, err := uuid.Parse(p.GetGuestId())
	if err != nil {
		return
	}
	clean := make(map[string]*hostdv1.GuestAgentPack, len(p.GetAgents()))
	for _, a := range p.GetAgents() {
		name := a.GetAgent()
		if !layer.ValidAgentName(name) {
			continue
		}
		v := a.GetVersion()
		if v != "" && v != None && !layer.ValidAgentVersion(strings.TrimPrefix(v, layer.BasePrefix)) {
			continue
		}
		reason := layer.Reason(a.GetReason())
		clean[name] = &hostdv1.GuestAgentPack{
			Agent:          name,
			Version:        v,
			Target:         a.GetTarget(),
			AttemptVersion: a.GetAttemptVersion(),
			Result:         a.GetResult(),
			Reason:         reason,
		}
		if a.GetResult() == layer.ResultRefused {
			s.log().Warn("guest refused agent pack", "event", "agent_pack_rollout",
				"host_id", hostID.String(), "guest_id", gid.String(), "agent", name,
				"version", a.GetAttemptVersion(), "reason", reason)
		}
	}
	s.mu.Lock()
	if s.reports == nil {
		s.reports = map[string]map[string]*hostdv1.GuestAgentPack{}
	}
	s.reports[gid.String()] = clean
	s.mu.Unlock()
}

// Run delivers SetAgentPacks at start, on pg_notify changes, and periodically.
func (s *AgentService) Run(ctx context.Context) {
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

func (s *AgentService) deliver(ctx context.Context, only *uuid.UUID) {
	if s.Send == nil {
		return
	}
	r, err := LoadAgents(ctx, s.Pool)
	if err != nil {
		s.log().Error("agent pack rollout not read", "event", "agent_pack_rollout", "err", err.Error())
		return
	}
	if len(r.Agents) == 0 {
		return
	}
	hosts, err := s.hosts(ctx, only)
	if err != nil {
		s.log().Error("agent pack hosts not read", "event", "agent_pack_rollout", "err", err.Error())
		return
	}
	for id, guests := range hosts {
		w := r.wish(guests)
		b, err := proto.MarshalOptions{Deterministic: true}.Marshal(w)
		if err != nil {
			continue
		}
		s.mu.Lock()
		same := s.told[id] == string(b)
		s.mu.Unlock()
		if same {
			continue
		}
		cmd := &hostdv1.Command{
			CommandId: AgentCmdPrefix + uuid.NewString(),
			Cmd:       &hostdv1.Command_SetAgentPacks{SetAgentPacks: w},
		}
		if err := s.Send.Send(ctx, id, cmd); err != nil {
			continue
		}
		s.mu.Lock()
		if s.told == nil {
			s.told = map[uuid.UUID]string{}
		}
		s.told[id] = string(b)
		s.mu.Unlock()
		s.log().Info("agent pack wish sent to host", "event", "agent_pack_rollout", "host_id", id.String(), "agents", len(w.Agents))
	}
}

func (s *AgentService) hosts(ctx context.Context, only *uuid.UUID) (map[uuid.UUID]map[string]uuid.UUID, error) {
	rows, err := s.Pool.Query(ctx, `select h.id, p.guest_id, p.user_id from hosts h
		left join projects p on p.host_id = h.id and p.guest_id is not null and p.state <> 'destroyed'
		where h.state in ('ready', 'draining') and $1 = any(h.features) and ($2::uuid is null or h.id = $2)`, AgentFeature, only)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[uuid.UUID]map[string]uuid.UUID{}
	for rows.Next() {
		var h uuid.UUID
		var guest, user *uuid.UUID
		if err := rows.Scan(&h, &guest, &user); err != nil {
			return nil, err
		}
		if out[h] == nil {
			out[h] = map[string]uuid.UUID{}
		}
		if guest != nil && user != nil {
			out[h][guest.String()] = *user
		}
	}
	return out, rows.Err()
}

func (s *AgentService) listen(ctx context.Context, kicks chan<- struct{}) {
	backoff := time.Second
	for ctx.Err() == nil {
		conn, err := db.ConnectDedicated(ctx, s.Pool)
		if err == nil {
			if _, err = conn.Exec(ctx, "listen "+AgentNotifyChannel); err == nil {
				backoff = time.Second
				for {
					if _, err := conn.WaitForNotification(ctx); err != nil {
						break
					}
					select {
					case kicks <- struct{}{}:
					default:
					}
				}
			}
			cctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			_ = conn.Close(cctx)
			cancel()
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(backoff):
			backoff = min(backoff*2, 30*time.Second)
		}
	}
}
