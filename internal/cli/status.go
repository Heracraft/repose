//go:build !desktopd

package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"text/tabwriter"
	"time"

	"github.com/heracraft/repose/internal/multiplexer"
	"github.com/heracraft/repose/internal/triggerrun"
)

// StatusCmd implements `repose status [PROJECT] [--json]` (07-cli.md §5.7).
func StatusCmd(ctx context.Context, e *Env, projectArg string) error {
	project, err := requireProject(ctx, e, projectArg)
	if err != nil {
		return err
	}
	return statusFor(ctx, e, project)
}

// statusJSON is `repose status --json`: the api's Project, unchanged,
// plus what the machine said about its checkout (I-616). Git is absent
// for a machine that is not running or did not answer.
type statusJSON struct {
	*Project
	Git []gitRow `json:"git,omitempty"`
	// GitError is why git is absent from a running machine (I-634):
	// ssh_timeout or ssh_failed. Absent when the machine answered.
	GitError string `json:"git_error,omitempty"`
	// GitAt is set on a stopped machine's rows: when this laptop read
	// them, before its stop (I-634).
	GitAt *time.Time `json:"git_at,omitempty"`
	// Forwards is what the attached laptops forward, in either
	// direction (I-1106). Absent when none does.
	Forwards []forwardJSON `json:"forwards,omitempty"`
}

// statusFor prints project's status, read now.
func statusFor(ctx context.Context, e *Env, project *Project) error {
	// The machine's answer (listeners, its disk, what runs its
	// terminals and its checkout's git state, I-509, I-567, I-616) is
	// asked beside the api's reads.
	guest := make(chan guestStatus, 1)
	if project.State == "running" && e.tokenOnly() {
		guest <- guestStatus{probeErr: probeNoLogin}
	} else if project.State == "running" {
		have := laptopCommits(e, project)
		go func() { guest <- guestStatusRead(ctx, e.target(project.Slug), project.Slug, have) }()
	} else {
		guest <- guestStatus{}
	}
	left, hasLeft := stoppedRows(e.Dir, project)
	if e.JSON {
		g := <-guest
		liveAgents(project, g.windows, time.Now())
		doc := statusJSON{Project: project, Git: g.git, GitError: g.probeErr, Forwards: statusForwardsJSON(g.forwards, g.procs)}
		if hasLeft {
			doc.Git, doc.GitError, doc.GitAt = left.Rows, left.Error, &left.At
		}
		return e.printJSON(doc)
	}
	bill := make(chan *Billing, 1)
	go func() { b, _ := e.Client.GetBilling(ctx); bill <- b }()
	var route *Route
	if e.Verbose {
		route, _ = e.Client.ProjectRoute(ctx, project.ID)
	}
	hooks := make(chan []WebhookRoute, 1)
	go func() { h, _ := e.Client.ListWebhooks(ctx, project.ID); hooks <- h }()
	// Beside the other reads, so the row costs no round trip of its own.
	trigs := make(chan []Trigger, 1)
	go func() { t, _ := e.Client.ListTriggers(ctx, project.ID); trigs <- t }()
	snaps, _ := e.Client.ListSnapshots(ctx, project.ID)
	events, _ := e.Client.ListEvents(ctx, project.ID, "")
	g := <-guest
	liveAgents(project, g.windows, time.Now())
	noteWaits(project, events)
	mux := g.mux
	if mux == "" {
		mux = multiplexer.Normalize(project.Multiplexer)
	}
	writeStatus(e.Out, statusView{
		p: project, route: route, snaps: snaps, events: events, mux: mux, own: e.ownHostsFor(ctx, []Project{*project}),
		disk: g.disk, procs: g.procs, forwards: g.forwards, git: g.git, probeErr: g.probeErr, probeDetail: g.probeDetail, probeWaited: g.waited, bill: <-bill, now: time.Now(),
		left: left, hasLeft: hasLeft, defaultAgent: e.Cfg.DefaultAgent, hooks: <-hooks,
		triggers: <-trigs,
	})
	return nil
}

// ProjectsCmd implements `repose ls`: a table of every project,
// ignoring cwd, with a header row and, under a project in `error`, why
// (DECISIONS I-153). --json is the api's list, unchanged.
func ProjectsCmd(ctx context.Context, e *Env) error {
	// The plan is read beside the list, for the table only.
	bill := make(chan *Billing, 1)
	if !e.JSON && !e.Quiet {
		go func() { b, _ := e.Client.GetBilling(ctx); bill <- b }()
	}
	projects, err := e.Client.ListProjects(ctx)
	if err != nil {
		return err
	}
	if e.JSON {
		if projects == nil {
			projects = []Project{}
		}
		return writeJSONOut(e.Out, projects)
	}
	if e.Quiet {
		for _, p := range projects {
			_, _ = fmt.Fprintln(e.Out, p.Slug)
		}
		return nil
	}
	if len(projects) == 0 {
		// Whose list was empty: an empty list on the wrong account or
		// server read as a lost project (review 8.5, I-633).
		whose := ""
		if me, err := e.Client.GetMe(ctx); err == nil && me.Handle != "" {
			whose = " for " + me.Handle
		}
		if e.Cfg.APIURL != "" && e.Cfg.APIURL != defaultAPIURL {
			whose += " on " + hostOf(e.Cfg.APIURL)
		}
		// A destroyed project can still come back; "yet" said otherwise
		// (DECISIONS I-615).
		if gone, err := e.Client.ListDestroyed(ctx); err == nil && len(gone) > 0 {
			_, _ = fmt.Fprintf(e.Out, "No projects%s. %s destroyed in the last 30 days can be restored.\n", whose, countDestroyed(gone))
			return nil
		}
		_, _ = fmt.Fprintf(e.Out, "No projects yet%s.\n", whose)
		return nil
	}
	noteWaitsOf(ctx, e.Client, projects)
	writeProjectsTableHere(e.Out, projects, e.hereProjectID(projects), e.ownHostsFor(ctx, projects))
	b := <-bill
	pl := planLine(b)
	if pl != "" {
		_, _ = fmt.Fprintln(e.Out, pl)
	}
	// Under the plan line, which has the figures, a warning says only
	// what happens (I-631).
	for _, l := range planWarningsAfter(b, pl != "") {
		_, _ = fmt.Fprintln(e.Out, l)
	}
	return nil
}

// hereProjectID is the project a command run here with no PROJECT acts
// on, from what `repose ls` already has (no api call): REPOSE_PROJECT,
// then this folder's link, then its git remote, by resolveProject's
// order (I-616). "" for none, and in the home folder (I-601).
func (e *Env) hereProjectID(projects []Project) string {
	byID := map[string]*Project{}
	for i := range projects {
		byID[projects[i].ID] = &projects[i]
	}
	if x := e.resolveArg(""); x != "" {
		x, _, _ = strings.Cut(x, ":")
		for i := range projects {
			if projects[i].ID == x || projects[i].Slug == x || projects[i].Name == x {
				return projects[i].ID
			}
		}
		return ""
	}
	if e.Cwd == "" {
		return ""
	}
	deps := defaultResolveDeps()
	if inHomeFolder(e.Cwd, deps) {
		return ""
	}
	key := dirKey(e.Cwd, deps)
	for _, k := range uniqueStrings(key, e.Cwd) {
		if co, ok := e.Cache.Checkouts[k]; ok && byID[co.ProjectID] != nil {
			return co.ProjectID
		}
	}
	remote := deps.RemoteFor(e.Cwd)
	for _, k := range uniqueStrings(key, e.Cwd) {
		if id, ok := e.Cache.ByDir[k]; ok && byID[id] != nil && sameRemote(byID[id].RemoteURL, remote) {
			return id
		}
	}
	if remote == "" {
		return ""
	}
	if c, ok := e.Cache.ByRemote[remote]; ok && byID[c.ProjectID] != nil && sameRemote(byID[c.ProjectID].RemoteURL, remote) {
		return c.ProjectID
	}
	for i := range projects {
		if sameRemote(projects[i].RemoteURL, remote) {
			return projects[i].ID
		}
	}
	return ""
}

// planLine is the line under `repose ls` with what the plan buys and
// how much of it is in use (I-616): the memory that refuses a start,
// the disk that refuses a create, the egress that adds a charge. Empty
// with no plan, or from an api that does not say.
func planLine(b *Billing) string {
	if b == nil || b.Subscription == nil || b.Usage.MemoryGB <= 0 {
		return ""
	}
	line := fmt.Sprintf("%s: %d of %d GB running", billingPlanName(b), b.Usage.RunningGB, b.Usage.MemoryGB)
	if b.Usage.DiskHeldGB != nil && b.Usage.DiskGB > 0 {
		line += fmt.Sprintf(", %s of %d GB disk", gbFigure(*b.Usage.DiskHeldGB), b.Usage.DiskGB)
	}
	if b.Usage.EgressIncludedGB > 0 {
		line += fmt.Sprintf(", %s of %d GB egress this month", gbFigure(b.Usage.EgressGB), b.Usage.EgressIncludedGB)
	}
	return line
}

// billingPlanName is the plan's name as the api lists it ("Solo"), else its id
// with a capital.
func billingPlanName(b *Billing) string {
	id := b.Subscription.Plan
	for _, p := range b.Plans {
		if p.ID == id && p.Name != "" {
			return p.Name
		}
	}
	if id == "" {
		return "Plan"
	}
	return strings.ToUpper(id[:1]) + id[1:]
}

// gbFigure is a GB figure with at most one decimal, none when whole.
func gbFigure(f float64) string {
	return strconv.FormatFloat(math.Round(f*10)/10, 'f', -1, 64)
}

// planWarnings are the lines `repose ls` and `repose status` print near
// a limit that refuses or stops something or adds a charge (I-585,
// I-616): the disk past the plan, egress past the allowance, a failed
// payment. Each names what happens.
func planWarnings(b *Billing) []string { return planWarningsAfter(b, false) }

// planWarningsAfter is planWarnings, without the figures the plan line
// above already printed when figures is true.
func planWarningsAfter(b *Billing, figures bool) []string {
	var out []string
	if l := diskOverPlanLine(b); l != "" {
		if figures {
			l = "disk past the plan: creating, restoring and growing a disk are refused until your projects hold less"
		}
		out = append(out, l)
	}
	if b == nil || b.Subscription == nil {
		return out
	}
	if inc := b.Usage.EgressIncludedGB; inc > 0 && b.Usage.EgressGB > float64(inc) {
		if figures {
			out = append(out, fmt.Sprintf("egress past the plan: each GB past %d GB adds $0.02, and your machines stop at %d GB", inc, 4*inc))
		} else {
			out = append(out, fmt.Sprintf("egress: %s GB this month, past the plan's %d GB: each GB past it adds $0.02, and your machines stop at %d GB",
				gbFigure(b.Usage.EgressGB), inc, 4*inc))
		}
	}
	if b.Subscription.Status == "past_due" {
		out = append(out, "payment failed: starting a machine is refused, and running machines stop on the third day; update your card at "+billingURL)
	}
	return out
}

// diskOverPlanLine is the line `repose ls` and `repose status` print
// while the projects hold more than the plan's disk (DECISIONS I-585):
// creating, restoring and growing a disk are refused until they
// hold less, which the user would otherwise learn only from a refusal.
// Empty within the plan, with no plan, or from an api that does not say.
func diskOverPlanLine(b *Billing) string {
	if b == nil || b.Subscription == nil || b.Usage.DiskHeldGB == nil || b.Usage.DiskGB <= 0 {
		return ""
	}
	held := *b.Usage.DiskHeldGB
	if held <= float64(b.Usage.DiskGB) {
		return ""
	}
	return fmt.Sprintf("disk: your projects hold %s GB of the plan's %d GB; creating, restoring and growing a disk are refused until they hold less",
		strconv.FormatFloat(held, 'f', -1, 64), b.Usage.DiskGB)
}

func writeProjectsTable(w io.Writer, projects []Project) {
	writeProjectsTableHere(w, projects, "", nil)
}

// ownHostsFor is the account's own hosts by id, read only when a project
// says its host has stopped answering (DECISIONS I-1370): then the line
// under the table can name the machine the user owns and turns back on,
// instead of calling it a server of repose's. nil the rest of the time,
// so the common listing still costs one round trip: the HOST column
// (I-1392) reads the name from the project's own host_name, and uses
// this map only for an api too old to send that field.
func (e *Env) ownHostsFor(ctx context.Context, projects []Project) map[string]Host {
	for i := range projects {
		if projects[i].HostUnreachable {
			return hostsOffline(ctx, e.Client)
		}
	}
	return nil
}

// writeProjectsTableHere is the table with the row of here, the project
// a command run in this folder acts on, marked `*` after its name, as
// `docker context ls` marks the current context (I-616).
func writeProjectsTableHere(w io.Writer, projects []Project, here string, own map[string]Host) {
	now := time.Now()
	// The STATE cell carries `paused` or `frozen` for a machine the api
	// rests (I-826, I-1818); it is not a column of its own, and the UP cell keeps the
	// uptime, which a pause does not change.
	// HOST, where the machine runs (I-1392), is a column only while a
	// machine of the account's own hardware is listed: the host is the
	// Mac on their desk, which they named and can unplug, and the
	// account that owns none has one possible answer and reads the
	// table it always had (I-484).
	// LEFT, a temporary machine's time left (I-347), is a column only
	// while one of them is listed (I-484).
	// DISK, a nearly full disk (I-567), likewise.
	// A machine on a host of the account's own has no size, and its cell
	// is the memory it uses (I-1632); while one is listed the column is
	// MEMORY, and a machine on repose's servers keeps its class there,
	// which is a memory size too. An account with none reads SIZE.
	host, left, disk, used := false, false, false, false
	for i := range projects {
		host = host || ownHostName(&projects[i], own) != ""
		left = left || projects[i].ExpiresAt != nil
		disk = disk || diskFullCell(&projects[i]) != ""
		used = used || unsized(&projects[i])
	}
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	head := "PROJECT\tSIZE\tSTATE\tUP\tAGENTS"
	if used {
		head = "PROJECT\tMEMORY\tSTATE\tUP\tAGENTS"
	}
	if host {
		head += "\tHOST"
	}
	if left {
		head += "\tLEFT"
	}
	if disk {
		head += "\tDISK"
	}
	_, _ = fmt.Fprintln(tw, head)
	for i := range projects {
		p := &projects[i]
		name := p.Slug
		if here != "" && p.ID == here {
			name += " *"
		}
		row := fmt.Sprintf("%s\t%s\t%s\t%s\t%s",
			name, orDash(sizeCell(p)), stateWithFrozen(p), orDash(uptime(p)), orDash(agentState(p)))
		if host {
			row += "\t" + orDash(hostCell(p, own))
		}
		if left {
			row += "\t" + orDash(tempLeft(p, now))
		}
		if disk {
			row += "\t" + orDash(diskFullCell(p))
		}
		_, _ = fmt.Fprintln(tw, row)
	}
	_ = tw.Flush()
	noNames := namesFailedByHost(projects)
	for i := range projects {
		p := &projects[i]
		if r := abuseStopReason(p); r != "" {
			_, _ = fmt.Fprintf(w, "%s: %s\n", p.Slug, r)
		}
		if r := oomStopReason(p); r != "" {
			_, _ = fmt.Fprintf(w, "%s: %s\n", p.Slug, withNext(r, ""))
		}
		if l := diskErrorsLine(p); l != "" {
			_, _ = fmt.Fprintf(w, "%s: %s\n", p.Slug, withNext(l, ""))
		}
		if l := parkedLine(p); l != "" {
			_, _ = fmt.Fprintf(w, "%s: %s\n", p.Slug, l)
		}
		if l := waitingStateLine(p); l != "" {
			_, _ = fmt.Fprintf(w, "%s: %s\n", p.Slug, l)
		}
		if slugs := noNames[p.HostName]; namesFailedNote(p) != "" && slugs != nil {
			// Once a host: it is the host that cannot, and one line for each
			// of its machines says the same thing over and over.
			_, _ = fmt.Fprintf(w, "%s: %s\n", someNames(slugs), namesFailedNote(p))
			delete(noNames, p.HostName)
		}
		if l := sizedDownLine(p); l != "" {
			_, _ = fmt.Fprintf(w, "%s: %s\n", p.Slug, l)
		}
		if l := restingLockedLine(p); l != "" {
			_, _ = fmt.Fprintf(w, "%s: %s\n", p.Slug, l)
		}
		if l := notAnsweringLine(p, now); l != "" {
			_, _ = fmt.Fprintf(w, "%s: %s\n", p.Slug, l)
		}
		if l := idleLine(p, now); l != "" {
			_, _ = fmt.Fprintf(w, "%s: %s\n", p.Slug, l)
		}
		// A host that is not answering is the whole account of the row,
		// in whatever state it left the machine, and it is the line in
		// place of the error reason: nothing can start there yet, so the
		// error line's `repose start` would be a command that fails.
		if off := hostUnreachableLine(p, own, now); off != "" {
			_, _ = fmt.Fprintf(w, "%s: %s.\n", p.Slug, off)
		} else if p.State == "error" {
			reason := projectReason(p)
			if reason == "" {
				reason = "its last operation failed"
			}
			_, _ = fmt.Fprintf(w, "%s: %s\n", p.Slug, withNext(reason, fmt.Sprintf("`repose start %s` restarts it.", p.Slug)))
		}
		if r := bootFallbackReason(p); r != "" {
			_, _ = fmt.Fprintf(w, "%s: %s\n", p.Slug, withNext(r, ""))
		}
	}
}

// pendingBaseLine is the line for a newer base waiting for a restart
// (DECISIONS I-1522): the dashboard's Config tab says it, and `repose
// status` here; "" when none waits. `repose ls` leaves it out: a line per
// machine after every base release buried the table (owner, 2026-12-07).
func pendingBaseLine(p *Project) string {
	if p.PendingBaseVersion == nil || *p.PendingBaseVersion == "" {
		return ""
	}
	verb := "start"
	if p.State == "running" {
		verb = "restart"
	}
	return fmt.Sprintf("base %s is ready; %s uses it at its next %s", *p.PendingBaseVersion, p.Slug, verb)
}

// baseCell is the status row for the base the machine runs and what it
// is, Ubuntu or NixOS (I-1522), since docs and help branch on that.
func baseCell(p *Project) string {
	if p.BaseVersion == "" {
		return ""
	}
	kind := "NixOS"
	if isErofs(p) {
		kind = "Ubuntu"
	}
	return p.BaseVersion + ", " + kind
}

func orDash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

// statusView is what `repose status` prints, read.
type statusView struct {
	p *Project
	// own is the account's own hosts by id, read only when the machine's
	// host has stopped answering (I-1370).
	own    map[string]Host
	route  *Route // only under -v: the host and the machine's address
	snaps  []Snapshot
	events []Event
	mux    string
	disk   guestDisk
	procs  []listeningProc
	// forwards is the machine's forward registry, which marks the
	// listening ports a laptop can open and fills the `laptop` row
	// (I-1106).
	forwards []forwardRow
	git      []gitRow
	// probeErr and probeDetail say why git is empty on a running
	// machine (I-634).
	probeErr, probeDetail string
	probeWaited           time.Duration
	// left is a stopped machine's rows from this laptop's stop of it.
	left    stopLeft
	hasLeft bool
	// defaultAgent is config.toml's default_agent, which the setup line
	// compares the project's agent with.
	defaultAgent string
	bill         *Billing
	// hooks are the project's webhook routes (DECISIONS I-1110); the
	// row shows only the ones a provider has used, so a project with
	// routes nobody has called yet adds no line.
	hooks []WebhookRoute
	// triggers are the project's triggers (DECISIONS I-1248); the row
	// shows each one's last run and the next fire, and a project with
	// none adds no line, which is the webhooks row's own rule.
	triggers []Trigger
	now      time.Time
}

func writeStatusLines(w io.Writer, p *Project, route *Route, snaps []Snapshot, events []Event) {
	writeStatusLinesMux(w, p, route, snaps, events, multiplexer.Normalize(p.Multiplexer), guestDisk{})
}

// writeStatusLinesMux is writeStatusLines with what the guest said: the
// multiplexer that runs now, so herdr is named after the size and the
// attached row has no tmux clients, since herdr's arrive over SSH
// (I-509); and its root filesystem, which the disk figure is (I-567).
func writeStatusLinesMux(w io.Writer, p *Project, route *Route, snaps []Snapshot, events []Event, mux string, gd guestDisk) {
	writeStatus(w, statusView{p: p, route: route, snaps: snaps, events: events, mux: mux, disk: gd, now: time.Now()})
}

// statusRow prints one labelled row of `repose status`, in the
// `fly status` style (I-616): the label in a column, then the value.
func statusRow(w io.Writer, label, value string) {
	_, _ = fmt.Fprintf(w, "  %-10s %s\n", label, value)
}

// statusIndent lines a continuation up under a row's value.
const statusIndent = "             "

// writeStatus prints `repose status`: a header with the name, state,
// size and a multiplexer other than tmux; one line for each thing that
// needs the reader (a stop by the platform, an unused machine, a
// temporary one's end, an error, a disk near full, a plan limit); then
// labelled rows. A host of repose's and the machine's address are
// platform internals nobody acts on, so they print only under -v
// (I-616, which amends I-192); --json has them as host_id and guest_ip.
// A host of the account's own is the opposite of an internal -- the Mac
// they bought, named and unplug -- so it gets a `host` row of its own
// (I-1392, which amends I-616 after I-1366 ended its premise).
func writeStatus(w io.Writer, v statusView) {
	p := v.p
	gd := v.disk
	if gd.Size <= 0 {
		gd = apiDisk(p)
	}
	_, _ = fmt.Fprintln(w, statusFirstLineMux(p, v.mux))
	if r := abuseStopReason(p); r != "" {
		// DECISIONS I-239: the platform stopped it, and says why.
		_, _ = fmt.Fprintf(w, "  %s\n", r)
	}
	if r := oomStopReason(p); r != "" {
		// DECISIONS I-1632: its host ran out of memory; I-1992: its
		// host's disk was nearly full.
		_, _ = fmt.Fprintf(w, "  %s\n", withNext(r, ""))
	}
	if l := diskErrorsLine(p); l != "" {
		// DECISIONS I-1992: it ran while its host's disk was full.
		_, _ = fmt.Fprintf(w, "  %s\n", withNext(l, ""))
	}
	if l := idleLine(p, v.now); l != "" {
		// DECISIONS I-262, I-617: nobody on it for a day.
		_, _ = fmt.Fprintf(w, "  %s\n", l)
	}
	if t := tempWhen(p, v.now); t != "" {
		// DECISIONS I-347: a temporary machine, and how long it has.
		_, _ = fmt.Fprintf(w, "  temporary: %s\n", t)
	}
	if l := setupLine(p, v.defaultAgent); l != "" {
		_, _ = fmt.Fprintf(w, "  %s\n", l)
	}
	if l := pendingBaseLine(p); l != "" {
		_, _ = fmt.Fprintf(w, "  %s\n", l)
	}
	// The host, not the machine (DECISIONS I-1370): said here as `repose
	// ls` says it, and in place of the error reason, whose `repose start`
	// cannot work while the host is quiet.
	if off := hostUnreachableLine(p, v.own, v.now); off != "" {
		_, _ = fmt.Fprintf(w, "  %s\n", off)
	} else if p.State == "error" {
		reason := projectReason(p)
		if reason == "" {
			reason = "its last operation failed"
		}
		_, _ = fmt.Fprintf(w, "  error: %s\n", withNext(reason, fmt.Sprintf("`repose start %s` restarts it.", p.Slug)))
	}
	if r := bootFallbackReason(p); r != "" {
		// DECISIONS I-590: running, on its previous system.
		_, _ = fmt.Fprintf(w, "  %s\n", withNext(r, ""))
	}
	running := p.State == "running"
	if l := waitingStateLine(p); l != "" {
		_, _ = fmt.Fprintf(w, "  %s\n", l)
	}
	if l := namesFailedNote(p); l != "" {
		_, _ = fmt.Fprintf(w, "  %s\n", l)
	}
	if l := sizedDownLine(p); l != "" {
		_, _ = fmt.Fprintf(w, "  %s\n", l)
	}
	if l := restingLockedLine(p); l != "" {
		_, _ = fmt.Fprintf(w, "  %s\n", l)
	}
	if l := notFrozenLine(p); l != "" {
		_, _ = fmt.Fprintf(w, "  %s\n", l)
	}
	if l := parkedLine(p); l != "" {
		_, _ = fmt.Fprintf(w, "  %s\n", l)
	} else if l := notAnsweringLine(p, v.now); l != "" {
		// Silent for about three minutes (I-1652): said as `repose ls`
		// says it, in place of the shorter silence's line.
		_, _ = fmt.Fprintf(w, "  %s\n", l)
	} else if running && guestdDead(p) {
		_, _ = fmt.Fprintf(w, "  repose's service on the machine is not answering, so the agents and sessions below are old; `repose start %s` restarts it\n", p.Slug)
	}
	if l := diskFullLine(p, gd); l != "" {
		_, _ = fmt.Fprintf(w, "  %s\n", l)
	}
	for _, l := range planWarnings(v.bill) {
		_, _ = fmt.Fprintf(w, "  %s\n", l)
	}
	if a := agentList(p); a != "" {
		statusRow(w, "agents", a)
	}
	if v.hasLeft {
		writeStoppedRows(w, v.left, v.now)
	} else {
		writeGitRowsOr(w, v.git, v.now, v.probeErr, v.probeDetail, v.probeWaited)
	}
	if running && p.Signals != nil {
		statusRow(w, "attached", attachedCell(p.Signals, v.mux))
		docker := p.Signals.Docker
		if p.Signals.DockerContainers > docker {
			docker = p.Signals.DockerContainers
		}
		if docker > 0 {
			statusRow(w, "docker", count(docker, "container"))
		}
	}
	writeListening(w, v.procs)
	if cell := laptopPortsCell(v.forwards); cell != "" {
		statusRow(w, "laptop", cell)
	}
	if b := baseCell(p); b != "" {
		statusRow(w, "base", b)
	}
	statusRow(w, "disk", statusDisk(p, gd)+", "+snapshotCell(p, v.snaps))
	if last := newestEvent(v.events); last != nil {
		agent := last.Agent
		if agent != "" {
			agent += " "
		}
		verb, summary := eventCells(*last)
		statusRow(w, "last event", fmt.Sprintf("%s, %s%s %q", humanAge(last.TS), agent, verb, summary))
	}
	if line := webhookStatusLine(v.hooks); line != "" {
		statusRow(w, "webhooks", line)
	}
	if line := triggerStatusLine(v.triggers); line != "" {
		statusRow(w, "triggers", line)
	}
	if v.route != nil {
		host := v.route.HostName
		if host == "" {
			host = v.route.HostID // an api without host_name
		}
		statusRow(w, "host", fmt.Sprintf("%s, ip %s", orDash(host), orDash(v.route.GuestIP)))
	} else if name := ownHostName(p, v.own); name != "" {
		// The machine is on the account's own hardware (I-1392): the
		// host is theirs to name and to unplug, so it is a row of its
		// own and not an internal behind `-v`. The address stays under
		// `-v`, where the row above says both.
		statusRow(w, "host", name)
	}
	if p.GPU {
		statusRow(w, "gpu", "on")
	}
}

// attachedCell is who is on the machine: its SSH sessions (an attach, an
// editor, a `repose exec`) and, on tmux, the clients attached to the
// session; "nobody" when there are none.
func attachedCell(s *Signals, mux string) string {
	tmux := 0
	if mux != multiplexer.Herdr {
		tmux = s.TmuxClients
	}
	if s.SSHSessions == 0 && tmux == 0 {
		return "nobody"
	}
	cell := count(s.SSHSessions, "SSH session")
	if tmux > 0 {
		cell += ", " + count(tmux, "tmux client")
	}
	return cell
}

// count is "1 commit", "3 commits".
func count(n int, noun string) string {
	return fmt.Sprintf("%d %s", n, plural(n, noun, noun+"s"))
}

// snapshotCell is the newest snapshot's age, from the list or else the
// project's last_snapshot_at. A project restored under another name has
// none of its own until its first stop or night: "no snapshot yet" says
// that, where "none" read as if it had come from nowhere.
func snapshotCell(p *Project, snaps []Snapshot) string {
	if s := newestSnapshot(snaps); s != nil {
		return "snapshot " + humanAge(s.CreatedAt)
	}
	if p.LastSnapshotAt != nil {
		return "snapshot " + humanAge(*p.LastSnapshotAt)
	}
	return "no snapshot yet"
}

// statusDisk is the disk figure: the guest's root filesystem, used over
// its size, from the guest's own answer or else the api's newest sample;
// with neither, the volume's size alone. The api's disk_used_bytes is not
// shown: it counts the volume's allocated blocks, which a deleted file
// keeps until the guest's daily fstrim (I-567, I-585).
//
// With the volume's size known it follows in parentheses, as `resize`
// prints it: "1.0 GB of 78.0 GB (80G disk)". The filesystem keeps part
// of the volume for itself, so `resize 80G` then a status of 78.0 GB
// read as two answers (review 5.7, I-633).
func statusDisk(p *Project, gd guestDisk) string {
	if gd.Size > 0 {
		s := fmt.Sprintf("%s of %s", humanBytes(gd.Used), humanBytes(gd.Size))
		if p.VolumeBytes > 0 {
			s += fmt.Sprintf(" (%s disk)", diskSize(p.VolumeBytes))
		}
		return s
	}
	if p.VolumeBytes > 0 {
		return humanBytes(p.VolumeBytes)
	}
	return "-"
}

// DiskFullPercent is where status calls the disk nearly full: guestd's
// disk_high threshold (I-11), the point past which a build or an agent's
// next write can fail.
const DiskFullPercent = 90

// maxDiskGB is the largest disk a resize gives: the api's and hostd's
// 2 TB (machine.md "Memory and disk"). It was the dashboard menu's 320,
// a second figure for one limit (review 2026-12-06, I-2040).
const maxDiskGB = 2048

// diskFullLine is the line under the host line when the guest's disk is
// nearly full, with the resize that grows it: a full disk fails writes,
// which is a loss the user cannot undo (I-567, I-484).
func diskFullLine(p *Project, gd guestDisk) string {
	pct := gd.Percent()
	if gd.Size <= 0 || pct < DiskFullPercent {
		return ""
	}
	line := fmt.Sprintf("disk %d percent full", pct)
	gb := p.VolumeBytes >> 30
	if gb <= 0 || gb >= maxDiskGB {
		return line
	}
	return fmt.Sprintf("%s; `repose resize %s %dG` grows it", line, p.Slug, min(2*gb, maxDiskGB))
}

// apiDisk is the guest's root filesystem as the api's newest sample has
// it (I-567): what status shows when the guest did not answer over SSH,
// and what `repose ls` reads. Zero Size when the api did not say.
func apiDisk(p *Project) guestDisk {
	if p.RootSizeBytes <= 0 || p.RootUsedBytes < 0 || p.RootUsedBytes > p.RootSizeBytes {
		return guestDisk{}
	}
	return guestDisk{Used: p.RootUsedBytes, Size: p.RootSizeBytes}
}

// diskFullCell is `repose ls`'s DISK column: "93% full" at DiskFullPercent
// or more, else empty. The column is there only while a listed project
// has one, as LEFT is (I-567, I-484).
func diskFullCell(p *Project) string {
	if d := apiDisk(p); d.Size > 0 && d.Percent() >= DiskFullPercent {
		return fmt.Sprintf("%d%% full", d.Percent())
	}
	return ""
}

// statusFirstLineMux is the header: the name, the state with its uptime,
// `paused` or `frozen` while the machine rests (I-826, I-1818), the size, and herdr when it
// runs the terminals (tmux is not named). The
// running hours it ended with since I-289 cost nothing on a plan, so they
// are gone (I-616); the agents have their own row.
func statusFirstLineMux(p *Project, mux string) string {
	state := p.State
	if up := uptime(p); up != "" {
		state += " " + up
	}
	// The rest's tier is its own word after the uptime, which a rest
	// does not change, so neither reads as the other's figure (I-826,
	// I-1818).
	if w := restWord(p); w != "" {
		state += "  " + w
	}
	if parked(p) {
		state += "  " + parkedWord
	}
	if notAnswering(p) {
		state += "  " + notAnsweringWord
	}
	// A machine on a host of the account's own has no size: the header
	// says what it uses while it runs, and nothing when it does not
	// (I-1632).
	line := p.Slug + "  " + state
	if c := sizeCell(p); c != "" {
		line += "  " + c
	}
	if mux == multiplexer.Herdr {
		line += "  herdr"
	}
	return line
}

// uptime is only meaningful while running: v0.1.4 printed "47h30m" for a
// project that had been in `error` for two days.
//
// Past two days it rolls to days, as the unused stretch does (idleFor):
// a machine left running for a week read "172h14m", and the minutes of
// the fourth hour of the seventh day are not what the column is for.
func uptime(p *Project) string {
	if p.State != "running" || p.StartedAt == nil {
		return ""
	}
	return upFor(time.Since(*p.StartedAt))
}

// upFor is the UP cell: minutes under an hour, hours and minutes up to
// two days, then whole days.
func upFor(d time.Duration) string {
	if d >= 48*time.Hour {
		return fmt.Sprintf("%dd", int(d/(24*time.Hour)))
	}
	return humanDuration(d)
}

// agentStateWords are guestd's agent states as text prints them
// (I-617); --json keeps the api's snake_case. `unknown` (an agent quiet
// for less than the idle time, or a window that just closed) tells the
// reader nothing, so it is not named. `running` is an agent with no turn
// hooks whose process is alive (I-694).
var agentStateWords = map[string]string{"needs_input": "needs input", "working": "working", "running": "running", "idle": "idle"}

// agentStateOrder puts the agent that needs you first.
var agentStateOrder = []string{"needs_input", "working", "running", "idle"}

func agentWord(state string) string {
	if w, ok := agentStateWords[state]; ok {
		return w
	}
	if state == "unknown" {
		return ""
	}
	return strings.ReplaceAll(state, "_", " ")
}

// splitTriggerWindows divides the machine's agents into the user's own
// and the triggers' runs, which are the windows named `t-...`: the
// prefix is reserved for them (guest-conventions.md "Triggers").
func splitTriggerWindows(all []AgentSignal) (mine, triggers []AgentSignal) {
	for _, a := range all {
		if strings.HasPrefix(a.Window, triggerrun.WindowPrefix) {
			triggers = append(triggers, a)
			continue
		}
		mine = append(mine, a)
	}
	return mine, triggers
}

// triggerWord is the AGENTS cell for a machine whose only agents are
// triggers' runs, and triggerTail what it adds beside the user's own.
func triggerWord(triggers []AgentSignal) string {
	switch len(triggers) {
	case 0:
		return ""
	case 1:
		return "1 trigger run"
	default:
		return fmt.Sprintf("%d trigger runs", len(triggers))
	}
}

func triggerTail(triggers []AgentSignal) string {
	if w := triggerWord(triggers); w != "" {
		return ", " + w
	}
	return ""
}

// agentState is the AGENTS column: the one agent with its state, or, for
// several, how many are in each state, needs input first. It showed the
// first agent alone, so a machine with five read `claude: working`
// (I-567).
func agentState(p *Project) string {
	if p.Signals == nil || p.State != "running" || len(p.Signals.Agents) == 0 {
		return ""
	}
	now := time.Now()
	// A trigger's window is an agent window, but it is not the user's:
	// a machine nobody is attached to must not read as `claude: working`
	// because a 03:00 sweep is running (DECISIONS I-1256). They are
	// counted on their own, after the user's.
	agents, triggers := splitTriggerWindows(p.Signals.Agents)
	if len(agents) == 0 {
		return triggerWord(triggers)
	}
	if len(agents) == 1 {
		if w := agentWord(agents[0].State); w != "" {
			return fmt.Sprintf("%s: %s%s%s%s", agents[0].Agent, w, staleMark(p, now), waitAge(p, agents[0], now), triggerTail(triggers))
		}
		return agents[0].Agent + triggerTail(triggers)
	}
	// The longest wait is the one to act on (I-634).
	var longest string
	var longestD time.Duration
	for _, a := range agents {
		if a.State != "needs_input" {
			continue
		}
		if t, ok := p.waitedSince[agentKey(a)]; ok && now.Sub(t) > longestD {
			longestD, longest = now.Sub(t), waitAge(p, a, now)
		}
	}
	counts := map[string]int{}
	order := append([]string{}, agentStateOrder...)
	for _, a := range agents {
		if agentWord(a.State) == "" {
			continue
		}
		if _, ok := counts[a.State]; !ok && !slices.Contains(order, a.State) {
			order = append(order, a.State)
		}
		counts[a.State]++
	}
	var parts []string
	for _, st := range order {
		if counts[st] > 0 {
			part := fmt.Sprintf("%d %s", counts[st], agentWord(st))
			if st == "needs_input" && longest != "" {
				part += " (" + strings.TrimSpace(longest) + ")"
			}
			parts = append(parts, part)
		}
	}
	if len(parts) == 0 {
		return fmt.Sprintf("%d agents", len(agents))
	}
	return fmt.Sprintf("%d agents: %s%s", len(agents), strings.Join(parts, ", "), staleMark(p, now))
}

// agentKey is how an agent's window is matched to its events: the
// window's name, else the agent's.
func agentKey(a AgentSignal) string {
	if a.Window != "" {
		return a.Window
	}
	return a.Agent
}

// waitAge is " 4h" after an agent that needs input, for how long it has
// waited: since the event that started its wait (I-634). "" when no
// event says.
func waitAge(p *Project, a AgentSignal, now time.Time) string {
	if a.State != "needs_input" {
		return ""
	}
	t, ok := p.waitedSince[agentKey(a)]
	if !ok {
		return ""
	}
	if d := now.Sub(t); d >= time.Minute {
		return " " + compactAge(d)
	}
	return " now"
}

// staleMark is "?" after agent states read from a sample older than
// signalFresh, as ps marks them (I-634): the agent may have moved on.
// A resting machine's processes cannot move on, so its states are never
// marked, however old the sample (I-826).
func staleMark(p *Project, now time.Time) string {
	if resting(p) || p.agentsLive {
		return ""
	}
	if p.Signals != nil && p.Signals.SampledAt != nil && now.Sub(*p.Signals.SampledAt) >= signalFresh {
		return "?"
	}
	return ""
}

// noteWaits reads, from a project's events, when each agent that needs
// input began to wait: the newest event of its window, when that event
// is the question (I-634). Anything after it (done, an error) means the
// event that started this wait is not in the list.
func noteWaits(p *Project, events []Event) {
	if p.Signals == nil {
		return
	}
	newest := map[string]Event{}
	for _, ev := range events {
		k := ev.Window
		if k == "" {
			k = ev.Agent
		}
		if k == "" {
			continue
		}
		if cur, ok := newest[k]; !ok || ev.TS.After(cur.TS) {
			newest[k] = ev
		}
	}
	for _, a := range p.Signals.Agents {
		if a.State != "needs_input" {
			continue
		}
		ev, ok := newest[agentKey(a)]
		if !ok || (ev.Kind != "needs_input" && ev.Kind != "agent_question") {
			continue
		}
		if p.waitedSince == nil {
			p.waitedSince = map[string]time.Time{}
		}
		p.waitedSince[agentKey(a)] = ev.TS
	}
}

// needsAnswer reports whether an agent on p waits for an answer.
func needsAnswer(p *Project) bool {
	if p.Signals == nil || p.State != "running" {
		return false
	}
	for _, a := range p.Signals.Agents {
		if a.State == "needs_input" {
			return true
		}
	}
	return false
}

// noteWaitsOf reads the events of each project with an agent that needs
// input, at once, for ls (I-634). A failed read leaves that project's
// ages out.
func noteWaitsOf(ctx context.Context, c *Client, projects []Project) {
	var wg sync.WaitGroup
	for i := range projects {
		p := &projects[i]
		if !needsAnswer(p) {
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			if evs, err := c.ListEvents(ctx, p.ID, ""); err == nil {
				noteWaits(p, evs)
			}
		}()
	}
	wg.Wait()
}

// agentList is status's agents row: each agent by its window's name
// (claude-2 when two run), with its state, the ones that need you first
// (I-616): `claude-2 needs input, claude working, codex idle`.
func agentList(p *Project) string {
	if p.Signals == nil || p.State != "running" || len(p.Signals.Agents) == 0 {
		return ""
	}
	rank := func(st string) int {
		if i := slices.Index(agentStateOrder, st); i >= 0 {
			return i
		}
		return len(agentStateOrder)
	}
	agents := slices.Clone(p.Signals.Agents)
	sort.SliceStable(agents, func(i, j int) bool { return rank(agents[i].State) < rank(agents[j].State) })
	now := time.Now()
	parts := make([]string, 0, len(agents))
	for _, a := range agents {
		name := a.Window
		if name == "" {
			name = a.Agent
		}
		if a.noTerminal() {
			name += " (" + noTerminalWords + ")"
		}
		if w := agentWord(a.State); w != "" {
			name += " " + w + staleMark(p, now) + waitAge(p, a, now)
		}
		parts = append(parts, name)
	}
	return strings.Join(parts, ", ")
}

func humanDuration(d time.Duration) string {
	d = d.Round(time.Minute)
	if d >= 48*time.Hour {
		// "400h19m" read as hours where a reader counts days (review
		// 2026-12-06, I-2040): past two days, whole days, as
		// compactAge says them.
		return fmt.Sprintf("%dd", int(d/(24*time.Hour)))
	}
	h := d / time.Hour
	m := (d % time.Hour) / time.Minute
	if h > 0 {
		return fmt.Sprintf("%dh%02dm", h, m)
	}
	return fmt.Sprintf("%dm", m)
}

func humanAge(t time.Time) string {
	d := time.Since(t).Round(time.Minute)
	if d < time.Minute {
		return "just now"
	}
	return humanDuration(d) + " ago"
}

// newestEvent and snapshotCell pick by time, not position: the api lists
// newest first and the fake oldest first, and status took the last
// element, which showed a running project's first event
// (guest_state_changed "creating") as its last (I-192).
func newestEvent(events []Event) *Event {
	var best *Event
	for i := range events {
		if best == nil || events[i].TS.After(best.TS) {
			best = &events[i]
		}
	}
	return best
}

// statusWatchEvery is how often `repose status --watch` reads again.
var statusWatchEvery = 5 * time.Second

// StatusWatch is `repose status --watch` (I-616): on a terminal it
// redraws the screen in place; elsewhere it prints the status again only
// when it changed. An api that cannot be reached, or answers 5xx or 429,
// does not end the watch: the last status stays, with a line saying the
// read failed. Any other error (no such project, logged out) ends it.
func StatusWatch(ctx context.Context, e *Env, projectArg string, tty bool) error {
	out := e.Out
	var last, lastErr string
	for {
		var b strings.Builder
		e2 := *e
		e2.Out = &b
		err := StatusCmd(ctx, &e2, projectArg)
		switch {
		case ctx.Err() != nil:
			return nil
		case err != nil && !transientErr(err):
			return err
		case err != nil:
			msg := fmt.Sprintf("Could not read the status at %s: %s", time.Now().Format("15:04:05"), briefErr(err))
			if tty {
				_, _ = fmt.Fprint(out, "\x1b[H\x1b[2J"+last+msg+"\n")
			} else if msg != lastErr {
				_, _ = fmt.Fprintln(e.ErrOut, msg)
			}
			lastErr = msg
		case tty:
			last = b.String()
			_, _ = fmt.Fprint(out, "\x1b[H\x1b[2J"+last)
		case b.String() != last:
			if last != "" && !e.JSON {
				_, _ = fmt.Fprintln(out)
			}
			last = b.String()
			_, _ = fmt.Fprint(out, last)
		}
		if err == nil {
			lastErr = ""
		}
		if sleepOrDone(ctx, statusWatchEvery) != nil {
			return nil
		}
	}
}

// transientErr is an error a later read can clear: the api not reached,
// a 5xx, a 429.
func transientErr(err error) bool {
	var u *unreachableError
	if errors.As(err, &u) {
		return true
	}
	var a *APIError
	return errors.As(err, &a) && (a.Status >= 500 || a.Status == 429)
}

// projectStates are the states `--wait` takes: the api's state enum
// (docs/interfaces/README.md).
var projectStates = []string{"creating", "building", "starting", "running", "stopping", "stopped", "restoring", "destroying", "destroyed", "error"}

// statusWaitEvery is how often `repose status --wait` reads the state.
var statusWaitEvery = 2 * time.Second

// StatusWait is `repose status --wait STATE` (I-616): it reads the
// project until it is in STATE and then prints its status (exit 0), for
// a script that started something elsewhere (the dashboard) and
// needs it there. A project that lands in error, or is destroyed, while
// another state is awaited exits 1 at once, as does the timeout.
func StatusWait(ctx context.Context, e *Env, projectArg, want string, timeout time.Duration) error {
	if !slices.Contains(projectStates, want) {
		return exitf(ExitUsage, "--wait takes a state: %s.", strings.Join(projectStates, ", "))
	}
	p, err := requireProject(ctx, e, projectArg)
	if err != nil {
		return err
	}
	deadline := time.Now().Add(timeout)
	for {
		if p.State == want {
			return statusFor(ctx, e, p)
		}
		if p.State == "error" || p.State == "destroyed" {
			msg := fmt.Sprintf("%s is %s, not %s", p.Slug, p.State, want)
			if r := projectReason(p); r != "" && p.State == "error" {
				msg += ": " + r
			}
			return exitf(ExitGeneric, "%s.", strings.TrimSuffix(msg, "."))
		}
		if !time.Now().Before(deadline) {
			return exitf(ExitGeneric, "%s is still %s after %s, not %s.", p.Slug, p.State, shortDuration(timeout), want)
		}
		if sleepOrDone(ctx, statusWaitEvery) != nil {
			return exitf(ExitInterrupted, "Interrupted.")
		}
		next, err := e.Client.GetProject(ctx, p.ID)
		switch {
		case isNotFound(err) && want != "destroyed":
			return exitf(ExitGeneric, "%s is destroyed, not %s.", p.Slug, want)
		case isNotFound(err):
			_, _ = fmt.Fprintf(e.Out, "%s is destroyed.\n", p.Slug)
			return nil
		case err != nil && !transientErr(err):
			return err
		case err == nil:
			p = next
		}
	}
}

// shortDuration is d without its zero parts: 10m, 1h, 1h30m, 45s.
func shortDuration(d time.Duration) string {
	s := d.String()
	if strings.HasSuffix(s, "m0s") {
		s = strings.TrimSuffix(s, "0s")
	}
	if strings.HasSuffix(s, "h0m") {
		s = strings.TrimSuffix(s, "0m")
	}
	return s
}
