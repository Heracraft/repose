package workspace

import (
	"encoding/json"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"
)

// saveScrubbed writes what SaveThread writes, with turns and without.
func TestSaveScrubbedWritesTheSameFile(t *testing.T) {
	s := NewThreadStore(t.TempDir())
	for _, n := range []int{0, 1, 2, 40} {
		td := longThread(n)
		td.Queue = []QueuedMessage{{ID: "q", Text: `a "turns":[] in words <&>`}}
		rec := persistedThreadRecord{Detail: normalizeThreadDetail(td), PendingPriorContext: "x", TitleManual: true}
		p, _ := s.threadPath(td.ID)
		if err := s.SaveThread(rec); err != nil {
			t.Fatal(err)
		}
		want, _ := os.ReadFile(p)
		if err := s.saveScrubbed(rec); err != nil {
			t.Fatal(err)
		}
		if got, _ := os.ReadFile(p); string(got) != string(want) {
			t.Errorf("%d turns: the files differ", n)
		}
	}
	// A newer daemon's field stays (I-2705).
	p, _ := s.threadPath("thr-light")
	raw, _ := os.ReadFile(p)
	if err := os.WriteFile(p, []byte(strings.Replace(string(raw), `"version":`, `"from_the_future":7,"version":`, 1)), 0o600); err != nil {
		t.Fatal(err)
	}
	rec, ok := s.LoadThread("thr-light", "m")
	if !ok {
		t.Fatal("the thread did not load")
	}
	if err := s.saveScrubbed(rec); err != nil {
		t.Fatal(err)
	}
	if raw, _ = os.ReadFile(p); !strings.Contains(string(raw), `"from_the_future":7`) {
		t.Error("a field of a newer daemon is gone")
	}
}

func onDisk(t *testing.T, r *ThreadRunner, id string) ThreadDetail {
	t.Helper()
	p, _ := r.store.threadPath(id)
	raw, err := os.ReadFile(p)
	var rec persistedThreadRecord
	if err == nil {
		err = json.Unmarshal(raw, &rec)
	}
	if err != nil {
		t.Fatal(err)
	}
	return rec.Detail
}

// A huge thread at work rests between saves. Nothing else waits for it, its own
// flush does not wait, and the end of its turn is saved at once.
func TestAHugeThreadAtWorkIsSavedLessOften(t *testing.T) {
	dir := t.TempDir()
	saveLong(t, dir, 3)
	srv, m, _ := lightServer(t, dir, "")
	r := srv.runner
	k := threadKey(m, "thr-light")
	r.loadThreadOnce(r.store, m, "thr-light")

	set := func(title string) {
		r.mu.Lock()
		r.managed[k].Title = title
		r.markPersistDirtyLocked(m, "thr-light")
		r.mu.Unlock()
	}
	r.mu.Lock()
	r.active[k] = &activeRun{turnID: "turn-2", cancel: func() {}, io: &agentIO{hold: &heldIO{}}}
	r.restUntil[k] = time.Now().Add(time.Hour)
	r.mu.Unlock()

	set("first")
	time.Sleep(100 * time.Millisecond)
	if got := onDisk(t, r, "thr-light").Title; got == "first" {
		t.Error("it was saved while it rests")
	}
	r.flushThread(m, "another")
	if got := onDisk(t, r, "thr-light").Title; got == "first" {
		t.Error("another thread's flush waited for it")
	}
	r.flushThread(m, "thr-light")
	if got := onDisk(t, r, "thr-light").Title; got != "first" {
		t.Errorf("its own flush left %q on disk", got)
	}

	r.mu.Lock()
	r.restUntil[k] = time.Now().Add(150 * time.Millisecond)
	r.mu.Unlock()
	set("second")
	waitUntil(t, "it was not saved after its rest", func() bool { return onDisk(t, r, "thr-light").Title == "second" })

	r.mu.Lock()
	r.restUntil[k] = time.Now().Add(time.Hour)
	r.active[k].io.hold.turns = map[string]*heldTurn{"turn-2": {gap: true}}
	r.mu.Unlock()
	set("journal full")
	waitUntil(t, "it rested with a full journal", func() bool { return onDisk(t, r, "thr-light").Title == "journal full" })

	r.mu.Lock()
	r.restUntil[k] = time.Now().Add(time.Hour)
	delete(r.active, k)
	r.mu.Unlock()
	set("third")
	waitUntil(t, "a thread at rest was not saved at once", func() bool { return onDisk(t, r, "thr-light").Title == "third" })

	r.mu.Lock()
	r.active[k] = &activeRun{turnID: "turn-2", cancel: func() {}, io: &agentIO{hold: &heldIO{}}}
	r.restUntil[k] = time.Now().Add(time.Hour)
	r.mu.Unlock()
	set("fourth")
	r.FlushPersistence()
	if got := onDisk(t, r, "thr-light").Title; got != "fourth" {
		t.Errorf("a full flush left %q on disk", got)
	}
	r.mu.Lock()
	delete(r.active, k)
	r.mu.Unlock()
}

// What is saved is what is in memory, also after some turns changed and some did not.
func TestSavedThreadFollowsEachChange(t *testing.T) {
	dir := t.TempDir()
	saveLong(t, dir, 12)
	srv, m, _ := lightServer(t, dir, "")
	r := srv.runner
	k := threadKey(m, "thr-light")
	r.loadThreadOnce(r.store, m, "thr-light")
	change := func(f func(*ThreadDetail)) {
		r.mu.Lock()
		f(r.managed[k])
		r.markPersistDirtyLocked(m, "thr-light")
		want := cloneThreadDetail(r.managed[k])
		r.mu.Unlock()
		r.FlushPersistence()
		if got := onDisk(t, r, "thr-light"); !reflect.DeepEqual(got.Turns, want.Turns) || got.CreatedAt != want.CreatedAt {
			t.Error("the file is not the thread")
		}
	}
	change(func(td *ThreadDetail) { td.Turns[4].Steps[0].Output = "other" })
	change(func(td *ThreadDetail) { td.Turns = append(td.Turns, Turn{ID: "turn-12", Index: 12, Streaming: true}) })
	change(func(td *ThreadDetail) {
		td.Turns[12].Steps = append(td.Turns[12].Steps, ToolStep{ID: "n", Status: "running"})
	})
	change(func(td *ThreadDetail) { td.Turns = td.Turns[:6] })
}

func waitUntil(t *testing.T, failed string, ok func() bool) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); !ok(); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal(failed)
		}
	}
}

// Two journals can have an open turn of one thread. Taking up the second ends a
// stand-in, and leaves the channel of a run to the run: closing it here as well
// ended the daemon.
func TestTakingUpATurnClosesNoOtherRunsChannel(t *testing.T) {
	dir := t.TempDir()
	saveLong(t, dir, 2)
	srv, m, _ := lightServer(t, dir, "")
	r := srv.runner
	k := threadKey(m, "thr-light")
	r.loadThreadOnce(r.store, m, "thr-light")
	n := &heldNote{Turn: "turn-1", Start: &turnStart{Machine: m, Thread: "thr-light", Turn: "turn-1", Agent: AgentPi, At: time.Now()}}

	run := make(chan struct{})
	r.mu.Lock()
	r.active[k] = &activeRun{cancel: func() {}, turnID: "turn-0", done: run}
	r.mu.Unlock()
	r.endHeldTurn(n, nil, "gone")
	close(run) // as the run does when it ends

	standIn, closed := make(chan struct{}), 0
	r.mu.Lock()
	r.active[k] = &activeRun{cancel: func() {}, turnID: "turn-0", done: standIn, standIn: func() { closed++; close(standIn) }}
	r.mu.Unlock()
	r.endHeldTurn(n, nil, "gone")
	if closed != 1 {
		t.Errorf("the stand-in was ended %d times, want 1", closed)
	}
}
