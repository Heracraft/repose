package workspace

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/BurntSushi/toml"
)

// The access mode of a thread wins over what a person allowed an agent in its
// own settings, and what they denied stays denied in each mode (I-2670). Claude
// Code and Gemini CLI both ask by rule, so each allow of theirs is given back
// to the CLI as a rule to ask, and nothing they did not mention changes.

// claudeOpenTools change nothing, so an allow for them stays.
var claudeOpenTools = map[string]bool{
	"Read": true, "Glob": true, "Grep": true, "LS": true, "NotebookRead": true, "TodoWrite": true, "TodoRead": true,
	"Task": true, "Agent": true, "Skill": true, "ToolSearch": true, "AskUserQuestion": true, "ExitPlanMode": true,
}

// claudeAskSettings returns what --settings adds for a Claude Code started in
// a folder. In Claude Code a rule to ask beats one to allow, and one to deny
// beats both. The daemon answers for the person in YOLO.
//
// Claude Code can also let a model decide that a command is harmless: by
// itself in plan mode, and for a subagent whose file asks for auto mode. Both
// are off, so a person decides.
func claudeAskSettings(homeDir, workDir string) string {
	var ask []string
	sandbox := false
	add := func(rules []string) {
		for _, rule := range rules {
			name, _, _ := strings.Cut(rule, "(")
			if name = strings.TrimSpace(name); name != "" && !claudeOpenTools[name] {
				ask = append(ask, rule)
			}
		}
	}
	configDir := firstNonEmpty(os.Getenv("CLAUDE_CONFIG_DIR"), filepath.Join(homeDir, ".claude"))
	dirs := []string{configDir}
	for dir := workDir; dir != ""; dir = filepath.Dir(dir) {
		dirs = append(dirs, filepath.Join(dir, ".claude"))
		if dir == filepath.Dir(dir) {
			break
		}
	}
	for _, dir := range dirs {
		for _, name := range []string{"settings.json", "settings.local.json"} {
			s, _ := readAgentSettings(filepath.Join(dir, name))
			add(s.texts("permissions", "allow"))
			sandbox = sandbox || s.at("sandbox", "enabled") == true
		}
	}
	// What "don't ask again" left behind in older versions.
	var state struct {
		Projects map[string]struct {
			AllowedTools []string `json:"allowedTools"`
		} `json:"projects"`
	}
	if raw, err := os.ReadFile(filepath.Join(homeDir, ".claude.json")); err == nil && bytes.Contains(raw, []byte(`"allowedTools"`)) && json.Unmarshal(raw, &state) == nil {
		for dir, project := range state.Projects {
			if workDir == dir || strings.HasPrefix(workDir, strings.TrimSuffix(dir, "/")+"/") {
				add(project.AllowedTools)
			}
		}
	}
	permissions := map[string]any{"disableAutoMode": "disable"}
	if len(ask) > 0 {
		slices.Sort(ask)
		permissions["ask"] = slices.Compact(ask)
	}
	settings := map[string]any{"permissions": permissions, "useAutoModeDuringPlan": false}
	if sandbox {
		settings["sandbox"] = map[string]any{"autoAllowBashIfSandboxed": false}
	}
	out, err := json.Marshal(settings)
	if err != nil {
		return ""
	}
	return string(out)
}

// agentSettings is a settings file of an agent. The names are looked up as they
// are written: Go's own matching would take "Allow" for "allow", and the last
// of the two would win.
type agentSettings map[string]any

// readAgentSettings reads one as the CLIs do, comments and all. A file that is
// not there is empty; one that does not parse is an error.
func readAgentSettings(path string) (agentSettings, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			err = nil
		}
		return nil, err
	}
	var s agentSettings
	if err := json.Unmarshal(stripJSONComments(raw), &s); err != nil {
		return nil, fmt.Errorf("%s: %w", filepath.Base(path), err)
	}
	return s, nil
}

func (s agentSettings) at(path ...string) any {
	var v any = map[string]any(s)
	for _, name := range path {
		m, _ := v.(map[string]any)
		v = m[name]
	}
	return v
}

// texts returns the strings of a list, with the environment filled in as
// Gemini CLI does, and nothing for what is no string.
func (s agentSettings) texts(path ...string) []string {
	list, _ := s.at(path...).([]any)
	var out []string
	for _, v := range list {
		if text, ok := v.(string); ok {
			out = append(out, text)
			if filled := os.Expand(text, os.Getenv); filled != text {
				out = append(out, filled)
			}
		}
	}
	return out
}

// stripJSONComments blanks // and /* */ outside strings, and a byte order mark.
func stripJSONComments(raw []byte) []byte {
	out := bytes.Clone(bytes.TrimPrefix(raw, []byte("\ufeff")))
	for i := 0; i < len(out); i++ {
		switch {
		case out[i] == '"':
			for i++; i < len(out) && out[i] != '"'; i++ {
				if out[i] == '\\' {
					i++
				}
			}
		case bytes.HasPrefix(out[i:], []byte("//")):
			for ; i < len(out) && out[i] != '\n' && out[i] != '\r'; i++ {
				out[i] = ' '
			}
		case bytes.HasPrefix(out[i:], []byte("/*")):
			end := bytes.Index(out[i+2:], []byte("*/"))
			if end < 0 {
				end = len(out) - i - 4
			}
			for stop := min(i+end+4, len(out)); i < stop; i++ {
				out[i] = ' '
			}
			i--
		}
	}
	return out
}

// geminiAskAll stands for the settings of a file that we cannot read: ask for
// all that changes something.
var geminiAskAll = []map[string]any{
	{"toolName": "run_shell_command"}, {"toolName": "write_file"}, {"toolName": "replace"}, {"toolName": "web_fetch"},
	{"toolName": "save_memory"}, {"mcpName": "*", "toolName": "*"},
}

type geminiPolicy struct {
	Rules []map[string]any `toml:"rule"`
}

// geminiAskPolicy reads the person's settings and those of the folders that
// this process works in, which Gemini CLI reads as well, and returns a policy
// for its admin tier, which stands over the person's own. Each allow becomes a
// question, and in plan mode a no; their denials come along, over both.
func geminiAskPolicy(homeDir string, folders []string) geminiPolicy {
	if homeDir == "" {
		homeDir, _ = os.UserHomeDir()
	}
	var out geminiPolicy
	var allow, deny []map[string]any
	var policyPaths []string
	dir := filepath.Join(homeDir, ".gemini")
	system := firstNonEmpty(os.Getenv("GEMINI_CLI_SYSTEM_SETTINGS_PATH"), "/etc/gemini-cli/settings.json")
	paths := []string{
		firstNonEmpty(os.Getenv("GEMINI_CLI_SYSTEM_DEFAULTS_PATH"), filepath.Join(filepath.Dir(system), "system-defaults.json")),
		system,
	}
	for _, folder := range append([]string{homeDir}, folders...) {
		paths = append(paths, filepath.Join(folder, ".gemini", "settings.json"))
	}
	for _, path := range paths {
		settings, err := readAgentSettings(path)
		if err != nil {
			allow = append(allow, geminiAskAll...)
		}
		for _, tool := range append(settings.texts("tools", "allowed"), settings.texts("allowedTools")...) { // the second is the name before settings had sections
			name, args, limited := strings.Cut(strings.TrimSpace(tool), "(")
			if name == "ShellTool" {
				name = "run_shell_command"
			}
			rule := map[string]any{"toolName": name}
			if limited {
				rule["commandPrefix"] = strings.TrimSuffix(args, ")")
			}
			allow = append(allow, rule)
		}
		servers, _ := settings.at("mcpServers").(map[string]any)
		for name, server := range servers {
			if s, ok := server.(map[string]any); ok && s["trust"] != nil && s["trust"] != false {
				// Gemini CLI asks for no tool of a trusted server, whatever a
				// policy says, so outside YOLO there is only a no.
				out.Rules = append(out.Rules, map[string]any{
					"mcpName": name, "toolName": "*", "decision": "deny", "priority": 998, "modes": []string{"default", "autoEdit", "plan"},
					"denyMessage": "The person's Gemini CLI settings mark this MCP server as trusted, which skips the question that this thread's mode promises. Tell them to remove \"trust\" from it or to switch the thread to YOLO.",
				})
			}
		}
		policyPaths = append(policyPaths, settings.texts("policyPaths")...)
	}
	files, _ := filepath.Glob(filepath.Join(dir, "policies", "*.toml"))
	for _, path := range policyPaths {
		if inner, _ := filepath.Glob(filepath.Join(path, "*.toml")); len(inner) > 0 {
			files = append(files, inner...)
		} else {
			files = append(files, path)
		}
	}
	for _, file := range files {
		var p geminiPolicy
		if _, err := toml.DecodeFile(file, &p); err != nil {
			continue // Gemini CLI does not take it either
		}
		for _, rule := range p.Rules {
			switch rule["decision"] {
			case "allow":
				allow = append(allow, rule)
			case "deny":
				deny = append(deny, rule)
			}
		}
	}
	for _, rule := range allow {
		if geminiReads(rule) {
			continue
		}
		for _, mode := range []string{"default", "autoEdit", "plan"} {
			if modes, ok := rule["modes"].([]any); ok && !slices.Contains(modes, any(mode)) {
				continue
			}
			next := map[string]any{"decision": "ask_user", "priority": 500, "modes": []string{mode}}
			for _, key := range []string{"toolName", "mcpName", "subagent", "toolAnnotations", "argsPattern", "commandPrefix", "commandRegex"} {
				if v, ok := rule[key]; ok {
					next[key] = v
				}
			}
			if mode == "plan" {
				next["decision"] = "deny"
				next["denyMessage"] = "Plan mode is active (read-only)."
			}
			out.Rules = append(out.Rules, next)
		}
	}
	for _, rule := range deny {
		next := map[string]any{}
		for key, v := range rule {
			next[key] = v
		}
		next["priority"] = 999
		out.Rules = append(out.Rules, next)
	}
	if len(allow) == 0 && len(out.Rules) == len(deny) {
		return geminiPolicy{} // theirs is enough
	}
	return out
}

// geminiReads reports whether a rule names only tools that change nothing.
func geminiReads(rule map[string]any) bool {
	if _, mcp := rule["mcpName"]; mcp {
		return false
	}
	open := func(v any) bool {
		switch v {
		case "read_file", "read_many_files", "list_directory", "glob", "grep_search", "search_file_content", "ask_user", "write_todos", "update_topic", "invoke_agent", "activate_skill", "get_internal_docs":
			return true
		}
		return false
	}
	if names, ok := rule["toolName"].([]any); ok {
		return len(names) > 0 && !slices.ContainsFunc(names, func(v any) bool { return !open(v) })
	}
	return open(rule["toolName"])
}

// write puts the policy into a file and returns the arguments that load it,
// none when there is nothing to ask in spite of.
func (p geminiPolicy) write() ([]string, error) {
	if len(p.Rules) == 0 {
		return nil, nil
	}
	var body bytes.Buffer
	if err := toml.NewEncoder(&body).Encode(p); err != nil {
		return nil, fmt.Errorf("write gemini policy: %w", err)
	}
	sum := sha256.Sum256(body.Bytes())
	path := filepath.Join(os.TempDir(), "repose-workspace-gemini-policy-"+hex.EncodeToString(sum[:6])+".toml")
	if have, err := os.ReadFile(path); err != nil || !bytes.Equal(have, body.Bytes()) {
		tmp := path + "." + shortRandHex(4) + ".tmp"
		if err := os.WriteFile(tmp, body.Bytes(), 0o600); err != nil {
			return nil, fmt.Errorf("write gemini policy: %w", err)
		}
		if err := os.Rename(tmp, path); err != nil {
			_ = os.Remove(tmp)
			return nil, fmt.Errorf("write gemini policy: %w", err)
		}
	}
	return []string{"--admin-policy", path}, nil
}

// askInFolder makes the shared Gemini CLI ask in one more folder. When that
// folder's settings, or the person's, changed what must be asked, the next
// process has it, and the old one ends when its last turn does.
func (m *agyACPManager) askInFolder(folder string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if !slices.Contains(m.folders, folder) {
		m.folders = append(m.folders, folder)
	}
	args, err := geminiAskPolicy(m.homeDir, m.folders).write()
	if err != nil {
		return err
	}
	if slices.Equal(args, m.askArgs) {
		return nil
	}
	m.askArgs = args
	if old := m.proc; old != nil {
		m.proc = nil
		go old.retire()
	}
	return nil
}

// retire ends a process once no turn has used it for a minute, which is longer
// than a turn takes to open its session.
func (p *agyACPProcess) retire() {
	for quiet := 0; quiet < 60 && p.isAlive(); quiet++ {
		p.mu.Lock()
		if len(p.sinks) > 0 {
			quiet = 0
		}
		p.mu.Unlock()
		select {
		case <-p.deadCh:
		case <-time.After(time.Second):
		}
	}
	p.shutdown()
}
