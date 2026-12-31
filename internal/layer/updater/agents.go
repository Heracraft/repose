package updater

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/heracraft/repose/internal/layer"
	"github.com/heracraft/repose/internal/machost"
)

const (
	// agentSelfcheckLimit bounds running an unpacked agent pack's selfcheck
	// command (e.g. `claude --version`) before activating it.
	agentSelfcheckLimit = 15 * time.Second
	// agentReloadNotifyLimit bounds POST /api/v1/internal/agent-reloaded over
	// Workspace's local Unix socket after an agent pack activates or reverts.
	agentReloadNotifyLimit = 3 * time.Second
)

// agentState is persisted per agent at <RW>/agents/<agent>/state.json.
type agentState struct {
	Good     string         `json:"good,omitempty"`
	Previous string         `json:"previous,omitempty"`
	Last     *layer.Outcome `json:"last,omitempty"`
}

// agentBaseSpec maps each canonical agent name to its versions.json key and
// immutable base-image execution details (matching images/guest/scripts/install-agents.sh).
type agentBaseSpec struct {
	versionsKey string
	libexecPath string
	baseExec    string
	baseEnv     []string
}

var agentBaseSpecs = map[string]agentBaseSpec{
	"claude": {
		versionsKey: "claude-code",
		libexecPath: "/usr/local/libexec/repose/agents/claude",
		baseExec:    "/opt/repose/claude-code/claude",
		baseEnv:     []string{"DISABLE_AUTOUPDATER=1", "DISABLE_INSTALLATION_CHECKS=1", "USE_BUILTIN_RIPGREP=0"},
	},
	"codex": {
		versionsKey: "codex",
		libexecPath: "/usr/local/libexec/repose/agents/codex",
		baseExec:    "/opt/repose/codex/bin/codex",
	},
	"agy": {
		versionsKey: "antigravity-cli",
		libexecPath: "/usr/local/libexec/repose/agents/agy",
		baseExec:    "/opt/repose/agy/agy",
		baseEnv:     []string{"AGY_CLI_DISABLE_AUTO_UPDATE=true"},
	},
	"gemini": {
		versionsKey: "gemini-cli",
		libexecPath: "/usr/local/libexec/repose/agents/gemini",
		baseExec:    "/usr/bin/node /opt/repose/gemini-cli/lib/node_modules/@google/gemini-cli/dist/index.js",
	},
	"opencode": {
		versionsKey: "opencode",
		libexecPath: "/usr/local/libexec/repose/agents/opencode",
		baseExec:    "/opt/repose/opencode/opencode",
		baseEnv:     []string{"OPENCODE_DISABLE_AUTOUPDATE=1"},
	},
	"pi": {
		versionsKey: "pi-coding-agent",
		libexecPath: "/usr/local/libexec/repose/agents/pi",
		baseExec:    "/opt/repose/pi/pi",
		baseEnv:     []string{"PI_SKIP_VERSION_CHECK=1"},
	},
}

func (u *Updater) agentRoot(agent string) string {
	return filepath.Join(u.RW, "agents", agent)
}

func (u *Updater) agentVDir(agent, version string) string {
	return filepath.Join(u.agentRoot(agent), "versions", version)
}

func (u *Updater) agentStatePath(agent string) string {
	return filepath.Join(u.agentRoot(agent), "state.json")
}

func (u *Updater) loadAgentState(agent string) agentState {
	var s agentState
	readJSON(u.agentStatePath(agent), &s)
	return s
}

func (u *Updater) saveAgentState(agent string, s agentState) error {
	if err := os.MkdirAll(u.agentRoot(agent), 0o755); err != nil {
		return err
	}
	return writeJSON(u.agentStatePath(agent), s)
}

func (u *Updater) takeAgentLock(agent string) (*os.File, error) {
	dir := u.agentRoot(agent)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(filepath.Join(dir, "lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = f.Close()
		return nil, refuse(layer.ReasonBusy, "agent %s update in progress", agent)
	}
	return f, nil
}

func (u *Updater) baseAgentVersions() map[string]string {
	out := map[string]string{}
	b, err := os.ReadFile(u.lowerPath("/usr/local/share/repose/versions.json"))
	if err != nil {
		b, err = os.ReadFile(u.at("/usr/local/share/repose/versions.json"))
		if err != nil {
			return out
		}
	}
	var doc map[string]struct {
		Version string `json:"version"`
	}
	if json.Unmarshal(b, &doc) != nil {
		return out
	}
	for agent, spec := range agentBaseSpecs {
		if ent, ok := doc[spec.versionsKey]; ok && ent.Version != "" {
			out[agent] = ent.Version
		}
	}
	return out
}

func (u *Updater) activeAgentVersion(agent string) string {
	l, err := os.Readlink(filepath.Join(u.agentRoot(agent), "current"))
	if err != nil {
		return ""
	}
	return strings.TrimPrefix(l, "versions/")
}

// AgentStatuses prunes any overrides superseded by the booted base image,
// collects old agent versions once their processes have exited, and reports
// every canonical agent's live-update status.
func (u *Updater) AgentStatuses() map[string]layer.AgentStatus {
	u.PruneAgentsForBase()
	u.tidyAgents()
	baseVers := u.baseAgentVersions()
	out := make(map[string]layer.AgentStatus, len(layer.CanonicalAgents))
	for _, agent := range layer.CanonicalAgents {
		st := u.loadAgentState(agent)
		bv := baseVers[agent]
		cur := u.activeAgentVersion(agent)
		as := layer.AgentStatus{
			BaseVersion: bv,
			Last:        st.Last,
		}
		if cur != "" {
			as.Version = cur
			as.Override = true
		} else if bv != "" {
			as.Version = layer.BasePrefix + bv
		}
		out[agent] = as
	}
	return out
}

type countReader struct {
	r io.Reader
	n int64
}

func (c *countReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n += int64(n)
	return n, err
}

// ApplyAgent receives a signed per-agent pack stream, verifies signature, arch,
// space, hashes, and selfcheck, then flips the agent's symlink atomically and
// notifies repose-workspace without killing running turns (DECISIONS I-2777).
func (u *Updater) ApplyAgent(q layer.Request, in io.Reader) error {
	if !layer.ValidAgentName(q.Agent) || !attemptRe.MatchString(q.Attempt) || !layer.ValidAgentVersion(q.Version) {
		return refuse(layer.ReasonPack, "bad agent, attempt, or version")
	}
	if !layer.ValidSHA(q.SHA) || q.Size <= 0 || q.Size > layer.MaxAgentPackBytes {
		return refuse(layer.ReasonPack, "bad pack size or sha")
	}
	lk, err := u.takeAgentLock(q.Agent)
	if err != nil {
		return err
	}
	defer func() { _ = lk.Close() }()

	st := u.loadAgentState(q.Agent)
	recordRefusal := func(err error) error {
		r := word(err, layer.ReasonInternal)
		st.Last = &layer.Outcome{Attempt: q.Attempt, Version: q.Version, Result: layer.ResultRefused, Reason: r}
		_ = u.saveAgentState(q.Agent, st)
		u.say("agent_refused", "agent", q.Agent, "attempt", q.Attempt, "version", q.Version, "reason", r, "err", err)
		return err
	}

	if free := u.Free(); free < margin {
		return recordRefusal(refuse(layer.ReasonNoSpace, "%d MB free", free>>20))
	}

	// Stream directly from the vsock connection into the content-addressed blob
	// store while hashing the full pack stream. This avoids writing a second
	// 250 MB+ inbox copy to /dev/vdb (half the peak disk headroom, 2x faster).
	h := sha256.New()
	cr := &countReader{r: io.TeeReader(io.LimitReader(in, q.Size), h)}
	m, freshDir, err := u.unpackAgent(q.Agent, cr)
	if err != nil {
		return recordRefusal(err)
	}
	cleanupFresh := func() {
		if freshDir {
			_ = os.RemoveAll(u.agentVDir(q.Agent, m.Version))
			u.tidyAgentsLocked(q.Agent)
		}
	}
	if _, err := io.Copy(io.Discard, cr); err != nil {
		cleanupFresh()
		return recordRefusal(refuse(layer.ReasonPack, "stream read: %w", err))
	}
	if cr.n != q.Size || hex.EncodeToString(h.Sum(nil)) != q.SHA {
		cleanupFresh()
		return recordRefusal(refuse(layer.ReasonPack, "checksum mismatch"))
	}
	if m.Agent != q.Agent || m.Version != q.Version {
		cleanupFresh()
		return recordRefusal(refuse(layer.ReasonPack, "manifest is %s %s, wanted %s %s", m.Agent, m.Version, q.Agent, q.Version))
	}

	// Selfcheck unpacked entrypoint BEFORE flipping the live symlink.
	if err := u.selfcheckAgent(m); err != nil {
		cleanupFresh()
		return recordRefusal(refuse(layer.ReasonSelfcheck, "%w", err))
	}

	prev := u.activeAgentVersion(q.Agent)
	if err := u.flipAgent(q.Agent, m); err != nil {
		return recordRefusal(refuse(layer.ReasonSwitchFailed, "%w", err))
	}
	if prev != "" && prev != m.Version {
		st.Previous = prev
	}
	st.Good = m.Version
	st.Last = &layer.Outcome{Attempt: q.Attempt, Version: m.Version, Result: layer.ResultGood}
	if err := u.saveAgentState(q.Agent, st); err != nil {
		return err
	}
	u.say("agent_applied", "agent", q.Agent, "version", m.Version, "attempt", q.Attempt, "prev", prev)
	u.notifyWorkspaceAgentReloaded(q.Agent, m.Version)
	u.tidyAgentsLocked(q.Agent)
	return nil
}

// BackAgent reverts one agent CLI to the immutable base image (0-byte rollback)
// or to a named previous override if requested, and notifies repose-workspace.
func (u *Updater) BackAgent(q layer.Request) error {
	if !layer.ValidAgentName(q.Agent) || !attemptRe.MatchString(q.Attempt) {
		return refuse(layer.ReasonPack, "bad agent or attempt")
	}
	lk, err := u.takeAgentLock(q.Agent)
	if err != nil {
		return err
	}
	defer func() { _ = lk.Close() }()

	st := u.loadAgentState(q.Agent)
	prev := u.activeAgentVersion(q.Agent)
	if err := u.restoreAgentBase(q.Agent); err != nil {
		return refuse(layer.ReasonSwitchFailed, "%w", err)
	}
	st.Good = ""
	st.Previous = ""
	ver := layer.BasePrefix + u.baseAgentVersions()[q.Agent]
	if ver == layer.BasePrefix {
		ver = "base"
	}
	st.Last = &layer.Outcome{Attempt: q.Attempt, Version: ver, Result: layer.ResultBack, Reason: layer.Reason(q.Reason)}
	if err := u.saveAgentState(q.Agent, st); err != nil {
		return err
	}
	u.say("agent_reverted", "agent", q.Agent, "from", prev, "to", ver, "reason", q.Reason)
	u.notifyWorkspaceAgentReloaded(q.Agent, ver)
	u.tidyAgentsLocked(q.Agent)
	return nil
}

// PruneAgentsForBase removes any active agent override whose version is older
// than or equal to the version already baked into the booted base image,
// reclaiming 100% of its /dev/vdb space automatically after a base upgrade.
func (u *Updater) PruneAgentsForBase() {
	baseVers := u.baseAgentVersions()
	if len(baseVers) == 0 {
		return
	}
	pruned := false
	for _, agent := range layer.CanonicalAgents {
		cur := u.activeAgentVersion(agent)
		bv := baseVers[agent]
		if cur == "" || bv == "" {
			continue
		}
		if machost.CompareVersions(bv, cur) < 0 {
			continue
		}
		lk, err := u.takeAgentLock(agent)
		if err != nil {
			continue
		}
		if err := u.restoreAgentBase(agent); err == nil {
			st := u.loadAgentState(agent)
			st.Good, st.Previous = "", ""
			_ = u.saveAgentState(agent, st)
			u.say("agent_pruned_for_base", "agent", agent, "override", cur, "base", bv)
			pruned = true
		}
		_ = lk.Close()
	}
	if pruned {
		u.tidyAgents()
	}
}

func (u *Updater) unpackAgent(agent string, r io.Reader) (*layer.AgentManifest, bool, error) {
	p, err := layer.OpenAgentPack(r, u.Keys)
	switch {
	case errors.Is(err, layer.ErrSignature):
		return nil, false, refuse(layer.ReasonSignature, "%w", err)
	case errors.Is(err, layer.ErrFormat):
		return nil, false, refuse(layer.ReasonTooOld, "%w", err)
	case err != nil:
		return nil, false, refuse(layer.ReasonPack, "%w", err)
	}
	defer p.Close()
	m := p.Manifest
	if m.Arch != u.Arch {
		return m, false, refuse(layer.ReasonArch, "pack for %s", m.Arch)
	}
	vdir := u.agentVDir(agent, m.Version)
	if old, err := os.ReadFile(filepath.Join(vdir, "agent-manifest.json")); err == nil {
		if bytes.Equal(old, p.Raw) {
			return m, false, nil
		}
		return m, false, refuse(layer.ReasonPack, "%s %s exists with different content", agent, m.Version)
	}

	need := int64(margin)
	modes := map[string]uint32{}
	for _, f := range m.Files {
		if f.SHA == "" {
			continue
		}
		if _, seen := modes[f.SHA]; !seen {
			if _, err := os.Stat(u.blob(f.SHA)); err != nil {
				need += f.Size
			}
		}
		modes[f.SHA] |= f.Mode
	}
	if free := u.Free(); free < need {
		return m, false, refuse(layer.ReasonNoSpace, "need %d MB, have %d MB", need>>20, free>>20)
	}

	tmp := filepath.Join(u.agentRoot(agent), "tmp")
	if err := os.RemoveAll(tmp); err != nil {
		return m, false, err
	}
	defer func() { _ = os.RemoveAll(tmp) }()
	tree := filepath.Join(tmp, "tree")
	stagedBlobs := filepath.Join(tmp, "blobs")
	for _, d := range []string{tree, stagedBlobs, filepath.Join(u.RW, "blobs"), filepath.Join(u.agentRoot(agent), "versions")} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			return m, false, err
		}
	}
	// Stage every new blob under tmp/blobs/ without per-file fsync, flush once
	// via syscall.Sync(), then rename into blobs/<sha>. This preserves full
	// crash-safety (a 0-byte blob can never land in blobs/) while avoiding N
	// separate ext4 fsync barriers on multi-hundred-file JS trees.
	var staged []string
	for {
		var f *os.File
		var part string
		sha, err := p.Next(func(sha string) (io.Writer, error) {
			if _, err := os.Stat(u.blob(sha)); err == nil {
				return nil, nil
			}
			part = filepath.Join(stagedBlobs, sha)
			var err error
			f, err = os.OpenFile(part, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
			return f, err
		})
		if errors.Is(err, io.EOF) {
			break
		}
		if f != nil {
			err = errors.Join(err, f.Chmod(os.FileMode(modes[sha]&0o755|0o444)), f.Close())
		}
		if err != nil {
			if errors.Is(err, layer.ErrPack) {
				return m, false, refuse(layer.ReasonPack, "%w", err)
			}
			return m, false, err
		}
		if f != nil {
			staged = append(staged, sha)
		}
	}
	if len(staged) > 0 {
		syscall.Sync()
		for _, sha := range staged {
			if err := os.Rename(filepath.Join(stagedBlobs, sha), u.blob(sha)); err != nil {
				return m, false, err
			}
		}
		if err := syncDir(filepath.Join(u.RW, "blobs")); err != nil {
			return m, false, err
		}
	}
	for _, f := range m.Files {
		at := filepath.Join(tree, filepath.FromSlash(f.Path))
		if err := os.MkdirAll(filepath.Dir(at), 0o755); err != nil {
			return m, false, err
		}
		if f.Link != "" {
			err = os.Symlink(f.Link, at)
		} else {
			err = os.Link(u.blob(f.SHA), at)
		}
		if errors.Is(err, os.ErrNotExist) {
			return m, false, refuse(layer.ReasonMissingBlobs, "%s", f.SHA)
		}
		if err == nil && f.Mode&0o111 != 0 && f.Link == "" {
			if st, serr := os.Stat(at); serr == nil && st.Mode()&0o111 == 0 {
				err = os.Chmod(at, st.Mode().Perm()|0o111)
			}
		}
		if err != nil {
			return m, false, err
		}
	}
	if err := errors.Join(
		writeAtomic(filepath.Join(tree, "agent-manifest.sig"), []byte(p.Sig), 0o444),
		writeAtomic(filepath.Join(tree, "agent-manifest.json"), p.Raw, 0o444),
	); err != nil {
		return m, false, err
	}
	syscall.Sync()
	if err := os.Rename(tree, vdir); err != nil {
		return m, false, err
	}
	return m, true, syncDir(filepath.Join(u.agentRoot(agent), "versions"))
}

func (u *Updater) selfcheckAgent(m *layer.AgentManifest) error {
	args := m.Selfcheck
	if len(args) == 0 {
		args = []string{"--version"}
	}
	entry := filepath.Join(u.agentVDir(m.Agent, m.Version), filepath.FromSlash(m.Entrypoint))
	argv := make([]string, 0, len(args)+2)
	if m.Runtime == "node" {
		argv = append(argv, "/usr/bin/node", entry)
	} else {
		argv = append(argv, entry)
	}
	argv = append(argv, args...)
	return u.Sys.Selfcheck(agentSelfcheckLimit, argv...)
}

func (u *Updater) flipAgent(agent string, m *layer.AgentManifest) error {
	cur := filepath.Join(u.agentRoot(agent), "current")
	want := "versions/" + m.Version
	_ = os.Remove(cur + ".new")
	if err := errors.Join(os.Symlink(want, cur+".new"), os.Rename(cur+".new", cur), syncDir(u.agentRoot(agent))); err != nil {
		return err
	}
	spec := agentBaseSpecs[agent]
	// Pin the shim directly to versions/<v> rather than current/ so interpreted
	// runtimes (Node.js for gemini/pi) never split-brain lazy imports across a
	// live swap AND /proc/<pid>/cmdline always names /agents/<agent>/versions/<v>/.
	versionDir := filepath.Join(u.Store, "agents", agent, "versions", m.Version)
	shim := renderAgentShim(versionDir, m, spec)
	libexec := u.at(spec.libexecPath)
	if err := os.MkdirAll(filepath.Dir(libexec), 0o755); err != nil {
		return err
	}
	if err := writeAtomic(libexec, []byte(shim), 0o755); err != nil {
		return err
	}
	// On pre-I-2777 base images, /usr/local/bin/codex execs /opt/repose/codex/bin/codex
	// directly instead of /usr/local/libexec/repose/agents/codex. Patch that exec line
	// atomically so already-running VMs pick up live codex packs with zero restart.
	if agent == "codex" {
		if err := u.ensureCodexWrapperUsesLibexec(); err != nil {
			return err
		}
	}
	return nil
}

func (u *Updater) restoreAgentBase(agent string) error {
	spec := agentBaseSpecs[agent]
	_ = os.Remove(filepath.Join(u.agentRoot(agent), "current"))
	_ = syncDir(u.agentRoot(agent))
	shim := renderBaseAgentShim(spec)
	libexec := u.at(spec.libexecPath)
	if err := os.MkdirAll(filepath.Dir(libexec), 0o755); err != nil {
		return err
	}
	return writeAtomic(libexec, []byte(shim), 0o755)
}

func (u *Updater) ensureCodexWrapperUsesLibexec() error {
	p := u.at("/usr/local/bin/codex")
	b, err := os.ReadFile(p)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	const oldExec = "exec /opt/repose/codex/bin/codex \"$@\""
	const newExec = "exec /usr/local/libexec/repose/agents/codex \"$@\""
	if !bytes.Contains(b, []byte(oldExec)) {
		return nil
	}
	updated := bytes.Replace(b, []byte(oldExec), []byte(newExec), 1)
	return writeAtomic(p, updated, 0o755)
}

func shellSingleQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", "'\\''") + "'"
}

func renderAgentShim(currentDir string, m *layer.AgentManifest, spec agentBaseSpec) string {
	var b strings.Builder
	b.WriteString("#!/bin/sh\n# managed by repose-layer agent pack (DECISIONS I-2777)\n")
	if len(m.Env) > 0 {
		keys := make([]string, 0, len(m.Env))
		for k := range m.Env {
			keys = append(keys, k)
		}
		slices.Sort(keys)
		b.WriteString("export")
		for _, k := range keys {
			b.WriteByte(' ')
			b.WriteString(k)
			b.WriteByte('=')
			b.WriteString(shellSingleQuote(m.Env[k]))
		}
		b.WriteByte('\n')
	} else if len(spec.baseEnv) > 0 {
		b.WriteString("export ")
		b.WriteString(strings.Join(spec.baseEnv, " "))
		b.WriteByte('\n')
	}
	target := filepath.Join(currentDir, filepath.FromSlash(m.Entrypoint))
	if m.Runtime == "node" {
		fmt.Fprintf(&b, "if [ -r %s ]; then\n  exec /usr/bin/node %s \"$@\"\nfi\n", shellSingleQuote(target), shellSingleQuote(target))
	} else {
		fmt.Fprintf(&b, "if [ -x %s ]; then\n  exec %s \"$@\"\nfi\n", shellSingleQuote(target), shellSingleQuote(target))
	}
	fmt.Fprintf(&b, "exec %s \"$@\"\n", spec.baseExec)
	return b.String()
}

func renderBaseAgentShim(spec agentBaseSpec) string {
	var b strings.Builder
	b.WriteString("#!/bin/sh\n")
	if len(spec.baseEnv) > 0 {
		b.WriteString("export ")
		b.WriteString(strings.Join(spec.baseEnv, " "))
		b.WriteByte('\n')
	}
	fmt.Fprintf(&b, "exec %s \"$@\"\n", spec.baseExec)
	return b.String()
}

// agentsInUse scans /proc for any live process executing, mapping, or holding
// open descriptors inside /.layer/agents/<agent>/versions/<v>/.
func (u *Updater) agentsInUse() map[string]bool {
	used := map[string]bool{}
	mark := func(s string) {
		for {
			_, rest, ok := strings.Cut(s, "/agents/")
			if !ok {
				return
			}
			agent, afterAgent, ok := strings.Cut(rest, "/versions/")
			if !ok {
				s = rest
				continue
			}
			ver, _, _ := strings.Cut(afterAgent, "/")
			if layer.ValidAgentName(agent) && ver != "" {
				used[agent+"/"+ver] = true
			}
			s = afterAgent
		}
	}
	dirs, _ := filepath.Glob(filepath.Join(u.Proc, "[0-9]*"))
	for _, d := range dirs {
		for _, l := range []string{"exe", "cwd"} {
			if t, err := os.Readlink(filepath.Join(d, l)); err == nil {
				mark(t)
			}
		}
		if fds, err := os.ReadDir(filepath.Join(d, "fd")); err == nil {
			for _, f := range fds {
				if t, err := os.Readlink(filepath.Join(d, "fd", f.Name())); err == nil {
					mark(t)
				}
			}
		}
		if m, err := os.ReadFile(filepath.Join(d, "maps")); err == nil {
			mark(string(m))
		}
		if cmd, err := os.ReadFile(filepath.Join(d, "cmdline")); err == nil {
			mark(string(cmd))
		}
	}
	return used
}

// tidyAgents removes unused old agent override versions (leaving any still
// mapped or open by running processes untouched) and collects orphaned blobs.
func (u *Updater) tidyAgents() {
	u.tidyAgentsLocked("")
}

// tidyAgentsLocked runs agent GC while respecting per-agent flocks so an
// in-flight ApplyAgent or BackAgent never has its freshly unpacked version dir
// or staged blobs deleted out from under selfcheck.
func (u *Updater) tidyAgentsLocked(heldAgent string) {
	inUse := u.agentsInUse()
	gone := 0
	anyBusy := false
	for _, agent := range layer.CanonicalAgents {
		var lk *os.File
		if agent != heldAgent {
			var err error
			lk, err = u.takeAgentLock(agent)
			if err != nil {
				anyBusy = true
				continue
			}
		}
		cur := u.activeAgentVersion(agent)
		vRoot := filepath.Join(u.agentRoot(agent), "versions")
		if entries, err := os.ReadDir(vRoot); err == nil {
			for _, e := range entries {
				v := e.Name()
				if v == cur || inUse[agent+"/"+v] {
					continue
				}
				if err := os.RemoveAll(filepath.Join(vRoot, v)); err == nil {
					gone++
				}
			}
		}
		if lk != nil {
			_ = lk.Close()
		}
	}
	if !anyBusy {
		for _, b := range u.blobs() {
			st, err := os.Lstat(u.blob(b))
			if err != nil {
				continue
			}
			if x, ok := st.Sys().(*syscall.Stat_t); ok && x.Nlink == 1 {
				_ = os.Remove(u.blob(b))
			}
		}
	}
	if gone > 0 {
		u.say("agents_collected", "versions", gone)
	}
}

// notifyWorkspaceAgentReloaded tells a running repose-workspace daemon over
// its local Unix socket to drop idle warm processes for agent, clear its
// cached model catalog, and broadcast agents.updated over SSE.
func (u *Updater) notifyWorkspaceAgentReloaded(agent, version string) {
	sock := u.WorkspaceSocket
	if sock == "" {
		sock = workspaceSocket
	}
	if _, err := os.Stat(sock); err != nil {
		return
	}
	body, err := json.Marshal(map[string]string{"agent": agent, "version": version})
	if err != nil {
		return
	}
	c := http.Client{
		Timeout: agentReloadNotifyLimit,
		Transport: &http.Transport{
			DisableKeepAlives: true,
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				return (&net.Dialer{}).DialContext(ctx, "unix", sock)
			},
		},
	}
	req, err := http.NewRequestWithContext(context.Background(), http.MethodPost, "http://workspace/api/v1/internal/agent-reloaded", bytes.NewReader(body))
	if err != nil {
		return
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.Do(req)
	if err != nil {
		u.say("workspace_reload_notify_failed", "agent", agent, "err", err)
		return
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	_ = resp.Body.Close()
}
