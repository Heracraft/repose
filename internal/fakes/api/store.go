package api

import (
	"encoding/json"
	"errors"
	"time"
)

// User is one account the fake knows. Options.Users maps bearer tokens to
// these; the zero Options has a single canned user.
type User struct {
	ID          string `json:"id"`
	Handle      string `json:"handle"`
	Email       string `json:"email"`
	GitHubLogin string `json:"github_login"`
}

// Project is the documented Project object.
type Project struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Slug      string `json:"slug"`
	RemoteURL string `json:"remote_url"`
	Class     string `json:"class"`
	State     string `json:"state"`
	OpID      string `json:"op_id,omitempty"` // the op pending or running (I-722)
	HostID    string `json:"host_id,omitempty"`
	// HostName is the owned host's name, beside its id (I-1392); a host
	// repose runs has none.
	HostName         string     `json:"host_name,omitempty"`
	LocalAddrs       []string   `json:"local_addrs,omitempty"`
	GuestIP          string     `json:"guest_ip,omitempty"`
	AgentDefault     string     `json:"agent_default"`
	HoldBaseUpdates  bool       `json:"hold_base_updates"`
	BaseVersion      string     `json:"base_version"`
	ConfigRevisionID string     `json:"config_revision_id"`
	VolumeBytes      int64      `json:"volume_bytes"`
	DiskUsedBytes    int64      `json:"disk_used_bytes,omitempty"`
	RootUsedBytes    int64      `json:"root_used_bytes,omitempty"` // the guest's root filesystem (I-567)
	RootSizeBytes    int64      `json:"root_size_bytes,omitempty"`
	CreatedAt        time.Time  `json:"created_at"`
	StartedAt        *time.Time `json:"started_at,omitempty"`
	Signals          *Signals   `json:"signals,omitempty"`
	CostTodayCents   int64      `json:"cost_today_cents"`
	CostMonthCents   int64      `json:"cost_month_cents"`
	LastSnapshotAt   *time.Time `json:"last_snapshot_at,omitempty"`
	LastError        *string    `json:"last_error"`
	HostUnreachable  bool       `json:"host_unreachable"`
	TZ               *string    `json:"tz"`
	// Idle is set by a test to stand for a running project nobody has used
	// for a day (DECISIONS I-262).
	Idle *Idle `json:"idle,omitempty"`
	// Resting is set on a running machine whose vCPUs are stopped and
	// whose memory is resident: every process survives and the first
	// thing that reaches it wakes it (DECISIONS I-818, api.md's
	// `resting`). It was a mock of I-683's frozen look until I-818 made
	// the field real.
	Resting *Resting `json:"resting,omitempty"`
	// NotAnswering is set on a running machine whose guestd has not
	// answered for about three minutes (DECISIONS I-1652). SetNotAnswering
	// sets it; Fake.out drops it where the api would not send it.
	NotAnswering *NotAnswering `json:"not_answering,omitempty"`
	// Parked is set on a machine parked on a Mac that waits for the
	// Mac's user to log in (DECISIONS I-1672). SetParked sets it.
	Parked *Parked `json:"parked,omitempty"`
	// WaitingForHost is set on a project whose create waits for a host
	// of the account's own to finish installing (DECISIONS I-1700).
	// Fake.out sets it from the record.
	WaitingForHost *WaitingForHost `json:"waiting_for_host,omitempty"`
	// VM is what a running machine's VM got on a host that sizes each
	// start (DECISIONS I-1680). SetVM sets it.
	VM *VM `json:"vm,omitempty"`
	// KeepAwake keeps this machine out of the rest rule (I-820).
	KeepAwake bool `json:"keep_awake"`
	// ExpiresAt is set on a temporary project (DECISIONS I-347).
	ExpiresAt *time.Time `json:"expires_at,omitempty"`
	// PersonalOptOut keeps the account's machine.nix off (I-490).
	PersonalOptOut bool `json:"personal_opt_out"`
	// Multiplexer is what the next start runs, tmux or herdr (I-502).
	Multiplexer string `json:"multiplexer"`
	// Placement is where the machine goes when it is placed, own or
	// hosted (I-1366).
	Placement string `json:"placement"`
	// GuestRuntime is nix or erofs and PendingBaseVersion the erofs base
	// the next start boots, null when none (I-1462).
	GuestRuntime       string  `json:"guest_runtime"`
	PendingBaseVersion *string `json:"pending_base_version"`
	// GPU enables opt-in Apple Silicon GPU passthrough (I-2808).
	GPU bool `json:"gpu"`
	// Checkout is the checkout's name under /home/dev as a CLI last named
	// it: "" for none, null until one has (I-1610).
	Checkout *string `json:"checkout"`
	// CloneRepository is the GitHub repository the machine clones at its
	// first start, owner/repo (I-1968); null otherwise.
	CloneRepository *string `json:"clone_repository"`
	// Sized is whether the class is a size: false on a host the account
	// owns whose hostd shares, where a machine has no size (I-1630,
	// I-1632). Fake.out sets it.
	Sized bool `json:"sized"`
	// MemUsedBytes is memory in use as the guest sees it, from the newest
	// sample, on a running machine only (I-1632). Fake.out sets it.
	MemUsedBytes *int64 `json:"mem_used_bytes,omitempty"`
}

// WaitingForHost is the api's `waiting_for_host` (I-1700): the host a
// create waits for, by name, and what the caller said it is (`mac` when
// `repose host add` ran on that Mac).
type WaitingForHost struct {
	Name     string `json:"name"`
	Provider string `json:"provider"`
	// HostedAllowed is the api's: the plan runs machines on repose's
	// servers, so the wait offers them (I-1740).
	HostedAllowed bool `json:"hosted_allowed"`
}

// fakeMemUsed is the memory every running fake machine reports in use,
// 1.4 GiB, unless a test set its own (SetMemUsed).
const fakeMemUsed = 1503238553

// out is p as the api answers it: the fields it derives on every read
// (sized and mem_used_bytes, I-1632) filled in from the record.
func (f *Fake) out(p *project) Project {
	o := p.Project
	o.Sized = true
	for _, h := range f.ownedHosts {
		if h.ID == o.HostID {
			if !h.oldHostd {
				o.Sized = false
			}
			if len(h.localAddrs) > 0 {
				o.LocalAddrs = append([]string(nil), h.localAddrs...)
			}
		}
	}
	if o.State != "running" || o.Resting != nil || o.HostUnreachable {
		o.NotAnswering = nil
	}
	o.WaitingForHost = nil
	if p.waitHost != "" && o.State == "creating" {
		for _, h := range f.ownedHosts {
			if h.ID == p.waitHost {
				o.WaitingForHost = &WaitingForHost{Name: h.Name, Provider: h.Provider, HostedAllowed: f.hostedAllowed()}
			}
		}
	}
	if o.State != "running" {
		o.Parked = nil // projects.go sends it on a running machine only
		o.VM = nil     // and vm (I-1680)
	}
	if o.Parked != nil {
		o.NotAnswering = nil // never both (I-1672)
	}
	o.MemUsedBytes = nil
	if o.State == "running" && o.NotAnswering == nil {
		m := int64(fakeMemUsed)
		if p.memUsed > 0 {
			m = p.memUsed
		}
		if o.Resting != nil && p.restSaved {
			// Resting as a save on a Mac: hostd reports no memory in
			// use, and the api sends 0, present (I-1690 amendment).
			m = 0
		}
		o.MemUsedBytes = &m
	}
	return o
}

// SetMemUsed sets the memory a running project reports in use.
func (f *Fake) SetMemUsed(projectID string, b int64) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if p := f.projects[projectID]; p != nil {
		p.memUsed = b
	}
}

// SetRestSaved makes a resting machine on a Mac one resting as a save,
// whose VM holds none of the Mac's memory (I-1690 amendment), or not.
func (f *Fake) SetRestSaved(projectID string, saved bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if p := f.projects[projectID]; p != nil {
		p.restSaved = saved
		if p.Resting != nil {
			p.Resting.Tier = "paused"
			if saved {
				p.Resting.Tier = "frozen"
			}
		}
	}
}

// Idle is Project.idle.
type Idle struct {
	Since       time.Time `json:"since"`
	HourlyCents int64     `json:"hourly_cents"`
}

// NotAnswering is Project.not_answering (I-1652).
type NotAnswering struct {
	Since time.Time `json:"since"`
}

// SetNotAnswering marks a running project's guestd silent since the
// given time, as the api does after three silent samples, or clears it
// with a nil since. A silent sample carries no memory figure and says
// guestd_ok false, so the signals say so too.
func (f *Fake) SetNotAnswering(projectID string, since *time.Time) {
	f.mu.Lock()
	defer f.mu.Unlock()
	p := f.projects[projectID]
	if p == nil {
		return
	}
	if since == nil {
		p.NotAnswering = nil
		if p.Signals != nil {
			p.Signals.GuestdOK = true
		}
		return
	}
	p.NotAnswering = &NotAnswering{Since: *since}
	if p.Signals == nil {
		p.Signals = &Signals{Agents: []AgentSignal{}}
	}
	p.Signals.GuestdOK = false
}

// VM is Project.vm (DECISIONS I-1680).
type VM struct {
	VCPUs        uint32 `json:"vcpus"`
	MemBytes     int64  `json:"mem_bytes"`
	FullVCPUs    uint32 `json:"full_vcpus"`
	FullMemBytes int64  `json:"full_mem_bytes"`
	SizedDown    bool   `json:"sized_down"`
}

// SetVM says what a running machine's VM got, as a Mac's hostd reports it
// (DECISIONS I-1680); nil clears it. sized_down follows the figures, as
// the api's does.
func (f *Fake) SetVM(projectID string, vm *VM) {
	f.mu.Lock()
	defer f.mu.Unlock()
	p := f.projects[projectID]
	if p == nil {
		return
	}
	if vm != nil {
		c := *vm
		c.SizedDown = c.VCPUs < c.FullVCPUs || c.MemBytes < c.FullMemBytes
		vm = &c
	}
	p.VM = vm
}

// Parked is Project.parked.
type Parked struct {
	Since    time.Time `json:"since"`
	WaitsFor string    `json:"waits_for"`
}

// SetParked marks a running machine parked and waiting for its Mac's
// user to log in, guestd silent as the real one is; nil clears it.
func (f *Fake) SetParked(projectID string, since *time.Time) {
	f.mu.Lock()
	defer f.mu.Unlock()
	p := f.projects[projectID]
	if p == nil {
		return
	}
	if since == nil {
		p.Parked = nil
		return
	}
	p.Parked = &Parked{Since: *since, WaitsFor: "login"}
	if p.Signals == nil {
		p.Signals = &Signals{Agents: []AgentSignal{}}
	}
	p.Signals.GuestdOK = false
}

// SetNotFrozen says why a resting machine paused past the freeze line
// is not frozen, as the api says it from hostd's sample (DECISIONS
// I-2022); "" clears it.
func (f *Fake) SetNotFrozen(projectID, why string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if p := f.projects[projectID]; p != nil && p.Resting != nil {
		p.Resting.NotFrozen = why
	}
}

// SetWaitsFor says what a resting or parked machine on a Mac waits for,
// "unlock" or "login", as the api says it from hostd's sample (DECISIONS
// I-1682); "" clears it on a resting one and is "login" on a parked one,
// as the api's is.
func (f *Fake) SetWaitsFor(projectID, waits string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	p := f.projects[projectID]
	if p == nil {
		return
	}
	if p.Resting != nil {
		p.Resting.WaitsFor = waits
	}
	if p.Parked != nil {
		// "restart": parked by a restart through repose while the Mac
		// reboots (I-1690 amendment).
		if waits != "unlock" && waits != "restart" {
			waits = "login"
		}
		p.Parked.WaitsFor = waits
	}
}

// Resting is Project.resting.
type Resting struct {
	Since time.Time `json:"since"`
	// Tier is paused or frozen (DECISIONS I-1818): frozen once the
	// machine rests as a save (SetRestSaved).
	Tier string `json:"tier"`
	// WaitsFor is what a machine resting as a save on a Mac waits for,
	// unlock or login (DECISIONS I-1682); SetWaitsFor sets it.
	WaitsFor string `json:"waits_for,omitempty"`
	// NotFrozen is why a machine paused past the freeze line is not
	// frozen (DECISIONS I-2022); SetNotFrozen sets it.
	NotFrozen string `json:"not_frozen,omitempty"`
}

// DestroyedProject is one row of GET /projects/destroyed (I-167).
type DestroyedProject struct {
	ID              string     `json:"id"`
	Name            string     `json:"name"`
	Slug            string     `json:"slug"`
	Class           string     `json:"class"`
	RemoteURL       string     `json:"remote_url,omitempty"`
	VolumeBytes     int64      `json:"volume_bytes"`
	DestroyedAt     time.Time  `json:"destroyed_at"`
	NameFree        bool       `json:"name_free"`
	RestorableUntil *time.Time `json:"restorable_until"`
	GoneWithHost    *string    `json:"gone_with_host"`
	Snapshot        Snapshot   `json:"snapshot"`
	// Sized is false for one that ran on a host of the account's own
	// that shares (I-1654).
	Sized bool `json:"sized"`
}

// Signals is Project.signals.
type Signals struct {
	SSHSessions int           `json:"ssh_sessions"`
	TmuxClients int           `json:"tmux_clients"`
	Agents      []AgentSignal `json:"agents"`
	GuestdOK    bool          `json:"guestd_ok"`
}

// AgentSignal is one entry of Signals.Agents.
type AgentSignal struct {
	Agent  string `json:"agent"`
	Window string `json:"window"`
	State  string `json:"state"`
	// AgentID and Terminal as the api serves them (DECISIONS I-1676): an
	// agent outside any terminal has an id, no window and no terminal.
	AgentID  string `json:"agent_id,omitempty"`
	Terminal string `json:"terminal,omitempty"`
	// StartedAt and Inbox, for an agent with no terminal only (DECISIONS
	// I-1784): when its process started (RFC 3339), and whether its
	// machine can post to its inbox. SetAgents gives a windowless Claude
	// Code an inbox unless SetSayNoInbox names it, as guestd does once its
	// hooks gave one; any other windowless agent has none.
	StartedAt string `json:"started_at,omitempty"`
	Inbox     *bool  `json:"inbox,omitempty"`
}

// Snapshot is one row of GET /projects/:id/snapshots.
type Snapshot struct {
	ID        string     `json:"id"`
	CreatedAt time.Time  `json:"created_at"`
	Bytes     int64      `json:"bytes"`
	Reason    string     `json:"reason"`
	ExpiresAt *time.Time `json:"expires_at,omitempty"`
	// GoneWithHost names the account's own host the snapshot was kept
	// on when that host was removed (I-1542); null otherwise.
	GoneWithHost *string `json:"gone_with_host"`
	// hostID is the host it was taken on, which keeps it on its disk
	// when that host is one of the account's own.
	hostID string
}

// Event is one row of GET /projects/:id/events.
type Event struct {
	ID      string    `json:"id"`
	TS      time.Time `json:"ts"`
	Kind    string    `json:"kind"`
	Agent   string    `json:"agent,omitempty"`
	Window  string    `json:"window,omitempty"`
	Summary string    `json:"summary"`
	// AgentID is the agent with no terminal the event came from (I-1784).
	AgentID string `json:"agent_id,omitempty"`
	// Source is api for repose's own notices, host for a machine's.
	Source string `json:"source,omitempty"`
	// Link is an agent's `--link` (DECISIONS I-931): {url, label}.
	Link map[string]string `json:"link,omitempty"`
	// Delivered is each channel's outcome (I-689, I-1280): a send time,
	// `held`, `dropped: resolved`, or a failure.
	Delivered map[string]string `json:"delivered,omitempty"`
}

// SecretMeta is one row of GET /projects/:id/secrets. Values are never
// kept, let alone returned.
type SecretMeta struct {
	Name      string    `json:"name"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

// Revision is one config revision.
type Revision struct {
	ID          string          `json:"revision_id"`
	CreatedAt   time.Time       `json:"created_at"`
	Status      string          `json:"status"`
	Error       string          `json:"error,omitempty"`
	Fragment    string          `json:"-"`
	Menu        json.RawMessage `json:"-"`
	BaseVersion string          `json:"-"`
	AppliedAt   *time.Time      `json:"-"`
	// Personal says the revision carries machine.nix (I-490).
	Personal     bool   `json:"personal"`
	personalText string // what GET /config returns as personal
}

// CatalogItem is one row of GET /catalog. Kind and Options were added to
// api.md by DECISIONS I-44 (internal/menu); this fake predated that entry
// and is brought in line with it here rather than in a new decision, since
// the interface doc was already right.
type CatalogItem struct {
	ID          string          `json:"id"`
	Label       string          `json:"label"`
	Group       string          `json:"group"`
	Kind        string          `json:"kind"`
	Description string          `json:"description"`
	Options     []CatalogOption `json:"options,omitempty"`
}

// CatalogOption is one entry of CatalogItem.Options.
type CatalogOption struct {
	ID      string   `json:"id"`
	Type    string   `json:"type"`
	Values  []string `json:"values"`
	Default string   `json:"default"`
}

// Op is GET /projects/:id/ops/:op_id.
type Op struct {
	State  string `json:"state"`
	Error  string `json:"error,omitempty"`
	LogURL string `json:"log_url,omitempty"`
	// Version, Phase and ProjectState are the long-poll's fields (I-236),
	// filled per read; Options.NoLongPoll leaves them out.
	Version      string `json:"version,omitempty"`
	Phase        string `json:"phase,omitempty"`
	ProjectState string `json:"project_state,omitempty"`
	// Result is a finished op's result: `{snapshot_id}` for a snapshot.
	Result map[string]any `json:"result,omitempty"`
	// CreatedAt and FinishedAt are when the op was queued and ended, as
	// the api answers them (nil FinishedAt while it runs).
	CreatedAt  *time.Time `json:"created_at,omitempty"`
	FinishedAt *time.Time `json:"finished_at,omitempty"`
}

// Host is one row of GET /internal/hosts.
type Host struct {
	HostID    string `json:"host_id"`
	WGPubkey  string `json:"wg_pubkey"`
	WGIP      string `json:"wg_ip"`
	GuestCIDR string `json:"guest_cidr"`
	State     string `json:"state"`
}

// UsageRow is one row of GET /usage.
type UsageRow struct {
	ProjectID  string           `json:"project_id"`
	Day        string           `json:"day"`
	GuestHours map[string]int64 `json:"guest_hours"`
	GBMonths   float64          `json:"gb_months"`
	EgressGB   float64          `json:"egress_gb"`
	CostCents  int64            `json:"cost_cents"`
}

type userRec struct {
	User
	// workspaceState is the account's synced Workspace UI state
	// (I-2349, workspace_state.go); nil before the first save.
	workspaceState *fakeWorkspaceState
	TZ             string
	CreatedAt      time.Time
	NotifyEmail    bool
	NtfyURL        string
	// GChatURL and GChatBrokenAt are the Google Chat channel (I-692).
	GChatURL      string
	GChatBrokenAt *time.Time
	// PushDevices are the browsers with notifications on (I-1926).
	PushDevices []pushDevice
	// Slack is the Slack app (I-1800); nil when it is not added. A POST
	// /me/slack/install adds it at the next GET /me, as a browser that
	// finished Slack's page would.
	Slack        *fakeSlack
	SlackPending bool
	// GhMode is how the account's machines reach GitHub (I-1872):
	// "login", "app" or "none"; "login" for a new account. A laptop may
	// copy the gh login only in "login". GhTokenExpiresAt is what GitHub
	// said about its GH_TOKEN (I-1342).
	GhMode           string
	GhTokenExpiresAt *time.Time
	// GhAutomaticOff is the account's App mode automatic grant switched
	// off (I-1908); a new account has it on.
	GhAutomaticOff bool
	Cancelling     bool
	// personal is the account's machine.nix saves, oldest first (I-490).
	personal []*personalRev
	// secrets is the account's secrets, for every project (I-697).
	secrets map[string]*SecretMeta
	// hostStorage is the account's BYO S3 snapshot bucket config (I-3048); nil when unconfigured.
	hostStorage *fakeHostStorage
}

type fakeHostStorage struct {
	Bucket          string
	Region          string
	Endpoint        string
	Prefix          string
	DisableSSE      bool
	AccessKeyID     string
	SecretAccessKey string
	UpdatedAt       time.Time
}

type project struct {
	// workspaceThreads is the project's saved Workspace thread index
	// (I-2609), nil until a client saves one.
	workspaceThreads *fakeWorkspaceThreads
	// skipFinal is a destroy that takes no final snapshot: its host's
	// disk pool is full (I-1994).
	skipFinal bool
	Project
	owner string
	// checkoutRemote is a temporary project's checkout remote (I-1918).
	checkoutRemote string
	// waitHost is the owned host this project's create waits for, and
	// waitOp that create (I-1700); "" when it waits for none.
	waitHost, waitOp string
	// memUsed is what SetMemUsed set, 0 for the default.
	memUsed int64
	// restSaved is a Mac machine resting as a save (SetRestSaved).
	restSaved bool
	// goneUnsized: destroyed off a host of the account's own that
	// shares, where it had no size (I-1654).
	goneUnsized bool
	// goneHostID is the host it ran on before its destroy: its snapshots
	// are on that host, and a restore of one comes back there (I-1542).
	goneHostID string
	// hostOwner is the account that owns the project's host, "" for a
	// host repose runs (DECISIONS I-1368).
	hostOwner   string
	destroyed   bool
	destroyedAt time.Time
	retained    time.Time // destroyed projects keep their last snapshot until then
	secrets     map[string]*SecretMeta
	webhooks    []*WebhookRoute
	triggers    []*FakeTrigger
	triggerRuns []FakeTriggerRun
	// triggerPrompts is the prompt text each trigger's machine was
	// given, which the real api carries to the guest and forgets
	// (I-1266). No route answers with it.
	triggerPrompts map[string]string
	revisions      []*Revision
	snapshots      []*Snapshot
	events         []*Event
	eventKeys      map[string]bool // (agent, kind, ts second) dedupe for /internal/events
	// relayOff is the agent relay's machine switch turned off (I-1786);
	// the api's column defaults to on.
	relayOff bool
}

type op struct {
	Op
	id        string
	projectID string
	kind      string
	phase     string // while running
	created   time.Time
	// finished is when a delayed op ended; an op that ended when it was
	// made reads as finished at created.
	finished *time.Time
	// lines is the op's log when it is not the Nix build's buildLines:
	// an erofs menu's ApplyMenu lines (I-1460).
	lines []string
	// hostID and errCode are a host op's (a host restart, I-1690): the
	// host it is on, and its error's code.
	hostID  string
	errCode string
}

type cert struct {
	serial     uint64
	owner      string
	projectIDs []string
	expiresAt  time.Time
	revoked    bool
}

type revocation struct {
	serial uint64
	at     time.Time
}

// SetProjectDisk gives a project the root-filesystem figures the Disk
// column reads (I-567). The fake's create leaves every machine at 1 GiB
// used, which draws the narrowest figure the column ever shows, so a
// test about how wide that column has to be cannot reproduce anything
// without this (ENG-24: the customer's read "15...." at 1440).
func (f *Fake) SetProjectDisk(projectID string, used, size int64) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	p := f.projects[projectID]
	if p == nil {
		return errors.New("no such project")
	}
	p.RootUsedBytes, p.RootSizeBytes = used, size
	return nil
}
