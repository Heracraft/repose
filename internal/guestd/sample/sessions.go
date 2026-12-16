package sample

import (
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/heracraft/repose/internal/multiplexer"
)

// sessionsFile is each tmux agent window's conversation id, as the
// window's own hooks reported it, for the restart reopen
// (repose-tmux-save, DECISIONS I-1772). One line per window: the window
// name, the unit separator \037, the id. In the run directory, root's
// and 0644, so the dev user's save reads it and cannot write it.
const sessionsFile = "agent-sessions"

// RecordSession keeps a window's conversation id with the agent process
// whose hook sent it (ENG-259). An id that is not one is dropped.
func (w *Watcher) RecordSession(window, proc, id string) {
	if window == "" || !sessionShape.MatchString(id) {
		return
	}
	w.mu.Lock()
	rec := w.hooks[window]
	if rec.RootSession != "" && len(rec.ActiveSessions) > 0 && id != rec.RootSession {
		w.mu.Unlock()
		return
	}
	if rec.Session == id && rec.SessionProc == proc {
		w.mu.Unlock()
		return
	}
	rec.Session, rec.SessionProc = id, proc
	if rec.Kind == "" {
		// A session hook before any other: the record carries the id
		// alone, and states nothing.
		rec.Kind, rec.At = kindQuiet, w.now()
	}
	w.hooks[window] = rec
	w.saveHooks()
	w.keepSessionsLocked()
	w.mu.Unlock()
}

// WindowAgentProc is a tmux window's agent process as "pid:starttime",
// "" when there is no such window, its process is not found yet, or the
// process it found has ended (a claude restarted in the window between
// two refreshes is not a second agent; cr-registry F5).
func (w *Watcher) WindowAgentProc(window string) string {
	w.mu.Lock()
	ws := w.windows[window]
	id := ""
	if ws != nil && ws.source == multiplexer.Tmux {
		id = ws.agentID
	}
	w.mu.Unlock()
	if pid, start, ok := splitProcKey(id); !ok || w.procStart(pid) != start {
		return ""
	}
	return id
}

// keepSessionsLocked writes sessionsFile when its body changed; called
// with mu held, so two writers never land out of order (a tmpfs write,
// as saveHooks makes under the lock; cr-registry F1).
func (w *Watcher) keepSessionsLocked() {
	if body, write := w.sessionsLocked(); write {
		w.writeSessionsLocked(body)
	}
}

// sessionsLocked is sessionsFile's body and whether it must be written;
// called with mu held. A window is in it while its recorded id came from
// the agent process the window runs now (or from a hook whose process
// was not found).
func (w *Watcher) sessionsLocked() (string, bool) {
	var lines []string
	for name, ws := range w.windows {
		if ws.source != multiplexer.Tmux {
			continue
		}
		rec, ok := w.hooks[name]
		if !ok || rec.Session == "" {
			continue
		}
		if rec.SessionProc != "" && rec.SessionProc != ws.agentID {
			continue
		}
		lines = append(lines, name+"\x1f"+rec.Session+"\n")
	}
	sort.Strings(lines)
	body := strings.Join(lines, "")
	if w.sessionsWritten && body == w.sessionsBody {
		return "", false
	}
	w.sessionsBody, w.sessionsWritten = body, true
	return body, true
}

// writeSessions replaces sessionsFile. Best effort: without it the save
// falls back to the pane option for one release, then reopens the window
// on the folder's newest conversation.
func (w *Watcher) writeSessionsLocked(body string) {
	dir := w.paths.RunDir()
	tmp := filepath.Join(dir, sessionsFile+".tmp")
	if os.MkdirAll(dir, 0o755) != nil || os.WriteFile(tmp, []byte(body), 0o644) != nil || os.Chmod(tmp, 0o644) != nil ||
		os.Rename(tmp, filepath.Join(dir, sessionsFile)) != nil {
		w.sessionsWritten = false
		w.log.Debug("could not keep the agent windows' sessions", "event", "agent_state", "reason", "write")
	}
}
