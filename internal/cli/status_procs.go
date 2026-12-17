//go:build !desktopd

package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/heracraft/repose/internal/multiplexer"
)

// The listening processes `repose status PROJECT` shows for a running
// guest (DECISIONS I-200, I-207): which dev servers are still up, for how
// long and at what memory, so a stale one can be found and stopped by
// hand. Nothing is ever stopped for the user.
//
// They are read from the guest over the user's own SSH at the moment
// status runs (ss and ps, stock tools), never sampled or stored by the
// platform: the privacy policy promises the platform records process names,
// CPU, memory and network bytes, and nothing else. Only names, ports, ages
// and memory come back, never a command line. The api's lines print first
// and stand alone; a guest that does not answer within a few seconds (no
// certificate yet, a network problem) just shows no list.

// statusProcsTimeout bounds the SSH status makes.
const statusProcsTimeout = 4 * time.Second

// listeningProc is one line of the list.
type listeningProc struct {
	Comm   string
	Port   int
	Age    time.Duration
	RSS    int64 // bytes
	HasPID bool
	// Laptop is the laptop port an attached CLI forwards this one to, 0
	// when none does (I-1106).
	Laptop int
}

// statusProcsScript also says how full the root filesystem is, after
// "#df", what runs the machine's terminals now, after "#mux", and what
// the attached laptops forward, after "#fwd": the machine's forward
// registry, which says which listening ports are on a laptop and which
// ports a laptop lends the machine (I-1106).
var statusProcsScript = `ss -Hltnp 2>/dev/null; echo '#ps'; ps -o pid=,etimes=,rss=,comm= -u "$(id -u)"; echo '#df'; stat -f -c '%b %a %S' /; echo '` + forwardRegistryMark + `'; ` + forwardRegistryScript() + `; echo '#mux'; ` + muxProbeScript + ` && echo herdr`

// guestDisk is the guest's root filesystem as statfs sees it: what the
// guest's writes run out of. The api's disk_used_bytes is the host
// volume's allocated blocks, which only the guest's fstrim gives back
// (daily, and at every stop since I-585), so it can read fuller than a
// disk with room (kanali, 2026-10-07: 39.5 of 40 GB
// allocated, 33 GB used). The api's root_used_bytes and root_size_bytes
// are the same figure from the newest sample (apiDisk). Zero Size means
// the guest did not say.
type guestDisk struct {
	Used, Size int64
}

// Percent is used over size as guestd's disk_high counts it (blocks less
// those available to dev, so root's reserve counts as used).
func (d guestDisk) Percent() int {
	if d.Size <= 0 {
		return 0
	}
	return int(d.Used * 100 / d.Size)
}

// parseStatusDisk reads the "#df" section: "BLOCKS AVAIL BSIZE".
func parseStatusDisk(out string) guestDisk {
	_, rest, ok := strings.Cut(out, "#df")
	if !ok {
		return guestDisk{}
	}
	rest, _, _ = strings.Cut(rest, forwardRegistryMark)
	f := strings.Fields(rest)
	if len(f) < 3 {
		return guestDisk{}
	}
	blocks, err1 := strconv.ParseInt(f[0], 10, 64)
	avail, err2 := strconv.ParseInt(f[1], 10, 64)
	bsize, err3 := strconv.ParseInt(f[2], 10, 64)
	if err1 != nil || err2 != nil || err3 != nil || blocks <= 0 || bsize <= 0 || avail < 0 || avail > blocks {
		return guestDisk{}
	}
	return guestDisk{Used: (blocks - avail) * bsize, Size: blocks * bsize}
}

var ssUsers = regexp.MustCompile(`users:\(\("((?:[^"\\]|\\.)*)",pid=(\d+)`)

// parseStatusProcs joins ss's listeners (the forwardable ones, as
// auto-forward sees them) with ps's age and memory by pid.
func parseStatusProcs(out string) []listeningProc {
	out, _, _ = strings.Cut(out, "#mux")
	out, _, _ = strings.Cut(out, forwardRegistryMark)
	out, _, _ = strings.Cut(out, "#df")
	ssPart, psPart, _ := strings.Cut(out, "#ps")
	type psRow struct {
		age time.Duration
		rss int64
	}
	ps := map[int]psRow{}
	for _, l := range strings.Split(psPart, "\n") {
		f := strings.Fields(l)
		if len(f) < 4 {
			continue
		}
		pid, err1 := strconv.Atoi(f[0])
		et, err2 := strconv.ParseInt(f[1], 10, 64)
		rss, err3 := strconv.ParseInt(f[2], 10, 64)
		if err1 != nil || err2 != nil || err3 != nil {
			continue
		}
		ps[pid] = psRow{time.Duration(et) * time.Second, rss * 1024}
	}
	listeners := parseListeners(ssPart)
	var procs []listeningProc
	for _, line := range strings.Split(ssPart, "\n") {
		f := strings.Fields(line)
		if len(f) < 4 {
			continue
		}
		i := strings.LastIndex(f[3], ":")
		if i < 0 {
			continue
		}
		port, err := strconv.Atoi(f[3][i+1:])
		if err != nil {
			continue
		}
		if _, ok := listeners[port]; !ok {
			continue
		}
		delete(listeners, port) // one line per port (a server's v4 and v6 sockets)
		p := listeningProc{Port: port}
		if m := ssUsers.FindStringSubmatch(line); m != nil {
			p.Comm = m[1]
			if pid, err := strconv.Atoi(m[2]); err == nil {
				if row, ok := ps[pid]; ok {
					p.Age, p.RSS, p.HasPID = row.age, row.rss, true
				}
			}
		}
		procs = append(procs, p)
	}
	sort.Slice(procs, func(i, j int) bool { return procs[i].Port < procs[j].Port })
	return procs
}

// parseStatusForwards reads the "#fwd" section: what the attached
// laptops forward, in either direction (I-1106).
func parseStatusForwards(out string) []forwardRow {
	_, sec, ok := strings.Cut(out, forwardRegistryMark)
	if !ok {
		return nil
	}
	sec, _, _ = strings.Cut(sec, "#mux")
	return parseForwardRows(sec)
}

// markForwarded marks each listening port an attached laptop forwards
// and takes the reverse listeners out of the list: the `laptop` row
// says what they are, and `sshd-session :5037 up 2h` under `listening`
// says nothing anyone acts on (I-1106).
func markForwarded(procs []listeningProc, rows []forwardRow) []listeningProc {
	toLaptop := map[int]int{}
	fromLaptop := map[int]bool{}
	for _, r := range rows {
		if r.In {
			fromLaptop[r.Machine] = true
			continue
		}
		toLaptop[r.Machine] = r.Laptop
	}
	var keep []listeningProc
	for _, p := range procs {
		if fromLaptop[p.Port] {
			continue
		}
		p.Laptop = toLaptop[p.Port]
		keep = append(keep, p)
	}
	return keep
}

// laptopPortsCell is the `laptop` row: the laptop ports lent to the
// machine, with the laptop's process name when its own tools said.
// Empty when no laptop lends one.
func laptopPortsCell(rows []forwardRow) string {
	var cells []string
	for _, r := range rows {
		if !r.In {
			continue
		}
		c := fmt.Sprintf(":%d", r.Machine)
		if r.Process != "" {
			c += " " + r.Process
		}
		cells = append(cells, c)
	}
	return strings.Join(cells, ", ")
}

// forwardJSON is one entry of `repose status --json`'s forwards
// (I-1106): a port the attached laptops forward, and which way.
type forwardJSON struct {
	// Port is the port on the machine, LaptopPort the port on the
	// laptop holding the forward.
	Port       int `json:"port"`
	LaptopPort int `json:"laptop_port"`
	// Direction is "to_laptop" for a machine port the laptop can open,
	// "from_laptop" for a laptop port lent to the machine.
	Direction string `json:"direction"`
	// Process is the program holding the port: the machine's for
	// to_laptop, the laptop's for from_laptop. Absent when unknown.
	Process string `json:"process,omitempty"`
}

// statusForwardsJSON is the forwards as --json carries them, with the
// machine's process name joined in for the ones going to a laptop.
func statusForwardsJSON(rows []forwardRow, procs []listeningProc) []forwardJSON {
	comm := map[int]string{}
	for _, p := range procs {
		comm[p.Port] = p.Comm
	}
	out := make([]forwardJSON, 0, len(rows))
	for _, r := range rows {
		f := forwardJSON{Port: r.Machine, LaptopPort: r.Laptop, Direction: "to_laptop", Process: comm[r.Machine]}
		if r.In {
			f.Direction, f.Process = "from_laptop", r.Process
		}
		out = append(out, f)
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// compactAge is "12m", "5h" or "3d".
func compactAge(d time.Duration) string {
	switch {
	case d < time.Hour:
		return fmt.Sprintf("%dm", int(d/time.Minute))
	case d < 48*time.Hour:
		return fmt.Sprintf("%dh", int(d/time.Hour))
	default:
		return fmt.Sprintf("%dd", int(d/(24*time.Hour)))
	}
}

// writeListening prints the list under the status lines:
//
//	listening  node :5173 up 3d 410.0 MB, on your laptop
//	           :5432
func writeListening(w io.Writer, procs []listeningProc) {
	for i, p := range procs {
		label := "  listening  "
		if i > 0 {
			label = "             "
		}
		s := fmt.Sprintf(":%d", p.Port)
		if p.Comm != "" {
			s = p.Comm + " " + s
		}
		if p.HasPID {
			s += fmt.Sprintf(" up %s %s", compactAge(p.Age), humanBytes(p.RSS))
		}
		switch {
		case p.Laptop == p.Port:
			s += ", on your laptop"
		case p.Laptop > 0:
			s += fmt.Sprintf(", on your laptop at :%d", p.Laptop)
		}
		_, _ = fmt.Fprintln(w, label+s)
	}
}

// guestStatus is what status reads from the guest itself.
type guestStatus struct {
	procs []listeningProc
	// forwards is the machine's forward registry: what the attached
	// laptops forward, in either direction (I-1106).
	forwards []forwardRow
	mux      string // "herdr", "tmux", or "" when the machine did not answer
	disk     guestDisk
	git      []gitRow // nil when the machine has no checkout or did not say
	// probeErr is why the machine did not say (I-634): "ssh_timeout"
	// when it did not answer in time, "ssh_failed" when ssh failed; ""
	// when it answered.
	probeErr string
	// probeDetail is ssh's last error line, for the row.
	probeDetail string
	// waited is how long the read waited before probeErr ssh_timeout.
	waited time.Duration
	// windows is the tmux session's windows as the machine read them now,
	// with each one's @repose-state (liveAgents, ENG-414); nil when the
	// machine did not answer or runs herdr.
	windows []PsWindow
}

// guestStatusRead asks the guest, best effort, for its listening
// processes, its root filesystem, the multiplexer that runs now (I-509)
// and its checkout's git state (I-616). have is the laptop's commit ids
// (laptopCommits), sent on stdin, so the machine can count the commits
// the laptop lacks. It rides a multiplexed connection when one is open
// and never leaves a new one behind (ControlMaster=no), so a status does
// not hold a gateway session for ControlPersist's ten minutes.
func guestStatusRead(ctx context.Context, t sshTarget, slug string, have []string) guestStatus {
	return guestStatusWithin(ctx, t, slug, have, statusProcsTimeout)
}

// guestStatusWithin is the read status and the stop make, bounded by
// budget from its start (I-740). A master whose connection died (the
// laptop slept) would hold the read for the whole budget, so
// masterAlive stops it first, inside the budget; a live one carries the
// read. waited is the time it took when it timed out, for the line.
func guestStatusWithin(ctx context.Context, t sshTarget, slug string, have []string, budget time.Duration) guestStatus {
	started := time.Now()
	ctx, cancel := context.WithTimeout(ctx, budget)
	defer cancel()
	masterAliveWithin(ctx, t, min(masterProbeTimeout, budget/2))
	g := guestStatusReadIn(ctx, t, slug, have, budget-time.Since(started))
	if g.probeErr == "ssh_timeout" {
		g.waited = time.Since(started)
	}
	return g
}

// guestStatusReadIn is guestStatusRead within budget: status's 4 s, or
// the stop's longer one (stopProbeTimeout, I-740). ssh's ConnectTimeout
// leaves a second of the budget for the script, and is at most 10 s.
func guestStatusReadIn(ctx context.Context, t sshTarget, slug string, have []string, budget time.Duration) guestStatus {
	ctx, cancel := context.WithTimeout(ctx, budget)
	defer cancel()
	connect := min(max(int((budget-time.Second)/time.Second), 1), 10)
	args := append([]string{"-o", "ControlMaster=no", "-o", "ConnectTimeout=" + strconv.Itoa(connect), "-o", "BatchMode=yes"}, t.Args...)
	var stdin io.Reader
	if len(have) > 0 {
		stdin = strings.NewReader(strings.Join(have, "\n") + "\n")
	}
	raw, err := runSSH(ctx, sshTarget{Args: args}, statusScript(slug, stdin != nil), stdin)
	out := string(raw)
	if err != nil && !strings.Contains(out, "#mux") {
		var se *sshError
		if ctx.Err() != nil || (errors.As(err, &se) && strings.Contains(strings.ToLower(se.Stderr), "timed out")) {
			return guestStatus{probeErr: "ssh_timeout"}
		}
		g := guestStatus{probeErr: "ssh_failed"}
		if errors.As(err, &se) {
			g.probeDetail = sshStderrDetail(se.Stderr)
		}
		return g
	}
	mux := multiplexer.Tmux
	if _, m, ok := strings.Cut(out, "#mux"); ok {
		m, _, _ = strings.Cut(m, "#git")
		if strings.TrimSpace(m) == multiplexer.Herdr {
			mux = multiplexer.Herdr
		}
	}
	rows := parseStatusForwards(out)
	g := guestStatus{procs: markForwarded(parseStatusProcs(out), rows), forwards: rows, mux: mux, disk: parseStatusDisk(out), git: parseStatusGit(out, len(have) > 0)}
	if mux == multiplexer.Tmux {
		g.windows = parseStatusWindows(out)
	}
	return g
}

// statusWindowsScript prints one "win" line per window of session slug,
// tab-separated: its name, the active pane's command and its
// @repose-state (I-606). The agent rows of `repose status` read these,
// where the api's sample can be a minute old (ENG-414, DECISIONS
// I-2026). Nothing when the session is gone.
func statusWindowsScript(slug string) string {
	return fmt.Sprintf("tmux list-windows -t %s -F 'win\t#{window_name}\t#{pane_current_command}\t#{%s}' 2>/dev/null\ntrue\n", shQuote("="+slug), psStateOption)
}

// parseStatusWindows reads statusWindowsScript's lines. An empty list,
// never nil, means the machine answered and has no windows.
func parseStatusWindows(out string) []PsWindow {
	ws := []PsWindow{}
	for _, l := range strings.Split(out, "\n") {
		f := strings.Split(strings.TrimRight(l, "\r"), "\t")
		if len(f) != 4 || f[0] != "win" || f[1] == "" {
			continue
		}
		ws = append(ws, PsWindow{Name: f[1], Command: f[2], State: f[3]})
	}
	return ws
}

// liveAgents puts the agents the machine's tmux runs now, with the state
// each window says now, in place of the api's sample's (ENG-414,
// DECISIONS I-2026). The sample is up to a minute old: an agent started
// since was missing from status, and one that went idle still read
// working where `repose ps` read idle. Agents outside tmux (herdr's,
// Claude Desktop's) keep the sample's rows. Without an answer from the
// machine, the sample stands.
func liveAgents(p *Project, windows []PsWindow, now time.Time) {
	if windows == nil || p == nil || p.State != "running" || resting(p) {
		return
	}
	var sampled []AgentSignal
	if p.Signals != nil {
		sampled = p.Signals.Agents
	}
	var agents []AgentSignal
	for _, a := range sampled {
		if a.noTerminal() || strings.HasPrefix(a.Terminal, multiplexer.Herdr+":") {
			agents = append(agents, a)
		}
	}
	for _, w := range windows {
		agent := windowAgent(w.Name, w.Command)
		if agent == "" {
			continue
		}
		row := AgentSignal{Agent: agent, Window: w.Name}
		for _, a := range sampled {
			if a.Window == w.Name {
				row = a
				break
			}
		}
		row.State = windowState(w, agent, p.Signals, now)
		agents = append(agents, row)
	}
	if p.Signals == nil {
		p.Signals = &Signals{}
	}
	p.Signals.Agents = agents
	p.agentsLive = true
}

// statusScript is statusProcsScript, which reads the laptop's commit
// ids from stdin first when have says it sends them, so no later command
// takes them, then the git section. With none it reads no stdin: the
// gateway relays the client's EOF beside its exec request, and an EOF
// that reaches the guest's sshd before the exec never closes the
// command's stdin, so `cat` waited out the whole read (I-740).
func statusScript(slug string, have bool) string {
	read := "repose_have=\n"
	if have {
		read = "repose_have=$(cat)\n"
	}
	return read + statusProcsScript + "\necho '#git'\n" + checkoutVar(slug, "") + statusGitScript + statusWindowsScript(slug)
}

// statusGitScript prints, after "#git", one line per worktree of the
// machine's checkout, the checkout itself first, tab-separated: "wt",
// the worktree's folder, its branch ("" when detached), how many of its
// commits are not among the laptop's ("-" when the laptop sent none, or
// none of them is on the machine), how many files `git status` lists
// ("-" when it took over two seconds) and its last commit's time in Unix
// seconds ("" for none). Nothing for a machine with no checkout or a
// checkout that is not a repository. The laptop's ids are filtered to
// commits the machine has, so one it lacks never fails the count.
const statusGitScript = `[ "$repose_co" != "$HOME" ] && cd "$repose_co" 2>/dev/null && git rev-parse --git-dir >/dev/null 2>&1 && {
repose_not=
[ -n "$repose_have" ] && repose_not=$(printf '%s\n' "$repose_have" | grep -E '^[0-9a-f]{40,64}$' | git cat-file --batch-check='%(objectname) %(objecttype)' 2>/dev/null | awk '$2 == "commit" { print "^" $1 }')
git worktree list --porcelain 2>/dev/null | awk '
/^worktree / { p = substr($0, 10); b = ""; bare = 0 }
/^branch / { b = substr($0, 8); sub(/^refs\/heads\//, "", b) }
/^bare/ { bare = 1 }
/^$/ { if (p != "" && !bare) print p "\t" b; p = "" }
END { if (p != "" && !bare) print p "\t" b }' | while IFS='	' read -r p b; do
  [ -d "$p" ] || continue
  n=-
  [ -n "$repose_not" ] && n=$(printf '%s\n' "$repose_not" | git -C "$p" rev-list --count HEAD --stdin 2>/dev/null)
  if s=$(timeout 2 git -C "$p" status --porcelain 2>/dev/null); then d=$(printf '%s' "$s" | grep -c .); else d=-; fi
  t=$(git -C "$p" log -1 --format=%ct 2>/dev/null)
  printf 'wt\t%s\t%s\t%s\t%s\t%s\n' "${p##*/}" "$b" "${n:--}" "$d" "$t"
done
}
true
`

// gitRow is one worktree of the machine's checkout as status shows it
// and `status --json` carries it (I-616).
type gitRow struct {
	// Worktree is the folder under /home/dev: the checkout's, or a
	// worktree's beside it.
	Worktree string `json:"worktree"`
	// Branch is "" when the worktree is on a detached HEAD.
	Branch string `json:"branch"`
	// NotOnLaptop counts the branch's commits the laptop that ran status
	// does not have, which `git fetch repose` brings; absent when status
	// ran outside the project's checkout and cannot tell.
	NotOnLaptop *int `json:"commits_not_on_laptop,omitempty"`
	// Uncommitted counts the files `git status` lists; absent when it
	// did not answer in time.
	Uncommitted  *int       `json:"uncommitted_files,omitempty"`
	LastCommitAt *time.Time `json:"last_commit_at,omitempty"`
}

// parseStatusGit reads statusGitScript's lines. counted is whether the
// laptop sent its commits: without them no count is believed.
func parseStatusGit(out string, counted bool) []gitRow {
	_, sec, ok := strings.Cut(out, "#git")
	if !ok {
		return nil
	}
	var rows []gitRow
	for _, l := range strings.Split(sec, "\n") {
		f := strings.Split(l, "\t")
		if len(f) != 6 || f[0] != "wt" || f[1] == "" {
			continue
		}
		r := gitRow{Worktree: f[1], Branch: f[2]}
		if n, err := strconv.Atoi(f[3]); err == nil && n >= 0 && counted {
			r.NotOnLaptop = &n
		}
		if d, err := strconv.Atoi(f[4]); err == nil && d >= 0 {
			r.Uncommitted = &d
		}
		if ts, err := strconv.ParseInt(f[5], 10, 64); err == nil && ts > 0 {
			t := time.Unix(ts, 0).UTC()
			r.LastCommitAt = &t
		}
		rows = append(rows, r)
	}
	return rows
}

// laptopCommitsMax bounds the ids status sends: a laptop with thousands
// of branches still answers in one round trip.
const laptopCommitsMax = 4000

// laptopCommits is the commit at every branch tip of p's checkouts on
// this laptop, their fetched `repose/*` branches included: the checkout
// at the working directory when it is p's (its `repose` remote names p's
// machine, or its origin is p's remote), and every other folder whose
// `repose` remote names it (laptopFolders, I-638), so `status todo-app`
// from ~ counts too. Nil when there is none, and status then shows each
// branch's last commit instead of what the laptop lacks (I-616).
func laptopCommits(e *Env, p *Project) []string {
	var roots []string
	if root := gitRepoRoot(e.Cwd); root != "" {
		if reposeRemoteHost(remoteURLOf(root, reposeRemoteName)) == p.Slug || (p.RemoteURL != "" && sameRemote(p.RemoteURL, gitRemoteOrigin(root))) {
			roots = append(roots, root)
		}
	}
	for _, r := range e.laptopFolders(p) {
		if len(roots) == 0 || r != roots[0] {
			roots = append(roots, r)
		}
	}
	seen := map[string]bool{}
	var ids []string
	for _, root := range roots {
		out, err := gitCmd(root, "for-each-ref", "--format=%(objectname)", "refs/heads", "refs/remotes")
		if err != nil {
			continue
		}
		for _, id := range nonEmptyLines(out) {
			if !seen[id] && len(ids) < laptopCommitsMax {
				seen[id] = true
				ids = append(ids, id)
			}
		}
		if head, err := gitHeadCommit(root); err == nil && !seen[head] {
			seen[head] = true
			ids = append(ids, head)
		}
	}
	return ids
}

// checkoutUnknown says why the checkout was not read, for status's row
// and the stop's line (I-634, I-740): "unknown (no ssh answer in 4 s)",
// "unknown (ssh failed: Connection refused)".
func checkoutUnknown(probeErr, detail string, waited time.Duration) string {
	return "unknown (" + unknownReason(probeErr, detail, waited) + ")"
}

// probeNoLogin is the read not made: REPOSE_TOKEN stands in for the
// login and opens no ssh (I-1314), so trying printed ssh's own "Could
// not resolve hostname" (I-2040).
const probeNoLogin = "no_login"

// hostOfflineDetail is whether ssh's detail is the gateway's banner for a
// machine whose host it cannot reach.
func hostOfflineDetail(detail string) bool {
	return strings.Contains(detail, gatewayOffline)
}

// unknownReason is checkoutUnknown's reason. waited is how long a read
// that timed out waited, in whole seconds: the budget, or less when
// ssh's ConnectTimeout gave up first.
func unknownReason(probeErr, detail string, waited time.Duration) string {
	switch {
	case probeErr == probeNoLogin:
		return "needs a login, not REPOSE_TOKEN"
	case probeErr == "ssh_timeout":
		return fmt.Sprintf("no ssh answer in %d s", max(int(waited.Round(time.Second)/time.Second), 1))
	case hostOfflineDetail(detail):
		return "its host is offline"
	case detail != "":
		return "ssh failed: " + detail
	}
	return "ssh failed"
}

// writeGitRowsOr prints the checkout row, one line per worktree:
//
//	checkout   main: 3 commits not on this laptop, 2 files not committed
//	           worktree-1: nothing new
//
// or, when the probe failed, one row that says the checkout is unknown
// and why (I-634): no row would read as a machine with no checkout.
func writeGitRowsOr(w io.Writer, rows []gitRow, now time.Time, probeErr, detail string, waited time.Duration) {
	if probeErr != "" {
		if waited == 0 {
			waited = statusProcsTimeout
		}
		statusRow(w, "checkout", checkoutUnknown(probeErr, detail, waited))
		return
	}
	for i, r := range rows {
		line := gitRowText(r, now)
		if i == 0 {
			statusRow(w, "checkout", line)
		} else {
			_, _ = fmt.Fprintln(w, statusIndent+line)
		}
	}
}

func gitRowText(r gitRow, now time.Time) string {
	name := r.Branch
	if name == "" {
		name = r.Worktree + " (detached)"
	}
	var parts []string
	switch {
	case r.NotOnLaptop != nil && *r.NotOnLaptop > 0:
		parts = append(parts, count(*r.NotOnLaptop, "commit")+" not on this laptop")
	case r.NotOnLaptop == nil && r.LastCommitAt != nil:
		age := "just now"
		if d := now.Sub(*r.LastCommitAt); d >= time.Minute {
			age = compactAge(d) + " ago"
		}
		parts = append(parts, "last commit "+age)
	}
	if r.Uncommitted != nil && *r.Uncommitted > 0 {
		parts = append(parts, count(*r.Uncommitted, "file")+" not committed")
	}
	if len(parts) == 0 {
		if r.NotOnLaptop == nil && r.LastCommitAt == nil {
			parts = append(parts, "no commits")
		} else {
			parts = append(parts, "nothing new")
		}
	}
	return name + ": " + strings.Join(parts, ", ")
}
