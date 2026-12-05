package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/heracraft/repose/internal/menu"
)

// Guest runtimes (DECISIONS I-1462), as the api answers them.

// MsgNixConfigRetired is the api's sentence for a Nix file sent to an
// erofs machine (internal/api/http.MsgNixConfigRetired).
const MsgNixConfigRetired = "This machine runs the Ubuntu base; custom Nix files are not used. Install packages on the machine with apt-get."

// MsgMenuStale is the api's sentence for a config PUT whose
// base_revision_id is not the project's current revision
// (internal/api/http.MsgMenuStale, I-1528).
const MsgMenuStale = "The configuration changed since you loaded it; reload it and make your change again."

// SetDefaultGuestRuntime is settings.default_guest_runtime: what a create
// gets when it names no runtime.
func (f *Fake) SetDefaultGuestRuntime(runtime string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.defaultRuntime = runtime
}

// SetNoRuntimeHost makes no host run the guest runtime (nix or erofs,
// "" clears it): a create of a machine of that runtime is refused with
// the api's answer (internal/api/ops/place.go, I-1464), 503 capacity,
// detail.reason no_runtime_host, since no stopping machine frees that.
func (f *Fake) SetNoRuntimeHost(runtime string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.noRuntimeHost = runtime
}

// refuseNoRuntimeHost is the api's no_runtime_host refusal for a create
// of runtime, nil when some host runs it. Called under f.mu.
func (f *Fake) refuseNoRuntimeHost(runtime string) *apiError {
	if f.noRuntimeHost == "" || f.noRuntimeHost != runtime {
		return nil
	}
	// The plan's FleetAllowed, as ops/place.go sends t.Fleet: false on
	// the Own hardware plan however a test chose it.
	hostedAllowed := f.hostedAllowed()
	return errf("capacity", "no host with capacity").withDetail(map[string]any{"reason": "no_runtime_host", "hosted_allowed": hostedAllowed})
}

// SetPendingBase sets a project's pending_base_version, as the base bump
// does for an erofs project; "" clears it. The next start boots it.
func (f *Fake) SetPendingBase(projectID, version string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	p, ok := f.projects[projectID]
	if !ok {
		return fmt.Errorf("no project %s", projectID)
	}
	if version == "" {
		p.PendingBaseVersion = nil
	} else {
		v := version
		p.PendingBaseVersion = &v
	}
	return nil
}

// createRuntime is the api's rule, called under f.mu: the default, or what an exempt account
// asks for; any other account asking for the other runtime is refused.
func (f *Fake) createRuntime(asked *string) (string, *apiError) {
	// Handlers run under f.mu (ServeHTTP).
	def := f.defaultRuntime
	exempt := f.billingStatus() == "exempt"
	if def != "erofs" {
		def = "nix"
	}
	if asked == nil {
		return def, nil
	}
	if *asked != "nix" && *asked != "erofs" {
		return "", invalid("guest_runtime must be nix or erofs").withDetail(map[string]any{"reason": "guest_runtime"})
	}
	if *asked != def && !exempt {
		return "", errf("forbidden", "this account cannot choose the guest runtime; new machines run %s", def).withDetail(map[string]any{"reason": "guest_runtime"})
	}
	return *asked, nil
}

// FailMenuPackage is a package name whose install the fake fails, for the
// CLI and dashboard to exercise an erofs menu's failure (as
// forceEvalErrorMarker does a Nix build's).
const FailMenuPackage = "repose-fake-missing"

// putMenuErofs is the api's PUT /config on an erofs project (I-1462,
// I-1464): ValidateFor("erofs") (apt package names; never Normalize, which
// applies the Nix rule), no fragment, and an op whose log is ApplyMenu's
// lines rather than a Nix build's: per item "installing X" then "X ready"
// (a package: "X installed"), per item the previous menu had and this one
// has not "removing X" then "X removed", and "X failed: <reason>" for a
// failure, which fails the op with menu_failed.
func (f *Fake) putMenuErofs(w http.ResponseWriter, p *project, raw json.RawMessage) *apiError {
	var sel menu.Selection
	if err := json.Unmarshal(raw, &sel); err != nil {
		return invalid("menu: %v", err)
	}
	cat, err := menuCatalog()
	if err != nil {
		return errf("internal", "catalog: %v", err)
	}
	if err := cat.ValidateFor(menu.RuntimeErofs, sel); err != nil {
		var me *menu.Error
		if errors.As(err, &me) {
			return invalid("%s", me.Message)
		}
		return errf("internal", "menu: %v", err)
	}
	name := func(it menu.Item) string {
		if it.Package != "" {
			return it.Package
		}
		return it.ID
	}
	now := f.now()
	keep := map[string]bool{}
	for _, it := range sel {
		keep[name(it)] = true
	}
	var lines []string
	if cur := p.revision(p.ConfigRevisionID); cur != nil && len(cur.Menu) > 0 {
		var prev menu.Selection
		if json.Unmarshal(cur.Menu, &prev) == nil {
			for _, it := range prev {
				if n := name(it); !keep[n] {
					lines = append(lines, "removing "+n, n+" removed")
				}
			}
		}
	}
	failed := ""
	for _, it := range sel {
		n := name(it)
		lines = append(lines, "installing "+n)
		if it.Package == FailMenuPackage {
			lines = append(lines, n+" failed: E: Unable to locate package "+n+" (apt-get exited 100)")
			failed = n
			break
		}
		if it.Package != "" {
			// guestd's step lines (DECISIONS I-1536).
			lines = append(lines, n+": installing 1 package (120 kB)", n+": unpacking", n+": setting up", n+" installed")
		} else {
			lines = append(lines, n+" ready")
		}
	}
	o := f.newOp(p, "config")
	o.lines = lines
	defer f.delayConfig(p, o, "apply_config")
	if failed != "" {
		msg := "menu_failed: " + failed + " failed: E: Unable to locate package " + failed + " (apt-get exited 100)"
		rev := &Revision{ID: f.nextID(), CreatedAt: now, Status: "failed", Error: msg, Menu: raw}
		p.revisions = append(p.revisions, rev)
		o.State, o.Error = "error", msg
		f.event(p, "config.failed", "", "revision failed: "+msg)
		writeJSON(w, http.StatusAccepted, map[string]string{"revision_id": rev.ID, "op_id": o.id})
		return nil
	}
	rev := &Revision{ID: f.nextID(), CreatedAt: now, Status: "applied", Menu: raw, AppliedAt: &now, BaseVersion: p.BaseVersion}
	p.revisions = append(p.revisions, rev)
	p.ConfigRevisionID = rev.ID
	f.event(p, "config.applied", "", "revision applied")
	writeJSON(w, http.StatusAccepted, map[string]string{"revision_id": rev.ID, "op_id": o.id})
	return nil
}

// delayConfig holds a config op "running" in phase for ConfigDelay, then
// gives it back the state it was decided with (done or error). Called
// under f.mu, after the op's outcome is set.
func (f *Fake) delayConfig(p *project, o *op, phase string) {
	d := f.opts.ConfigDelay
	if d <= 0 {
		return
	}
	final, finalErr := o.State, o.Error
	o.State, o.Error, o.phase = "running", "", phase
	p.OpID = o.id
	go func() {
		time.Sleep(d)
		f.mu.Lock()
		defer f.mu.Unlock()
		o.State, o.Error, o.phase = final, finalErr, ""
		if p.OpID == o.id {
			p.OpID = ""
		}
	}()
}

// streamRunningLog is the log of an op still running: its lines one at a
// time across ConfigDelay, then the done event once the op has ended,
// with the state it ended in.
func (f *Fake) streamRunningLog(w http.ResponseWriter, o *op, lines []string, since int) *apiError {
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.WriteHeader(http.StatusOK)
	flusher, _ := w.(http.Flusher)
	send := func(s string) bool {
		if _, err := fmt.Fprint(w, s); err != nil {
			return false
		}
		if flusher != nil {
			flusher.Flush()
		}
		return true
	}
	step := f.opts.ConfigDelay / time.Duration(len(lines)+1)
	for i, line := range lines {
		seq := i + 1
		if seq <= since {
			continue
		}
		time.Sleep(step)
		b, _ := json.Marshal(map[string]any{"seq": seq, "line": line})
		if !send(fmt.Sprintf("id: %d\ndata: %s\n\n", seq, b)) {
			return nil
		}
	}
	deadline := time.Now().Add(f.opts.ConfigDelay + 5*time.Second)
	for {
		f.mu.Lock()
		st := o.State
		f.mu.Unlock()
		if (st != "running" && st != "pending") || time.Now().After(deadline) {
			send("event: done\ndata: {\"state\":\"" + st + "\"}\n\n")
			return nil
		}
		time.Sleep(20 * time.Millisecond)
	}
}
