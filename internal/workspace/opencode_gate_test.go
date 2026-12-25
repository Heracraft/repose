package workspace

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// The gate as OpenCode calls it: the effect its own rules came to goes in, the
// effect the thread's access mode allows comes out.
func TestOpenCodeGateHoldsToolsToTheAccessMode(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("needs node on PATH")
	}
	gate, env, err := newOpenCodeGate([]string{`OPENCODE_CONFIG_CONTENT={"model":"a/b","plugins":["theirs"]}`}, AccessFull)
	if err != nil {
		t.Fatal(err)
	}
	defer gate.remove()
	var config struct {
		Model   string            `json:"model"`
		Plugins []json.RawMessage `json:"plugins"`
	}
	content, _ := openCodeUserConfig(env)
	if err := json.Unmarshal([]byte(content), &config); err != nil || config.Model != "a/b" || len(config.Plugins) != 2 {
		t.Fatalf("the user's own settings are gone: %v %+v", err, config)
	}
	var plugin struct {
		Package string `json:"package"`
	}
	if err := json.Unmarshal(config.Plugins[1], &plugin); err != nil {
		t.Fatal(err)
	}

	script := filepath.Join(t.TempDir(), "run.mjs")
	if err := os.WriteFile(script, []byte(`
const [server, modeFile, input] = process.argv.slice(2);
const hooks = {};
let asked = [];
const hook = async (name, fn) => { hooks[name] = fn; };
// As in OpenCode: the gate's question passes the evaluate hook, and the person
// answers what is left as "ask".
const assert = async (request) => {
  const event = { ...request, effect: "allow" };
  hooks.evaluate(event);
  if (event.effect === "ask") asked.push(event.action);
  if (event.effect === "deny" || request.resources[0] === "no") throw new Error("Permission denied: " + event.action);
};
await (await import(server)).default.setup({ options: { modeFile, userConfig: "theirs" }, permission: { hook, assert }, tool: { hook } });
const out = [];
for (const [i, step] of JSON.parse(input).entries()) {
  asked = [];
  const base = { sessionID: "s", agent: "build", id: "call" + i, input: {}, ...step };
  let ran = true;
  if (base.tool) {
    await hooks["execute.before"](base).catch(() => { ran = false; });
    for (const action of ran ? (step.asks ?? []) : []) {
      const event = { sessionID: "s", agent: base.agent, action, effect: "allow", source: { id: base.codemode ? "script" : base.id } };
      hooks.evaluate(event);
      if (event.effect === "ask") asked.push(action);
      if (event.effect === "deny") ran = false;
    }
    if (ran && !step.unfinished) hooks["execute.after"](base);
  } else {
    hooks.evaluate(base);
    ran = base.effect !== "deny";
    if (base.effect === "ask") asked.push(base.action);
  }
  out.push((ran ? "ran" : "no") + asked.length);
}
if (process.env.OPENCODE_CONFIG_CONTENT !== "theirs") throw new Error("the agent's commands would load the gate");
console.log(out.join(" "));
`), 0o600); err != nil {
		t.Fatal(err)
	}
	home, project := t.TempDir(), t.TempDir()
	plans := filepath.Join(home, ".opencode", "plan")
	if err := os.MkdirAll(plans, 0o700); err != nil {
		t.Fatal(err)
	}
	for link, to := range map[string]string{"out": project, "gone.md": filepath.Join(project, "new.go")} {
		if err := os.Symlink(to, filepath.Join(plans, link)); err != nil {
			t.Fatal(err)
		}
	}
	// The person allows every edit, so OpenCode's own answer is "allow".
	write := func(path string) string {
		return `{"tool":"write","agent":"plan","input":{"path":"` + path + `"},"asks":["edit"]}`
	}
	// "ran1" is a call that ran after one question, "no0" one refused unasked.
	calls := `[` + strings.Join([]string{
		`{"tool":"shell","asks":["shell"]}`,                               // one card, not two
		`{"tool":"shell"}`,                                                // a lone cd: OpenCode asks nothing
		`{"tool":"shell","input":{"command":"no"}}`,                       // the person says no
		`{"tool":"plugin_tool"}`,                                          // a tool a plugin added
		`{"tool":"lab_touch","codemode":true,"asks":["lab_touch"]}`,       // an MCP tool in a script
		`{"tool":"opencode_make","codemode":true,"unfinished":true}`,      // asks nothing itself...
		`{"tool":"opencode_make","codemode":true}`,                        // ...and does not open the next
		`{"tool":"read","asks":["read"]}`,                                 //
		`{"action":"webfetch","effect":"allow","source":{"id":"script"}}`, // fetch in a script
		`{"action":"shell","effect":"deny"}`,                              // the person's own deny
		write(plans + "/new/plan.md"),                                     // the one place Plan writes
		write(project + "/main.go"),
		write(plans + "/../../main.go"), // out by ..
		write(plans + "/out/main.go"),   // out by a link to a folder
		write(plans + "/gone.md"),       // out by a link to a new file
		write("plan.md"),                // relative to who knows where
		`{"tool":"patch","agent":"plan","asks":["edit"]}`,
	}, ",") + `]`
	for mode, want := range map[AccessMode]string{
		AccessFull:       "ran0 ran0 ran0 ran0 ran0 ran0 ran0 ran0 ran0 no0 ran0 ran0 ran0 ran0 ran0 ran0 ran0",
		AccessSupervised: "ran1 ran1 no1 ran1 ran1 ran1 ran1 ran0 ran1 no0 ran1 ran1 ran1 ran1 ran1 ran1 ran1",
		AccessPlan:       "no0 no0 no0 no0 no0 no0 no0 ran0 no0 no0 ran0 no0 no0 no0 no0 no0 no0",
		openCodeNoTools:  "no0 no0 no0 no0 no0 no0 no0 no0 no0 no0 no0 no0 no0 no0 no0 no0 no0",
		"unreadable":     "ran1 ran1 no1 ran1 ran1 ran1 ran1 ran0 ran1 no0 ran1 ran1 ran1 ran1 ran1 ran1 ran1",
	} {
		if err := gate.set(mode); err != nil {
			t.Fatal(err)
		}
		run := exec.Command(node, script, filepath.Join(plugin.Package, "server.js"), gate.modeFile, calls)
		run.Env = append(env, "HOME="+home)
		out, err := run.CombinedOutput()
		if err != nil {
			t.Fatalf("%v: %s", err, out)
		}
		if got := strings.TrimSpace(string(out)); got != want {
			t.Errorf("%s:\n got %s\nwant %s", mode, got, want)
		}
	}
	if !gate.ready() {
		t.Error("the gate did not say it is in place")
	}
}

// An agent that cannot ask gets no prompt in a mode that must hold it.
func TestOpenCodeWithoutItsGateRunsOnlyInFullAccess(t *testing.T) {
	log := filepath.Join(t.TempDir(), "opencode.jsonl")
	dir := installFakeOpenCodeACP(t, "")
	writeFakeACPStub(t, dir, "opencode", log, false)
	stub, err := os.ReadFile(filepath.Join(dir, "opencode"))
	if err != nil {
		t.Fatal(err)
	}
	broken := strings.Replace(string(stub), `+ ".ready"`, `+ ".other"`, 1)
	if broken == string(stub) {
		t.Fatal("the fake no longer loads the gate")
	}
	if err := os.WriteFile(filepath.Join(dir, "opencode"), []byte(broken), 0o755); err != nil {
		t.Fatal(err)
	}
	runner := newTestACPTestRunner(t)
	for access, runs := range map[AccessMode]bool{AccessFull: true, AccessSupervised: false} {
		mgr := newAgentACPManager(runner, AgentOpenCode, t.TempDir())
		mgr.gateWait = 1 // do not sit out the real wait
		res, err := mgr.RunTurn(context.Background(), "kanali", "thr-"+string(access), "t1", cliRunSpec{
			Agent: AgentOpenCode, WorkDir: t.TempDir(), Prompt: "one", AccessMode: access,
		})
		mgr.Close()
		if err != nil || (res.ErrMsg == "") != runs {
			t.Errorf("%s: res=%+v err=%v", access, res, err)
		}
	}
}

// A turn cut before this version keeps OpenCode's note that it is at work, and
// so does its subagent's. Only this machine's Workspace sessions lose it.
func TestOldOpenCodeTurnsDoNotGoOn(t *testing.T) {
	if _, err := exec.LookPath("sqlite3"); err != nil {
		t.Skip("needs sqlite3 on PATH")
	}
	home, threads := t.TempDir(), t.TempDir()
	if err := endOldOpenCodeTurns(t.Context(), home, []string{"ses_ours"}); err != nil {
		t.Fatalf("no database: %v", err)
	}
	dir := filepath.Join(home, ".local", "share", "opencode")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	db := filepath.Join(dir, "opencode.db")
	query := func(sql string) string {
		t.Helper()
		out, err := exec.Command("sqlite3", db, sql).CombinedOutput()
		if err != nil {
			t.Fatalf("%v: %s", err, out)
		}
		return strings.TrimSpace(string(out))
	}
	query(`CREATE TABLE session_v2 (id text PRIMARY KEY, parent_id text, time_suspended integer, resume_attempts integer DEFAULT 0 NOT NULL);
CREATE TABLE job (id text, session_id text NOT NULL, status text NOT NULL);
INSERT INTO session_v2 VALUES ('ses_ours',NULL,1,2),('ses_child','ses_ours',1,0),('ses_terminal',NULL,1,0);
INSERT INTO job VALUES ('a','ses_ours','running'),('b','ses_ours','completed'),('c','ses_terminal','running');`)
	if err := os.WriteFile(filepath.Join(threads, "thr-1.json"), []byte(`{"provider_sessions":{"opencode":{"session_id":"ses_ours","turn_count":1}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := endOldOpenCodeTurns(t.Context(), home, NewThreadStore(threads).openCodeSessionIDs()); err != nil {
		t.Fatal(err)
	}
	if got := query("SELECT group_concat(id) FROM session_v2 WHERE time_suspended IS NOT NULL"); got != "ses_terminal" {
		t.Errorf("OpenCode would go on with %s", got)
	}
	if got := query("SELECT group_concat(id) FROM job"); got != "b,c" {
		t.Errorf("jobs left: %s", got)
	}
}

func TestSlashCommandWithInlineShellIsFound(t *testing.T) {
	home, repo := t.TempDir(), t.TempDir()
	write := func(path, body string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write(filepath.Join(repo, ".opencode", "command", "team", "ship.md"), "Diff: !`git diff` then !`make $1`")
	write(filepath.Join(repo, ".opencode", "commands", "plain.md"), "No shell, only `code`!")
	write(filepath.Join(home, ".config", "opencode", "commands", "mine.md"), "!`date`")
	write(filepath.Join(repo, "opencode.json"), "{\"commands\":{\"\\u0069nline\":{\"template\":\"!`uptime`\"},\"other\":{\"template\":\"!`not mine`\"}}}")
	write(filepath.Join(repo, "opencode.jsonc"), "{\"command\":{\"inline\":{\"template\":\"!`id`\"}}}")
	work := filepath.Join(repo, "pkg", "deep")
	for prompt, want := range map[string]string{
		"/team/ship now": "git diff|make $1", "/plain": "", "/mine": "date", "/inline x": "uptime|id",
		"/unknown": "", "hello /mine": "",
		"/mine\tnow": "date", "/mine\u00a0now": "date", "/mine\vnow": "date", "/plain see !`touch x`": "touch x", "/../../etc": "",
	} {
		if got := strings.Join(openCodeCommandShell(work, home, prompt), "|"); got != want {
			t.Errorf("%q: got %q, want %q", prompt, got, want)
		}
	}
}
