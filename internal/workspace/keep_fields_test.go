package workspace

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The files of a daemon that a newer one wrote before this one was put back.
// Each is loaded and saved once here, and keeps what this daemon cannot read.
func TestAnOlderDaemonKeepsANewerOnesFields(t *testing.T) {
	home := t.TempDir()
	threads := filepath.Join(home, "threads")
	const id = "thr-0123456789ab"
	files := map[string]string{
		filepath.Join(threads, id+".json"): `{"version":1,"new_top":1,"detail":{"id":"` + id + `","machine":"m","agent":"claude","new_thread":{"a":[1]},
			"turns":[{"id":"t1","prompt":"p","new_turn":2,"steps":[{"id":"s1","kind":"bash","new_step":3}]}],"queue":[]}}`,
		filepath.Join(threads, "index.json"):        `{"version":1,"new_index":4,"threads":[{"id":"` + id + `","machine":"m","new_summary":5}]}`,
		filepath.Join(threads, "goals", id+".json"): `{"version":1,"new_record":6,"goal":{"lead_thread_id":"` + id + `","text":"x","new_goal":7,"steps":[{"title":"one","state":"todo","new_goal_step":8}]}}`,
		filepath.Join(home, "prefs.json"):           `{"new_prefs":9,"machines":{"m":{"default_agent":"codex","new_pref":10}}}`,
		filepath.Join(home, "triggers.json"):        `{"machines":{"m":{"new_machine":11,"triggers":[{"id":"trg-1","title":"nightly","new_trigger":12}]}}}`,
	}
	for path, body := range files {
		mustWriteFile(t, path, []byte(body))
	}

	store := NewThreadStore(threads)
	sums := store.LoadIndex("m")
	rec, ok := store.LoadThread(id, "m")
	if !ok || len(sums) != 1 {
		t.Fatalf("not loaded: %v %v", ok, sums)
	}
	rec.Detail.Turns = append(rec.Detail.Turns, Turn{ID: "t2", Prompt: "more"})
	if err := store.SaveThread(rec); err != nil {
		t.Fatal(err)
	}
	if err := store.SaveIndex(sums); err != nil {
		t.Fatal(err)
	}
	notifier := NewWorkspaceNotifier(filepath.Join(home, "prefs.json"))
	notifier.mu.Lock()
	err := notifier.savePrefsLocked()
	notifier.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	gov := NewGovernanceManager("m", false, nil)
	gov.ConfigureTriggersPersistence(filepath.Join(home, "triggers.json"))
	gov.mu.Lock()
	gov.savePersistedTriggersLocked()
	gov.mu.Unlock()
	fleet := NewFleetManager("m", t.TempDir(), false, NewEventBroker())
	runner := NewThreadRunner(fleet, gov, NewTranscriptScanner(home), NewEventBroker(), false)
	defer runner.Close()
	runner.configureGoals(threads)
	runner.saveGoal(fleet.LocalSlug(), id)

	for path, before := range files {
		after, err := os.ReadFile(path)
		if err != nil || !json.Valid(after) {
			t.Fatalf("%s: %v", filepath.Base(path), err)
		}
		for _, word := range strings.FieldsFunc(before, func(r rune) bool { return r == '"' }) {
			if strings.HasPrefix(word, "new_") && !strings.Contains(string(after), `"`+word+`"`) {
				t.Errorf("%s lost %s", filepath.Base(path), word)
			}
		}
	}
}
