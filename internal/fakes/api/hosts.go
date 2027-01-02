package api

import (
	"crypto/rand"
	"encoding/base64"
	"fmt"
	"net/http"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

// The hosts a user owns, of docs/interfaces/api.md "Hosts you own"
// (DECISIONS I-1366). The fake keeps the shapes `repose host` and the
// dashboard's Hosts page read: the list, the mint's token and install
// line, and every refusal, so a test sees what the api would answer.
//
// A fake host never registers by itself, because nothing here runs
// hostd. `SetOwnedHostState` is how a test moves one to `ready`,
// `unreachable` or anything else, and `SetOwnedHostMachines` gives it
// the project counts the list shows.

// FakeHostInstall is the install line the fake answers, with the token
// already in it. The real api's is the `host_install_command` setting
// and empty until an operator records one; the fake fills it so a test
// of the printing has something to print, and SetHostInstall("") is how
// a test takes it away again.
const FakeHostInstall = "repose host add --join %s"

// maxFakeHosts is billing.ExemptHosts: the hosts a billing-exempt
// account, or an api with billing off, may own (DECISIONS I-1366,
// I-1582, and since I-1594 the Own hardware plan's any number).
// TestExemptHostsIsTheApis holds the two equal.
const maxFakeHosts = unlimitedHosts

// maxWaitingHosts is hostmgr.MaxWaitingHosts: the hosts one account may
// have added that have not joined yet (ENG-211).
const maxWaitingHosts = 10

// maxWaitingHostsUnpaid is hostmgr.MaxWaitingHostsUnpaid: the same for
// an account that pays nothing, no live plan or a plan with no price
// (ENG-215, I-1754).
const maxWaitingHostsUnpaid = 1

// waitingAllowed is the api's waitingAllowed in the fake's terms: ten
// for a billing-exempt account and a live plan with a price, one for
// every other account. The api reads it from the subscription whatever
// the gate enforces; an account with none reaches it only through a
// host limit a test set (SetHostLimit), as one reaches the api's only
// with billing enforcement off.
func (f *Fake) waitingAllowed() int {
	// "off" is the fake's exempt account (BillingOff), as hostsAllowed
	// reads it.
	if f.bill.mode == BillingExempt || f.bill.mode == BillingOff {
		return maxWaitingHosts
	}
	if p := f.currentPlan(); p != nil && p.PriceCents > 0 {
		return maxWaitingHosts
	}
	return maxWaitingHostsUnpaid
}

// waitingRefusal is the api's waitingRefusal, word for word: the
// waiting_limit sentence, from the hosts waiting
// (oldest first) and the account's limit: how many wait, and how many
// must go before another may be added (ENG-215, I-1754). With a limit of
// one, removing is the way out, because the install step is shown once,
// at add; with ten, finishing one install is too.
func waitingRefusal(names []string, limit int) string {
	n := len(names)
	drop := n - limit + 1
	switch {
	case n == 1:
		return fmt.Sprintf("%s has not joined yet. Remove it before you add another", names[0])
	case drop >= n:
		return fmt.Sprintf("%s have not joined yet. Remove them before you add another", joinAnd(names))
	case drop == 1:
		return fmt.Sprintf("%d hosts have not joined yet. Finish installing one, or remove one, before you add another", n)
	}
	return fmt.Sprintf("%d hosts have not joined yet. Remove %d of them before you add another", n, drop)
}

// SetHostAddressesFull makes every host address in the deployment held,
// so `POST /hosts` answers as the api does then (ENG-215, I-1754).
func (f *Fake) SetHostAddressesFull(full bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.hostAddressesFull = full
}

// ownHardwareRequired is billing.OwnHardwareRequiredMessage's sentence,
// word for word, built from the fake's own plan table so that a change
// to the real one is a deliberate change here too
// (TestOwnHardwareRefusalIsTheApis holds them equal). It names the
// price: the refusal is the one place in the product that tells a
// buyer what a host costs while the public copy is held (ENG-39).
func ownHardwareRequired() string {
	var hosted []string
	for _, p := range Plans {
		if p.Hosts > 0 {
			hosted = append(hosted, p.Name)
		}
	}
	return fmt.Sprintf("A host of your own needs a plan. %s is %s a month for %s, and %s include them: choose one at %s/billing.",
		OwnPlan.Name, dollars(OwnPlan.PriceCents), hostsPhrase(OwnPlan.Hosts), joinAnd(hosted), FakeDashboard)
}

// hostsPhrase is billing.HostsPhrase: "one host", "3 hosts", or "any
// number of hosts" for unlimitedHosts.
func hostsPhrase(n int) string {
	switch {
	case n >= unlimitedHosts:
		return "any number of hosts"
	case n == 1:
		return "one host"
	}
	return fmt.Sprintf("%d hosts", n)
}

// dollars is billing.Dollars: "$10", or "$10.50" when the cents are not
// whole.
func dollars(cents int64) string {
	if cents%100 == 0 {
		return fmt.Sprintf("$%d", cents/100)
	}
	return fmt.Sprintf("$%d.%02d", cents/100, cents%100)
}

// FakeDashboard is the origin the fake builds the refusals' and the
// install's addresses on.
const FakeDashboard = "https://repose.run"

// fakeWGKey is a canned WireGuard public key: 32 zero bytes in base64,
// which is the right shape and the right length and opens nothing.
const fakeWGKey = "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA="

var hostNameRe = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,31}$`)

// OwnedHost is one host the account owns, as the api returns it. Host
// is taken by the row of GET /internal/hosts, which is the edge's view
// of the fleet and a different thing entirely.
type OwnedHost struct {
	// Locked: a Mac logged in with its screen locked (I-1726); SetHostLocked.
	Locked bool `json:"locked,omitempty"`
	// MemoryShort: a Mac that swaps for want of memory (I-2698);
	// SetHostMemoryShort.
	MemoryShort     map[string]any `json:"memory_short,omitempty"`
	ID              string         `json:"id"`
	Name            string         `json:"name"`
	State           string         `json:"state"`
	Provider        string         `json:"provider,omitempty"`
	Arch            string         `json:"arch,omitempty"`
	GPU             bool           `json:"gpu,omitempty"`
	MemBytes        int64          `json:"mem_bytes"`
	VCPUs           int            `json:"vcpus"`
	Cores           int            `json:"cores"`
	Projects        int            `json:"projects"`
	RunningProjects int            `json:"running_projects"`
	// FreeMemBytes and RunningLimit are a sharing host's room (I-1654):
	// what it reports free, and on a Mac the machines its cores run at
	// once. The listing fills them in.
	FreeMemBytes *int64 `json:"free_mem_bytes,omitempty"`
	RunningLimit int    `json:"running_limit,omitempty"`
	// DiskBytes and DiskFreeBytes are the disk pool the host's machines
	// share and what is free (DECISIONS I-1992); SetOwnedHostDisk.
	DiskBytes     *int64 `json:"disk_bytes,omitempty"`
	DiskFreeBytes *int64 `json:"disk_free_bytes,omitempty"`
	// SnapshotAtRisk: the pool is 80 percent used or more on a host
	// that is not a Mac, where a destroy may keep no final snapshot.
	SnapshotAtRisk bool `json:"snapshot_at_risk,omitempty"`
	// Snapshots counts the live snapshots kept on the host's disk, which
	// removing it deletes (I-1542).
	Snapshots int `json:"snapshots"`
	// HasRemoteStorage is true when the account configured BYO S3 off-host
	// snapshot storage for owned hosts (I-3048).
	HasRemoteStorage bool `json:"has_remote_storage,omitempty"`
	// CanRestart is a host that parks its machines before a restart, so
	// the dashboard offers Restart (I-1690).
	CanRestart bool `json:"can_restart,omitempty"`
	// HostdVersion and LastUpdate report the host's hostd release and
	// updater outcome (I-2065).
	HostdVersion string            `json:"hostd_version,omitempty"`
	LastUpdate   *HostUpdateReport `json:"last_update,omitempty"`
	// UpdateHoldUntil is the owner's hold on new hostd releases (I-2066).
	UpdateHoldUntil *time.Time `json:"update_hold_until,omitempty"`
	// Freeze is a Linux host's setting for saving memory (I-2722).
	Freeze *HostFreeze `json:"freeze,omitempty"`
	// Voice is an Apple Silicon Mac host's voice dictation setting (I-2819).
	Voice *HostVoice `json:"voice,omitempty"`
	// RestartingSince is set while the host restarts through repose
	// (I-1690 amendment).
	RestartingSince *time.Time `json:"restarting_since,omitempty"`
	// RoomBytes is a Mac's room: its memory less 4 GiB less the VM size of
	// each running machine there not resting as a save (I-1690 amendment).
	RoomBytes       *int64     `json:"room_bytes,omitempty"`
	LastHeartbeatAt *time.Time `json:"last_heartbeat_at,omitempty"`
	RegisteredAt    *time.Time `json:"registered_at,omitempty"`
	CreatedAt       time.Time  `json:"created_at"`
	// The three the POST answer alone carries.
	JoinToken          string            `json:"join_token,omitempty"`
	JoinTokenExpiresAt *time.Time        `json:"join_token_expires_at,omitempty"`
	Install            *OwnedHostInstall `json:"install,omitempty"`
}

// OwnedHostInstall is OwnedHost.install: the line to run on the machine and the
// page that explains it. Command is empty when the api has no line
// recorded, and a client then shows the token and the page.
type OwnedHostInstall struct {
	Command  string `json:"command"`
	Argument string `json:"argument,omitempty"`
	URL      string `json:"url"`
}

type ownedHostRec struct {
	OwnedHost
	owner string
	// freeMem is the free memory this host reports, which is what the api
	// places a machine on an owned host against (DECISIONS I-1630); -1
	// is the fake's default, half the host's memory.
	freeMem int64
	// oldHostd is a host whose hostd does not share (no "shared" Hello
	// feature): the api places there by class, as before I-1630.
	oldHostd bool
	// restarts is a host whose hostd names `restart` (I-1690), and
	// notParked the slugs its next restart cannot park.
	restarts  bool
	notParked []string
	locked    bool
	noLogin   bool
	// diskBytes and diskFree are its disk pool (SetOwnedHostDisk); 0
	// diskBytes is a host that has not said.
	diskBytes, diskFree int64
	// noHold is a host whose hostd does not name update_hold (I-2066).
	noHold bool
	// localAddrs are the private LAN/VPN ip:port endpoints reported by hostd (I-3041).
	localAddrs []string
}

// SetOwnedHostLocalAddrs sets the local SSH edge addresses for the account's
// live owned host named name (DECISIONS I-3041).
func (f *Fake) SetOwnedHostLocalAddrs(name string, addrs []string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, h := range f.ownedHosts {
		if h.Name == name && h.State != "retired" && h.State != "lost" {
			h.localAddrs = append([]string(nil), addrs...)
		}
	}
}

// SetOwnedHostOldHostd makes the account's live host called name one
// whose hostd does not share, or one that does again.
func (f *Fake) SetOwnedHostOldHostd(name string, old bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, h := range f.ownedHosts {
		if h.Name == name && h.State != "retired" && h.State != "lost" {
			h.oldHostd = old
		}
	}
}

// room is what placement counts free on h and what a machine of class
// needs there: the reported free against a gigabyte on a host that
// shares, the class arithmetic on one that does not (I-1630).
func (f *Fake) room(h *ownedHostRec, class string) (free, need int64) {
	if h.oldHostd {
		return f.ownedHostFree(h), int64(classGB[class]) << 30
	}
	return h.reportedFree(), ownedStartFreeBytes
}

// ownedHostFree is the memory the api's placement counts free on an
// owned host whose hostd does not share: its memory, less the eighth it
// keeps (never under 2 GiB, never over 16), less the class memory of
// every machine on it that holds memory.
func (f *Fake) ownedHostFree(h *ownedHostRec) int64 {
	reserve := min(max(h.MemBytes/8, 2<<30), 16<<30)
	free := h.MemBytes - reserve
	for _, p := range f.projects {
		if p.destroyed || p.HostID != h.ID {
			continue
		}
		switch p.State {
		case "creating", "building", "starting", "running", "stopping", "restoring":
			free -= int64(classGB[p.Class]) << 30
		}
	}
	return max(free, 0)
}

// reportedFree is what the host reports free: freeMem once a test has
// set it, else half its memory, which takes any number of machines.
func (h *ownedHostRec) reportedFree() int64 {
	if h.freeMem >= 0 {
		return h.freeMem
	}
	return h.MemBytes / 2
}

// SetOwnedHostFree sets the free memory the account's live host called
// name reports, as its hostd's heartbeat would (DECISIONS I-1630).
func (f *Fake) SetOwnedHostFree(name string, b int64) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, h := range f.ownedHosts {
		if h.Name == name && h.State != "retired" && h.State != "lost" {
			h.freeMem = b
		}
	}
}

// SetOwnedHostDisk sets the disk pool a live host of that name reports:
// its size and what is free (DECISIONS I-1992). A pool with nothing free
// is full, and a destroy there goes on without its final snapshot, as
// the api's does.
func (f *Fake) SetOwnedHostDisk(name string, size, free int64) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, h := range f.ownedHosts {
		if h.Name == name && h.State != "retired" && h.State != "lost" {
			h.diskBytes, h.diskFree = size, free
		}
	}
}

// snapshotAtRisk mirrors the api's SnapshotAtRisk: a pool at 80 percent
// or more, where LVM refuses a new thin volume, on a host whose disks are
// thin volumes (I-1994).
func (h *ownedHostRec) snapshotAtRisk() bool {
	return h.diskBytes > 0 && h.Provider != "mac" && (h.diskBytes-h.diskFree)*100 >= h.diskBytes*80
}

// ownedHostAtRisk is snapshotAtRisk for the owned host by id.
func (f *Fake) ownedHostAtRisk(hostID string) bool {
	for _, h := range f.ownedHosts {
		if h.ID == hostID {
			return h.snapshotAtRisk()
		}
	}
	return false
}

// ownedHostDisk is the disk pool of an owned host by id: its size and
// free bytes, 0 and 0 when unknown or a host repose runs.
func (f *Fake) ownedHostDisk(hostID string) (size, free int64) {
	for _, h := range f.ownedHosts {
		if h.ID == hostID {
			return h.diskBytes, h.diskFree
		}
	}
	return 0, 0
}

// SetOwnedHostState moves one of an account's hosts to a state, which is what
// a registration, a heartbeat or a silence would have done. The host
// gets its memory and its registration times with `ready`, so a test
// does not have to fill them in. A name is the live host's, as in the
// api, where a removed host's name is free again: a retired or lost
// host keeps its state. Moving every row of that name brought the
// hosts earlier tests had removed back as `registering`, and a create
// then named six waiting mac-minis (main 49b140b0, I-1582).
func (f *Fake) SetOwnedHostState(name, state string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, h := range f.ownedHosts {
		if h.Name != name || h.State == "retired" || h.State == "lost" {
			continue
		}
		h.State = state
		if state == "registering" {
			// As the api has it: a host waiting to join has never
			// registered and holds a token good for 24 hours (I-1700
			// waits for exactly that).
			expires := f.now().Add(24 * time.Hour)
			h.RegisteredAt, h.LastHeartbeatAt, h.JoinTokenExpiresAt = nil, nil, &expires
		}
		if state == "ready" && h.RegisteredAt == nil {
			now := f.now()
			h.RegisteredAt = &now
			h.LastHeartbeatAt = &now
			h.MemBytes, h.VCPUs, h.Cores, h.Arch = 24<<30, 8, 8, "aarch64"
			h.JoinToken = ""
		}
		f.settleWaits(h)
	}
}

// waitableHost is the api's ops.waitable (I-1700): a host that has never
// registered and whose join token is still good.
func (f *Fake) waitableHost(h *ownedHostRec) bool {
	return h.State == "registering" && h.RegisteredAt == nil && h.JoinTokenExpiresAt != nil && f.now().Before(*h.JoinTokenExpiresAt)
}

// settleWaits is the api's engine on the creates waiting for h to
// register (I-1700): once h is ready each is placed there and made; once
// it is removed or can no longer join, each fails and its project goes,
// as one refused at placement never exists (I-1648), saying why.
func (f *Fake) settleWaits(h *ownedHostRec) {
	for _, p := range f.projects {
		if p.waitHost != h.ID || p.destroyed {
			continue
		}
		o := f.ops[p.waitOp]
		switch {
		case h.State == "ready":
			p.waitHost, p.waitOp, p.OpID = "", "", ""
			p.HostID, p.HostName = h.ID, h.Name
			if !f.out(p).Sized {
				p.Class, p.VolumeBytes = "large", 40<<30
			}
			f.run(p)
			if o != nil {
				o.State = "done"
			}
		case h.State == "retired" || h.State == "lost" || !f.waitableHost(h):
			why := "your host " + h.Name + " did not finish installing within 24 hours of `repose host add`"
			if h.State == "retired" || h.State == "lost" {
				why = "your host " + h.Name + " was removed before it finished installing"
			}
			p.waitHost, p.waitOp, p.OpID = "", "", ""
			if o != nil {
				o.State, o.Error = "error", why
			}
			le := createRefusedPrefix + why
			p.State, p.destroyed, p.destroyedAt, p.LastError = "destroyed", true, f.now(), &le
		}
	}
}

// ExpireJoinToken makes the join token of the account's live host called
// name expire now, as 24 hours after `repose host add` does.
func (f *Fake) ExpireJoinToken(name string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, h := range f.ownedHosts {
		if h.Name == name && h.State != "retired" && h.State != "lost" {
			past := f.now().Add(-time.Second)
			h.JoinTokenExpiresAt = &past
			f.settleWaits(h)
		}
	}
}

// SetHostInstall replaces the install line the mint answers; "" is an
// api with none recorded.
func (f *Fake) SetHostInstall(line string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.hostInstall, f.hostInstallSet = line, true
}

// SetHostLimit replaces the hosts an account may own, which is the
// plan's figure in the real api; 0 is a plan that sells none, and a
// figure below 0 puts the default back (the billing mode's figure, any
// number of hosts with billing off, and memory on repose's servers too).
// No plan the api sells has a figure above 0 that a count reaches
// (I-1594); a test sets one to reach the host_limit refusal an older
// plan answered. A figure a test set above 0 is read as the
// Own hardware plan, which sells no fleet memory, so `hosted` is
// refused on it (createProject).
func (f *Fake) SetHostLimit(n int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if n < 0 {
		f.hostLimit = nil
		return
	}
	f.hostLimit = &n
}

// hostsAllowed is the plan's figure in the real api: maxFakeHosts for
// an exempt account or billing off, the plan's own figure otherwise, and
// SetHostLimit is how a test asks for a figure of its own.
func (f *Fake) hostsAllowed() int {
	if f.hostLimit != nil {
		return *f.hostLimit
	}
	// The api's answer, in the fake's terms (billing.Gate.HostsAllowed):
	// a billing-exempt account and an api with billing off get any
	// number, an account with no live subscription Own hardware's any
	// number while its trial may start or runs (I-1814), and
	// otherwise the plan's own figure decides -- any number on Own
	// hardware (I-1594), none on the plans that sell memory on repose's
	// fleet.
	//
	// It used to hand one to every account whatever its plan, which is a
	// fake that says yes where the api says no: a reviewer running
	// against it reports "I added a Mac without ever paying and nothing
	// stopped me" about a contract that does stop them (ENG-36), and no
	// test of ours disagrees, because the tests that care set the limit
	// by hand.
	switch f.bill.mode {
	case BillingOff, BillingExempt:
		return maxFakeHosts
	}
	plan := f.currentPlan()
	if plan == nil {
		// No live plan: the trial's ownTrialHosts while it may start or
		// runs (I-1814), none once it has ended.
		if f.bill.mode == BillingNone && !f.ownTrialEnded() {
			return ownTrialHosts
		}
		return 0
	}
	return plan.Hosts
}

func (f *Fake) listHosts(w http.ResponseWriter, r *http.Request) *apiError {
	u := userFrom(r)
	out := []*OwnedHost{}
	for _, h := range f.ownedHosts {
		if h.owner != u.ID {
			continue
		}
		row := h.OwnedHost
		row.JoinToken, row.JoinTokenExpiresAt, row.Install = "", nil, nil
		if h.State == "registering" && h.RegisteredAt == nil {
			// Until when it can join, as the api says it (ENG-60).
			row.JoinTokenExpiresAt = h.JoinTokenExpiresAt
		}
		row.Projects, row.RunningProjects = f.machinesOn(h.ID)
		if h.diskBytes > 0 {
			size, free := h.diskBytes, h.diskFree
			row.DiskBytes, row.DiskFreeBytes = &size, &free
			row.SnapshotAtRisk = h.snapshotAtRisk()
		}
		row.Snapshots = f.snapshotsOn(h.ID)
		row.HasRemoteStorage = u.hostStorage != nil
		if h.State == "ready" && !h.oldHostd {
			// The api's hostRoom: a sharing host's free memory, and the
			// I-1640 bound on a Mac.
			free := h.reportedFree()
			row.FreeMemBytes = &free
			// None on a Mac without the appliance (I-1692).
			if row.Arch == "aarch64" && row.VCPUs > 0 && !h.restarts {
				row.RunningLimit = max((row.VCPUs-2)/2, 1)
			}
		}
		row.CanRestart = h.restarts
		if h.restarts && h.State == "ready" && !h.oldHostd && h.MemBytes > 0 {
			room := h.MemBytes - 4<<30
			for _, p := range f.projects {
				if p.HostID == h.ID && !p.destroyed && p.State == "running" && p.VM != nil && (p.Resting == nil || !p.restSaved) {
					room -= p.VM.MemBytes
				}
			}
			room = max(room, 0)
			row.RoomBytes = &room
		}
		out = append(out, &row)
	}
	writeJSON(w, 200, out)
	return nil
}

// machinesOn counts the live projects placed on a host and those of them
// in a state that holds memory, as the api's own query does. Counted at
// every read rather than kept on the row: a project destroyed after it
// was placed must stop counting, and a stored count said a host still
// held a machine that was gone.
func (f *Fake) machinesOn(hostID string) (projects, running int) {
	for _, p := range f.projects {
		if p.destroyed || p.HostID != hostID {
			continue
		}
		projects++
		switch p.State {
		case "creating", "building", "starting", "running", "stopping", "restoring":
			running++
		}
	}
	return projects, running
}

func (f *Fake) createHost(w http.ResponseWriter, r *http.Request) *apiError {
	var body struct {
		Name     string `json:"name"`
		Provider string `json:"provider"`
	}
	if e := decodeBody(r, &body, true); e != nil {
		return e
	}
	// What the caller knows the machine is before it registers (I-1700),
	// as the api takes it.
	provider := "metal"
	switch body.Provider {
	case "", "metal":
	case "mac":
		provider = "mac"
	default:
		return invalid("provider is mac or metal").withDetail(map[string]any{"reason": "provider"})
	}
	name := strings.TrimSpace(body.Name)
	if name != "" && !hostNameRe.MatchString(name) {
		return invalid("a host name is lower-case letters, digits and dashes, at most 32 characters, like home-server").
			withDetail(map[string]any{"reason": "name"})
	}
	u := userFrom(r)
	allowed := f.hostsAllowed()
	if allowed <= 0 {
		return errf("payment_required", "%s", ownHardwareRequired()).
			withDetail(map[string]any{"reason": "own_hardware_plan_required", "limit": 0})
	}
	have := 0
	var waiting []string
	var revive *ownedHostRec
	for _, h := range f.ownedHosts {
		gone := h.State == "retired" || h.State == "lost"
		if h.owner == u.ID && !gone {
			have++
		}
		if h.owner == u.ID && h.State == "registering" && h.JoinTokenExpiresAt != nil && h.JoinTokenExpiresAt.After(f.now()) {
			waiting = append(waiting, h.Name)
		}
		if h.owner == u.ID && name != "" && h.Name == name {
			if !gone {
				return errf("conflict", "you already have a host called %s", name).
					withDetail(map[string]any{"reason": "name_taken"})
			}
			// A removed host's name is free again and its own row takes
			// it back, as the api does.
			revive = h
		}
	}
	if have >= allowed && f.bill.mode == BillingNone && f.hostLimit == nil && !f.ownTrialEnded() {
		// The api's TrialHostLimitMessage, word for word.
		var names []string
		for _, h := range f.ownedHosts {
			if h.owner == u.ID && h.State != "retired" && h.State != "lost" {
				names = append(names, h.Name)
			}
		}
		return errf("payment_required", "Your trial includes %d hosts of your own, and you have %s. %s is %s a month for any number: choose it at %s/billing.",
			ownTrialHosts, joinAnd(names), OwnPlan.Name, dollars(OwnPlan.PriceCents), FakeDashboard).
			withDetail(map[string]any{"reason": "host_limit", "limit": allowed, "hosts": names})
	}
	if have >= allowed {
		word := "hosts"
		if allowed == 1 {
			word = "host"
		}
		return errf("conflict", "your plan includes %d %s; remove one before you add another", allowed, word).
			withDetail(map[string]any{"reason": "host_limit", "limit": allowed})
	}
	// The api's per-account cap on hosts that have not joined (ENG-211),
	// checked after the plan's as there.
	if limit := f.waitingAllowed(); len(waiting) >= limit {
		return errf("conflict", "%s", waitingRefusal(waiting, limit)).
			withDetail(map[string]any{"reason": "waiting_limit", "limit": limit, "hosts": waiting})
	}
	// Every address held: the api's answer once the plan and the waiting
	// cap have passed, since it comes from the allocation after them.
	if f.hostAddressesFull {
		return errf("unavailable", "Repose has no room for another host right now. Try again later").
			withDetail(map[string]any{"reason": "host_address_exhausted"})
	}
	if name == "" {
		name = f.nextHostName(u.ID)
	}
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return errf("internal", "%v", err)
	}
	expires := f.now().Add(24 * time.Hour)
	h := &ownedHostRec{owner: u.ID, freeMem: -1, OwnedHost: OwnedHost{
		ID: f.nextID(), Name: name, State: "registering", Provider: provider,
		CreatedAt: f.now(), JoinToken: base64.RawURLEncoding.EncodeToString(raw), JoinTokenExpiresAt: &expires,
	}}
	if revive != nil {
		// Same row, same id, nothing of the machine it was.
		h.ID, h.CreatedAt = revive.ID, revive.CreatedAt
	}
	line := FakeHostInstall
	if f.hostInstallSet {
		line = f.hostInstall
	}
	// The step's argument is the join bundle (DECISIONS I-1380): the
	// token and the machine's place on the hub, which it needs before it
	// can reach the api at all. The fake runs no hub, so the WireGuard
	// half is canned -- but it is there, and the same size it is in
	// production (a bundle is about 340 characters, not the 60 a token
	// alone makes). A client's layout and its copy button are judged
	// against what a user will actually be handed.
	argument := base64.RawURLEncoding.EncodeToString([]byte(`{"v":1,"token":"` + h.JoinToken +
		`","wg":{"private_key":"` + fakeWGKey + `","address":"10.255.0.9/16","edge_pubkey":"` + fakeWGKey +
		`","edge_endpoint":"edge.repose.test:51820"}}`))
	command := ""
	if strings.Contains(line, "%s") {
		command = strings.Replace(line, "%s", argument, 1)
	}
	h.Install = &OwnedHostInstall{Command: command, Argument: argument, URL: FakeDashboard + "/docs/own-hardware"}
	if revive != nil {
		*revive = *h
	} else {
		f.ownedHosts = append(f.ownedHosts, h)
	}
	writeJSON(w, 201, h.OwnedHost)
	return nil
}

func (f *Fake) deleteHost(w http.ResponseWriter, r *http.Request) *apiError {
	u := userFrom(r)
	id := r.PathValue("id")
	for _, h := range f.ownedHosts {
		if h.ID != id || h.owner != u.ID {
			continue
		}
		if h.State == "retired" {
			w.WriteHeader(204)
			return nil
		}
		gone := h.State == "unreachable" || h.State == "lost"
		force := r.URL.Query().Get("force") == "true" || r.URL.Query().Get("force") == "1"
		if slugs := f.slugsOnHost(h.ID, u.ID); len(slugs) > 0 && !gone && !force {
			word := "machines"
			if len(slugs) == 1 {
				word = "machine"
			}
			return errf("conflict", "%s still holds %d %s (%s). Remove them first, or pass force=true to destroy them with the host.",
				h.Name, len(slugs), word, strings.Join(slugs, ", ")).
				withDetail(map[string]any{"reason": "host_has_projects", "projects": slugs})
		}
		// A host that has stopped answering (I-2010), or a forced remove
		// (I-2773), destroys its machines with it as the real api does.
		if gone || force {
			for _, p := range f.projects {
				if p.owner == u.ID && !p.destroyed && p.HostID == h.ID {
					p.destroyed = true
				}
			}
		}
		h.State = "retired"
		h.JoinToken = ""
		// A create waiting for it fails (I-1700).
		f.settleWaits(h)
		// Its snapshots were on its disk and go with it (I-1542).
		name := h.Name
		for _, p := range f.projects {
			for _, s := range p.snapshots {
				if s.hostID == h.ID && s.GoneWithHost == nil {
					s.GoneWithHost = &name
				}
			}
		}
		w.WriteHeader(204)
		return nil
	}
	return notFound("host " + id)
}

// snapshotsOn counts the live snapshots kept on a host's disk.
func (f *Fake) snapshotsOn(hostID string) int {
	n := 0
	for _, p := range f.projects {
		for _, s := range p.snapshots {
			if s.hostID == hostID && s.GoneWithHost == nil && (s.ExpiresAt == nil || s.ExpiresAt.After(f.now())) {
				n++
			}
		}
	}
	return n
}

// slugsOnHost names the account's live projects placed on the host, in
// name order so the refusal reads the same twice.
func (f *Fake) slugsOnHost(hostID, owner string) []string {
	var slugs []string
	for _, p := range f.projects {
		if p.owner == owner && !p.destroyed && p.HostID == hostID {
			slugs = append(slugs, p.Slug)
		}
	}
	sort.Strings(slugs)
	return slugs
}

func (f *Fake) nextHostName(owner string) string {
	for i := 1; ; i++ {
		name := fmt.Sprintf("host-%d", i)
		taken := false
		for _, h := range f.ownedHosts {
			if h.owner == owner && h.Name == name {
				taken = true
			}
		}
		if !taken {
			return name
		}
	}
}

// AddOwnedHost adds a host of the canned user's that has already
// registered and is answering, and returns its id. `POST /hosts` only
// ever makes a `registering` one, because in the real api a host
// becomes `ready` by running hostd, which nothing here does; a test
// about what a working host looks like starts from this.
// SetHostLocked marks an owned host a Mac logged in with its screen
// locked, as its hostd's heartbeat says (DECISIONS I-1726).
func (f *Fake) SetHostLocked(id string, locked bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, h := range f.ownedHosts {
		if h.ID == id {
			h.Locked = locked
		}
	}
}

// SetHostMemoryShort marks an owned host a Mac that swaps for want of
// memory, with the machine that holds the most of it (DECISIONS I-2698).
// slug is "" when the Mac's other programs hold the most.
func (f *Fake) SetHostMemoryShort(id, slug string, held int64) {
	f.mu.Lock()
	defer f.mu.Unlock()
	short := map[string]any{"most_held_by": slug, "most_held_bytes": held}
	if slug == "" {
		short = map[string]any{"other_programs_bytes": held}
	}
	for _, h := range f.ownedHosts {
		if h.ID == id {
			h.MemoryShort = short
		}
	}
}

func (f *Fake) AddOwnedHost(name string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	now := f.now()
	h := &ownedHostRec{owner: CannedUser.ID, freeMem: -1, OwnedHost: OwnedHost{
		ID: f.nextID(), Name: name, State: "ready", Provider: "mac", Arch: "aarch64",
		MemBytes: 24 << 30, VCPUs: 8, Cores: 8,
		LastHeartbeatAt: &now, RegisteredAt: &now, CreatedAt: now,
	}}
	f.ownedHosts = append(f.ownedHosts, h)
	return h.ID
}

// AddOwnedLinuxHost is AddOwnedHost for a Linux x86 machine: provider
// metal, its disks thin volumes in one pool (DECISIONS I-1992).
func (f *Fake) AddOwnedLinuxHost(name string) string {
	id := f.AddOwnedHost(name)
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, h := range f.ownedHosts {
		if h.ID == id {
			h.Provider, h.Arch, h.MemBytes, h.VCPUs, h.Cores = "metal", "x86_64", 64<<30, 16, 16
		}
	}
	return id
}

// SetOwnedHostArch replaces a host's reported arch, so a layout test can
// verify that even a long unbroken arch never pushes Remove off a phone.
func (f *Fake) SetOwnedHostArch(id, arch string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, h := range f.ownedHosts {
		if h.ID == id {
			h.Arch = arch
		}
	}
}

// SetOwnedHostOffline marks a host unreachable and puts its last
// heartbeat quiet ago, which is what a machine switched off looks like.
// The duration is the point: a surface that says how long it has been
// quiet reads `last_heartbeat_at` and not the state.
func (f *Fake) SetOwnedHostOffline(id string, quiet time.Duration) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, h := range f.ownedHosts {
		if h.ID != id {
			continue
		}
		at := f.now().Add(-quiet)
		h.State, h.LastHeartbeatAt = "unreachable", &at
		// A host that stops answering takes every machine on it with
		// it: the api's sweep sets `host_unreachable` on each, which is
		// the field `repose ls`, `repose status` and the dashboard read
		// (I-1370). Without this a test of an offline host would have to
		// set the flag by hand and could set it on a project that is not
		// even on the host.
		for _, p := range f.projects {
			if !p.destroyed && p.HostID == id {
				p.HostUnreachable = true
			}
		}
	}
}

// SetHostGPU marks an owned host as supporting Apple Silicon GPU
// passthrough (I-2808).
func (f *Fake) SetHostGPU(hostID string, gpu bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, h := range f.ownedHosts {
		if h.ID == hostID || h.Name == hostID {
			h.GPU = gpu
			return
		}
	}
}

func (f *Fake) checkCreateGPU(u *userRec, placement string, pin *ownedHostRec) *apiError {
	if placement == "hosted" {
		return invalid("GPU machines run only on an Apple Silicon Mac you own running macOS 27 or later, not on hosted servers.").
			withDetail(map[string]any{"reason": "gpu_unsupported"})
	}
	if pin != nil {
		if !pin.GPU {
			if pin.Provider == "mac" && pin.Arch == "aarch64" {
				return invalid("%s does not support GPU. Upgrade it to macOS 27 or later with Repose's GPU libraries installed.", pin.Name).
					withDetail(map[string]any{"reason": "gpu_unsupported", "host": pin.Name})
			}
			return invalid("%s does not support GPU. GPU machines require an Apple Silicon Mac running macOS 27 or later.", pin.Name).
				withDetail(map[string]any{"reason": "gpu_unsupported", "host": pin.Name})
		}
		return nil
	}
	owned, hasGPU := 0, false
	for _, h := range f.ownedHosts {
		if h.owner != u.ID || h.State == "retired" || h.State == "lost" {
			continue
		}
		owned++
		if h.GPU {
			hasGPU = true
		}
	}
	if owned == 0 {
		return invalid("GPU machines require an Apple Silicon Mac you own running macOS 27 or later.").
			withDetail(map[string]any{"reason": "gpu_unsupported"})
	}
	if !hasGPU {
		return invalid("None of your hosts support GPU. GPU machines require an Apple Silicon Mac running macOS 27 or later.").
			withDetail(map[string]any{"reason": "gpu_unsupported"})
	}
	return nil
}

func (f *Fake) checkPatchGPU(u *userRec, p *project) *apiError {
	if p.HostID == "" {
		return invalid("GPU machines run only on an Apple Silicon Mac you own running macOS 27 or later, not on hosted servers.").
			withDetail(map[string]any{"reason": "gpu_unsupported"})
	}
	for _, h := range f.ownedHosts {
		if h.ID == p.HostID && h.owner == u.ID {
			if h.GPU {
				return nil
			}
			if h.Provider == "mac" && h.Arch == "aarch64" {
				return invalid("%s does not support GPU. Upgrade it to macOS 27 or later with Repose's GPU libraries installed.", h.Name).
					withDetail(map[string]any{"reason": "gpu_unsupported", "host": h.Name})
			}
			return invalid("%s does not support GPU. GPU machines require an Apple Silicon Mac running macOS 27 or later.", h.Name).
				withDetail(map[string]any{"reason": "gpu_unsupported", "host": h.Name})
		}
	}
	return invalid("GPU machines run only on an Apple Silicon Mac you own running macOS 27 or later, not on hosted servers.").
		withDetail(map[string]any{"reason": "gpu_unsupported"})
}

// SetProjectHost places a project on a host, which the real api's
// scheduler does at the create and the fake does not do at all.
func (f *Fake) SetProjectHost(projectID, hostID string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if p := f.projects[projectID]; p != nil {
		p.HostID, p.HostName = hostID, f.ownedHostName(hostID)
	}
}

// MacLiveGrowRefusal is hostd's answer on a Mac to a disk grow of a
// running machine (internal/hostd/guest/stop.go, I-1666).
const MacLiveGrowRefusal = "a machine on this host gets a bigger disk while it is stopped: stop it, resize, and start it again"

// ownedHostProvider is the provider of the account's host hostID, "" for a
// host of the fleet.
func (f *Fake) ownedHostProvider(hostID string) string {
	for _, h := range f.ownedHosts {
		if h.ID == hostID {
			return h.Provider
		}
	}
	return ""
}

// ownedHostName is the name of an owned host by id, "" for a host
// repose runs (I-1392): what Project.host_name carries.
func (f *Fake) ownedHostName(hostID string) string {
	for _, h := range f.ownedHosts {
		if h.ID == hostID {
			return h.Name
		}
	}
	return ""
}

// placeNew is where an `own` project goes (DECISIONS I-1366, I-1390),
// answered at the create as the api answers it: a host of the account's
// own that is online; a `capacity` refusal that names the host and its
// state when none it owns is online, and every host when it owns several
// (I-1582); the fleet (no host yet, f.run picks the fleet's) when it owns
// none. `hosted` is the fleet whatever it owns. The refusal's detail is
// the api's: `reason` no_own_host, `host` and `host_state` (the oldest
// host's), and `hosted_allowed`, whether the plan sells memory on
// repose's servers.
//
// pin is the host the create named (`host`, I-1584): that host when it
// is online, else a refusal about it alone, never another host.
//
// wait is the host the create waits for instead (I-1700): the pinned
// host, or the oldest of the account's, that is still installing, when
// no host of the account's can take the machine now.
func (f *Fake) placeNew(u *userRec, class, placement string, pin *ownedHostRec, gpu bool) (id string, wait *ownedHostRec, e *apiError) {
	if placement == "hosted" {
		return "", nil, nil
	}
	// A plan that sells a host sells no fleet memory (I-1364), so `hosted`
	// is refused on it. De Morgan of !(set && above zero); the nil check
	// still short-circuits the deref.
	hostedAllowed := f.hostedAllowed()
	if pin != nil {
		// The pinned host alone, under the same memory term (I-1586,
		// I-1630).
		if free, need := f.room(pin, class); pin.State == "ready" && free >= need && (!gpu || pin.GPU) {
			return pin.ID, nil, nil
		}
		if f.waitableHost(pin) {
			return "", pin, nil
		}
		return "", nil, errf("capacity", "your host %s %s", pin.Name, f.ownHostWhy(pin, class, false)).withDetail(map[string]any{
			"reason": "no_own_host", "host": pin.Name, "host_state": pin.State, "host_count": 1, "hosted_allowed": hostedAllowed})
	}
	var own []*ownedHostRec
	best, bestFree := "", int64(-1)
	for _, h := range f.ownedHosts {
		if h.owner == u.ID && h.State != "retired" && h.State != "lost" {
			// The api's memory term on a host the user owns, the memory
			// it reports free against a gigabyte and no class (I-1630),
			// and no CPU term (I-1586): the most free first, as the
			// scheduler orders.
			if (!gpu || h.GPU) && h.State == "ready" {
				if free, need := f.room(h, class); free >= need && free > bestFree {
					best, bestFree = h.ID, free
				}
			}
			own = append(own, h)
		}
	}
	if best != "" {
		return best, nil, nil
	}
	if len(own) == 0 {
		// A plan that sells no memory on repose's servers (Own hardware)
		// has nowhere to put the machine until a host joins: the api's
		// ownHostRefusalDetail with no live host (ops/phases.go).
		if plan := f.currentPlan(); plan != nil && !hostedPlan(plan) {
			return "", nil, errf("capacity", "you have no host of your own yet. `repose host add` adds one").withDetail(map[string]any{
				"reason": "no_own_host", "hosted_allowed": false})
		}
		return "", nil, nil
	}
	for _, h := range own {
		if f.waitableHost(h) {
			return "", h, nil
		}
	}
	msg := ownLabel(own[0].Name, own[0].Arch) + " " + f.ownHostWhy(own[0], class, false)
	if len(own) > 1 {
		why := make([]string, len(own))
		for i, h := range own {
			why[i] = h.Name + " " + f.ownHostWhy(h, class, true)
		}
		msg = "none of your hosts has room: " + strings.Join(why, "; ")
		for _, h := range own {
			if h.oldHostd {
				msg = "none of your hosts has room for " + aClass(class) + " machine (" + gbText(int64(classGB[class])<<30) + "): " + strings.Join(why, "; ")
				break
			}
		}
	}
	return "", nil, errf("capacity", "%s", msg).withDetail(map[string]any{
		"reason": "no_own_host", "host": own[0].Name, "host_state": own[0].State, "host_count": len(own), "hosted_allowed": hostedAllowed})
}

// hostedAllowed is the api's FleetAllowed (billing SellsFleetMemory):
// false on the Own hardware plan, which sells no memory on repose's
// servers (I-1364), whether a test chose it with SetPlan("own") or
// with a host limit above zero, and in the Own hardware trial (I-1814);
// true on the hosted plans, with no plan otherwise and with billing off,
// as the api answers an exempt account.
func (f *Fake) hostedAllowed() bool {
	if f.hostLimit != nil && *f.hostLimit > 0 {
		return false
	}
	switch f.bill.mode {
	case BillingOff, BillingExempt:
		// Billing off, an exempt account: the api allows.
		return true
	case BillingNone:
		// No live plan, the trial to come or running: its machines run on
		// its own hosts only (I-1814); after it the gate refuses first.
		return f.ownTrialEnded()
	}
	if p := planByID(f.bill.plan); p != nil && !hostedPlan(p) {
		return false
	}
	return true
}

// hostPin is the api's createHostPin (I-1584): POST /projects' `host`,
// one live host the account owns by id or name, refused as `invalid`
// with reason `host` beside `hosted` or when the account has no such
// host. nil is no pin.
func (f *Fake) hostPin(u *userRec, host *string, placement string) (*ownedHostRec, *apiError) {
	if host == nil || strings.TrimSpace(*host) == "" {
		return nil, nil
	}
	want := strings.TrimSpace(*host)
	if placement == "hosted" {
		return nil, invalid("host names one of your hosts and placement hosted is repose's servers; send one of them").withDetail(map[string]any{"reason": "host"})
	}
	for _, h := range f.ownedHosts {
		if h.owner == u.ID && (h.ID == want || h.Name == want) && h.State != "retired" && h.State != "lost" {
			return h, nil
		}
	}
	return nil, invalid("you have no host called %s", want).withDetail(map[string]any{"reason": "host", "host": want})
}

// ownLabel is the api's ops.ownLabel: "your Mac NAME" for an arm64
// host of the user's own, else "your host NAME" (I-1724).
func ownLabel(name, arch string) string {
	if arch == "aarch64" || arch == "arm64" {
		return "your Mac " + name
	}
	return "your host " + name
}

// ownHostWhy is the api's ops.Engine.ownHostWhy: why one host took no
// placement, as the words after its name (I-1724's words).
func (f *Fake) ownHostWhy(h *ownedHostRec, class string, short bool) string {
	switch h.State {
	case "registering":
		if !f.waitableHost(h) {
			// The api's ENG-59 words for a host that can no longer join.
			if short {
				return "never finished installing"
			}
			return "never finished installing. Remove it and add it again: repose host rm " + h.Name + ", then repose host add"
		}
		return "has not joined your account yet"
	case "unreachable":
		quiet := "90s"
		if h.LastHeartbeatAt != nil {
			quiet = quietFor(f.now().Sub(*h.LastHeartbeatAt))
		}
		return "has not answered for " + quiet
	case "draining":
		return "is being removed"
	}
	// The fake has no disk, so memory is the only figure it can refuse
	// by; either way the host is full.
	if short {
		return "is full"
	}
	if f.guestsOn(h) == 0 {
		// The api's ownMemoryNoMachinesWhy: no machine to stop there.
		free, need := f.room(h, class)
		if h.oldHostd {
			return "has " + gbText(free) + " free and " + aClass(class) + " machine needs " + gbText(need) + ". Choose a smaller size, or free memory on it"
		}
		return "has " + gbText(free) + " free and a machine needs " + gbText(need) + ". Free memory on it"
	}
	return "is full. Stop a machine there"
}

// guestsOn is the api's host_reservations.guests for h: the machines on
// it in a state that holds a place there.
func (f *Fake) guestsOn(h *ownedHostRec) int {
	n := 0
	for _, p := range f.projects {
		if p.destroyed || p.HostID != h.ID {
			continue
		}
		switch p.State {
		case "creating", "building", "starting", "running", "stopping", "restoring":
			n++
		}
	}
	return n
}

// ownedStartFreeBytes is scheduler.OwnedStartFreeBytes, the free memory
// an owned host must report for a machine to go there (I-1630).
const ownedStartFreeBytes int64 = 1 << 30

// aClass is a size class with its article, as the api's: "a small", "an xl".
func aClass(class string) string {
	if class == "xl" {
		return "an xl"
	}
	return "a " + class
}

// gbText is the api's ops.gbText: GiB, whole or to one decimal.
func gbText(b int64) string {
	t := strconv.FormatFloat(float64(b)/(1<<30), 'f', 1, 64)
	return strings.TrimSuffix(t, ".0") + " GB"
}

// quietFor is how long a host has been silent, in the api's shortest
// true unit: "14m", "3h", "2d".
func quietFor(d time.Duration) string {
	switch {
	case d < time.Hour:
		return fmt.Sprintf("%dm", max(1, int(d.Minutes())))
	case d < 48*time.Hour:
		return fmt.Sprintf("%dh", int(d.Hours()))
	default:
		return fmt.Sprintf("%dd", int(d.Hours()/24))
	}
}

// joinAnd is billing's joinAnd: "Solo, Plus and Pro".
func joinAnd(s []string) string {
	if len(s) <= 1 {
		return strings.Join(s, "")
	}
	return strings.Join(s[:len(s)-1], ", ") + " and " + s[len(s)-1]
}

// HostStorage is the JSON response of GET/PUT/DELETE /v1/hosts/storage (DECISIONS I-3048).
type HostStorage struct {
	Configured    bool       `json:"configured"`
	Bucket        string     `json:"bucket,omitempty"`
	Region        string     `json:"region,omitempty"`
	Endpoint      string     `json:"endpoint,omitempty"`
	Prefix        string     `json:"prefix,omitempty"`
	DisableSSE    bool       `json:"disable_sse,omitempty"`
	AccessKeyHint string     `json:"access_key_hint,omitempty"`
	UpdatedAt     *time.Time `json:"updated_at,omitempty"`
}

// SetHostStorageTestError makes POST /v1/hosts/storage/test fail with msg ("" restores success).
func (f *Fake) SetHostStorageTestError(msg string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.hostStorageTestErr = msg
}

func maskAccessKey(id string) string {
	if len(id) <= 4 {
		return "..." + id
	}
	return "..." + id[len(id)-4:]
}

func (s *fakeHostStorage) response() HostStorage {
	if s == nil {
		return HostStorage{Configured: false}
	}
	t := s.UpdatedAt
	return HostStorage{
		Configured:    true,
		Bucket:        s.Bucket,
		Region:        s.Region,
		Endpoint:      s.Endpoint,
		Prefix:        s.Prefix,
		DisableSSE:    s.DisableSSE,
		AccessKeyHint: maskAccessKey(s.AccessKeyID),
		UpdatedAt:     &t,
	}
}

func (f *Fake) getHostStorage(w http.ResponseWriter, r *http.Request) *apiError {
	u := userFrom(r)
	writeJSON(w, 200, u.hostStorage.response())
	return nil
}

func (f *Fake) putHostStorage(w http.ResponseWriter, r *http.Request) *apiError {
	var body struct {
		Bucket          string `json:"bucket"`
		Region          string `json:"region"`
		Endpoint        string `json:"endpoint"`
		Prefix          string `json:"prefix"`
		AccessKeyID     string `json:"access_key_id"`
		SecretAccessKey string `json:"secret_access_key"`
		DisableSSE      bool   `json:"disable_sse"`
	}
	if e := decodeBody(r, &body, false); e != nil {
		return e
	}
	u := userFrom(r)
	bucket := strings.TrimSpace(body.Bucket)
	region := strings.TrimSpace(body.Region)
	endpoint := strings.TrimSpace(body.Endpoint)
	prefix := strings.TrimSpace(body.Prefix)
	accessKeyID := strings.TrimSpace(body.AccessKeyID)
	secretAccessKey := strings.TrimSpace(body.SecretAccessKey)

	if bucket == "" {
		return invalid("bucket is required").withDetail(map[string]any{"reason": "bucket"})
	}
	if region == "" {
		return invalid("region is required").withDetail(map[string]any{"reason": "region"})
	}
	if endpoint != "" && !strings.HasPrefix(endpoint, "https://") && !strings.HasPrefix(endpoint, "http://") {
		return invalid("endpoint must start with https:// or http://").withDetail(map[string]any{"reason": "endpoint"})
	}
	if accessKeyID == "" && u.hostStorage != nil {
		accessKeyID = u.hostStorage.AccessKeyID
	}
	if secretAccessKey == "" && u.hostStorage != nil {
		secretAccessKey = u.hostStorage.SecretAccessKey
	}
	if accessKeyID == "" {
		return invalid("access_key_id is required").withDetail(map[string]any{"reason": "access_key_id"})
	}
	if secretAccessKey == "" {
		return invalid("secret_access_key is required").withDetail(map[string]any{"reason": "secret_access_key"})
	}
	u.hostStorage = &fakeHostStorage{
		Bucket:          bucket,
		Region:          region,
		Endpoint:        endpoint,
		Prefix:          prefix,
		DisableSSE:      body.DisableSSE,
		AccessKeyID:     accessKeyID,
		SecretAccessKey: secretAccessKey,
		UpdatedAt:       f.now(),
	}
	writeJSON(w, 200, u.hostStorage.response())
	return nil
}

func (f *Fake) testHostStorage(w http.ResponseWriter, r *http.Request) *apiError {
	u := userFrom(r)
	if u.hostStorage == nil {
		return notFound("host storage")
	}
	if f.hostStorageTestErr != "" {
		return errf("invalid", "%s", f.hostStorageTestErr)
	}
	writeJSON(w, 200, map[string]bool{"ok": true})
	return nil
}

func (f *Fake) deleteHostStorage(w http.ResponseWriter, r *http.Request) *apiError {
	u := userFrom(r)
	u.hostStorage = nil
	writeJSON(w, 200, HostStorage{Configured: false})
	return nil
}
