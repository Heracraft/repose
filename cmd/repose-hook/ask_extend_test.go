package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/heracraft/repose/internal/guestd/questions"
)

// TestAskGrantExtension is DECISIONS I-2048: an ask that reaches past the
// machine's live grant asks the owner, where it used to answer "already"
// and exit 0 with nobody asked. A yes waits for the new grant; a no exits
// 5 and says the machine keeps the grant it had.
func TestAskGrantExtension(t *testing.T) {
	old, oldWait := pollWait, grantWait
	pollWait, grantWait = 1, 2*time.Second
	t.Cleanup(func() { pollWait, grantWait = old, oldWait })
	g := newGuestSide(t)
	dir := t.TempDir()
	withEnv(t, "REPOSE_HOOK_SOCKET", g.socket, "REPOSE_HOOK_AGENT", "", "REPOSE_AGENT", "", "REPOSE_CONNECTORS_DIR", dir)
	live := func(scope string, until time.Time) {
		body := `{"version":1,"connectors":{"grafana":{"id":"a1","kind":"grafana","transport":"local","grant":"live","grant_expires":"` +
			until.UTC().Format(time.RFC3339) + `","scope":"` + scope + `","state":"ok"}}}`
		if err := os.WriteFile(filepath.Join(dir, "mcp.json"), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	soon := time.Now().Add(7 * time.Hour).Truncate(time.Second)

	t.Run("a later end asks the owner, and a yes waits for the new grant", func(t *testing.T) {
		live("editor", soon)
		n := g.distinctAsked()
		done, out, errb := ask([]string{"--grant", "grafana", "--scope", "editor", "--for", "24h", "deploy"}, make(chan os.Signal))
		q := openGrantQ(t, g, "editor")
		if g.distinctAsked() != n+1 || q.GrantDurationS != 24*3600 {
			t.Fatalf("asked %+v", q)
		}
		_ = g.store.Answer(q.ID, questions.StateAnswered, "granted")
		go func() {
			time.Sleep(300 * time.Millisecond)
			live("editor", time.Now().Add(24*time.Hour))
		}()
		c := waitExit(t, done)
		t.Logf("exit %d stdout %q stderr %q", c, out, errb)
		if c != ExitOK || out.Len() != 0 || strings.Contains(errb.String(), soon.UTC().Format("15:04")+" UTC") {
			t.Fatalf("exit %d stderr %q", c, errb)
		}
	})
	t.Run("no scope named: an extension of the grant it has", func(t *testing.T) {
		live("editor", soon)
		done, _, errb := ask([]string{"--grant", "grafana", "--for", "24h", "deploy"}, make(chan os.Signal))
		q := openQ(t, g)
		if q.GrantScope != "" {
			t.Fatalf("asked %+v", q)
		}
		_ = g.store.Answer(q.ID, questions.StateCancelled, "")
		c := waitExit(t, done)
		t.Logf("exit %d stderr %q", c, errb)
		if c != ExitCancelled || !strings.Contains(errb.String(), "keeps the grafana connector (editor) until") {
			t.Fatalf("exit %d stderr %q", c, errb)
		}
	})
	t.Run("a no keeps the grant it had: exit 5", func(t *testing.T) {
		live("editor", soon)
		done, _, errb := ask([]string{"--grant", "grafana", "--for", "12h", "deploy"}, make(chan os.Signal))
		q := openQ(t, g)
		_ = g.store.Answer(q.ID, questions.StateCancelled, "")
		c := waitExit(t, done)
		t.Logf("exit %d stderr %q", c, errb)
		if c != ExitCancelled || !strings.Contains(errb.String(), "did not grant grafana") || !strings.Contains(errb.String(), "keeps the grafana connector (editor) until") {
			t.Fatalf("exit %d stderr %q", c, errb)
		}
	})
	t.Run("a yes whose grant never reaches the machine: exit 1", func(t *testing.T) {
		live("editor", soon)
		done, _, errb := ask([]string{"--grant", "grafana", "--for", "24h", "deploy"}, make(chan os.Signal))
		q := openQ(t, g)
		_ = g.store.Answer(q.ID, questions.StateAnswered, "granted")
		if c := waitExit(t, done); c != ExitError || !strings.Contains(errb.String(), "has not reached this machine") {
			t.Fatalf("exit %d stderr %q", c, errb)
		}
	})
	t.Run("a grant that covers the ask: exit 0 at once, nobody asked", func(t *testing.T) {
		live("editor", soon)
		n := g.distinctAsked()
		for _, args := range [][]string{
			{"--grant", "grafana", "--for", "7h", "deploy"},
			{"--grant", "grafana", "--scope", "editor", "--for", "2h", "deploy"},
			{"--grant", "grafana", "deploy"},
		} {
			done, _, errb := ask(args, make(chan os.Signal))
			if c := waitExit(t, done); c != ExitOK || !strings.Contains(errb.String(), "already") || g.distinctAsked() != n {
				t.Fatalf("%v: exit %d stderr %q", args, c, errb)
			}
		}
	})
}

// openQ is the one open question, waiting for it to reach guestd.
func openQ(t *testing.T, g *guestSide) questions.Question {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if p := g.store.List(func(q questions.Question) bool { return q.Open() }); len(p) > 0 {
			return p[0]
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("the ask never reached guestd")
	return questions.Question{}
}
