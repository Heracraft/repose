// Package layerrollout is the api's half of the core layer (DECISIONS
// I-2689, docs/interfaces/guest-layer.md): which version each machine should
// run, told to its host as one SetLayer, and what the hosts say became of it.
//
// A release goes out in two steps, the first accounts and then everyone, and
// an operator moves it. Three things stop it: a revert, which sends every
// machine to the version before; a share of the accounts it failed for, which
// halts it; and the floor, which an operator raises by hand after a security release
// has settled.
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
	// Setting is the settings key of the rollout.
	Setting = "layer_rollout"
	// NotifyChannel wakes the delivery loop after a change.
	NotifyChannel = "repose_layer_rollout"
	// CmdPrefix starts the ids of our commands, so OnResult knows them.
	CmdPrefix = "layer-"
	// Feature is in Hello.features of a host that takes SetLayer.
	Feature = "guest_layer"

	// StageFirst is the first accounts' machines, StageEveryone all.
	StageFirst    = "first"
	StageEveryone = "everyone"

	// None is the machine's own files, with no layer.
	None = "base"

	// Bake is how long a release stays with the first accounts.
	Bake = 24 * time.Hour
	// A release stops when it failed for HaltAt accounts and for one in
	// HaltShare of those that were offered it. A machine can lie about its
	// result, and so can the owner of a host: neither one account's machines
	// nor a few sign-ups may stop everybody's updates. One failure is enough
	// for an alert (LayerFailed).
	HaltAt    = 2
	HaltShare = 10
	// historyKept is how many versions a revert can walk back through.
	historyKept = 5
)

// Release is one published layer.
type Release struct {
	AMD64URL    string `json:"amd64_url"`
	ARM64URL    string `json:"arm64_url"`
	Security    bool   `json:"security,omitempty"`
	ForceAfterS int    `json:"force_after_s,omitempty"`
}

// Rollout is what the operator wants. Settled is the version every machine
// ran before Version, the newest of History.
type Rollout struct {
	Version string    `json:"version"`
	Stage   string    `json:"stage"`
	StageAt time.Time `json:"stage_at"`
	// Revert is set by Pull until another release has reached everyone: until
	// then a machine that slept has to go below the base it started on.
	Revert bool `json:"revert,omitempty"`
	// Since is when the step began or an operator resumed it, by the database's
	// clock. Failures from before it do not halt.
	Since    time.Time          `json:"since,omitzero"`
	Halted   string             `json:"halted,omitempty"` // why; empty when it runs
	Floor    string             `json:"floor,omitempty"`
	First    []uuid.UUID        `json:"first,omitempty"`   // the first accounts
	History  []string           `json:"history,omitempty"` // versions that reached everyone, oldest first
	Pulled   []string           `json:"pulled,omitempty"`  // reverted: never published again
	Releases map[string]Release `json:"releases,omitempty"`

	clock time.Time // the database's now, in Change
}

// Reverting reports whether Version is what a revert went back to.
func (r *Rollout) Reverting() bool { return r.Revert && r.Stage == StageEveryone }

// before is what every machine had before Version: None when that was its own
// files.
func (r *Rollout) before() string {
	for _, v := range slices.Backward(r.History) {
		if v != r.Version {
			return v
		}
	}
	return None
}

func (r *Rollout) settled() string {
	if n := len(r.History); n > 0 {
		return r.History[n-1]
	}
	return None
}

// Load reads the rollout; an empty one when nothing was ever published.
func Load(ctx context.Context, q store.Querier) (*Rollout, error) {
	v, err := store.Setting(ctx, q, Setting)
	if err != nil {
		return nil, err
	}
	r := &Rollout{}
	if strings.TrimSpace(v) == "" {
		return r, nil
	}
	if err := json.Unmarshal([]byte(v), r); err != nil {
		return nil, fmt.Errorf("layer rollout setting: %w", err)
	}
	return r, nil
}

// Change runs f on the rollout under a lock and stores what it leaves.
func Change(ctx context.Context, pool *db.Pool, f func(*Rollout) error) (*Rollout, error) {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, "select pg_advisory_xact_lock(hashtext($1))", Setting); err != nil {
		return nil, err
	}
	r, err := Load(ctx, tx)
	if err != nil {
		return nil, err
	}
	if err := tx.QueryRow(ctx, "select now()").Scan(&r.clock); err != nil {
		return nil, err
	}
	if err := f(r); err != nil {
		return nil, err
	}
	used := append([]string{r.Version}, r.History...)
	for v := range r.Releases {
		if !slices.Contains(used, v) {
			delete(r.Releases, v)
		}
	}
	b, err := json.Marshal(r)
	if err != nil {
		return nil, err
	}
	if err := store.SetSetting(ctx, tx, Setting, string(b)); err != nil {
		return nil, err
	}
	if _, err := tx.Exec(ctx, "select pg_notify($1, '')", NotifyChannel); err != nil {
		return nil, err
	}
	return r, tx.Commit(ctx)
}

// Publish starts a release with the first accounts.
func (r *Rollout) Publish(v string, rel Release, now time.Time) error {
	switch {
	case !layer.ValidVersion(v):
		return fmt.Errorf("version %q", v)
	case len(r.First) == 0:
		return errors.New("no first accounts are named (layer first HANDLE...)")
	case r.Halted != "":
		return fmt.Errorf("%s is halted (%s); run layer revert or layer resume first", r.Version, r.Halted)
	case slices.Contains(r.Pulled, v):
		return fmt.Errorf("%s was pulled; a fix gets a new number", v)
	case r.Floor != "" && machost.CompareVersions(v, r.Floor) < 0:
		return fmt.Errorf("%s is below the floor %s", v, r.Floor)
	case r.settled() != None && machost.CompareVersions(v, r.settled()) <= 0:
		return fmt.Errorf("%s is not newer than %s, which every machine has", v, r.settled())
	}
	if r.Releases == nil {
		r.Releases = map[string]Release{}
	}
	r.Releases[v] = rel
	r.Version, r.Stage, r.StageAt, r.Since, r.Halted = v, StageFirst, now, r.clock, ""
	return nil
}

// Everyone moves the release on. ran is how many of the first machines run
// it. now skips the wait, for a security release alone.
func (r *Rollout) Everyone(ran int, skipWait bool, now time.Time) error {
	switch {
	case r.Version == "" || r.Stage != StageFirst:
		return errors.New("no release is with the first accounts")
	case r.Halted != "":
		return fmt.Errorf("halted: %s", r.Halted)
	case ran == 0:
		return fmt.Errorf("no machine runs %s yet", r.Version)
	case skipWait && !r.Releases[r.Version].Security:
		return errors.New("--now is for a security release")
	case !skipWait && now.Sub(r.StageAt) < Bake:
		return fmt.Errorf("%s has been out for %s of %s", r.Version, now.Sub(r.StageAt).Round(time.Minute), Bake)
	}
	r.Stage, r.StageAt, r.Since, r.Revert = StageEveryone, now, r.clock, false
	r.History = append(r.History, r.Version)
	if len(r.History) > historyKept {
		r.History = r.History[len(r.History)-historyKept:]
	}
	return nil
}

// Resume sends a halted release on. What failed until now was looked at.
func (r *Rollout) Resume() { r.Halted, r.Since = "", r.clock }

// Pull takes the release back: every machine goes to the version before it,
// or to its own files when there is none.
func (r *Rollout) Pull(now time.Time) error {
	if r.Version == "" || r.Version == None {
		return errors.New("nothing is published")
	}
	bad := r.Version
	r.History = slices.DeleteFunc(r.History, func(v string) bool { return v == bad })
	to := r.settled()
	if r.Floor != "" && (to == None || machost.CompareVersions(to, r.Floor) < 0) {
		return fmt.Errorf("%s is below the floor %s: publish a fix", to, r.Floor)
	}
	if !slices.Contains(r.Pulled, bad) {
		r.Pulled = append(r.Pulled, bad)
	}
	if len(r.Pulled) > 50 {
		r.Pulled = r.Pulled[len(r.Pulled)-50:]
	}
	r.Version, r.Stage, r.StageAt, r.Revert, r.Halted = to, StageEveryone, now, true, ""
	return nil
}

// RaiseFloor names the oldest version a machine may be taken back to.
func (r *Rollout) RaiseFloor(v string) error {
	switch {
	case !layer.ValidVersion(v):
		return fmt.Errorf("version %q", v)
	case r.Floor != "" && machost.CompareVersions(v, r.Floor) < 0:
		return fmt.Errorf("a floor cannot be lowered: it is %s", r.Floor)
	case !slices.Contains(r.History, v):
		return fmt.Errorf("%s has not reached everyone", v)
	}
	r.Floor = v
	return nil
}

// machine is a guest of a host, its account and the layer it runs.
type machine struct {
	account uuid.UUID
	on      string
}

// offered reports whether an account's machines are to run Version.
func (r *Rollout) offered(account uuid.UUID) bool {
	return r.Stage == StageEveryone || slices.Contains(r.First, account)
}

// wish is what one host is told about its guests. Who is not offered Version
// is told what everyone had before it, by name: a machine that slept through a
// revert, or started on another base, has something else.
func (r *Rollout) wish(guests map[string]machine) *hostdv1.SetLayer {
	w := &hostdv1.SetLayer{Version: r.Version, Floor: r.Floor, Revert: r.Revert, Guests: map[string]string{}}
	if r.Stage != StageEveryone || r.Halted != "" {
		w.Version = r.before()
		for id, g := range guests {
			if r.offered(g.account) && (r.Halted == "" || g.on == r.Version) { // a halt: who has it keeps it
				w.Guests[id] = r.Version
			}
		}
	}
	for v, rel := range r.Releases {
		w.Releases = append(w.Releases, &hostdv1.LayerRelease{Version: v, Amd64Url: rel.AMD64URL, Arm64Url: rel.ARM64URL,
			Security: rel.Security, ForceAfterS: uint32(rel.ForceAfterS)})
	}
	slices.SortFunc(w.Releases, func(a, b *hostdv1.LayerRelease) int { return strings.Compare(a.Version, b.Version) })
	return w
}

// Sender is hostmgr's Send.
type Sender interface {
	Send(ctx context.Context, hostID uuid.UUID, cmd *hostdv1.Command) error
}

// Service tells hosts what their machines should run and keeps what they say.
type Service struct {
	Pool     *db.Pool
	Send     Sender
	Log      *slog.Logger
	Interval time.Duration // of the periodic look; 0 is a minute
	// Halted is called once when a release halts itself.
	Halted func(version string)
	// Counted is told each minute where the running machines are.
	Counted func(Counts)

	mu   sync.Mutex
	told map[uuid.UUID]string
}

func (s *Service) log() *slog.Logger {
	if s.Log != nil {
		return s.Log
	}
	return obs.Nop(obs.ComponentAPI)
}

// OnHello records each guest's layer and tells the host again: one that
// restarted may have missed the last wish.
func (s *Service) OnHello(ctx context.Context, hostID uuid.UUID, h *hostdv1.Hello) {
	for _, g := range h.GetGuests() {
		if g.GetLayer() != nil {
			s.record(ctx, hostID, g.GetLayer())
		}
	}
	if s.Send == nil || !slices.Contains(h.GetFeatures(), Feature) {
		return
	}
	s.forget(hostID)
	s.deliver(ctx, &hostID)
}

// OnEvent records a GuestLayer; false for any other event.
func (s *Service) OnEvent(ctx context.Context, hostID uuid.UUID, ev *hostdv1.Event) bool {
	g := ev.GetGuestLayer()
	if g == nil {
		return false
	}
	s.record(ctx, hostID, g)
	return true
}

// OnResult handles the results of our commands; false for others.
func (s *Service) OnResult(_ context.Context, hostID uuid.UUID, r *hostdv1.Result) bool {
	if !strings.HasPrefix(r.GetCommandId(), CmdPrefix) {
		return false
	}
	if !r.GetOk() {
		s.log().Warn("host refused SetLayer", "event", "layer_rollout", "host_id", hostID.String(), "code", r.GetError().GetCode())
		s.forget(hostID)
	}
	return true
}

func (s *Service) forget(hostID uuid.UUID) {
	s.mu.Lock()
	delete(s.told, hostID)
	s.mu.Unlock()
}

func validReport(v string) string {
	if layer.ValidVersion(strings.TrimPrefix(v, layer.BasePrefix)) || v == None {
		return v
	}
	return ""
}

func null(v string) *string {
	if v == "" {
		return nil
	}
	return &v
}

// record stores a report. An owned host is its owner's machine, so its words
// are read as a guest's are: versions and words of ours, nothing else.
func (s *Service) record(ctx context.Context, hostID uuid.UUID, g *hostdv1.GuestLayer) {
	gid, err := uuid.Parse(g.GetGuestId())
	v := validReport(g.GetVersion())
	if err != nil || v == "" {
		return
	}
	features := []string{}
	for _, f := range g.GetFeatures() {
		if layer.ValidFeature(f) && len(features) < 64 {
			features = append(features, f)
		}
	}
	result, reason := g.GetResult(), layer.Reason(g.GetReason())
	switch result {
	case "", layer.ResultGood, layer.ResultBack, layer.ResultRefused:
	default:
		result, reason = "", ""
	}
	tag, err := s.Pool.Exec(ctx, `update projects set layer_version = $3, layer_target = $4, layer_features = $5,
		layer_attempt_version = $6, layer_result = $7, layer_reason = $8,
		layer_at = case when (layer_attempt_version, layer_result, layer_reason) is not distinct from ($6, $7, $8) then layer_at else now() end
		where guest_id = $1 and host_id = $2`,
		gid, hostID, v, null(validReport(g.GetTarget())), features, null(validReport(g.GetAttemptVersion())), null(result), null(reason))
	if err != nil {
		s.log().Error("guest layer not recorded", "event", "layer_rollout", "host_id", hostID.String(), "err", err.Error())
		return
	}
	if tag.RowsAffected() == 1 && (result == layer.ResultBack || result == layer.ResultRefused) && layer.ReleaseAtFault(reason) {
		s.haltIfBad(ctx, g.GetAttemptVersion())
	}
}

// failures counts the accounts Version was offered to, and those whose machine
// has said since then that it failed.
func (r *Rollout) failures(ctx context.Context, q store.Querier) (failed, offered int, err error) {
	err = q.QueryRow(ctx, `select
		count(distinct p.user_id) filter (where p.layer_attempt_version = $1 and p.layer_result in ('went_back', 'refused')
			and p.layer_reason = any($2) and p.layer_at > $3),
		count(distinct p.user_id)
		from projects p join hosts h on h.id = p.host_id
		where p.state = 'running' and p.guest_runtime = 'erofs' and $4 = any(h.features) and ($5 or p.user_id = any($6))`,
		r.Version, layer.FaultReasons(), r.Since, Feature, r.Stage == StageEveryone, r.First).Scan(&failed, &offered)
	return failed, offered, err
}

// haltIfBad stops a release that failed for too many (HaltAt, HaltShare).
func (s *Service) haltIfBad(ctx context.Context, v string) {
	r, err := Load(ctx, s.Pool)
	if err != nil || r.Version != v || r.Halted != "" || r.Reverting() {
		return // Load's error is logged each minute by deliver
	}
	accounts, offered, err := r.failures(ctx, s.Pool)
	if err != nil {
		s.log().Error("layer failures not counted", "event", "layer_rollout", "err", err.Error())
		return
	}
	if accounts < HaltAt || accounts*HaltShare < offered {
		return
	}
	since, halted := r.Since, false
	_, err = Change(ctx, s.Pool, func(r *Rollout) error {
		if r.Version != v || r.Halted != "" || !r.Since.Equal(since) {
			return nil // an operator moved it while we counted
		}
		halted = true
		r.Halted = fmt.Sprintf("failed for %d of %d accounts", accounts, offered)
		return nil
	})
	if err != nil {
		s.log().Error("layer rollout not halted", "event", "layer_rollout", "version", v, "err", err.Error())
		return
	}
	if halted {
		s.log().Error("layer rollout halted", "event", "layer_rollout", "version", v, "accounts", accounts, "offered", offered)
		if s.Halted != nil {
			s.Halted(v)
		}
	}
}

// Run tells hosts at the start, on a change, and once a minute, until ctx
// ends. The minute is for machines that were made or moved meanwhile.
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
		if s.Counted != nil {
			if c, err := Count(ctx, s.Pool); err == nil {
				s.Counted(c)
			}
		}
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
	r, err := Load(ctx, s.Pool)
	if err != nil {
		s.log().Error("layer rollout not read", "event", "layer_rollout", "err", err.Error())
		return
	}
	if r.Version == "" {
		return
	}
	hosts, err := s.hosts(ctx, only)
	if err != nil {
		s.log().Error("layer rollout hosts not read", "event", "layer_rollout", "err", err.Error())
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
		cmd := &hostdv1.Command{CommandId: CmdPrefix + uuid.NewString(), Cmd: &hostdv1.Command_SetLayer{SetLayer: w}}
		if err := s.Send.Send(ctx, id, cmd); err != nil {
			continue // not connected to this replica; its next Hello brings it
		}
		s.mu.Lock()
		if s.told == nil {
			s.told = map[uuid.UUID]string{}
		}
		s.told[id] = string(b)
		s.mu.Unlock()
		s.log().Info("layer wish sent to host", "event", "layer_rollout", "host_id", id.String(), "version", w.Version, "guests", len(w.Guests), "revert", w.Revert)
	}
}

func (s *Service) hosts(ctx context.Context, only *uuid.UUID) (map[uuid.UUID]map[string]machine, error) {
	rows, err := s.Pool.Query(ctx, `select h.id, p.guest_id, p.user_id, coalesce(p.layer_version, '') from hosts h
		left join projects p on p.host_id = h.id and p.guest_id is not null and p.state <> 'destroyed'
		where h.state in ('ready', 'draining') and $1 = any(h.features) and ($2::uuid is null or h.id = $2)`, Feature, only)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	o := map[uuid.UUID]map[string]machine{}
	for rows.Next() {
		var h uuid.UUID
		var guest, user *uuid.UUID
		var on string
		if err := rows.Scan(&h, &guest, &user, &on); err != nil {
			return nil, err
		}
		if o[h] == nil {
			o[h] = map[string]machine{}
		}
		if guest != nil && user != nil {
			o[h][guest.String()] = machine{*user, on}
		}
	}
	return o, rows.Err()
}

func (s *Service) listen(ctx context.Context, kicks chan<- struct{}) {
	backoff := time.Second
	for ctx.Err() == nil {
		conn, err := db.ConnectDedicated(ctx, s.Pool)
		if err == nil {
			if _, err = conn.Exec(ctx, "listen "+NotifyChannel); err == nil {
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

func onTarget(version, target string) bool {
	if target == "" || version == "" || target == version {
		return true
	}
	bv, ok := strings.CutPrefix(version, layer.BasePrefix)
	if !ok {
		return false
	}
	if target == None {
		return true
	}
	return machost.CompareVersions(bv, target) >= 0
}

// Counts is where the machines are, for `layer status` and the metrics.
type Counts struct {
	On     map[string]int // by version; "" has not been looked at
	Total  int
	Behind int // running machines that should run another version
	Failed int // whose newest attempt failed
}

// Count counts running machines.
func Count(ctx context.Context, q store.Querier) (Counts, error) {
	c := Counts{On: map[string]int{}}
	rows, err := q.Query(ctx, `select coalesce(layer_version, ''), coalesce(layer_target, ''), count(*),
		count(*) filter (where layer_result in ('went_back', 'refused') and layer_attempt_version = layer_target)
		from projects where state = 'running' and guest_runtime = 'erofs' group by 1, 2`)
	if err != nil {
		return c, err
	}
	defer rows.Close()
	for rows.Next() {
		var v, target string
		var n, failed int
		if err := rows.Scan(&v, &target, &n, &failed); err != nil {
			return c, err
		}
		c.On[v] += n
		c.Total += n
		if !onTarget(v, target) {
			c.Behind += n
		}
		c.Failed += failed
	}
	return c, rows.Err()
}
