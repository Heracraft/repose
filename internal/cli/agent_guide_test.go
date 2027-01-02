//go:build !desktopd

package cli

import (
	"flag"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"
)

// The machine guide agents in the guest read (DECISIONS I-243) is
// images/guest/agent-guide.md, the Ubuntu base's (I-1492), which
// images/guest/scripts/agent-files.sh renders into /etc/repose/AGENTS.md,
// the file every agent's instructions name (I-1758). These tests keep it in step
// with the user docs and the guest: every section of the machine, agents
// and limits pages is summarised by a guide line (or listed below with why
// not), every reference names a real page and heading, and every command
// the guide tells an agent to run is on the machine. agent-guide.commands
// is that command list, for a guest test to run `command -v` on.

const (
	guidePath         = "../../images/guest/agent-guide.md"
	guideCommandsPath = "testdata/agent-guide.commands"
	docsDir           = "../../apps/web/src/content/docs"
	// imageDir holds what the guest is built from; a guestCommands source
	// under it is checked only when it is here.
	imageDir = "../../images/guest"
)

var updateGuideCommands = flag.Bool("update-agent-guide", false, "rewrite internal/cli/testdata/agent-guide.commands")

// guidePages are the pages whose every H2 and H3 the guide must reference:
// what the machine has, what agents get, what is not allowed.
var guidePages = []string{"machine", "agents", "limits"}

// guideSkippedSections are headings of guidePages the guide leaves out on
// purpose, as "page#anchor" with why. A new heading must be summarised in
// the guide or added here.
var guideSkippedSections = map[string]string{
	"agents#permissions":                            "the user's own permission settings, not something the machine offers",
	"agents#agent-states":                           "what the user sees of the agent; the guide's turn line covers what the agent does",
	"agents#start-one":                              "how the user starts an agent; nothing the agent inside the machine does",
	"agents#send-it-a-message":                      "a `repose say` arrives in the agent's own input as the user's next prompt (I-1144); there is nothing for the agent to do about it, and a line narrating it would be help nobody asked for",
	"agents#continue-a-conversation-on-the-machine": "`repose run --session` reads files on the laptop; an agent on the machine cannot bring one and would only find the conversation already there (I-1328)",
	"limits#projects":                               "account limits on the number of projects, not the machine",
	"limits#when-repose-is-full":                    "the seats waitlist gates choosing a plan (I-290); an agent on a machine is past it",
	"limits#ssh-connections":                        "the gateway limits connections from laptops into machines; an agent on the machine makes none",
	"machine#gpu-on-a-mac":                          "opt-in Apple Silicon GPU passthrough on owned macOS 27+ Macs (I-2808); omitted so CPU machines carry no GPU guide text",
	"machine#your-mac-hosts-ports-on-the-machine":   "host-side Mac localhost port allowlist configured by the Mac owner (I-2810); an agent inside the machine cannot enable it",
}

// guestCommands is every command the guide may tell an agent to run, with
// where the guest gets it: "file:word" means the word must appear in that
// file (the Dockerfile's package lists, the agents' install script),
// "system:why" is a command the Ubuntu 24.04 base has.
var guestCommands = map[string]string{
	"sudo":    "images/guest/rootfs/etc/sudoers.d/repose:dev",
	"sh":      "system:Ubuntu's /bin/sh (dash)",
	"bash":    "system:Ubuntu's bash (the login shell)",
	"[":       "system:a bash builtin (and coreutils)",
	"grep":    "system:Ubuntu's base (grep)",
	"df":      "system:Ubuntu's base (coreutils)",
	"nproc":   "system:Ubuntu's base (coreutils); the guide's cores line (I-1326)",
	"dmesg":   "system:Ubuntu's base (util-linux)",
	"ss":      "system:Ubuntu's base (iproute2); auto-forward reads it too",
	"fstrim":  "system:Ubuntu's base (util-linux); fstrim.timer runs it daily (I-585)",
	"python3": "system:Ubuntu 24.04's Python 3.12",
	"apt-get": "system:Ubuntu's package manager",
	"nohup":   "system:Ubuntu's base (coreutils)",
	"pkill":   "system:Ubuntu's base (procps)",
	// Scheduled jobs are user timers (I-518).
	"systemctl": "system:systemd, Ubuntu's init",
	"curl":      "images/guest/Dockerfile:curl",
	"jq":        "images/guest/Dockerfile:jq",
	"git":       "images/guest/Dockerfile:git",
	"gh":        "images/guest/Dockerfile:gh",
	"rsync":     "images/guest/Dockerfile:rsync",
	"nano":      "images/guest/Dockerfile:nano",
	"az":        "images/guest/rootfs/usr/local/bin/az:REPOSE_AZ_GRANT_SIG",
	"npm":       "images/guest/Dockerfile:nodejs",
	"npx":       "images/guest/Dockerfile:nodejs",
	"go":        "images/guest/Dockerfile:go",
	"uv":        "images/guest/Dockerfile:uv",
	// uv's installer puts uvx beside uv (nixpkgs' uv has both).
	"uvx":    "images/guest/Dockerfile:uv",
	"rustup": "images/guest/Dockerfile:rustup",
	"docker": "images/guest/Dockerfile:docker-ce",
	// The quick tunnel for an owner who is away (I-1246).
	"cloudflared": "images/guest/Dockerfile:cloudflared",
	"claude":      "images/guest/scripts/install-agents.sh:claude",
	"codex":       "images/guest/scripts/install-agents.sh:codex",
	"opencode":    "images/guest/scripts/install-agents.sh:opencode",
	"gemini":      "images/guest/scripts/install-agents.sh:gemini",
	"agy":         "images/guest/scripts/install-agents.sh:agy",
	"pi":          "images/guest/scripts/install-agents.sh:pi",
}

// notCommands are backticked words in the guide that are names, not
// commands: MCP servers, menu entries, the user, a .envrc line.
var notCommands = map[string]string{
	"dev":                  "the user",
	"localhost":            "an address",
	"0.0.0.0":              "an address",
	"host.docker.internal": "a host name",
	"playwright":           "an MCP server name (the command is playwright-mcp)",
	"chrome-devtools":      "an MCP server name",
	"redis":                "a menu entry",
	"mysql":                "a menu entry",
	"attached":             "a word repose-presence prints",
	"away":                 "a word repose-presence prints",
	"env_vars":             "a Codex config key",
	"bearer_token_env_var": "a Codex config key",
	"repose-agents":        "an MCP server name, the agent relay's (I-1786)",
	"agents_list":          "an MCP tool of repose-agents",
	"agent_send":           "an MCP tool of repose-agents",
	"agent_wait":           "an MCP tool of repose-agents",
	"delegate_task":        "an MCP tool of repose-agents (I-2645)",
	"manage_subagent":      "an MCP tool of repose-agents (I-3050)",
	"access_mode":          "an argument of delegate_task and manage_subagent (I-2604, I-3050)",
	"plan":                 "an access_mode value (I-2604, I-3050)",
	"supervised":           "an access_mode value (I-2604, I-3050)",
	"full":                 "an access_mode value (I-2604, I-3050)",
	"tool_exec":            "a Workspace tool approval kind (I-3050)",
	"reply_to":             "an argument of agent_send (I-2090)",
	"block":                "an argument of agent_wait (I-2090)",
	"role":                 "an argument of delegate_task (I-2645)",
	"effort":               "an argument of delegate_task (I-2645)",
	"low":                  "an effort value of delegate_task (I-2645)",
	"top_level":            "an argument of delegate_task (I-2645)",
	"new_worktree":         "an argument of delegate_task (I-2604, I-2645)",
	"notify":               "an argument of delegate_task (I-2604, I-2645)",
	"request_id":           "an argument of delegate_task (I-2604, I-2645)",
}

type guideLine struct {
	n     int
	text  string // without comments
	refs  []string
	needs []string
}

var (
	guideRefRE   = regexp.MustCompile(`<!--\s*(/docs/[^\s>]*)\s*-->`)
	guideNeedsRE = regexp.MustCompile(`<!--\s*needs:\s*([A-Za-z0-9._-]+)\s*-->`)
	guideCmtRE   = regexp.MustCompile(`\s*<!--.*?-->`)
)

// readGuide returns the guide's lines as agent-guide.nix renders them
// (comments dropped), with each line's references and needs, skipping the
// leading maintainers' comment. Headings and blank lines are left out.
func readGuide(t *testing.T) []guideLine {
	t.Helper()
	b, err := os.ReadFile(guidePath)
	if err != nil {
		t.Fatal(err)
	}
	var out []guideLine
	inComment := false
	for i, raw := range strings.Split(string(b), "\n") {
		if inComment {
			inComment = !strings.Contains(raw, "-->")
			continue
		}
		if strings.HasPrefix(raw, "<!--") && !strings.Contains(raw, "-->") {
			inComment = true
			continue
		}
		text := strings.TrimSpace(guideCmtRE.ReplaceAllString(raw, ""))
		if text == "" || strings.HasPrefix(text, "#") {
			continue
		}
		l := guideLine{n: i + 1, text: text}
		for _, m := range guideRefRE.FindAllStringSubmatch(raw, -1) {
			l.refs = append(l.refs, m[1])
		}
		for _, m := range guideNeedsRE.FindAllStringSubmatch(raw, -1) {
			l.needs = append(l.needs, m[1])
		}
		out = append(out, l)
	}
	return out
}

// docSlug is apps/web/src/lib/docs.ts slugify: a heading's anchor.
func docSlug(s string) string {
	s = strings.ToLower(s)
	s = regexp.MustCompile(`<[^>]+>`).ReplaceAllString(s, "")
	s = regexp.MustCompile(`&[a-z#0-9]+;`).ReplaceAllString(s, "")
	s = strings.NewReplacer("'", "", "’", "").Replace(s)
	s = regexp.MustCompile(`[^a-z0-9]+`).ReplaceAllString(s, "-")
	return strings.Trim(s, "-")
}

// docHeadings returns a page's heading anchors (numbered like docs.ts on a
// repeat) and, separately, those of its H2 and H3 headings.
func docHeadings(t *testing.T, page string) (all map[string]bool, sections []string) {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(docsDir, page+".md"))
	if err != nil {
		t.Fatalf("docs page %s: %v", page, err)
	}
	all = map[string]bool{}
	seen := map[string]int{}
	fence := false
	for _, line := range strings.Split(string(b), "\n") {
		if strings.HasPrefix(line, "```") {
			fence = !fence
			continue
		}
		if fence || !strings.HasPrefix(line, "#") {
			continue
		}
		depth := len(line) - len(strings.TrimLeft(line, "#"))
		id := docSlug(strings.TrimSpace(line[depth:]))
		if n := seen[id]; n > 0 {
			seen[id]++
			id += "-" + strconv.Itoa(n)
		} else {
			seen[id] = 1
		}
		all[id] = true
		if depth == 2 || depth == 3 {
			sections = append(sections, id)
		}
	}
	return all, sections
}

func TestAgentGuideCoversTheMachineDocs(t *testing.T) {
	lines := readGuide(t)
	referenced := map[string]bool{}
	for _, l := range lines {
		for _, r := range l.refs {
			referenced[strings.TrimPrefix(r, "/docs/")] = true
		}
	}
	for _, page := range guidePages {
		_, sections := docHeadings(t, page)
		have := map[string]bool{}
		for _, id := range sections {
			key := page + "#" + id
			have[key] = true
			if !referenced[key] && guideSkippedSections[key] == "" {
				t.Errorf("/docs/%s has no line in the agent guide (images/guest/agent-guide.md): summarise what it means for an agent there with a <!-- /docs/%s --> reference, or add it to guideSkippedSections with why", key, key)
			}
		}
		for key := range guideSkippedSections {
			if strings.HasPrefix(key, page+"#") && !have[key] {
				t.Errorf("guideSkippedSections names %s, which is no longer a section of /docs/%s", key, page)
			}
		}
	}
}

func TestAgentGuideReferencesExist(t *testing.T) {
	pages := map[string]map[string]bool{}
	for _, l := range readGuide(t) {
		if len(l.refs) == 0 {
			t.Errorf("agent-guide.md:%d has no <!-- /docs/PAGE#ANCHOR --> reference: %q", l.n, l.text)
		}
		for _, r := range l.refs {
			page, anchor, _ := strings.Cut(strings.TrimPrefix(r, "/docs/"), "#")
			if pages[page] == nil {
				if _, err := os.Stat(filepath.Join(docsDir, page+".md")); err != nil {
					t.Errorf("agent-guide.md:%d references %s: there is no page %s.md", l.n, r, page)
					pages[page] = map[string]bool{}
					continue
				}
				pages[page], _ = docHeadings(t, page)
			}
			if anchor != "" && !pages[page][anchor] {
				t.Errorf("agent-guide.md:%d references %s: /docs/%s has no heading with that anchor", l.n, r, page)
			}
		}
	}
}

// guideCommands returns the commands each guide line names: the first word
// of every backticked span and of each part of a pipeline or && list, with
// `sudo` looked through. Paths, variables, flags, URLs and notCommands are
// not commands.
func guideCommands(l guideLine) []string {
	var cmds []string
	for _, sp := range backtickSpans(l.text) {
		if notCommands[sp] != "" {
			continue
		}
		for _, part := range regexp.MustCompile(`\||&&|;`).Split(sp, -1) {
			f := strings.Fields(part)
			for len(f) > 0 {
				w := f[0]
				if notCommands[w] != "" || strings.ContainsAny(w[:1], "/~.$-") || strings.Contains(w, ":") || strings.Contains(w, "@") {
					break
				}
				cmds = append(cmds, w)
				if w != "sudo" {
					break
				}
				f = f[1:]
			}
		}
	}
	return cmds
}

func TestAgentGuideCommandsExist(t *testing.T) {
	root := docsRoot()
	var list []string
	seen := map[string]bool{}
	for _, l := range readGuide(t) {
		for _, sp := range backtickSpans(l.text) {
			if _, ok, ghost := commandPath(root, sp); ok && ghost != "" {
				t.Errorf("agent-guide.md:%d: `%s` names %s, which is not a repose command", l.n, sp, ghost)
			}
		}
		for _, c := range guideCommands(l) {
			needed := false
			for _, n := range l.needs {
				needed = needed || n == c
			}
			switch {
			case c == "repose":
				continue // the laptop's CLI, checked above; the guest has none
			case needed:
				// Rendered only on a guest that has it (agent-guide.nix).
			case guestCommands[c] == "":
				t.Errorf("agent-guide.md:%d tells the agent to run %s, which is not in guestCommands; add where the guest gets it, or mark the line <!-- needs: %s -->", l.n, c, c)
				continue
			}
			entry := c
			if needed {
				entry = c + " needs"
			}
			if !seen[entry] {
				seen[entry] = true
				list = append(list, entry)
			}
		}
	}
	_, imageErr := os.Stat(imageDir)
	if imageErr != nil {
		t.Logf("%s is not on this branch; the guestCommands sources are not checked", imageDir)
	}
	for c, src := range guestCommands {
		file, word, _ := strings.Cut(src, ":")
		if file == "system" || imageErr != nil {
			continue
		}
		b, err := os.ReadFile(filepath.Join("../..", file))
		if err != nil {
			t.Errorf("guestCommands[%s]: %v", c, err)
			continue
		}
		if !regexp.MustCompile(`(^|[^A-Za-z0-9_-])` + regexp.QuoteMeta(word) + `($|[^A-Za-z0-9_-])`).Match(b) {
			t.Errorf("guestCommands[%s]: %s no longer mentions %s; the guest may not have %s any more", c, file, word, c)
		}
	}

	// The list the guest VM test checks with `command -v`.
	sort.Strings(list)
	want := "# Generated by internal/cli/agent_guide_test.go (go test ./internal/cli -run AgentGuide -update-agent-guide).\n" +
		"# Every command images/guest/agent-guide.md names; \"needs\" ones are rendered only where the guest has them.\n" +
		strings.Join(list, "\n") + "\n"
	if *updateGuideCommands {
		if err := os.WriteFile(guideCommandsPath, []byte(want), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	got, err := os.ReadFile(guideCommandsPath)
	if err != nil || string(got) != want {
		t.Errorf("%s is stale; run go test ./internal/cli -run AgentGuide -update-agent-guide", guideCommandsPath)
	}
}

// TestAgentGuideReachesEveryAgent checks that agent-files.sh renders the
// guide once, as /etc/repose/AGENTS.md, and that every agent's
// instructions name that file or a link to it (I-1758): no agent reads a
// copy that can fall out of step.
func TestAgentGuideReachesEveryAgent(t *testing.T) {
	read := func(p string) string {
		b, err := os.ReadFile(filepath.Join(imageDir, p))
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	conf := strings.ReplaceAll(read("scripts/agent-files.sh"), `"$root"/`, "/") // what a machine sees
	pi := read("rootfs/etc/repose/pi-extension.js")
	setup := read("rootfs/usr/local/bin/repose-agent-setup")
	hooks := read("rootfs/etc/systemd/user/repose-agent-hooks.service")
	install := read("scripts/install-agents.sh")
	const guide = "/etc/repose/AGENTS.md"
	for _, c := range []struct{ what, in, want string }{
		{"the guide rendered to " + guide, conf, "> " + guide + "\n"},
		{"Claude Code's managed memory a link to it", conf, "ln -sfn " + guide + " /etc/claude-code/CLAUDE.md\n"},
		{"agent-guide.md a link to it for one release", conf, "ln -sfn AGENTS.md /etc/repose/agent-guide.md\n"},
		{"Codex developer_instructions rendered from it", conf, "printf 'developer_instructions = '; jq -Rs . " + guide + "\n"},
		{"opencode instructions naming it", conf, `instructions: [ "` + guide + `" ]`},
		{"the Gemini extension's context file AGENTS.md", conf, `contextFileName: "AGENTS.md"`},
		{"the Gemini extension's AGENTS.md a link to it", conf, "ln -sfn " + guide + " /etc/repose/gemini-extension/AGENTS.md\n"},
		{"the pi extension reading it", pi, `readFileSync("` + guide + `"`},
		// A project's own file: Gemini CLI reads AGENTS.md as well as
		// GEMINI.md, Codex falls back to CLAUDE.md (I-1758).
		{"Gemini CLI reading a project's AGENTS.md", conf, `context: {fileName: ["AGENTS.md", "GEMINI.md"]}`},
		{"Codex falling back to a project's CLAUDE.md", conf, `project_doc_fallback_filenames = ["CLAUDE.md"]`},
		// Antigravity CLI loads plugins, not Gemini CLI extensions (I-1760).
		{"the Antigravity plugin named repose", conf, `name: "repose"`},
		{"the Antigravity plugin's always-on rule a link to it", conf, "ln -sfn " + guide + " /etc/repose/antigravity-plugin/rules/AGENTS.md\n"},
		{"the Antigravity plugin's MCP servers", conf, "> /etc/repose/antigravity-plugin/mcp_config.json\n"},
		{"the Antigravity plugin linked into the home", setup, `link_owned "$HOME/.gemini/config/plugins/repose" /etc/repose/antigravity-plugin`},
		{"repose-agent-setup taking antigravity", setup, "  antigravity) setup_antigravity ;;\n"},
		{"the link made at login", hooks, "ExecStart=/usr/local/bin/repose-agent-setup antigravity\n"},
		// agy is installed and reports its turns (I-1762).
		{"agy installed", install, `wrap agy "$lib/agy"`},
		{"agy's self-update off", install, "export AGY_CLI_DISABLE_AUTO_UPDATE=true\n"},
		{"agy's wrapper setup", setup, "  agy) setup_agy ;;\n"},
		{"agy's prompt hook", conf, `PreInvocation: [ { type: "command", command: "repose-hook --agent agy" } ]`},
		{"agy's end-of-turn hook", conf, `Stop: [ { type: "command", command: "repose-hook --agent agy" } ]`},
		{"agy's hooks in the plugin", conf, "> /etc/repose/antigravity-plugin/hooks.json\n"},
	} {
		if !strings.Contains(c.in, c.want) {
			t.Errorf("%s: no %q", c.what, c.want)
		}
	}
	// Antigravity's user-level instructions are the user's, never written
	// (I-243): ~/.gemini/config/{AGENTS,GEMINI}.md, ~/.gemini/{AGENTS,
	// GEMINI}.md and ~/.gemini/config/rules/*.md.
	userFiles := regexp.MustCompile(`\.gemini/(config/)?(AGENTS|GEMINI)\.md|\.gemini/config/rules/`)
	for name, src := range map[string]string{"agent-files.sh": conf, "configure.sh": read("scripts/configure.sh"), "repose-agent-setup": setup, "install-agents.sh": install} {
		if m := userFiles.FindString(src); m != "" {
			t.Errorf("%s names %q, a file of the user's Antigravity setup", name, m)
		}
	}
	// A copy is a second file to keep in step: every name but AGENTS.md
	// is a link, and nothing writes into one.
	for _, re := range []string{`\bcp [^\n]*(AGENTS|CLAUDE|GEMINI|agent-guide)\.md`, `> */etc/(claude-code/CLAUDE|repose/agent-guide|repose/gemini-extension/[A-Z]+|repose/antigravity-plugin/rules/[^ \n]+)\.md`, `gemini-extension/GEMINI\.md`} {
		if m := regexp.MustCompile(re).FindString(conf); m != "" {
			t.Errorf("agent-files.sh writes a copy of the guide: %q", m)
		}
	}
}
