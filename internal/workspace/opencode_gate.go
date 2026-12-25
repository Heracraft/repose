package workspace

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"
	"unicode"
)

// openCodeGateJS makes OpenCode keep to a thread's access mode. OpenCode's own
// default allows every tool, in its plan agent too, and the ACP mode names only
// an agent, so without this a turn in Ask first asks for nothing (I-2667).
//
// It holds each tool call, not only the calls OpenCode asks a permission for.
// The mode wins over a rule of the user's own that allows; their deny stays a
// deny in every mode (I-2670).
// OpenCode waits for its plugins before each model call and each tool call, so
// nothing runs ahead of it. A mode it cannot read is Ask first.
//
// It also takes back OpenCode's note that a session is at work (I-2669).
// OpenCode's background service, which starts when anybody types opencode,
// goes on with every session that has one. It cannot tell a session cut off
// yesterday from one this process works on now, so it would run a cut turn
// behind a card that says Interrupted, or a live one twice.
const openCodeGateJS = `import fs from "node:fs";
import os from "node:os";
import path from "node:path";

// Tools that read the project or only start another agent, whose tools meet the
// same gate. "execute" runs a script with no reach of its own: each tool, fetch
// and file write in it comes here by itself.
const OPEN = new Set(["read", "grep", "glob", "skill", "question", "todowrite", "subagent", "execute"]);
// The same for permissions. A command or an edit outside the project is asked
// about by itself, so external_directory adds no second question.
const OPEN_ACTIONS = new Set([...OPEN, "external_directory"]);

const PLAN = "Plan mode is active (read-only). Do not edit files, run commands, fetch pages or call MCP tools.";
const NONE = "This is a side question. Answer it without tools.";

function currentMode(file) {
  try {
    const raw = fs.readFileSync(file, "utf8").trim();
    if (raw === "full" || raw === "plan" || raw === "none") return raw;
  } catch {
    // fall through to asking
  }
  return "supervised";
}

async function keepSessionsHere(ctx, signal) {
  const { Database } = await import("bun:sqlite");
  const data = process.env.XDG_DATA_HOME || path.join(os.homedir(), ".local", "share");
  const db = new Database(path.resolve(data, "opencode", process.env.OPENCODE_DB || "opencode.db"), { readwrite: true });
  // Never wait for the lock: this runs on OpenCode's own thread, and it is
  // most often OpenCode that holds it.
  db.run("PRAGMA busy_timeout = 0");
  // Look first: a write takes the database's one lock even when nothing matches.
  const steps = [
    ["SELECT 1 FROM session_v2 WHERE id = ? AND time_suspended IS NOT NULL",
      "UPDATE session_v2 SET time_suspended = NULL, resume_attempts = 0 WHERE id = ?"],
    ["SELECT 1 FROM job WHERE session_id = ? AND status = 'running'",
      "DELETE FROM job WHERE session_id = ? AND status = 'running'"],
  ].map((pair) => pair.map((sql) => db.query(sql)));
  const seen = new Set();
  let timer;
  const flush = () => {
    timer = undefined;
    for (const id of seen) {
      try {
        for (const [has, clear] of steps) if (has.get(id)) clear.run(id);
        seen.delete(id);
      } catch {
        timer ??= setTimeout(flush, 20); // locked
      }
    }
  };
  for await (const event of ctx.event.subscribe({ signal })) {
    const id = event?.data?.sessionID;
    if (!id) continue;
    seen.add(id);
    if (event.type === "session.execution.started") flush();
    timer ??= setTimeout(flush, 200);
  }
}

// Where a write to file would land, links followed; undefined when that is not
// certain, as for a relative path or a link to nothing.
function landing(file) {
  if (typeof file !== "string" || !path.isAbsolute(file)) return undefined;
  let at = path.resolve(file);
  const rest = [];
  while (true) {
    try {
      return path.join(fs.realpathSync(at), ...rest);
    } catch {
      if (fs.lstatSync(at, { throwIfNoEntry: false }) || at === path.dirname(at)) return undefined;
      rest.unshift(path.basename(at));
      at = path.dirname(at);
    }
  }
}

// Plan writes in one folder, OpenCode's own for plans, and decides it here: an
// "allow" of the person's own would open the whole disk to the plan agent.
function inPlanFolder(event) {
  if (event.tool !== "edit" && event.tool !== "write") return false;
  const folder = path.join(fs.realpathSync(os.homedir()), ".opencode", "plan");
  return landing(folder) === folder && landing(event.input?.path)?.startsWith(folder + path.sep) === true;
}

export default {
  id: "repose-workspace-gate",
  async setup(ctx) {
    const { modeFile, userConfig } = ctx.options;
    // OpenCode has read this. What the agent runs from here on, and an OpenCode
    // that it starts for the person's terminal, get the person's own again.
    if (typeof userConfig === "string") process.env.OPENCODE_CONFIG_CONTENT = userConfig;
    else delete process.env.OPENCODE_CONFIG_CONTENT;
    const allowed = new Set(); // the calls a person let through
    // A script's own calls name the script when they ask, so they are known by
    // their tool. Not for these: a script can also ask for them without a call.
    const nested = (event, tool) => event.sessionID + " " + tool;
    const byScript = new Set(["shell", "edit", "webfetch"]);

    // Each call, whatever OpenCode makes of it. It asks no permission for a
    // tool that a plugin added, nor for a lone "cd", which may still redirect.
    await ctx.tool.hook("execute.before", async (event) => {
      const mode = currentMode(modeFile);
      if (mode === "full") return;
      if (mode === "none") throw new Error(NONE);
      if (OPEN.has(event.tool)) return;
      if (mode === "plan") {
        if (!inPlanFolder(event)) throw new Error(PLAN);
        allowed.add(event.id);
        return;
      }
      const command = event.input?.command;
      try {
        await ctx.permission.assert({
          sessionID: event.sessionID,
          agent: event.agent,
          action: event.tool,
          resources: [command ? String(command) : "*"],
          source: { type: "tool", messageID: event.messageID, id: event.id },
          metadata: { ...event.input, reposeGate: true },
        });
      } catch (error) {
        // A rule of the person's own says why. Their Deny on the card does not.
        throw new Error(error?.message?.startsWith("Permission") ? error.message : "Denied by user");
      }
      allowed.add(event.codemode ? nested(event, event.tool) : event.id);
    });
    await ctx.tool.hook("execute.after", (event) => {
      allowed.delete(event.codemode ? nested(event, event.tool) : event.id);
    });

    // What a call asks for on its way, after every rule: a deny stays a deny.
    await ctx.permission.hook("evaluate", (event) => {
      if (event.effect === "deny") return;
      const mode = currentMode(modeFile);
      if (mode === "full") return;
      const open = OPEN_ACTIONS.has(event.action);
      if (mode === "supervised") {
        // The gate's own question always reaches the person.
        if (event.metadata?.reposeGate) event.effect = "ask";
        else if (allowed.has(event.source?.id)) event.effect = "allow";
        else if (!byScript.has(event.action) && allowed.delete(nested(event, event.action))) event.effect = "allow";
        else if (!open) event.effect = "ask";
        return;
      }
      if (mode === "plan") {
        if (open && event.effect === "allow") return;
        if (event.action === "edit" && allowed.has(event.source?.id)) return;
      }
      event.message = mode === "plan" ? PLAN : NONE;
      event.effect = "deny";
    });
    fs.writeFileSync(modeFile + ".ready", "");
    // Not waited for: no turn depends on it.
    const stop = new AbortController();
    keepSessionsHere(ctx, stop.signal).catch(() => {});
    return () => stop.abort();
  },
};
`

// errCannotAsk ends a turn whose agent started without a way to ask, instead of
// running it as if the thread were in YOLO.
const errCannotAsk = "The agent started without a way to ask you, so your message did not run. Send it again."

// openCodeNoTools is the gate's mode for a side question, which no thread has.
const openCodeNoTools AccessMode = "none"

const openCodeConfigEnv = "OPENCODE_CONFIG_CONTENT"

// openCodeGate is one OpenCode process's gate: the file that holds its mode,
// and the one the gate writes when it is in place.
type openCodeGate struct{ modeFile string }

// newOpenCodeGate writes the gate and its first mode, and returns the
// environment that loads it into an OpenCode started with env.
func newOpenCodeGate(env []string, mode AccessMode) (*openCodeGate, []string, error) {
	sum := sha256.Sum256([]byte(openCodeGateJS))
	dir := filepath.Join(os.TempDir(), "repose-workspace-opencode-gate-"+hex.EncodeToString(sum[:6]))
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, nil, fmt.Errorf("write opencode gate: %w", err)
	}
	for name, body := range map[string]string{"package.json": `{"type":"module"}`, "server.js": openCodeGateJS} {
		path := filepath.Join(dir, name)
		if have, err := os.ReadFile(path); err == nil && string(have) == body {
			continue
		}
		tmp := fmt.Sprintf("%s.%d-%s.tmp", path, os.Getpid(), shortRandHex(4))
		if err := os.WriteFile(tmp, []byte(body), 0o600); err != nil {
			return nil, nil, fmt.Errorf("write opencode gate: %w", err)
		}
		if err := os.Rename(tmp, path); err != nil {
			_ = os.Remove(tmp)
			return nil, nil, fmt.Errorf("write opencode gate: %w", err)
		}
	}
	g := &openCodeGate{modeFile: filepath.Join(os.TempDir(), "repose-ws-opencode-mode-"+shortRandHex(8))}
	if err := g.set(mode); err != nil {
		return nil, nil, fmt.Errorf("write opencode mode: %w", err)
	}
	options := map[string]any{"modeFile": g.modeFile}
	if have, ok := openCodeUserConfig(env); ok {
		options["userConfig"] = have
	}
	env, err := withOpenCodePlugin(env, dir, options)
	if err != nil {
		g.remove()
		return nil, nil, err
	}
	return g, env, nil
}

// withOpenCodePlugin adds a plugin to OPENCODE_CONFIG_CONTENT, which OpenCode
// reads after every config file, and keeps what the user set there.
func withOpenCodePlugin(env []string, dir string, options map[string]any) ([]string, error) {
	config := map[string]any{}
	if have, _ := openCodeUserConfig(env); strings.TrimSpace(have) != "" {
		if err := json.Unmarshal([]byte(have), &config); err != nil {
			return nil, errors.New("OPENCODE_CONFIG_CONTENT is not valid JSON, so OpenCode cannot start in Workspace")
		}
	}
	plugins, _ := config["plugins"].([]any)
	config["plugins"] = append(plugins, map[string]any{"package": dir, "options": options})
	content, err := json.Marshal(config)
	if err != nil {
		return nil, err
	}
	return replaceOrAppendEnv(env, openCodeConfigEnv, string(content)), nil
}

func openCodeUserConfig(env []string) (string, bool) {
	for i := len(env) - 1; i >= 0; i-- { // the last one wins, as exec has it
		if v, ok := strings.CutPrefix(env[i], openCodeConfigEnv+"="); ok {
			return v, true
		}
	}
	return "", false
}

func (g *openCodeGate) set(mode AccessMode) error {
	if mode == "" {
		mode = AccessSupervised
	}
	return writeAtomicModeFile(g.modeFile, mode)
}

// waitReady reports whether OpenCode loaded the gate. A turn that must ask does
// not start without it.
func (g *openCodeGate) waitReady(ctx context.Context, limit time.Duration) bool {
	deadline := time.Now().Add(limit)
	for {
		if g.ready() {
			return true
		}
		if time.Now().After(deadline) {
			return false
		}
		select {
		case <-ctx.Done():
			return false
		case <-time.After(20 * time.Millisecond):
		}
	}
}

func (g *openCodeGate) ready() bool {
	_, err := os.Stat(g.modeFile + ".ready")
	return err == nil
}

func (g *openCodeGate) remove() {
	_ = os.Remove(g.modeFile)
	_ = os.Remove(g.modeFile + ".ready")
}

// endOldOpenCodeTurns takes back the notes that turns cut before the gate did
// it left behind, so OpenCode's background service does not go on with them
// (I-2669). OpenCode has no command for it. An older or newer database, or
// none, is left as it is.
func endOldOpenCodeTurns(ctx context.Context, homeDir string, sessionIDs []string) error {
	db := filepath.Join(homeDir, ".local", "share", "opencode", "opencode.db")
	if _, err := os.Stat(db); err != nil || len(sessionIDs) == 0 {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	// isSafeSessionID allows no quote, so an id cannot leave its string.
	cmd := exec.CommandContext(ctx, "sqlite3", "-bail", "-cmd", ".timeout 10000", db)
	cmd.Stdin = strings.NewReader(`BEGIN IMMEDIATE;
CREATE TEMP TABLE ours AS WITH RECURSIVE t(id) AS (
  SELECT id FROM session_v2 WHERE id IN ('` + strings.Join(sessionIDs, "','") + `')
  UNION SELECT s.id FROM session_v2 s JOIN t ON s.parent_id = t.id) SELECT id FROM t;
UPDATE session_v2 SET time_suspended = NULL, resume_attempts = 0 WHERE time_suspended IS NOT NULL AND id IN ours;
DELETE FROM job WHERE status = 'running' AND session_id IN ours;
COMMIT;
`)
	return cmd.Run()
}

var openCodeInlineShell = regexp.MustCompile("!`([^`]+)`")

// openCodeCommandShell returns the shell commands that a slash command runs
// before OpenCode sends it. OpenCode asks about none of them, and no plugin
// hook sees them, so the daemon reads what the person typed and the command's
// own text in the usual places: each .opencode folder up from the work folder,
// and the person's own. It is a help and no wall: a project's files can run
// code in OpenCode by other ways, a plugin first of all.
func openCodeCommandShell(workDir, homeDir, prompt string) []string {
	space := func(r rune) bool { return unicode.IsSpace(r) || r == '\uFEFF' } // as in JavaScript
	prompt = strings.TrimFunc(prompt, space)
	name, slash := strings.CutPrefix(prompt, "/")
	if i := strings.IndexFunc(name, space); i >= 0 {
		name = name[:i]
	}
	if !slash || name == "" || strings.Contains(name, "..") {
		return nil
	}
	dirs := []string{filepath.Join(homeDir, ".config", "opencode"), os.Getenv("OPENCODE_CONFIG_DIR")}
	for dir := workDir; dir != ""; dir = filepath.Dir(dir) {
		dirs = append(dirs, dir, filepath.Join(dir, ".opencode"))
		if dir == filepath.Dir(dir) {
			break
		}
	}
	var out []string
	add := func(text string) {
		for _, m := range openCodeInlineShell.FindAllStringSubmatch(text, -1) {
			out = append(out, m[1])
		}
	}
	add(prompt)
	for _, dir := range dirs {
		if dir == "" {
			continue
		}
		for _, folder := range []string{"command", "commands"} {
			if raw, err := os.ReadFile(filepath.Join(dir, folder, name+".md")); err == nil {
				add(string(raw))
			}
		}
		for _, file := range []string{"opencode.json", "opencode.jsonc"} {
			raw, err := os.ReadFile(filepath.Join(dir, file))
			if err != nil {
				continue
			}
			type command struct {
				Template string `json:"template"`
			}
			var config struct {
				Command  map[string]command `json:"command"`
				Commands map[string]command `json:"commands"`
			}
			if json.Unmarshal(raw, &config) == nil {
				add(config.Command[name].Template)
				add(config.Commands[name].Template)
			} else if strings.Contains(string(raw), `"`+name+`"`) { // comments in it
				add(string(raw))
			}
		}
	}
	return out
}
