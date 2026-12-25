package workspace

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime/debug"
	"sync"
	"time"

	"github.com/heracraft/repose/internal/hold"
)

// What an agent wrote is read again by each daemon that comes. If one line of
// it ends the daemon, every next one would end on it too, and Workspace would be
// gone with all its threads. So a daemon leaves behind what it was doing, and
// the next one can tell which agent it was:
//
//   - After a crash the agents are read one at a time, each by its name. The one
//     that a daemon crashed on is set aside: that agent ends, its threads say
//     so, and everything else comes up.
//   - A daemon that was killed from outside in the middle of an agent may have
//     been unlucky, or the reading took the machine's memory. The third time in
//     a row, that agent is set aside as well.
//   - When four daemons crash in a row, each soon after its start and all within
//     ten minutes, and it is no one agent's reading, all of them end. Agents at
//     work that nobody can see or stop are worse than a cut turn.
//
// A message that is sent again to an agent has a name here too.
const (
	guardCalm    = 10 * time.Second       // a daemon that lives this long after its start is well
	guardPause   = 300 * time.Millisecond // after an agent is read, for what the reading set off
	guardCrashed = 3                      // strikes for a crash, which is certain
	guardAside   = 3
	guardCrashes = 4
	guardDeaths  = 12
	guardRow     = 10 * time.Minute // deaths further apart are not in a row
	asideMax     = 16 << 20
	asideFor     = 24 * time.Hour
)

const errHeldAside = "Workspace crashed on what this agent wrote and stopped the agent, send a message to go on"

const errHeldAll = "Workspace crashed several times and stopped its agents, send a message to go on"

const errMessageAside = "Workspace crashed on this message and did not send it"

type crashGuard struct {
	path  string
	dump  string // what Go writes when this process crashes; a kill writes nothing
	pause time.Duration

	mu      sync.Mutex
	doc     guardDoc
	careful bool // one at a time
	crashed bool // the daemon before this one crashed
}

type guardDoc struct {
	Open    bool           `json:"open"`  // no daemon has been well since
	Since   time.Time      `json:"since"` // the start of the first of them
	ID      string         `json:"id,omitempty"`
	Reading bool           `json:"reading,omitempty"` // ID is being read, and not only watched
	Strikes map[string]int `json:"strikes,omitempty"`
	Crashes int            `json:"crashes,omitempty"`
	Deaths  int            `json:"deaths,omitempty"`
}

// openCrashGuard reads what the daemon before left, and begins this one's own.
func openCrashGuard(dir string) *crashGuard {
	g := &crashGuard{path: filepath.Join(dir, "reading.json"), dump: filepath.Join(dir, "crash.txt"), pause: guardPause}
	if b, err := os.ReadFile(g.path); err == nil {
		_ = json.Unmarshal(b, &g.doc)
	}
	if st, err := os.Stat(g.dump); err == nil && st.Size() > 0 {
		g.crashed = true
		_ = os.Rename(g.dump, g.dump+".last")
	}
	g.careful = g.crashed || g.doc.Open
	if age := time.Since(g.doc.Since); !g.doc.Open || age < 0 || age > guardRow {
		g.doc = guardDoc{Since: time.Now(), ID: g.doc.ID, Reading: g.doc.Reading}
	} else {
		g.doc.Deaths++
	}
	if g.doc.Strikes == nil {
		g.doc.Strikes = map[string]int{}
	}
	if g.crashed {
		g.doc.Crashes++
	}
	switch id := g.doc.ID; {
	case id == "":
	case g.crashed:
		g.doc.Strikes[id] += guardCrashed
	case g.doc.Reading:
		g.doc.Strikes[id]++
	}
	g.doc.Open, g.doc.ID, g.doc.Reading = true, "", false
	g.save()
	g.forget()
	return g
}

// catchCrashes has Go write a crash of this process where the next one looks.
func (g *crashGuard) catchCrashes() {
	f, err := os.OpenFile(g.dump, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return
	}
	_ = debug.SetCrashOutput(f, debug.CrashOptions{})
	_ = f.Close()
}

func (g *crashGuard) save() {
	b, err := json.Marshal(g.doc)
	if err == nil && os.WriteFile(g.path+".new", b, 0o600) == nil {
		_ = os.Rename(g.path+".new", g.path)
	}
}

// alone runs read with id written down as what this daemon is at.
func (g *crashGuard) alone(id string, read func()) {
	g.mark(id, true)
	read()
	if g.crashed {
		g.mark(id, false)
		time.Sleep(g.pause)
	}
	g.mark("", false)
}

func (g *crashGuard) mark(id string, reading bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.doc.ID, g.doc.Reading = id, reading
	g.save()
}

// aside returns what the threads of id say when it is not read or sent again, ""
// when it is.
func (g *crashGuard) aside(id, own string) string {
	g.mu.Lock()
	defer g.mu.Unlock()
	switch {
	case g.doc.Strikes[id] >= guardAside:
		return own
	case g.hopeless():
		return errHeldAll
	}
	return ""
}

func (g *crashGuard) hopeless() bool {
	return g.doc.Crashes >= guardCrashes || g.doc.Deaths >= guardDeaths
}

// well ends the count: this daemon came up and stays.
func (g *crashGuard) well() {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.doc = guardDoc{}
	g.save()
}

// setAside ends the agent in dir without reading what it wrote. Its files stay
// for whoever looks for the fault: on the tmpfs and nowhere else, 16 MiB of the
// newest, until the next one is set aside, a day has passed or the machine stops.
func (r *ThreadRunner) setAside(dir, why string) {
	hold.Kill(dir)
	t := readHeldNotes(hold.PeekNotes(dir))
	turns := 0
	for _, n := range t.open {
		if r.openHeldTurn(n, t.steers[n.Turn], false) {
			r.endHeldTurn(n, t.steers[n.Turn], why)
			turns++
		}
	}
	r.held.log.Error("an agent was set aside", "event", "held_aside", "agent_dir", filepath.Base(dir), "turns", turns,
		"crashes", r.held.guard.doc.Crashes, "deaths", r.held.guard.doc.Deaths)
	kept := r.held.guard.kept()
	_ = os.RemoveAll(kept)
	hold.Shorten(dir, asideMax)
	now := time.Now()
	if os.Rename(dir, kept) != nil {
		_ = os.RemoveAll(dir)
	}
	_ = os.Chtimes(kept, now, now)
	time.AfterFunc(asideFor+time.Minute, r.held.guard.forget)
}

func (g *crashGuard) kept() string { return filepath.Join(filepath.Dir(g.path), "aside") }

// forget removes what was set aside a day ago.
func (g *crashGuard) forget() {
	if st, err := os.Stat(g.kept()); err == nil && time.Since(st.ModTime()) > asideFor {
		_ = os.RemoveAll(g.kept())
		_ = os.Remove(g.dump + ".last")
	}
}
