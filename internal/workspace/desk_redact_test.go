package workspace

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// An agent writes desk notes and handoff lines in its own words, and those can
// quote a secret. None reaches the answer, the thread list or the disk.
func TestRedactDeskNotesAndHandoffLines(t *testing.T) {
	g := newDeskRig(t)
	const (
		named  = "planted-named-secret-775533"
		bearer = "plantedBearerToken0123456789abcdef"
		oauth  = "plantedOAuthAccess0123456789"
	)
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "DB_PASS"), []byte(named), 0o400); err != nil {
		t.Fatal(err)
	}
	g.s.runner.SetRedactor(NewWorkspaceRedactor(dir))

	secrets := []string{named, bearer, oauth}
	clean := func(where, s string) {
		t.Helper()
		for _, secret := range secrets {
			// A cut through a secret must not leave its first half either.
			if strings.Contains(s, secret) || strings.Contains(s, secret[:16]) {
				t.Errorf("%s holds a secret: %s", where, s)
			}
		}
	}
	lines := []string{
		"The database takes " + named + " now.",
		"Send Authorization: Bearer " + bearer + " with it.",
		"It answered access_token=" + oauth + " and stopped.",
		// The limit falls inside the secret.
		strings.Repeat("a ", (handoffAgentRunes-20)/2) + named,
	}
	for _, line := range lines {
		rec := g.do(http.MethodPut, "/threads/"+g.thread+"/handoff", HandoffRequest{Line: line})
		if rec.Code != http.StatusOK {
			t.Fatalf("handoff: %d %s", rec.Code, rec.Body)
		}
		clean("the handoff answer", rec.Body.String())
		sum := g.summary(g.thread)
		if sum.Handoff == nil || !strings.HasPrefix(sum.Handoff.Line, line[:8]) {
			t.Fatalf("the words around the secret are gone: %+v", sum.Handoff)
		}
		clean("the thread list", sum.Handoff.Line)

		rec = g.do(http.MethodPost, "/threads/"+g.thread+"/desk/items",
			DeskAddRequest{Kind: "file", Path: "src/ledger.mjs", Note: line})
		if rec.Code != http.StatusCreated {
			t.Fatalf("desk add: %d %s", rec.Code, rec.Body)
		}
		clean("the desk answer", rec.Body.String())
		for _, it := range g.desk(g.thread).Items {
			clean("the desk", it.Note)
		}
	}

	// The first sentence of a reply stands for a line the agent did not write.
	g.do(http.MethodPut, "/threads/"+g.thread+"/handoff", HandoffRequest{Clear: true})
	g.endTurn(g.thread, Turn{ID: "turn-1", AssistantMD: "I set the password to " + named + "."}, "")
	if h := g.summary(g.thread).Handoff; h == nil || h.Source != "reply" {
		t.Fatalf("no line from the reply: %+v", h)
	} else {
		clean("the reply's line", h.Line)
	}

	g.s.runner.FlushPersistence()
	err := filepath.WalkDir(g.threads, func(p string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		raw, err := os.ReadFile(p)
		clean(filepath.Base(p), string(raw))
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
}
