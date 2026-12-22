//go:build !desktopd

package cli

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"testing"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
)

// A feature without user docs is not done (DECISIONS I-242). These tests
// hold the CLI to the public CLI reference, apps/web/src/content/docs/cli.md
// (served at /docs/cli): every command, flag, config.toml key, environment
// variable and exit code the CLI has must be named there, in backticks, and
// nothing may be named there that the CLI does not have. A change that adds
// one without the docs fails here; so does a docs line left behind by a
// removal.

const cliDocPath = "../../apps/web/src/content/docs/cli.md"

// hiddenCommands is every hidden command, with why it stays out of the
// docs. Hiding a command is not a way around this test: a hidden command
// missing here fails it.
var hiddenCommands = map[string]string{
	// The session helper the CLI starts beside an attach (session.go). It
	// reads its options from REPOSE_SESSION and does nothing useful when
	// typed by hand.
	"repose __session": "internal helper process",
	// `repose browser`'s background forward (I-1962): started detached
	// by the CLI with its spec in REPOSE_BROWSER_FORWARD.
	"repose __browser-forward": "internal helper process",
	// Run by ssh itself from the Match line in ~/.ssh/repose/config
	// (I-281), before every ssh to <project>.repose; typing it does what
	// that ssh would have done, and nobody needs to.
	"repose ssh-prepare": "run by ssh from ~/.ssh/repose/config",
	// Removed in v0.1.45 (I-1082): hidden for one release, it prints
	// where to go and exits 2, and v0.1.46 deletes it.
	"repose fork": "removed in v0.1.45; prints where to go",
	// What design 1's appliance job ran at every login (I-1376); on a lab
	// Mac that still has that job it says how to remove it, once, in the
	// job's log (I-1776). Nobody types it.
	"repose host run": "run by design 1's leftover launchd job; prints how to remove it",
	// What a git or npm user types for the CLI's settings; each only
	// says those are config.toml keys (I-622).
	"repose config set":       "answers that the CLI's settings are config.toml keys",
	"repose config get":       "answers that the CLI's settings are config.toml keys",
	"repose config":           "for machines nobody runs any more (I-2629)",
	"repose config show":      "for machines nobody runs any more (I-2629)",
	"repose config revisions": "for machines nobody runs any more (I-2629)",
	"repose config edit":      "for machines nobody runs any more (I-2629)",
	"repose config apply":     "for machines nobody runs any more (I-2629)",
	"repose config on":        "for machines nobody runs any more (I-2629)",
	"repose config off":       "for machines nobody runs any more (I-2629)",
	// Gone on an Ubuntu machine (I-1698): add refuses and names apt-get,
	// remove takes an older menu's item off for one release; both still
	// work on a Nix machine, whose base names them.
	"repose config add":    "refused on Ubuntu machines since I-1698; Nix machines only",
	"repose config remove": "refused on Ubuntu machines since I-1698 but for an older menu's items",
	// The GH_TOKEN path (I-1064), not offered since I-1872: the GitHub
	// App replaced it. Kept working for one release, for a token someone
	// stored.
	"repose github setup": "stores GH_TOKEN; not offered since I-1872, kept one release",
	// The names before a trigger was active or paused (the owner,
	// 2026-12-02): kept working for one release, each saying its new name.
	"repose triggers on":  "old name of repose triggers resume, kept one release",
	"repose triggers off": "old name of repose triggers pause, kept one release",
	// Internal background child for tip-first shallow sync (DECISIONS I-2084).
	"repose sync-history": "internal background child spawned by repose run/sync to unshallow a tip-first checkout (I-2084)",
}

// undocumentedFlags is "<command path> --<flag>" for any flag that is
// intentionally left out of the docs, with why. Keep it to old names.
var undocumentedFlags = map[string]string{
	// The old name of `repose browser` (I-292): kept working, hidden from
	// help; cli.md names it once as the old name under repose browser.
	"repose open --desktop": "old name of repose browser",
	"repose open --stop":    "old name of repose browser stop",
	// One spelling per idea (I-619): the old names, hidden for a release.
	"repose open --local-port": "old form of repose open LOCAL:PORT",
	"repose browser --stop":    "old name of repose browser stop",
	"repose browser --no-open": "old name of repose browser --no-browser",
	// Always on since I-1234: a directory copies without it. Hidden for
	// a release for the hands that type it.
	"repose cp --recursive":              "always on (I-1234)",
	"repose browser bridge --no-browser": "old name of --no-inspect",
	"repose snapshots restore --as-new":  "old name of --as",
	"repose mcp forward --remove":        "old name of repose mcp rm",
	"repose config show --revisions":     "old name of repose config revisions",
	// Moved to `repose sync` (I-367): hidden on run for a release, and
	// they only print where they went.
	"repose run --stash-machine":   "moved to repose sync --stash-machine",
	"repose run --discard-machine": "moved to repose sync --discard-machine",
	"repose run --stash-remote":    "old name, moved to repose sync --stash-machine",
	"repose run --discard-remote":  "old name, moved to repose sync --discard-machine",
	// The names before I-633, hidden for a release.
	"repose sync --stash-remote":   "old name of --stash-machine",
	"repose sync --discard-remote": "old name of --discard-machine",
	// PROJECT's old spelling (I-603): hidden for a release.
	"repose run --name":        "old spelling of repose run PROJECT",
	"repose sync --name":       "old spelling of repose sync PROJECT",
	"repose run --no-personal": "for machines nobody runs any more (I-2629)",
	// The old name of status -f (I-609): kept working, hidden from help;
	// cli.md names it once as the old name.
	"repose status --watch": "old name of repose status -f",
	// Hidden from help, which every user reads, for the few who run
	// their own server (review 8.7); cli.md's "Other servers" has it.
	"repose --api-url": "for a test or self-hosted server",
}

// internalEnvVars are REPOSE_* names the package reads that no user sets.
var internalEnvVars = map[string]string{
	"REPOSE_SESSION":               "the session helper's options, set by the CLI for its own child (session.go)",
	"REPOSE_BROWSER_FORWARD":       "the browser forward's spec, set by the CLI for its own child (browserforward.go)",
	"REPOSE_SSH_PREPARED":          "set by the CLI for its own ssh, so ssh-prepare skips work already done (sshprepare.go)",
	"REPOSE_DEVSHELL_QUIET":        "set in the guest by the exec script for the dev-shell loader, never read on the laptop (exec.go)",
	"REPOSE_TEST_GOOS":             "tests only: pretend to be another OS (goos())",
	"REPOSE_CLAUDE_PLATFORM":       "tests only: the guest's platform settings path in the Claude merge script",
	"REPOSE_ENV_GEN":               "never read: a guest variable `secrets set` refuses as a name (secrets.go, DECISIONS I-475)",
	"REPOSE_CARRY_EARLY":           "set in the guest by a first sync's apply for the carry it runs in the background, never read on the laptop (sync_prefetch.go, DECISIONS I-743)",
	"REPOSE_CHECKOUT":              "never read: part of @@REPOSE_CHECKOUT@@, the placeholder the MCP carry's guest script replaces (carry_mcp.go, DECISIONS I-556)",
	"REPOSE_MAC_HOST_MANIFEST_URL": "a lab knob: the manifest `repose host add` on a Mac installs from instead of the pinned release's (machost.go, DECISIONS I-1684); no Mac owner sets it",
	"REPOSE_MAC_HOST_PUBKEY":       "a lab knob: the key that manifest is signed with instead of the release key (machost.go); no Mac owner sets it",
	"REPOSE_PAYLOAD":               "never read: a variable the machine sets for a trigger's own session, named in `triggers add`'s example (triggerscmd.go, DECISIONS I-1256); the set is in /docs/triggers",
}

func readCLIDoc(t *testing.T) string {
	t.Helper()
	b, err := os.ReadFile(cliDocPath)
	if err != nil {
		t.Fatalf("read the CLI reference: %v", err)
	}
	return string(b)
}

// backtickSpans returns the text inside every `...` span of s.
var backtickRE = regexp.MustCompile("`([^`\n]+)`")

func backtickSpans(s string) []string {
	var out []string
	for _, m := range backtickRE.FindAllStringSubmatch(s, -1) {
		out = append(out, m[1])
	}
	return out
}

// spanTokens splits a backticked span into words: `--kind console|build|ops`
// gives --kind, console, build, ops; `REPOSE_TIMING=1` gives REPOSE_TIMING, 1.
func spanTokens(span string) []string {
	return strings.FieldsFunc(span, func(r rune) bool {
		return r == ' ' || r == '|' || r == '[' || r == ']' || r == '\\' || r == '=' || r == ','
	})
}

func tokenSet(text string) map[string]bool {
	set := map[string]bool{}
	for _, sp := range backtickSpans(text) {
		for _, tok := range spanTokens(sp) {
			set[tok] = true
		}
	}
	return set
}

// section returns the text under the "## <title>" heading, up to the next
// "## " heading.
func section(t *testing.T, doc, title string) string {
	t.Helper()
	start := strings.Index(doc, "\n## "+title+"\n")
	if start < 0 {
		t.Fatalf("cli.md has no %q section", "## "+title)
	}
	rest := doc[start+len(title)+5:]
	if end := strings.Index(rest, "\n## "); end >= 0 {
		rest = rest[:end]
	}
	return rest
}

// commandPath is the command a span names ("repose config add PACKAGE..."
// names "repose config add"), and whether the span names one at all.
func commandPath(root *cobra.Command, span string) (path string, ok bool, ghost string) {
	toks := strings.Fields(span)
	if len(toks) == 0 || toks[0] != "repose" {
		return "", false, ""
	}
	cur := root
	for _, tok := range toks[1:] {
		if tok == "" || tok[0] < 'a' || tok[0] > 'z' || strings.ContainsAny(tok, "|") {
			break
		}
		if !cur.HasSubCommands() {
			break // an argument of a leaf, such as `repose completion bash`
		}
		next := findChild(cur, tok)
		if next == nil {
			return "", true, cur.CommandPath() + " " + tok
		}
		cur = next
	}
	return cur.CommandPath(), true, ""
}

func findChild(c *cobra.Command, name string) *cobra.Command {
	for _, s := range c.Commands() {
		if s.Name() == name || s.HasAlias(name) {
			return s
		}
	}
	return nil
}

// commandText maps each command path to the docs text that belongs to it:
// a "### `repose X`" heading owns the lines up to the next heading, a table
// row whose first cell is "`repose X`" owns its own line.
func commandText(root *cobra.Command, doc string) map[string]string {
	owned := map[string]string{}
	owner := ""
	for _, line := range strings.Split(doc, "\n") {
		switch {
		case strings.HasPrefix(line, "#"):
			owner = ""
			if strings.HasPrefix(line, "### ") {
				if spans := backtickSpans(line); len(spans) > 0 {
					if p, ok, _ := commandPath(root, spans[0]); ok {
						owner = p
					}
				}
			}
		case strings.HasPrefix(line, "| `repose "):
			spans := backtickSpans(line)
			if p, ok, _ := commandPath(root, spans[0]); ok {
				owned[p] += line + "\n"
			}
			continue
		}
		if owner != "" {
			owned[owner] += line + "\n"
		}
	}
	return owned
}

func walkCommands(c *cobra.Command, fn func(*cobra.Command)) {
	fn(c)
	for _, s := range c.Commands() {
		walkCommands(s, fn)
	}
}

func docsRoot() *cobra.Command {
	root := newRootCmd("dev")
	root.InitDefaultHelpCmd()
	root.InitDefaultVersionFlag()
	return root
}

func TestDocsNameEveryCommandAndFlag(t *testing.T) {
	doc := readCLIDoc(t)
	root := docsRoot()
	owned := commandText(root, doc)
	allTokens := tokenSet(doc)

	var missing []string
	flagOf := map[string]bool{}
	walkCommands(root, func(c *cobra.Command) {
		path := c.CommandPath()
		if c.Hidden {
			if _, ok := hiddenCommands[path]; !ok {
				missing = append(missing, path+": hidden, and not in hiddenCommands with a reason")
			}
			return
		}
		if c.IsAdditionalHelpTopicCommand() {
			// A help topic is `repose help NAME` (I-635).
			if !strings.Contains(doc, "`repose help "+c.Name()+"`") {
				missing = append(missing, path+": no `repose help "+c.Name()+"` in cli.md")
			}
			return
		}
		if c != root && !c.HasSubCommands() {
			if _, ok := owned[path]; !ok {
				missing = append(missing, path+": no `"+path+"` heading or table row")
			}
		}
		// Flags go with their command: under its heading or on its row.
		// Root flags (global) go anywhere.
		text := owned[path]
		fs := c.LocalNonPersistentFlags()
		if c == root {
			fs = c.Flags()
		}
		have := tokenSet(text)
		fs.VisitAll(func(f *pflag.Flag) {
			flagOf["--"+f.Name] = true
			if f.Shorthand != "" {
				flagOf["-"+f.Shorthand] = true
			}
			key := path + " --" + f.Name
			if f.Hidden {
				if _, ok := undocumentedFlags[key]; !ok {
					missing = append(missing, key+": hidden, and not in undocumentedFlags with a reason")
				}
				return
			}
			if _, ok := undocumentedFlags[key]; ok {
				return
			}
			in := have
			if c == root {
				in = allTokens
			}
			if !in["--"+f.Name] {
				missing = append(missing, key+": flag not documented with its command")
			}
			if f.Shorthand != "" && !in["-"+f.Shorthand] {
				missing = append(missing, path+" -"+f.Shorthand+": short flag not documented with its command")
			}
		})
		// A parent's persistent flags other than root's (`repose config
		// --global`, DECISIONS I-490) are checked on the parent.
		if c != root {
			c.PersistentFlags().VisitAll(func(f *pflag.Flag) {
				flagOf["--"+f.Name] = true
				if !allTokens["--"+f.Name] {
					missing = append(missing, path+" --"+f.Name+": persistent flag not documented")
				}
			})
		}
	})

	// The other way round: a command or flag the docs name must exist.
	// Only repose's own spans are read for flags: a span that starts with
	// another program's name is that program's command line, and
	// `claude --resume` is Claude Code's flag, not one this CLI must have.
	var ghosts []string
	for _, sp := range backtickSpans(doc) {
		if _, ok, ghost := commandPath(root, sp); ok && ghost != "" {
			ghosts = append(ghosts, "`"+sp+"` names "+ghost+", which is not a command")
		}
		if f := strings.Fields(sp); len(f) > 0 && f[0] != "repose" && !strings.HasPrefix(f[0], "-") {
			continue
		}
		for _, tok := range spanTokens(sp) {
			if strings.HasPrefix(tok, "-") && len(tok) > 1 && !flagOf[tok] && tok != "--help" && tok != "-h" && tok != "--" {
				ghosts = append(ghosts, "`"+sp+"` names "+tok+", which no command has")
			}
		}
	}
	sort.Strings(missing)
	for _, m := range missing {
		t.Errorf("undocumented in cli.md: %s", m)
	}
	for _, g := range ghosts {
		t.Errorf("ghost in cli.md: %s", g)
	}
}

// configKeys is every config.toml key the Config struct reads, dotted for
// tables ("sync.exclude").
func configKeys(t reflect.Type, prefix string) []string {
	var keys []string
	for i := 0; i < t.NumField(); i++ {
		f := t.Field(i)
		tag := strings.Split(f.Tag.Get("toml"), ",")[0]
		if tag == "" || tag == "-" {
			continue
		}
		if f.Type.Kind() == reflect.Struct {
			keys = append(keys, configKeys(f.Type, prefix+tag+".")...)
			continue
		}
		keys = append(keys, prefix+tag)
	}
	return keys
}

func TestDocsNameEveryConfigKey(t *testing.T) {
	doc := section(t, readCLIDoc(t), "config.toml")
	have := tokenSet(doc)
	keys := map[string]bool{}
	for _, k := range configKeys(reflect.TypeOf(Config{}), "") {
		keys[k] = true
		if !have[k] {
			t.Errorf("config.toml key %q is not in cli.md's config.toml section", k)
		}
	}
	// A key-shaped token in the table that the CLI does not read.
	for _, line := range strings.Split(doc, "\n") {
		if !strings.HasPrefix(line, "| `") {
			continue
		}
		k := backtickSpans(line)[0]
		if !keys[k] {
			t.Errorf("ghost in cli.md: config.toml key %q is not read by the CLI", k)
		}
	}
}

var reposeEnvRE = regexp.MustCompile(`\bREPOSE_[A-Z0-9_]+\b`)

func TestDocsNameEveryEnvVar(t *testing.T) {
	doc := section(t, readCLIDoc(t), "Environment variables")
	have := tokenSet(doc)
	registered := map[string]bool{}
	for _, v := range userEnvVars {
		registered[v] = true
		if !have[v] {
			t.Errorf("environment variable %s is in userEnvVars but not in cli.md's Environment variables section", v)
		}
	}
	for tok := range have {
		if reposeEnvRE.MatchString(tok) && !registered[tok] {
			t.Errorf("ghost in cli.md: %s is documented but the CLI does not read it", tok)
		}
	}
	// Every REPOSE_* name in the package's code is registered or internal,
	// so a new os.Getenv("REPOSE_X") can't skip the registry.
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for _, name := range reposeEnvRE.FindAllString(string(b), -1) {
			if !registered[name] && internalEnvVars[name] == "" {
				t.Errorf("%s reads %s: add it to userEnvVars (env.go) and cli.md, or to internalEnvVars here with why", f, name)
			}
		}
	}
}

func TestDocsListEveryExitCode(t *testing.T) {
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, "exitcode.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	codes := map[int]string{}
	ast.Inspect(file, func(n ast.Node) bool {
		vs, ok := n.(*ast.ValueSpec)
		if !ok {
			return true
		}
		for i, name := range vs.Names {
			if !strings.HasPrefix(name.Name, "Exit") || i >= len(vs.Values) {
				continue
			}
			lit, ok := vs.Values[i].(*ast.BasicLit)
			if !ok {
				t.Fatalf("%s is not a literal", name.Name)
			}
			v, _ := strconv.Atoi(lit.Value)
			codes[v] = name.Name
		}
		return true
	})
	doc := section(t, readCLIDoc(t), "Exit codes")
	rows := map[int]bool{}
	for _, line := range strings.Split(doc, "\n") {
		cells := strings.Split(line, "|")
		if len(cells) < 3 {
			continue
		}
		if v, err := strconv.Atoi(strings.TrimSpace(cells[1])); err == nil {
			rows[v] = true
		}
	}
	for v, name := range codes {
		if !rows[v] {
			t.Errorf("exit code %d (%s) is not in cli.md's Exit codes table", v, name)
		}
	}
	for v := range rows {
		if _, ok := codes[v]; !ok {
			t.Errorf("ghost in cli.md: exit code %d is not an Exit constant in exitcode.go", v)
		}
	}
}

// docsCommandLines is every `repose ...` a docs page shows: backticked
// spans, and the lines of fenced code blocks (a leading "$ " dropped),
// with the page and line for the message.
func docsCommandLines(t *testing.T) []struct{ where, text string } {
	t.Helper()
	pages, err := filepath.Glob(filepath.Join(docsDir, "*.md"))
	if err != nil || len(pages) == 0 {
		t.Fatalf("no docs pages under %s: %v", docsDir, err)
	}
	var out []struct{ where, text string }
	for _, page := range pages {
		b, err := os.ReadFile(page)
		if err != nil {
			t.Fatal(err)
		}
		fenced := false
		for i, line := range strings.Split(string(b), "\n") {
			where := filepath.Base(page) + ":" + strconv.Itoa(i+1)
			if strings.HasPrefix(strings.TrimSpace(line), "```") {
				fenced = !fenced
				continue
			}
			if fenced {
				l := strings.TrimPrefix(strings.TrimSpace(line), "$ ")
				if strings.HasPrefix(l, "repose ") {
					out = append(out, struct{ where, text string }{where, l})
				}
				continue
			}
			for _, sp := range backtickSpans(line) {
				if strings.HasPrefix(sp, "repose ") {
					out = append(out, struct{ where, text string }{where, sp})
				}
			}
		}
	}
	return out
}

var quotedRE = regexp.MustCompile(`"[^"]*"|'[^']*'`)

// docsNotCommands are spans that start with "repose " and are output,
// not a command: messages, a typo shown on purpose, a git remote line.
var docsNotCommands = []string{"repose lss", "repose is ", "repose gateway:", "repose run: ", "repose  ",
	// The api's sentence for a full fleet, which troubleshooting.md and
	// the dashboard both quote (I-771 gave each cause its own sentence).
	"repose has no room"}

// TestEveryDocsPageNamesRealCommands holds every docs page, not only
// cli.md, to the CLI (review C7): a `repose X` must be a command, and a
// flag after it must be one that X takes, so `repose sync --agent`
// fails though `repose run` has --agent.
func TestEveryDocsPageNamesRealCommands(t *testing.T) {
	root := docsRoot()
	for _, l := range docsCommandLines(t) {
		if slices.ContainsFunc(docsNotCommands, func(p string) bool { return strings.HasPrefix(l.text, p) }) {
			continue
		}
		text := quotedRE.ReplaceAllString(l.text, "Q")
		for _, sep := range []string{" $(", " # ", " && ", " | ", " || ", "; "} {
			if i := strings.Index(text, sep); i >= 0 {
				text = text[:i]
			}
		}
		path, _, ghost := commandPath(root, text)
		if ghost != "" {
			t.Errorf("%s: `%s` names %s, which is not a command", l.where, l.text, ghost)
			continue
		}
		cmd, _, err := root.Find(strings.Fields(path)[1:])
		if err != nil {
			t.Errorf("%s: %v", l.where, err)
			continue
		}
		rest := strings.Fields(text)[len(strings.Fields(path)):]
		positional := 0
		for _, tok := range rest {
			if tok == "--" {
				break
			}
			// exec's flags end at COMMAND; what follows is the command's own.
			if !strings.HasPrefix(tok, "-") {
				positional++
				if strings.Contains(cmd.Use, "COMMAND") && (positional > 1 || !looksLikeProjectWord(tok)) {
					break
				}
				continue
			}
			name, _, _ := strings.Cut(tok, "=")
			if name == "-" {
				// A lone dash is a value, not a flag: it is standard
				// input wherever it appears (`repose host add --join -`,
				// I-1424). Reading it as a flag made this test wrong
				// about a legitimate form, which pushes the next author
				// into rewording a page rather than fixing the test.
				positional++
				continue
			}
			var f *pflag.Flag
			if strings.HasPrefix(name, "--") {
				f = cmd.Flags().Lookup(name[2:])
				if f == nil {
					f = cmd.InheritedFlags().Lookup(name[2:])
				}
			} else if len(name) >= 2 {
				// -it is -i and -t.
				for _, r := range name[1:] {
					f = cmd.Flags().ShorthandLookup(string(r))
					if f == nil {
						f = cmd.InheritedFlags().ShorthandLookup(string(r))
					}
					if f == nil {
						break
					}
				}
			}
			if f == nil && name != "--help" && name != "-h" {
				t.Errorf("%s: `%s` gives %s a flag it does not have: %s", l.where, l.text, path, name)
			}
		}
	}
}

// looksLikeProjectWord is a word the docs use for a project in an exec
// example: a placeholder or a slug such as todo-app.
func looksLikeProjectWord(s string) bool {
	return s == "PROJECT" || strings.HasPrefix(s, "PROJECT:") || strings.Contains(s, "-")
}

// The help topics print cli.md's three reference tables (I-635): each
// row here is the row there, cell for cell, and no row is missing on
// either side.
func TestHelpTopicsMatchTheDocs(t *testing.T) {
	doc := readCLIDoc(t)
	for _, c := range []struct {
		title string
		rows  []topicRow
	}{{"Environment variables", envTopic}, {"Exit codes", exitTopic}, {"config.toml", configTopic}} {
		var docRows []topicRow
		header := true
		for _, line := range strings.Split(section(t, doc, c.title), "\n") {
			if !strings.HasPrefix(line, "| ") {
				continue
			}
			if header || strings.HasPrefix(line, "| ---") || strings.HasPrefix(line, "| -") {
				header = false
				continue
			}
			cells := strings.Split(strings.Trim(strings.TrimSpace(line), "|"), " | ")
			for i := range cells {
				cells[i] = strings.TrimSpace(cells[i])
			}
			docRows = append(docRows, topicRow{keys: cells[:len(cells)-1], text: cells[len(cells)-1]})
		}
		if !reflect.DeepEqual(docRows, c.rows) {
			for i := 0; i < max(len(docRows), len(c.rows)); i++ {
				var d, h topicRow
				if i < len(docRows) {
					d = docRows[i]
				}
				if i < len(c.rows) {
					h = c.rows[i]
				}
				if !reflect.DeepEqual(d, h) {
					t.Errorf("%s row %d:\n cli.md %q %q\n help   %q %q", c.title, i, d.keys, d.text, h.keys, h.text)
				}
			}
		}
	}
}
