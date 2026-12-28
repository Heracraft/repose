package workspace

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/heracraft/repose/internal/keepjson"
)

// Saved scripts live in ~/.repose/workspace-scripts.json, by checkout. A file in
// the repository would show in the user's git status, in every checkpoint and in
// the diff an agent is asked about. Linked worktrees share the list of their main
// checkout, so a script saved in one thread is there in the next (DECISIONS I-2757).

const (
	maxScriptsPerRepo   = 40
	maxScriptName       = 32
	maxScriptCommand    = 1000
	maxDetectedScripts  = 60
	maxScriptFileBytes  = 512 << 10
	scriptStopWait      = 6 * time.Second
	scriptMinPreview    = 1024
	scriptMaxPreview    = 65535
	detectScriptsDirCap = 200
	detectScriptsBudget = 1500 * time.Millisecond
)

var (
	errScriptNotFound = errors.New("this script no longer exists")

	makeTargetRe = regexp.MustCompile(`^([A-Za-z0-9][A-Za-z0-9_.-]*)(?:[ \t]+[A-Za-z0-9][A-Za-z0-9_.-]*)*[ \t]*::?(?:[^=]|$)`)
	justRecipeRe = regexp.MustCompile(`^@?([A-Za-z][A-Za-z0-9_-]*)((?:[ \t]+[^:=]+(?:=(?:'[^']*'|"[^"]*"|[^ \t:]+))?)*)[ \t]*:(?:[^=]|$)`)
)

// WorkspaceScript is a command the user saved for a repository.
type WorkspaceScript struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Command string `json:"command"`
	// CWD is a folder inside the checkout, "" for its root.
	CWD string `json:"cwd,omitempty"`
	// Hotkey is "1" to "9": Ctrl+Shift and that digit.
	Hotkey string `json:"hotkey,omitempty"`
	// PreviewPort is where the script serves, for a server whose port no process
	// of the terminal holds (a container).
	PreviewPort int `json:"preview_port,omitempty"`
}

// DetectedScript is a command the repository itself defines.
type DetectedScript struct {
	Name    string `json:"name"`
	Command string `json:"command"`
	CWD     string `json:"cwd,omitempty"`
	Source  string `json:"source"` // package.json, Makefile, justfile
}

type ScriptsResponse struct {
	Scripts  []WorkspaceScript `json:"scripts"`
	Detected []DetectedScript  `json:"detected"`
}

type SaveScriptRequest struct {
	WorkspaceScript
	Worktree string `json:"worktree,omitempty"`
}

type RunScriptRequest struct {
	Worktree string `json:"worktree,omitempty"`
	Restart  bool   `json:"restart,omitempty"`
}

type RunScriptResponse struct {
	Window TerminalWindow `json:"window"`
	// AlreadyRunning says that the script was running and was left alone.
	AlreadyRunning bool `json:"already_running,omitempty"`
}

type scriptsFile struct {
	Repos map[string]repoScripts `json:"repos"`
}

type repoScripts struct {
	Scripts []WorkspaceScript `json:"scripts"`
}

// scriptStore keeps the saved scripts of each checkout in one file.
type scriptStore struct {
	path string
	mu   sync.Mutex
}

// DefaultWorkspaceScriptsPath returns ~/.repose/workspace-scripts.json, or "" with
// no home directory.
func DefaultWorkspaceScriptsPath() string {
	home, err := os.UserHomeDir()
	if err != nil || strings.TrimSpace(home) == "" {
		return ""
	}
	return filepath.Join(home, ".repose", "workspace-scripts.json")
}

func (st *scriptStore) load() (scriptsFile, *keepjson.Extra, error) {
	doc := scriptsFile{}
	raw, err := os.ReadFile(st.path)
	if errors.Is(err, os.ErrNotExist) || (err == nil && len(bytes.TrimSpace(raw)) == 0) {
		return scriptsFile{Repos: map[string]repoScripts{}}, nil, nil
	}
	if err != nil {
		return doc, nil, errors.New("the saved scripts could not be read")
	}
	extra, err := keepjson.Decode(raw, &doc)
	if err != nil {
		return doc, nil, errors.New("the saved scripts could not be read")
	}
	if doc.Repos == nil {
		doc.Repos = map[string]repoScripts{}
	}
	return doc, extra, nil
}

func (st *scriptStore) list(repo string) ([]WorkspaceScript, error) {
	st.mu.Lock()
	defer st.mu.Unlock()
	doc, _, err := st.load()
	return doc.Repos[repo].Scripts, err
}

// change edits one repository's list and writes the file.
func (st *scriptStore) change(repo string, edit func([]WorkspaceScript) ([]WorkspaceScript, error)) error {
	st.mu.Lock()
	defer st.mu.Unlock()
	doc, extra, err := st.load()
	if err != nil {
		return err // a file that cannot be read is not written over
	}
	next, err := edit(cloneSlice(doc.Repos[repo].Scripts))
	if err != nil {
		return err
	}
	for path := range doc.Repos {
		if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) && path != repo {
			delete(doc.Repos, path) // the checkout is gone
		}
	}
	if len(next) == 0 {
		delete(doc.Repos, repo)
	} else {
		doc.Repos[repo] = repoScripts{Scripts: next}
	}
	if st.path == "" {
		return errors.New("this daemon has no place to save scripts")
	}
	data, err := keepjson.EncodeIndent(doc, extra)
	if err == nil {
		err = os.MkdirAll(filepath.Dir(st.path), 0o700)
	}
	if err == nil {
		tmp := st.path + ".tmp-" + shortRandHex(4)
		if err = writeFileSynced(tmp, append(data, '\n')); err == nil {
			err = os.Rename(tmp, st.path)
		}
		if err != nil {
			_ = os.Remove(tmp)
		}
	}
	if err != nil {
		return errors.New("the script could not be saved")
	}
	return nil
}

// writeFileSynced has the bytes on the disk before the caller renames the file: a
// machine that loses power between the two would find the name with nothing in it.
func writeFileSynced(path string, data []byte) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	_, err = f.Write(data)
	return errors.Join(err, f.Sync(), f.Close())
}

func cleanScript(in WorkspaceScript) (WorkspaceScript, error) {
	in.Name = strings.Join(strings.Fields(in.Name), " ")
	in.Command = strings.TrimSpace(in.Command)
	switch {
	case in.Name == "":
		return in, errors.New("give the script a name")
	case len([]rune(in.Name)) > maxScriptName:
		return in, fmt.Errorf("use a name of %d characters or fewer", maxScriptName)
	case in.Command == "":
		return in, errors.New("enter a command")
	case len(in.Command) > maxScriptCommand:
		return in, fmt.Errorf("use a command of %d characters or fewer", maxScriptCommand)
	case strings.ContainsFunc(in.Command, func(r rune) bool { return r < ' ' || r == 0x7f }):
		return in, errors.New("enter the command on one line")
	case strings.ContainsFunc(in.Name, func(r rune) bool { return r < ' ' || r == 0x7f }):
		return in, errors.New("give the script a plain name")
	}
	if cwd := strings.TrimSpace(in.CWD); cwd != "" {
		cwd = filepath.ToSlash(filepath.Clean(cwd))
		if !filepath.IsLocal(cwd) || strings.ContainsFunc(cwd, func(r rune) bool { return r < ' ' }) {
			return in, errors.New("enter a folder inside the project")
		}
		if cwd == "." {
			cwd = ""
		}
		in.CWD = cwd
	} else {
		in.CWD = ""
	}
	if in.Hotkey != "" && (len(in.Hotkey) != 1 || in.Hotkey[0] < '1' || in.Hotkey[0] > '9') {
		return in, errors.New("pick a shortcut from 1 to 9")
	}
	if in.PreviewPort != 0 && (in.PreviewPort < scriptMinPreview || in.PreviewPort > scriptMaxPreview) {
		return in, fmt.Errorf("enter a port between %d and %d", scriptMinPreview, scriptMaxPreview)
	}
	return in, nil
}

// saveScript adds in, or replaces the script with its id.
func (st *scriptStore) save(repo string, in WorkspaceScript) (WorkspaceScript, error) {
	in, err := cleanScript(in)
	if err != nil {
		return in, err
	}
	err = st.change(repo, func(list []WorkspaceScript) ([]WorkspaceScript, error) {
		at := -1
		for i, sc := range list {
			switch {
			case in.ID != "" && sc.ID == in.ID:
				at = i
			case strings.EqualFold(sc.Name, in.Name):
				return nil, fmt.Errorf("you already have a script named %s", sc.Name)
			case in.Hotkey != "" && sc.Hotkey == in.Hotkey:
				return nil, fmt.Errorf("%s already uses that shortcut", sc.Name)
			}
		}
		if at >= 0 {
			list[at] = in
			return list, nil
		}
		if in.ID != "" {
			return nil, errScriptNotFound
		}
		if len(list) >= maxScriptsPerRepo {
			return nil, fmt.Errorf("you can save %d scripts for a project; delete one first", maxScriptsPerRepo)
		}
		in.ID = "sc-" + shortRandHex(5)
		return append(list, in), nil
	})
	return in, err
}

func (st *scriptStore) remove(repo, id string) error {
	return st.change(repo, func(list []WorkspaceScript) ([]WorkspaceScript, error) {
		out := make([]WorkspaceScript, 0, len(list))
		for _, sc := range list {
			if sc.ID != id {
				out = append(out, sc)
			}
		}
		return out, nil
	})
}

// scriptRoot is the checkout a request is about and the main checkout whose list
// it shares.
func (s *Server) scriptRoot(ctx context.Context, worktree string) (root, repo string, err error) {
	root, err = s.projectDir(ctx, worktree)
	if err != nil {
		return "", "", err
	}
	root = filepath.Clean(root)
	if common := s.gitHome(ctx, root); filepath.Base(common) == ".git" {
		return root, filepath.Dir(common), nil
	}
	return root, root, nil
}

// ListScripts returns the saved scripts of a checkout and what the repository
// defines beside them.
func (s *Server) ListScripts(ctx context.Context, machine, worktree string) (ScriptsResponse, error) {
	res := ScriptsResponse{Scripts: []WorkspaceScript{}, Detected: []DetectedScript{}}
	if !s.fleet.IsLocal(machine) {
		return res, nil
	}
	root, repo, err := s.scriptRoot(ctx, worktree)
	if err != nil {
		return res, err
	}
	saved, err := s.scripts.list(repo)
	if err != nil {
		return res, err
	}
	res.Scripts = nonNilSlice(saved)
	have := make(map[string]bool, len(saved))
	for _, sc := range saved {
		have[sc.CWD+"\x00"+sc.Command] = true
	}
	for _, d := range detectScripts(ctx, root) {
		if !have[d.CWD+"\x00"+d.Command] {
			res.Detected = append(res.Detected, d)
		}
	}
	return res, nil
}

// RunScript runs a saved script in a window of its own, or finds the one where it
// runs. The window belongs to tmux, so it stays when the page closes.
func (s *Server) RunScript(ctx context.Context, machine, id string, req RunScriptRequest) (RunScriptResponse, error) {
	if !s.fleet.IsLocal(machine) {
		return RunScriptResponse{}, errors.New("scripts run on this project's own machine")
	}
	root, repo, err := s.scriptRoot(ctx, req.Worktree)
	if err != nil {
		return RunScriptResponse{}, err
	}
	saved, err := s.scripts.list(repo)
	if err != nil {
		return RunScriptResponse{}, err
	}
	var script WorkspaceScript
	for _, sc := range saved {
		if sc.ID == id {
			script = sc
		}
	}
	if script.ID == "" {
		return RunScriptResponse{}, errScriptNotFound
	}
	dir := filepath.Join(root, filepath.FromSlash(script.CWD))
	if st, err := os.Stat(dir); err != nil || !st.IsDir() {
		return RunScriptResponse{}, fmt.Errorf("this checkout has no folder %s", script.CWD)
	}
	// A folder of the checkout can be a link to a place outside it.
	if _, err := s.projectDir(ctx, dir); err != nil {
		return RunScriptResponse{}, err
	}
	dirKey := scriptDirKey(dir)

	// Two clicks, or a click and a shortcut, start it once.
	s.scriptRunMu.Lock()
	defer s.scriptRunMu.Unlock()

	for _, w := range s.listTermWindows(ctx) {
		if w.ScriptID != id || w.scriptDir != dirKey {
			continue
		}
		if w.Running && !req.Restart {
			return RunScriptResponse{Window: w.TerminalWindow, AlreadyRunning: true}, nil
		}
		if w.Running && !s.stopInWindow(ctx, w.ID) {
			// It ignores Ctrl+C: its window goes, and it with it.
			_ = s.term.run(ctx, "kill-window", "-t", w.ID)
			break
		}
		if err := s.typeInWindow(ctx, &w, script.Command); err != nil {
			return RunScriptResponse{}, err
		}
		return RunScriptResponse{Window: w.TerminalWindow}, nil
	}

	w, err := s.openTermWindow(ctx, script.Name, dir, map[string]string{termScriptOption: id, termScriptDirOption: dirKey})
	if err != nil {
		return RunScriptResponse{}, err
	}
	w.ScriptID, w.scriptDir = id, dirKey
	if err := s.typeInWindow(ctx, &w, script.Command); err != nil {
		return RunScriptResponse{}, err
	}
	return RunScriptResponse{Window: w.TerminalWindow}, nil
}

// scriptDirKey stands for a folder in a tmux option, where a path could hold the
// tab that separates fields.
func scriptDirKey(dir string) string {
	sum := sha256.Sum256([]byte(dir))
	return hex.EncodeToString(sum[:8])
}

// stopInWindow presses Ctrl+C until the shell is back.
func (s *Server) stopInWindow(ctx context.Context, win string) bool {
	for range 2 {
		if s.term.run(ctx, "send-keys", "-t", win, "C-c") != nil {
			return false
		}
		if s.term.waitIdle(ctx, win, scriptStopWait/2) {
			return true
		}
	}
	return false
}

// detectScripts reads package.json, Makefile and justfile in root and in the
// folders right under it. On a slow disk it stops after detectScriptsBudget with
// what it has: the list is a suggestion, and the page waits for it.
func detectScripts(ctx context.Context, root string) []DetectedScript {
	ctx, cancel := context.WithTimeout(ctx, detectScriptsBudget)
	defer cancel()
	dirs := []string{""}
	entries, _ := os.ReadDir(root)
	for _, e := range entries {
		if len(dirs) >= detectScriptsDirCap {
			break
		}
		n := e.Name()
		if e.IsDir() && !strings.HasPrefix(n, ".") && n != "node_modules" && n != "vendor" && n != "dist" && n != "build" && n != "target" {
			dirs = append(dirs, n)
		}
	}
	out := []DetectedScript{}
	for _, dir := range dirs {
		if ctx.Err() != nil {
			break
		}
		abs := filepath.Join(root, dir)
		found := detectPackageScripts(root, abs)
		found = append(found, detectMakeTargets(abs)...)
		found = append(found, detectJustRecipes(abs)...)
		for _, d := range found {
			if len(out) >= maxDetectedScripts {
				return out
			}
			d.CWD = dir
			out = append(out, d)
		}
	}
	return out
}

func readSmallFile(path string) []byte {
	st, err := os.Stat(path)
	if err != nil || !st.Mode().IsRegular() || st.Size() > maxScriptFileBytes {
		return nil
	}
	b, _ := os.ReadFile(path)
	return b
}

var scriptRank = map[string]int{"dev": 0, "start": 1, "serve": 2, "preview": 3, "test": 4, "build": 5, "lint": 6, "check": 7}

func detectPackageScripts(root, dir string) []DetectedScript {
	raw := readSmallFile(filepath.Join(dir, "package.json"))
	if raw == nil {
		return nil
	}
	var pkg struct {
		Scripts        map[string]string `json:"scripts"`
		PackageManager string            `json:"packageManager"`
	}
	if json.Unmarshal(raw, &pkg) != nil {
		return nil
	}
	run := packageRunner(root, dir, pkg.PackageManager)
	var out []DetectedScript
	for name := range pkg.Scripts {
		if strings.ContainsAny(name, " \t'\"$`\\;&|<>()") || isLifecycleScript(name, pkg.Scripts) {
			continue
		}
		out = append(out, DetectedScript{Name: name, Command: run + " " + name, Source: "package.json"})
	}
	sort.Slice(out, func(i, j int) bool {
		ri, oki := scriptRank[out[i].Name]
		rj, okj := scriptRank[out[j].Name]
		if oki != okj {
			return oki
		}
		if ri != rj {
			return ri < rj
		}
		return out[i].Name < out[j].Name
	})
	return out
}

// isLifecycleScript says that the package manager runs name by itself.
func isLifecycleScript(name string, all map[string]string) bool {
	switch name {
	case "prepare", "prepublishOnly", "prepack", "postpack", "install", "preinstall", "postinstall":
		return true
	}
	for _, p := range []string{"pre", "post"} {
		if base, ok := strings.CutPrefix(name, p); ok && all[base] != "" {
			return true
		}
	}
	return false
}

func packageRunner(root, dir, declared string) string {
	for _, pm := range []string{"pnpm", "yarn", "bun", "npm"} {
		if strings.HasPrefix(declared, pm+"@") {
			return pm + " run"
		}
	}
	locks := []struct{ file, run string }{
		{"pnpm-lock.yaml", "pnpm run"}, {"yarn.lock", "yarn run"}, {"bun.lock", "bun run"}, {"bun.lockb", "bun run"}, {"package-lock.json", "npm run"},
	}
	for _, d := range []string{dir, root} {
		for _, l := range locks {
			if _, err := os.Stat(filepath.Join(d, l.file)); err == nil {
				return l.run
			}
		}
	}
	return "npm run"
}

func detectMakeTargets(dir string) []DetectedScript {
	var raw []byte
	for _, name := range []string{"GNUmakefile", "makefile", "Makefile"} {
		if raw = readSmallFile(filepath.Join(dir, name)); raw != nil {
			break
		}
	}
	return detectLines(raw, "Makefile", "make ", func(line string) string {
		m := makeTargetRe.FindStringSubmatch(line)
		// A target with a dot or a slash is a file make builds.
		if m == nil || strings.Contains(m[1], ".") {
			return ""
		}
		return m[1]
	})
}

func detectJustRecipes(dir string) []DetectedScript {
	var raw []byte
	for _, name := range []string{"justfile", "Justfile", ".justfile"} {
		if raw = readSmallFile(filepath.Join(dir, name)); raw != nil {
			break
		}
	}
	private := false
	return detectLines(raw, "justfile", "just ", func(line string) string {
		if strings.HasPrefix(line, "[") {
			private = private || strings.Contains(line, "private")
			return ""
		}
		m := justRecipeRe.FindStringSubmatch(line)
		if m == nil {
			return ""
		}
		wasPrivate := private
		private = false
		for _, param := range strings.Fields(m[2]) {
			// A recipe that needs an argument does not run by its name alone.
			if !strings.Contains(param, "=") && !strings.HasPrefix(param, "*") {
				return ""
			}
		}
		if wasPrivate || m[1] == "alias" || m[1] == "set" || m[1] == "export" || m[1] == "import" || m[1] == "mod" {
			return ""
		}
		return m[1]
	})
}

func detectLines(raw []byte, source, run string, name func(line string) string) []DetectedScript {
	var out []DetectedScript
	seen := map[string]bool{}
	for _, line := range strings.Split(string(raw), "\n") {
		line = strings.TrimRight(line, "\r")
		if n := name(line); n != "" && !seen[n] {
			seen[n] = true
			out = append(out, DetectedScript{Name: n, Command: run + n, Source: source})
		}
	}
	return out
}

// terminalsFingerprint changes when a page's list of terminals would.
func terminalsFingerprint(list []TerminalWindow) string {
	var b strings.Builder
	for _, w := range list {
		b.WriteString(w.ID + "\x00" + w.Name + "\x00" + w.CWD + "\x00" + w.Command + "\x00" + strconv.FormatBool(w.Running) + "\x00" + w.ScriptID + "\n")
	}
	return b.String()
}
