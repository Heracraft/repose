package main

import (
	"bytes"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/heracraft/repose/internal/connectors"
	"github.com/heracraft/repose/internal/guestd/questions"
)

// TestAskGrant is `repose-ask --grant` (DECISIONS I-1852): the question
// carries the connector, scope and duration; the owner's grant arrives as
// a push, and the asker exits 0 once mcp.json shows it live; an unknown
// connector is exit 8 before anyone is asked; a denial is 5; the api's
// no_connector close is 8; a rate_limited close is 9 with the wait
// (I-2051); a second ask waits on the first question.
func TestAskGrant(t *testing.T) {
	old, oldWait := pollWait, grantWait
	pollWait, grantWait = 1, 3*time.Second
	t.Cleanup(func() { pollWait, grantWait = old, oldWait })
	g := newGuestSide(t)
	dir := t.TempDir()
	withEnv(t, "REPOSE_HOOK_SOCKET", g.socket, "REPOSE_HOOK_AGENT", "", "REPOSE_AGENT", "", "REPOSE_CONNECTORS_DIR", dir)
	writeConn := func(grant string) {
		body := `{"version":1,"connectors":{"grafana":{"id":"g1","kind":"grafana","transport":"local","grant":"` + grant + `","grant_expires":"` + time.Now().Add(time.Hour).UTC().Format(time.RFC3339) + `","scope":"viewer","state":"ok"}}}`
		if err := os.WriteFile(filepath.Join(dir, "mcp.json"), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	writeConn("none")

	t.Run("granted: exit 0, nothing on stdout", func(t *testing.T) {
		done, out, errb := ask([]string{"--grant", "grafana", "--scope", "viewer", "--for", "2h", "read", "the", "alerts"}, make(chan os.Signal))
		q := g.open(t)
		if q.Grant != "grafana" || q.GrantScope != "viewer" || q.GrantDurationS != 7200 || q.Text != "read the alerts" {
			t.Fatalf("asked %+v", q)
		}
		writeConn("live")
		_ = g.store.Answer(q.ID, questions.StateAnswered, "granted")
		c := waitExit(t, done)
		t.Logf("exit %d stdout %q stderr %q", c, out, errb)
		if c != ExitOK || out.Len() != 0 || !strings.Contains(errb.String(), "this machine has the grafana connector (viewer) until") {
			t.Fatalf("exit %d stdout %q stderr %q", c, out, errb)
		}
	})
	writeConn("none")
	t.Run("granted but the push never came: exit 1", func(t *testing.T) {
		done, _, errb := ask([]string{"--grant", "grafana", "why"}, make(chan os.Signal))
		q := g.open(t)
		_ = g.store.Answer(q.ID, questions.StateAnswered, "granted")
		if c := waitExit(t, done); c != ExitError || !strings.Contains(errb.String(), "has not reached this machine") {
			t.Fatalf("exit %d stderr %q", c, errb)
		}
	})
	t.Run("denied: exit 5", func(t *testing.T) {
		done, _, errb := ask([]string{"--grant", "grafana", "why"}, make(chan os.Signal))
		q := g.open(t)
		_ = g.store.Answer(q.ID, questions.StateCancelled, "")
		if c := waitExit(t, done); c != ExitCancelled || !strings.Contains(errb.String(), "the owner did not grant grafana") {
			t.Fatalf("exit %d stderr %q", c, errb)
		}
	})
	t.Run("the api knows no such connector: exit 8", func(t *testing.T) {
		done, _, errb := ask([]string{"--grant", "grafana", "why"}, make(chan os.Signal))
		q := g.open(t)
		_ = g.store.Answer(q.ID, questions.StateNoConnector, "")
		if c := waitExit(t, done); c != ExitNoConnector {
			t.Fatalf("exit %d stderr %q", c, errb)
		}
	})
	// ENG-388, I-1948: the api's reason for an ask it refused, or for a
	// tap whose grant it could not issue, is what the asker prints.
	t.Run("the api says why it refused the ask: exit 8, its words", func(t *testing.T) {
		done, _, errb := ask([]string{"--grant", "grafana", "why"}, make(chan os.Signal))
		q := g.open(t)
		_ = g.store.Answer(q.ID, questions.StateNoConnector, "acme/infra is not a repository the repose app reaches.")
		if c := waitExit(t, done); c != ExitNoConnector || !strings.Contains(errb.String(), "repose-ask: acme/infra is not a repository") {
			t.Fatalf("exit %d stderr %q", c, errb)
		}
	})
	t.Run("the tap's grant was refused: exit 5, its words", func(t *testing.T) {
		done, _, errb := ask([]string{"--grant", "grafana", "why"}, make(chan os.Signal))
		q := g.open(t)
		_ = g.store.Answer(q.ID, questions.StateCancelled, "You cannot push to acme/infra.")
		if c := waitExit(t, done); c != ExitCancelled || !strings.Contains(errb.String(), "grafana was not granted: You cannot push to acme/infra.") {
			t.Fatalf("exit %d stderr %q", c, errb)
		}
	})
	t.Run("the api has one open already: exit 7", func(t *testing.T) {
		done, _, errb := ask([]string{"--grant", "grafana", "why"}, make(chan os.Signal))
		q := g.open(t)
		_ = g.store.Answer(q.ID, questions.StateDuplicate, "")
		if c := waitExit(t, done); c != ExitAskedNotAnswered || !strings.Contains(errb.String(), "another grant question") {
			t.Fatalf("exit %d stderr %q", c, errb)
		}
	})
	t.Run("over the api's ask limit: exit 9 with the wait", func(t *testing.T) {
		done, _, errb := ask([]string{"--grant", "grafana", "why"}, make(chan os.Signal))
		q := g.open(t)
		_ = g.store.Answer(q.ID, questions.StateRateLimited, "38")
		if c := waitExit(t, done); c != ExitRateLimited || !strings.Contains(errb.String(), "38") {
			t.Fatalf("exit %d stderr %q", c, errb)
		}
	})
	t.Run("not on this machine: exit 8, nobody asked", func(t *testing.T) {
		n := g.distinctAsked()
		done, _, errb := ask([]string{"--grant", "github", "why"}, make(chan os.Signal))
		c := waitExit(t, done)
		t.Logf("exit %d stderr %q", c, errb)
		if c != ExitNoConnector || !strings.Contains(errb.String(), "no connector named github") || g.distinctAsked() != n {
			t.Fatalf("exit %d stderr %q", c, errb)
		}
	})
	t.Run("one open question per connector", func(t *testing.T) {
		d1, _, _ := ask([]string{"--grant", "grafana", "first"}, make(chan os.Signal))
		q := g.open(t)
		d2, _, _ := ask([]string{"--grant", "grafana", "second"}, make(chan os.Signal))
		time.Sleep(300 * time.Millisecond)
		open := g.store.List(func(x questions.Question) bool { return x.Open() })
		if len(open) != 1 {
			t.Fatalf("%d open questions", len(open))
		}
		_ = g.store.Answer(q.ID, questions.StateCancelled, "")
		if waitExit(t, d1) != ExitCancelled || waitExit(t, d2) != ExitCancelled {
			t.Fatal("both askers should read the one answer")
		}
	})
	t.Run("a hostd without connectors: refused", func(t *testing.T) {
		g.noRelay = true
		defer func() { g.noRelay = false }()
		done, _, errb := ask([]string{"--grant", "grafana", "why"}, make(chan os.Signal))
		if c := waitExit(t, done); c != ExitError || !strings.Contains(errb.String(), "grant grafana on the dashboard") {
			t.Fatalf("exit %d stderr %q", c, errb)
		}
	})
	t.Run("a live grant of that scope: exit 0 at once, nobody asked", func(t *testing.T) {
		writeConn("live")
		defer writeConn("none")
		n := g.distinctAsked()
		done, _, errb := ask([]string{"--grant", "grafana", "--scope", "viewer", "why"}, make(chan os.Signal))
		c := waitExit(t, done)
		t.Logf("exit %d stderr %q", c, errb)
		if c != ExitOK || !strings.Contains(errb.String(), "(viewer) until") || g.distinctAsked() != n {
			t.Fatalf("exit %d stderr %q", c, errb)
		}
	})
	t.Run("a wider ask does not join a narrower open question", func(t *testing.T) {
		d1, _, _ := ask([]string{"--grant", "grafana", "--scope", "viewer", "read"}, make(chan os.Signal))
		q := openGrantQ(t, g, "viewer")
		d2, _, errb := ask([]string{"--grant", "grafana", "--scope", "editor", "change"}, make(chan os.Signal))
		c := waitExit(t, d2)
		t.Logf("exit %d stderr %q", c, errb)
		if c != ExitAskedNotAnswered || !strings.Contains(errb.String(), "another scope is open") {
			t.Fatalf("exit %d stderr %q", c, errb)
		}
		_ = g.store.Answer(q.ID, questions.StateCancelled, "")
		waitExit(t, d1)
	})
	t.Run("granted a narrower scope than asked: exit 1", func(t *testing.T) {
		done, _, errb := ask([]string{"--grant", "grafana", "--scope", "editor", "change"}, make(chan os.Signal))
		q := openGrantQ(t, g, "editor")
		writeConn("live") // the entry's scope is viewer
		defer writeConn("none")
		_ = g.store.Answer(q.ID, questions.StateAnswered, "granted")
		if c := waitExit(t, done); c != ExitError || !strings.Contains(errb.String(), "not editor") {
			t.Fatalf("exit %d stderr %q", c, errb)
		}
	})
	t.Run("usage is one line, --for over 24h says so, no reason never waits on stdin", func(t *testing.T) {
		var out, errb bytes.Buffer
		r, w := io.Pipe() // an agent's tool that holds stdin open
		defer w.Close()   //nolint:errcheck // test pipe
		if c := runAsk([]string{"--grant", "grafana"}, r, &out, &errb, make(chan os.Signal)); c != ExitUsage || strings.Count(errb.String(), "\n") > 2 {
			t.Fatalf("no reason: exit %d stderr %q", c, errb.String())
		}
		errb.Reset()
		if c := runAsk([]string{"--grant", "grafana", "--for", "25h", "why"}, strings.NewReader(""), &out, &errb, make(chan os.Signal)); c != ExitUsage || !strings.Contains(errb.String(), "--for is at most 24h") {
			t.Fatalf("--for 25h: exit %d stderr %q", c, errb.String())
		}
	})
	t.Run("invalid scope lists accepted scopes from mcp.json", func(t *testing.T) {
		done, _, errb := ask([]string{"--grant", "grafana", "--scope", "admin", "why"}, make(chan os.Signal))
		c := waitExit(t, done)
		if c != ExitUsage || !strings.Contains(errb.String(), "no scope admin") || !strings.Contains(errb.String(), "presets: viewer, editor") {
			t.Fatalf("exit %d stderr %q", c, errb.String())
		}
	})
	t.Run("usage", func(t *testing.T) {
		for _, args := range [][]string{
			{"--grant", "Bad_Name", "why"},
			{"--grant", "grafana", "--options", "a,b", "why"},
			{"--grant", "grafana", "--secret", "KEY", "why"},
			{"--grant", "grafana", "--for", "25h", "why"},
			{"--scope", "viewer", "why"},
			{"--grant", "grafana", "--scope", "admin", "why"},
			{"--cancel", "--grant", "grafana"},
		} {
			done, _, _ := ask(args, make(chan os.Signal))
			if got := waitExit(t, done); got != ExitUsage {
				t.Errorf("%v: exit %d", args, got)
			}
		}
	})
}

// TestGitCredential: the helper answers for a listed repository on the
// connector's host with the token file's value, and with nothing for any
// other, so git asks its next helper.
func TestGitCredential(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("REPOSE_CONNECTORS_DIR", dir)
	_ = os.MkdirAll(filepath.Join(dir, "github"), 0o755)
	_ = os.WriteFile(filepath.Join(dir, "github", "token"), []byte("ghs_abc\n"), 0o400)
	_ = os.WriteFile(filepath.Join(dir, "github", "repositories"), []byte("acme/app\nacme/api\n"), 0o444)
	run := func(in string, args ...string) string {
		var out, errb strings.Builder
		if c := gitCredential(args, strings.NewReader(in), &out, &errb); c != 0 {
			t.Fatalf("exit %d", c)
		}
		if errb.Len() > 0 {
			t.Fatalf("stderr %q with a token", errb.String())
		}
		return out.String()
	}
	if got := run("protocol=https\nhost=github.com\npath=acme/app.git\n", "github", "get"); got != "username=x-access-token\npassword=ghs_abc\n" {
		t.Fatalf("listed: %q", got)
	}
	for _, in := range []string{"protocol=https\nhost=github.com\npath=other/repo\n", "protocol=https\nhost=gitlab.com\npath=acme/app\n", "protocol=http\nhost=github.com\npath=acme/app\n", "protocol=https\nhost=github.com\n"} {
		if got := run(in, "github", "get"); got != "" {
			t.Errorf("%q answered %q", in, got)
		}
	}
	if got := run("protocol=https\nhost=github.com\npath=acme/app\n", "github", "store"); got != "" {
		t.Errorf("store answered %q", got)
	}
	if got := run("protocol=https\nhost=github.com\npath=acme/app\n", "nothere", "get"); got != "" {
		t.Errorf("unknown connector answered %q", got)
	}

	// No token: nothing on stdout, so git asks gh; the delivery's ask
	// line, when there is one (App mode, no grant; I-1910), on stderr.
	_ = os.Remove(filepath.Join(dir, "github", "token"))
	noToken := func() (string, string) {
		var out, errb strings.Builder
		if c := gitCredential([]string{"github", "get"}, strings.NewReader("protocol=https\nhost=github.com\npath=acme/app\n"), &out, &errb); c != 0 {
			t.Fatalf("exit %d", c)
		}
		return out.String(), errb.String()
	}
	if out, errs := noToken(); out != "" || errs != "" {
		t.Fatalf("no token, no ask line: stdout %q stderr %q", out, errs)
	}
	_ = os.WriteFile(filepath.Join(dir, "github", "ask"), []byte("ask line\n"), 0o444)
	if out, errs := noToken(); out != "" || !strings.Contains(errs, "--scope repo:edit:acme/app") || !strings.Contains(errs, "repo:read:acme/app") {
		t.Fatalf("no token, an ask line: stdout %q stderr %q", out, errs)
	}

	// Relayed GitHub mode: quit=1 and exact repo narrow scope with or without ask file (I-2088).
	_ = os.WriteFile(filepath.Join(dir, "mcp.json"), []byte(`{"version":1,"connectors":{"github":{"id":"g1","kind":"github","transport":"relay","grant":"none","state":"ok"}}}`), 0o644)
	if out, errs := noToken(); out != "quit=1\n" || !strings.Contains(errs, "no grant for the github connector") || !strings.Contains(errs, "--scope repo:edit:acme/app") {
		t.Fatalf("relayed no grant: stdout %q stderr %q", out, errs)
	}
	_ = os.Remove(filepath.Join(dir, "github", "ask"))
	if out, errs := noToken(); out != "quit=1\n" || !strings.Contains(errs, "does not reach acme/app") || !strings.Contains(errs, "--scope repo:edit:acme/app") || !strings.Contains(errs, "repo:read:acme/app") {
		t.Fatalf("relayed unreached repo: stdout %q stderr %q", out, errs)
	}
}

// openGrantQ waits for the open grant question at scope.
func openGrantQ(t *testing.T, g *guestSide, scope string) questions.Question {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if p := g.store.List(func(q questions.Question) bool { return q.Open() && q.Grant != "" && q.GrantScope == scope }); len(p) > 0 {
			return p[0]
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("the grant ask never reached guestd")
	return questions.Question{}
}

// TestCoversNarrow (DECISIONS I-1912): a live narrow grant answers an ask
// whose parts it holds, in any order or case; one it lacks is asked for.
func TestCoversNarrow(t *testing.T) {
	e := connectors.GuestEntry{Kind: connectors.KindCloudflare, Scope: "dns:edit:example.com,workers:edit"}
	for scope, want := range map[string]bool{
		"workers:read": true, "Workers:Edit": true, "dns:read:Example.com": true, "workers:edit,dns:edit:example.com": true,
		"r2:read": false, "dns:edit": false, "viewer": false,
	} {
		if got := covers(e, scope); got != want {
			t.Errorf("%q: %v, want %v", scope, got, want)
		}
	}
	if !covers(connectors.GuestEntry{Kind: connectors.KindCoolify, Scope: "full"}, "full") {
		t.Error("a preset does not cover itself")
	}
}
