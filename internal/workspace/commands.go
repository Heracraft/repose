package workspace

import (
	"context"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	slashCommandsCacheTTL  = 30 * time.Second
	maxDiscoveredCommands  = 128
	maxCommandSubdirDepth  = 3
	maxSkillFrontmatterLen = 16384
)

type slashCommandsCache struct {
	mu      sync.Mutex
	entries map[string]cachedSlashCommands
}

type cachedSlashCommands struct {
	at     time.Time
	cmds   []SlashCommandOption
	hidden map[string]bool
}

func newSlashCommandsCache() *slashCommandsCache {
	return &slashCommandsCache{entries: make(map[string]cachedSlashCommands)}
}

func (c *slashCommandsCache) Forget() {
	if c == nil {
		return
	}
	c.mu.Lock()
	c.entries = make(map[string]cachedSlashCommands)
	c.mu.Unlock()
}

// Discover returns commands for callers that did not specify a harness.
func (c *slashCommandsCache) Discover(workDir, homeDir string, agyACP *agyACPManager) []SlashCommandOption {
	return c.DiscoverForAgent("", workDir, homeDir, agyACP)
}

// DiscoverForAgent returns slash commands and user-invocable skills scoped to
// the active harness, worktree, and home directory.
func (c *slashCommandsCache) DiscoverForAgent(agent AgentKind, workDir, homeDir string, liveACP *agyACPManager) []SlashCommandOption {
	key := string(agent) + "\x00" + workDir + "\x00" + homeDir
	var base []SlashCommandOption
	var hidden map[string]bool
	if c != nil {
		c.mu.Lock()
		if hit, ok := c.entries[key]; ok && time.Since(hit.at) < slashCommandsCacheTTL {
			base = make([]SlashCommandOption, len(hit.cmds))
			copy(base, hit.cmds)
			if len(hit.hidden) > 0 {
				hidden = make(map[string]bool, len(hit.hidden))
				for k, v := range hit.hidden {
					hidden[k] = v
				}
			}
			c.mu.Unlock()
		} else {
			c.mu.Unlock()
		}
	}

	if base == nil {
		base, hidden = scanHarnessCommandsWithHidden(agent, workDir, homeDir)
		if c != nil {
			c.mu.Lock()
			// Bound cache size against unbounded growth across many worktrees/agents.
			if len(c.entries) > 64 {
				c.entries = make(map[string]cachedSlashCommands)
			}
			c.entries[key] = cachedSlashCommands{at: time.Now(), cmds: base, hidden: hidden}
			c.mu.Unlock()
		}
	}

	if agent == AgentAgy || agent == "" {
		for k := range collectAgyBuiltinSkillSlugs(homeDir) {
			if hidden == nil {
				hidden = make(map[string]bool)
			}
			hidden[k] = true
		}
	}
	return mergeLiveACPCommandsForAgent(agent, base, liveACP, hidden)
}

func parseOptionalAgentKind(raw string) AgentKind {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "claude", "claude-code":
		return AgentClaude
	case "codex":
		return AgentCodex
	case "agy", "antigravity":
		return AgentAgy
	case "gemini", "gemini-cli":
		return AgentGemini
	case "opencode":
		return AgentOpenCode
	case "pi":
		return AgentPi
	default:
		return ""
	}
}

func isWorkspaceBuiltinSlash(name string) bool {
	switch strings.ToLower(strings.TrimPrefix(strings.TrimSpace(name), "/")) {
	case "plan", "compact", "clear", "model", "side", "btw", "aside", "browser",
		"new", "preview", "refresh", "wake", "freeze", "snapshot", "done", "settle",
		"ask", "supervised", "default", "yolo", "full", "auto", "effort", "thinking",
		"zoom", "skills":
		return true
	default:
		return false
	}
}

// mergeLiveACPCommands preserves backward compatibility for existing callers/tests.
func mergeLiveACPCommands(base []SlashCommandOption, agyACP *agyACPManager) []SlashCommandOption {
	return mergeLiveACPCommandsForAgent(AgentAgy, base, agyACP, nil)
}

func mergeLiveACPCommandsForAgent(agent AgentKind, base []SlashCommandOption, liveACP *agyACPManager, hiddenBuiltins map[string]bool) []SlashCommandOption {
	seen := make(map[string]bool, len(base)+16)
	out := make([]SlashCommandOption, 0, len(base)+16)
	for _, cmd := range base {
		k := strings.ToLower(cmd.Name)
		if k == "" || seen[k] {
			continue
		}
		seen[k] = true
		out = append(out, cmd)
	}

	if liveACP != nil {
		source := string(agent)
		if source == "" {
			source = string(liveACP.agent)
		}
		if source == "" {
			source = string(AgentAgy)
		}
		for _, cmd := range liveACP.AvailableCommands() {
			k := strings.ToLower(strings.TrimPrefix(strings.TrimSpace(cmd.Name), "/"))
			if k == "" || seen[k] || isWorkspaceBuiltinSlash(k) {
				continue
			}
			// Suppress harness-internal built-in skills (e.g. ~/.gemini/antigravity-cli/builtin/skills)
			// unless the user explicitly installed an overriding repo/user skill (already in `seen`).
			if hiddenBuiltins[k] || strings.HasPrefix(k, "swarm_") {
				continue
			}
			seen[k] = true
			out = append(out, SlashCommandOption{
				Name:        k,
				Description: truncateInlineUTF8(firstSentence(strings.TrimSpace(cmd.Description)), 140),
				Category:    "agent",
				Source:      source,
				ArgHint:     strings.TrimSpace(cmd.ArgHint),
			})
		}
	}

	sort.SliceStable(out, func(i, j int) bool {
		ri, rj := commandCategoryRank(out[i].Category), commandCategoryRank(out[j].Category)
		if ri != rj {
			return ri < rj
		}
		return out[i].Name < out[j].Name
	})
	return out
}

func commandCategoryRank(cat string) int {
	switch cat {
	case "command":
		return 0
	case "agent":
		return 1
	case "skill":
		return 2
	default:
		return 3
	}
}

type discoveredSkill struct {
	Option SlashCommandOption
	Path   string
}

type skillRoot struct {
	dir    string
	source string // "repo" | "user"
}

type commandRoot struct {
	dir    string
	source string // "repo" | "user"
	format string // "md" | "toml"
	prefix string // optional name prefix, e.g. "prompts:" for Codex
}

func skillRootsForAgent(agent AgentKind, workDir, homeDir string) []skillRoot {
	var roots []skillRoot
	add := func(dir, source string) {
		if dir != "" {
			roots = append(roots, skillRoot{dir: dir, source: source})
		}
	}

	switch agent {
	case AgentClaude:
		if workDir != "" {
			add(filepath.Join(workDir, ".claude", "skills"), "repo")
			add(filepath.Join(workDir, ".agents", "skills"), "repo")
		}
		if homeDir != "" {
			add(filepath.Join(homeDir, ".claude", "skills"), "user")
			add(filepath.Join(homeDir, ".agents", "skills"), "user")
		}
	case AgentCodex:
		if workDir != "" {
			add(filepath.Join(workDir, ".codex", "skills"), "repo")
			add(filepath.Join(workDir, ".agents", "skills"), "repo")
		}
		if homeDir != "" {
			add(filepath.Join(homeDir, ".codex", "skills"), "user")
			add(filepath.Join(homeDir, ".agents", "skills"), "user")
		}
	case AgentAgy:
		if workDir != "" {
			add(filepath.Join(workDir, ".gemini", "skills"), "repo")
			add(filepath.Join(workDir, ".agents", "skills"), "repo")
			add(filepath.Join(workDir, ".claude", "skills"), "repo")
		}
		if homeDir != "" {
			add(filepath.Join(homeDir, ".gemini", "config", "skills"), "user")
			add(filepath.Join(homeDir, ".gemini", "antigravity-cli", "skills"), "user")
			add(filepath.Join(homeDir, ".agents", "skills"), "user")
			add(filepath.Join(homeDir, ".claude", "skills"), "user")
		}
	case AgentGemini:
		if workDir != "" {
			add(filepath.Join(workDir, ".gemini", "skills"), "repo")
			add(filepath.Join(workDir, ".agents", "skills"), "repo")
		}
		if homeDir != "" {
			add(filepath.Join(homeDir, ".gemini", "skills"), "user")
			add(filepath.Join(homeDir, ".agents", "skills"), "user")
		}
	case AgentOpenCode:
		if workDir != "" {
			add(filepath.Join(workDir, ".opencode", "skills"), "repo")
			add(filepath.Join(workDir, ".agents", "skills"), "repo")
			add(filepath.Join(workDir, ".claude", "skills"), "repo")
		}
		if homeDir != "" {
			add(filepath.Join(homeDir, ".config", "opencode", "skills"), "user")
			add(filepath.Join(homeDir, ".agents", "skills"), "user")
			add(filepath.Join(homeDir, ".claude", "skills"), "user")
		}
	case AgentPi:
		if workDir != "" {
			add(filepath.Join(workDir, ".pi", "skills"), "repo")
			add(filepath.Join(workDir, ".agents", "skills"), "repo")
		}
		if homeDir != "" {
			add(filepath.Join(homeDir, ".pi", "agent", "skills"), "user")
			add(filepath.Join(homeDir, ".agents", "skills"), "user")
		}
	default:
		// Legacy / unspecified agent: portable user & repo skill roots only
		// (never harness-internal builtin directories).
		if workDir != "" {
			add(filepath.Join(workDir, ".agents", "skills"), "repo")
			add(filepath.Join(workDir, ".claude", "skills"), "repo")
		}
		if homeDir != "" {
			add(filepath.Join(homeDir, ".agents", "skills"), "user")
			add(filepath.Join(homeDir, ".claude", "skills"), "user")
			add(filepath.Join(homeDir, ".gemini", "config", "skills"), "user")
		}
	}
	return roots
}

func commandRootsForAgent(agent AgentKind, workDir, homeDir string) []commandRoot {
	var roots []commandRoot
	add := func(dir, source, format, prefix string) {
		if dir != "" {
			roots = append(roots, commandRoot{dir: dir, source: source, format: format, prefix: prefix})
		}
	}

	switch agent {
	case AgentClaude:
		if workDir != "" {
			add(filepath.Join(workDir, ".claude", "commands"), "repo", "md", "")
		}
		if homeDir != "" {
			add(filepath.Join(homeDir, ".claude", "commands"), "user", "md", "")
		}
	case AgentCodex:
		if homeDir != "" {
			add(filepath.Join(homeDir, ".codex", "prompts"), "user", "md", "prompts:")
		}
	case AgentGemini:
		if workDir != "" {
			add(filepath.Join(workDir, ".gemini", "commands"), "repo", "toml", "")
		}
		if homeDir != "" {
			add(filepath.Join(homeDir, ".gemini", "commands"), "user", "toml", "")
		}
	case AgentOpenCode:
		if workDir != "" {
			add(filepath.Join(workDir, ".opencode", "commands"), "repo", "md", "")
			add(filepath.Join(workDir, ".opencode", "command"), "repo", "md", "")
		}
		if homeDir != "" {
			add(filepath.Join(homeDir, ".config", "opencode", "commands"), "user", "md", "")
			add(filepath.Join(homeDir, ".config", "opencode", "command"), "user", "md", "")
		}
	case AgentPi:
		if workDir != "" {
			add(filepath.Join(workDir, ".pi", "prompts"), "repo", "md", "")
			add(filepath.Join(workDir, ".pi", "agent", "prompts"), "repo", "md", "")
		}
		if homeDir != "" {
			add(filepath.Join(homeDir, ".pi", "agent", "prompts"), "user", "md", "")
		}
	}
	return roots
}

// collectAgyBuiltinSkillSlugs reads ~/.gemini/antigravity-cli/builtin/skills so
// agy's internal runtime skills can be filtered out of live ACP command updates
// without maintaining a hardcoded denylist that drifts across agy releases.
func collectAgyBuiltinSkillSlugs(homeDir string) map[string]bool {
	if homeDir == "" {
		return nil
	}
	dir := filepath.Join(homeDir, ".gemini", "antigravity-cli", "builtin", "skills")
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	slugs := make(map[string]bool, len(entries)*2)
	for _, ent := range entries {
		name := ent.Name()
		if strings.HasPrefix(name, ".") {
			continue
		}
		slugs[strings.ToLower(name)] = true
		raw, err := os.ReadFile(filepath.Join(dir, name, "SKILL.md"))
		if err != nil || len(raw) == 0 {
			continue
		}
		if len(raw) > maxSkillFrontmatterLen {
			raw = raw[:maxSkillFrontmatterLen]
		}
		fm := parseSkillFrontmatterMeta(string(raw))
		if s := strings.ToLower(strings.TrimPrefix(strings.TrimSpace(fm.Name), "/")); s != "" {
			slugs[s] = true
		}
	}
	return slugs
}

// scanWorkspaceSkills preserves the legacy helper signature for tests.
func scanWorkspaceSkills(workDir, homeDir string) []SlashCommandOption {
	return scanHarnessCommands("", workDir, homeDir)
}

func scanHarnessCommands(agent AgentKind, workDir, homeDir string) []SlashCommandOption {
	cmds, _ := scanHarnessCommandsWithHidden(agent, workDir, homeDir)
	return cmds
}

func scanHarnessCommandsWithHidden(agent AgentKind, workDir, homeDir string) ([]SlashCommandOption, map[string]bool) {
	seen := make(map[string]bool)
	out := make([]SlashCommandOption, 0, 32)

	// 1. Custom slash commands / prompt templates take precedence over skills of
	// the same name because they are explicit user-authored commands.
	for _, root := range commandRootsForAgent(agent, workDir, homeDir) {
		for _, opt := range scanCustomCommandRoot(root) {
			if len(out) >= maxDiscoveredCommands {
				return out, nil
			}
			k := strings.ToLower(opt.Name)
			if k == "" || seen[k] || isWorkspaceBuiltinSlash(k) {
				continue
			}
			seen[k] = true
			out = append(out, opt)
		}
	}

	// 2. User & repo skills (strictly respecting open-standard visibility flags
	// and excluding harness-internal / system skills).
	skills, hidden := scanDiscoveredSkillsWithHidden(agent, workDir, homeDir)
	for _, sk := range skills {
		if len(out) >= maxDiscoveredCommands {
			return out, hidden
		}
		k := strings.ToLower(sk.Option.Name)
		if k == "" || seen[k] || isWorkspaceBuiltinSlash(k) {
			continue
		}
		seen[k] = true
		out = append(out, sk.Option)
	}

	return out, hidden
}

func scanDiscoveredSkills(agent AgentKind, workDir, homeDir string) []discoveredSkill {
	skills, _ := scanDiscoveredSkillsWithHidden(agent, workDir, homeDir)
	return skills
}

func scanDiscoveredSkillsWithHidden(agent AgentKind, workDir, homeDir string) ([]discoveredSkill, map[string]bool) {
	seen := make(map[string]bool)
	hidden := make(map[string]bool)
	var out []discoveredSkill
	for _, root := range skillRootsForAgent(agent, workDir, homeDir) {
		entries, err := os.ReadDir(root.dir)
		if err != nil {
			continue
		}
		for _, ent := range entries {
			if len(out) >= maxDiscoveredCommands {
				return out, hidden
			}
			name := ent.Name()
			if strings.HasPrefix(name, ".") {
				continue
			}
			skillPath := filepath.Join(root.dir, name, "SKILL.md")
			raw, err := os.ReadFile(skillPath)
			if err != nil || len(raw) == 0 {
				continue
			}
			if len(raw) > maxSkillFrontmatterLen {
				raw = raw[:maxSkillFrontmatterLen]
			}
			fm := parseSkillFrontmatterMeta(string(raw))
			slug := strings.TrimSpace(fm.Name)
			if slug == "" {
				slug = name
			}
			slug = strings.ToLower(strings.TrimPrefix(slug, "/"))
			if slug == "" || seen[slug] || strings.HasPrefix(slug, "swarm_") {
				continue
			}
			if !fm.isUserVisible() {
				// Record as seen & hidden so neither a lower-precedence duplicate nor
				// a live ACP update overrides an explicit user-invocable: false.
				seen[slug] = true
				hidden[slug] = true
				continue
			}
			seen[slug] = true
			desc := fm.ShortDescription
			if desc == "" {
				desc = firstSentence(fm.Description)
			}
			out = append(out, discoveredSkill{
				Option: SlashCommandOption{
					Name:        slug,
					Description: truncateUTF8(desc, 120),
					Category:    "skill",
					Source:      root.source,
					ArgHint:     truncateUTF8(strings.TrimSpace(fm.ArgHint), 48),
					ManualOnly:  fm.DisableModelInvocation,
				},
				Path: skillPath,
			})
		}
	}
	return out, hidden
}

func scanCustomCommandRoot(root commandRoot) []SlashCommandOption {
	var out []SlashCommandOption
	var walk func(dir string, relParts []string, depth int)
	walk = func(dir string, relParts []string, depth int) {
		if depth > maxCommandSubdirDepth || len(out) >= maxDiscoveredCommands {
			return
		}
		entries, err := os.ReadDir(dir)
		if err != nil {
			return
		}
		for _, ent := range entries {
			if len(out) >= maxDiscoveredCommands {
				return
			}
			name := ent.Name()
			if strings.HasPrefix(name, ".") {
				continue
			}
			full := filepath.Join(dir, name)
			info, err := os.Stat(full)
			if err != nil {
				continue
			}
			if info.IsDir() {
				walk(full, append(append([]string(nil), relParts...), name), depth+1)
				continue
			}
			if !info.Mode().IsRegular() {
				continue
			}
			lower := strings.ToLower(name)
			var baseName string
			switch root.format {
			case "toml":
				if !strings.HasSuffix(lower, ".toml") {
					continue
				}
				baseName = strings.TrimSuffix(name, filepath.Ext(name))
			default:
				if !strings.HasSuffix(lower, ".md") {
					continue
				}
				baseName = strings.TrimSuffix(name, filepath.Ext(name))
			}
			if baseName == "" || strings.EqualFold(baseName, "readme") {
				continue
			}
			raw, err := os.ReadFile(full)
			if err != nil || len(raw) == 0 {
				continue
			}
			if len(raw) > maxSkillFrontmatterLen {
				raw = raw[:maxSkillFrontmatterLen]
			}
			parts := append(append([]string(nil), relParts...), baseName)
			slug := root.prefix + strings.ToLower(strings.Join(parts, ":"))
			if root.format == "toml" {
				desc := parseGeminiTOMLDescription(string(raw))
				out = append(out, SlashCommandOption{
					Name:        slug,
					Description: truncateUTF8(firstSentence(desc), 120),
					Category:    "command",
					Source:      root.source,
				})
				continue
			}
			fm, body := parseMarkdownCommandMeta(string(raw))
			if !fm.isUserVisible() {
				continue
			}
			desc := fm.ShortDescription
			if desc == "" {
				desc = firstSentence(fm.Description)
			}
			if desc == "" {
				desc = firstSentence(firstNonHeadingLine(body))
			}
			out = append(out, SlashCommandOption{
				Name:        slug,
				Description: truncateUTF8(desc, 120),
				Category:    "command",
				Source:      root.source,
				ArgHint:     truncateUTF8(strings.TrimSpace(fm.ArgHint), 48),
				ManualOnly:  true,
			})
		}
	}
	walk(root.dir, nil, 0)
	return out
}

type skillFrontmatter struct {
	Name                   string
	Description            string
	ShortDescription       string
	ArgHint                string
	UserInvocable          *bool
	DisableSlashCommand    bool
	DisableModelInvocation bool
	Hidden                 bool
	OpenCodeSlash          *bool
	Surfaces               []string
}

func (fm skillFrontmatter) isUserVisible() bool {
	if fm.UserInvocable != nil && !*fm.UserInvocable {
		return false
	}
	if fm.DisableSlashCommand || fm.Hidden {
		return false
	}
	if fm.OpenCodeSlash != nil && !*fm.OpenCodeSlash {
		return false
	}
	if len(fm.Surfaces) > 0 {
		allowed := false
		for _, s := range fm.Surfaces {
			ls := strings.ToLower(strings.TrimSpace(s))
			if ls == "cli" || ls == "workspace" || ls == "web" || ls == "all" {
				allowed = true
				break
			}
		}
		if !allowed {
			return false
		}
	}
	return true
}

func parseMarkdownCommandMeta(content string) (skillFrontmatter, string) {
	norm := strings.ReplaceAll(content, "\r\n", "\n")
	lines := strings.Split(norm, "\n")
	if len(lines) >= 3 && strings.TrimSpace(lines[0]) == "---" {
		for i := 1; i < len(lines); i++ {
			if strings.TrimSpace(lines[i]) == "---" {
				return parseSkillFrontmatterMeta(norm), strings.Join(lines[i+1:], "\n")
			}
		}
	}
	return skillFrontmatter{}, norm
}

func parseSkillFrontmatterMeta(content string) skillFrontmatter {
	var fm skillFrontmatter
	lines := strings.Split(strings.ReplaceAll(content, "\r\n", "\n"), "\n")
	if len(lines) < 3 || strings.TrimSpace(lines[0]) != "---" {
		return fm
	}
	end := -1
	for i := 1; i < len(lines); i++ {
		if strings.TrimSpace(lines[i]) == "---" {
			end = i
			break
		}
	}
	if end < 0 {
		return fm
	}

	inMetadata := false
	inMetaSurfaces := false

	for i := 1; i < end; i++ {
		line := lines[i]
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		indent := leadingSpaces(line)

		if indent == 0 {
			inMetadata = false
			inMetaSurfaces = false
		} else if inMetaSurfaces && strings.HasPrefix(trimmed, "-") {
			item := strings.Trim(strings.TrimSpace(strings.TrimPrefix(trimmed, "-")), `"'`)
			if item != "" {
				fm.Surfaces = append(fm.Surfaces, item)
			}
			continue
		}

		k, rawVal, ok := strings.Cut(trimmed, ":")
		if !ok {
			continue
		}
		key := strings.ToLower(strings.TrimSpace(k))
		val := strings.TrimSpace(rawVal)

		if indent == 0 && key == "metadata" && val == "" {
			inMetadata = true
			inMetaSurfaces = false
			continue
		}

		// Handle YAML block scalars (>, >-, >+, |, |-, |+)
		if isYAMLBlockScalar(val) {
			var parts []string
			blockIndent := -1
			for j := i + 1; j < end; j++ {
				sub := lines[j]
				subTrim := strings.TrimSpace(sub)
				if subTrim == "" {
					continue
				}
				subIndent := leadingSpaces(sub)
				if subIndent <= indent {
					break
				}
				if blockIndent < 0 {
					blockIndent = subIndent
				}
				parts = append(parts, subTrim)
				i = j
			}
			val = strings.Join(parts, " ")
		} else {
			val = stripYAMLQuotes(val)
		}

		if inMetadata && indent > 0 {
			inMetaSurfaces = false
			switch key {
			case "short-description", "short_description":
				if val != "" {
					fm.ShortDescription = val
				}
			case "opencode/slash":
				if b, ok := parseYAMLBool(val); ok {
					fm.OpenCodeSlash = &b
				}
			case "surfaces":
				if val == "" {
					inMetaSurfaces = true
				} else {
					fm.Surfaces = append(fm.Surfaces, parseYAMLInlineList(val)...)
				}
			}
			continue
		}

		if indent > 0 {
			continue
		}

		switch key {
		case "name":
			if val != "" {
				fm.Name = val
			}
		case "description":
			if val != "" {
				fm.Description = val
			}
		case "short-description", "short_description":
			if val != "" {
				fm.ShortDescription = val
			}
		case "argument-hint", "argument_hint", "arg-hint", "arg_hint":
			if val != "" {
				fm.ArgHint = val
			}
		case "user-invocable", "user_invocable":
			if b, ok := parseYAMLBool(val); ok {
				fm.UserInvocable = &b
			}
		case "disable-slash-command", "disable_slash_command":
			if b, ok := parseYAMLBool(val); ok {
				fm.DisableSlashCommand = b
			}
		case "disable-model-invocation", "disable_model_invocation":
			if b, ok := parseYAMLBool(val); ok {
				fm.DisableModelInvocation = b
			}
		case "hidden", "internal":
			if b, ok := parseYAMLBool(val); ok && b {
				fm.Hidden = true
			}
		}
	}
	return fm
}

func isYAMLBlockScalar(val string) bool {
	switch val {
	case ">", ">-", ">+", "|", "|-", "|+":
		return true
	default:
		return false
	}
}

func leadingSpaces(s string) int {
	n := 0
	for _, r := range s {
		switch r {
		case ' ':
			n++
		case '\t':
			n += 2
		default:
			return n
		}
	}
	return n
}

func stripYAMLQuotes(val string) string {
	val = strings.TrimSpace(val)
	if len(val) >= 2 {
		if (val[0] == '"' && val[len(val)-1] == '"') || (val[0] == '\'' && val[len(val)-1] == '\'') {
			return val[1 : len(val)-1]
		}
	}
	return val
}

func parseYAMLBool(val string) (bool, bool) {
	switch strings.ToLower(strings.TrimSpace(stripYAMLQuotes(val))) {
	case "true", "yes", "on":
		return true, true
	case "false", "no", "off":
		return false, true
	default:
		return false, false
	}
}

func parseYAMLInlineList(val string) []string {
	v := strings.TrimSpace(val)
	v = strings.TrimPrefix(v, "[")
	v = strings.TrimSuffix(v, "]")
	if v == "" {
		return nil
	}
	raw := strings.Split(v, ",")
	out := make([]string, 0, len(raw))
	for _, item := range raw {
		if s := stripYAMLQuotes(item); s != "" {
			out = append(out, s)
		}
	}
	return out
}

var geminiTOMLDescRe = regexp.MustCompile(`(?m)^\s*description\s*=\s*(?:"""([\s\S]*?)"""|"([^"\n]*)"|'([^'\n]*)')`)

func parseGeminiTOMLDescription(content string) string {
	m := geminiTOMLDescRe.FindStringSubmatch(content)
	if len(m) == 0 {
		return ""
	}
	for i := 1; i < len(m); i++ {
		if s := strings.TrimSpace(m[i]); s != "" {
			return s
		}
	}
	return ""
}

func firstNonHeadingLine(body string) string {
	for _, line := range strings.Split(body, "\n") {
		t := strings.TrimSpace(line)
		if t == "" || strings.HasPrefix(t, "#") || strings.HasPrefix(t, "```") {
			continue
		}
		return t
	}
	return ""
}

var dollarSkillTokenRe = regexp.MustCompile(`(^|[\s(\[{,:;])\$([a-zA-Z][a-zA-Z0-9_-]{0,63})\b`)

// resolvePromptSkillDispatch translates user skill invocations (leading
// `/skill [args]` or `$skill` anywhere in the prompt) into the active harness's
// native invocation format across all six harnesses (claude, codex, agy,
// gemini, opencode, pi).
func resolvePromptSkillDispatch(agent AgentKind, workDir, homeDir, prompt string, hasPriorContext bool) (string, []ResolvedSkillRef) {
	trimmed := strings.TrimSpace(prompt)
	if trimmed == "" || strings.HasPrefix(trimmed, "!") {
		return prompt, nil
	}
	// Fast path: prompts with neither a leading `/` nor an inline `$skill`
	// token cannot match any skill trigger, avoiding a directory scan per turn.
	if !strings.HasPrefix(trimmed, "/") && !strings.ContainsRune(trimmed, '$') {
		return prompt, nil
	}

	skills := scanDiscoveredSkills(agent, workDir, homeDir)
	if len(skills) == 0 {
		return prompt, nil
	}
	byName := make(map[string]discoveredSkill, len(skills))
	for _, sk := range skills {
		byName[strings.ToLower(sk.Option.Name)] = sk
	}

	// 1. Check for a leading `/<skill>` (or Pi's `/skill:<skill>`) invocation.
	if strings.HasPrefix(trimmed, "/") {
		wsIdx := strings.IndexFunc(trimmed, unicode.IsSpace)
		token := trimmed
		rest := ""
		if wsIdx >= 0 {
			token = trimmed[:wsIdx]
			rest = strings.TrimSpace(trimmed[wsIdx+1:])
		}
		if !strings.Contains(token[1:], "/") {
			bare := strings.ToLower(strings.TrimPrefix(token, "/"))
			piPrefixed := false
			if strings.HasPrefix(bare, "skill:") {
				bare = strings.TrimPrefix(bare, "skill:")
				piPrefixed = true
			}
			if sk, ok := byName[bare]; ok {
				ref := ResolvedSkillRef{Name: sk.Option.Name, Path: sk.Path}
				return formatLeadingSkillPrompt(agent, sk, rest, hasPriorContext, piPrefixed), []ResolvedSkillRef{ref}
			}
		}
	}

	// 2. Check for a single leading `$<skill>` invocation (without additional `$skill` tokens).
	refs := extractDollarSkillRefs(prompt, byName)
	if len(refs) == 0 {
		return prompt, nil
	}

	if len(refs) == 1 && strings.HasPrefix(trimmed, "$") {
		wsIdx := strings.IndexFunc(trimmed, unicode.IsSpace)
		token := trimmed
		rest := ""
		if wsIdx >= 0 {
			token = trimmed[:wsIdx]
			rest = strings.TrimSpace(trimmed[wsIdx+1:])
		}
		if strings.EqualFold(strings.TrimPrefix(token, "$"), refs[0].Name) {
			if sk, ok := byName[strings.ToLower(refs[0].Name)]; ok {
				return formatLeadingSkillPrompt(agent, sk, rest, hasPriorContext, false), refs
			}
		}
	}

	// 3. Mid-sentence or multi-skill `$skill` references.
	// Codex natively understands `$name` + structured UserInput{type:"skill"}.
	if agent == AgentCodex {
		return prompt, refs
	}

	// For Claude, Agy, Pi, OpenCode, and Gemini, keep the user's natural prompt
	// readable and append a crisp explicit skill-path instruction block so every
	// harness reliably loads every referenced SKILL.md without being limited to
	// single-command slash syntax.
	var b strings.Builder
	b.WriteString(prompt)
	b.WriteString("\n\n[Invoked skills — read and follow each SKILL.md:\n")
	for _, ref := range refs {
		b.WriteString("- ")
		b.WriteString(ref.Name)
		b.WriteString(": ")
		b.WriteString(ref.Path)
		b.WriteByte('\n')
	}
	b.WriteByte(']')
	return b.String(), refs
}

func formatLeadingSkillPrompt(agent AgentKind, sk discoveredSkill, args string, hasPriorContext bool, alreadyPiPrefixed bool) string {
	joinArgs := func(prefix string) string {
		if args == "" {
			return prefix
		}
		return prefix + " " + args
	}

	switch agent {
	case AgentCodex:
		return joinArgs("$" + sk.Option.Name)
	case AgentPi:
		if hasPriorContext {
			return formatExplicitSkillCue(sk, args)
		}
		if alreadyPiPrefixed {
			return joinArgs("/skill:" + sk.Option.Name)
		}
		return joinArgs("/skill:" + sk.Option.Name)
	case AgentClaude, AgentAgy:
		if hasPriorContext {
			return formatExplicitSkillCue(sk, args)
		}
		return joinArgs("/" + sk.Option.Name)
	case AgentOpenCode, AgentGemini:
		// Neither OpenCode ACP nor Gemini ACP expands `/<skill>` as a slash
		// command (only custom commands in `.opencode/commands` / `.gemini/commands`
		// are slash commands; skills are activated via tool/file instructions).
		return formatExplicitSkillCue(sk, args)
	default:
		if hasPriorContext {
			return formatExplicitSkillCue(sk, args)
		}
		return joinArgs("/" + sk.Option.Name)
	}
}

func formatExplicitSkillCue(sk discoveredSkill, args string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Use the %q skill (read and follow instructions at %s).", sk.Option.Name, sk.Path)
	if args != "" {
		b.WriteString("\n\n")
		b.WriteString(args)
	}
	return b.String()
}

// extractDollarSkillRefs finds `$skill` tokens outside fenced code blocks and
// inline backtick spans, returning matched skills in first-seen order.
func extractDollarSkillRefs(prompt string, byName map[string]discoveredSkill) []ResolvedSkillRef {
	stripped := stripCodeSpansForSkillScan(prompt)
	matches := dollarSkillTokenRe.FindAllStringSubmatch(stripped, -1)
	if len(matches) == 0 {
		return nil
	}
	seen := make(map[string]bool, len(matches))
	var refs []ResolvedSkillRef
	for _, m := range matches {
		if len(m) < 3 {
			continue
		}
		key := strings.ToLower(m[2])
		if seen[key] {
			continue
		}
		if sk, ok := byName[key]; ok {
			seen[key] = true
			refs = append(refs, ResolvedSkillRef{Name: sk.Option.Name, Path: sk.Path})
		}
	}
	return refs
}

func stripCodeSpansForSkillScan(s string) string {
	var out strings.Builder
	out.Grow(len(s))
	inFence := false
	inInline := false
	lines := strings.Split(s, "\n")
	for li, line := range lines {
		if li > 0 {
			out.WriteByte('\n')
		}
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "```") || strings.HasPrefix(trimmed, "~~~") {
			inFence = !inFence
			continue
		}
		if inFence {
			continue
		}
		for i := 0; i < len(line); i++ {
			ch := line[i]
			if ch == '`' {
				inInline = !inInline
				out.WriteByte(' ')
				continue
			}
			if inInline {
				out.WriteByte(' ')
			} else {
				out.WriteByte(ch)
			}
		}
		inInline = false
	}
	return out.String()
}

// Ensure fs import stays used if needed by future directory helpers.
var _ fs.FileMode

func firstSentence(s string) string {
	s = strings.Join(strings.Fields(strings.TrimSpace(s)), " ")
	if s == "" {
		return ""
	}
	offset := 0
	for {
		rel := strings.Index(s[offset:], ". ")
		if rel < 0 {
			return s
		}
		idx := offset + rel
		if idx >= 110 {
			return s
		}
		if idx > 10 && !endsWithAbbrev(s[:idx+1]) {
			return s[:idx+1]
		}
		offset = idx + 2
	}
}

func endsWithAbbrev(prefix string) bool {
	lower := strings.ToLower(prefix)
	for _, abbr := range []string{"e.g.", "i.e.", "vs.", "etc.", "mr.", "dr."} {
		if strings.HasSuffix(lower, abbr) {
			return true
		}
	}
	return false
}

const (
	compactedSummaryMaxTotalBytes     = 8 * 1024
	compactedSummaryMaxTurns          = 16
	compactedSummaryRecentUserBytes   = 600
	compactedSummaryRecentAsstBytes   = 1200
	compactedSummaryOlderUserBytes    = 240
	compactedSummaryOlderAsstBytes    = 360
	compactedSummaryMaxEditedFilesLen = 240
	// collapseInlineScanLimit caps raw bytes scanned linearly before falling back
	// to head+tail slicing on multi-megabyte pathological inputs.
	collapseInlineScanLimit = 64 * 1024
)

// collapseInlineWhitespace trims, bounds, and collapses whitespace runs into
// single spaces. Inputs up to 64 KiB are collapsed cleanly before middle
// truncation so whitespace-heavy strings never lose middle content; larger
// inputs bound raw work to O(collapseInlineScanLimit).
func collapseInlineWhitespace(s string, maxBytes int) string {
	s = strings.TrimSpace(s)
	if s == "" || maxBytes <= 0 {
		return ""
	}
	collapse := func(in string) string {
		var b strings.Builder
		b.Grow(len(in))
		inSpace := false
		for _, r := range in {
			if unicode.IsSpace(r) {
				if !inSpace {
					b.WriteByte(' ')
					inSpace = true
				}
				continue
			}
			inSpace = false
			b.WriteRune(r)
		}
		return strings.TrimSpace(b.String())
	}
	if len(s) <= collapseInlineScanLimit {
		return truncateMiddleInlineUTF8(collapse(s), maxBytes)
	}
	half := collapseInlineScanLimit / 2
	headCut := half
	for headCut > 0 && !utf8.RuneStart(s[headCut]) {
		headCut--
	}
	tailStart := len(s) - half
	for tailStart < len(s) && !utf8.RuneStart(s[tailStart]) {
		tailStart++
	}
	head := collapse(s[:headCut])
	tail := collapse(s[tailStart:])
	const marker = " ... "
	if maxBytes <= len(marker)+16 {
		return truncateMiddleInlineUTF8(head, maxBytes)
	}
	avail := maxBytes - len(marker)
	hb := avail * 35 / 100
	tb := avail - hb
	if len(head) > hb {
		cut := hb
		for cut > 0 && !utf8.RuneStart(head[cut]) {
			cut--
		}
		head = strings.TrimSpace(head[:cut])
	}
	if len(tail) > tb {
		start := len(tail) - tb
		for start < len(tail) && !utf8.RuneStart(tail[start]) {
			start++
		}
		tail = strings.TrimSpace(tail[start:])
	}
	if head == "" {
		return tail
	}
	if tail == "" {
		return head
	}
	return head + marker + tail
}

// joinEditedFilesBounded formats a bounded, single-line comma-separated list of
// non-empty file paths without joining huge slices or slicing mid-filename.
func joinEditedFilesBounded(files []string, maxBytes int) string {
	if len(files) == 0 || maxBytes <= 0 {
		return ""
	}
	var b strings.Builder
	included := 0
	nonEmptyTotal := 0
	for _, raw := range files {
		if strings.TrimSpace(raw) != "" {
			nonEmptyTotal++
		}
	}
	if nonEmptyTotal == 0 {
		return ""
	}
	const moreReserve = 16 // ", +99999 more"
	seenNonEmpty := 0
	for _, raw := range files {
		clean := collapseInlineWhitespace(raw, maxBytes)
		if clean == "" {
			continue
		}
		seenNonEmpty++
		sepLen := 0
		if included > 0 {
			sepLen = 2
		}
		remainingAfter := nonEmptyTotal - seenNonEmpty
		reserve := 0
		if remainingAfter > 0 {
			reserve = moreReserve
		}
		if included > 0 && b.Len()+sepLen+len(clean)+reserve > maxBytes {
			remaining := nonEmptyTotal - included
			fmt.Fprintf(&b, ", +%d more", remaining)
			break
		}
		if included > 0 {
			b.WriteString(", ")
		}
		b.WriteString(clean)
		included++
	}
	return b.String()
}

func buildCompactedThreadSummary(turns []Turn, instructions string) string {
	var header strings.Builder
	header.WriteString("Compacted context from earlier turns in this thread")
	if inst := collapseInlineWhitespace(instructions, 160); inst != "" {
		header.WriteString(" (focus: ")
		header.WriteString(inst)
		header.WriteString(")")
	}
	header.WriteString(":\n\n")
	headerStr := header.String()

	if len(turns) == 0 {
		return headerStr
	}

	const compactedSummaryFooter = "\nContinue directly from this compacted context; do not search ~/.repose or local agent transcript logs unless asked."
	const omittedReserve = 48
	bodyBudget := compactedSummaryMaxTotalBytes - len(headerStr) - omittedReserve - len(compactedSummaryFooter)
	if bodyBudget < 512 {
		bodyBudget = 512
	}

	type selectedEntry struct {
		idx   int
		entry string
	}
	selected := make([]selectedEntry, 0, compactedSummaryMaxTurns)
	usedBytes := 0
	omittedOlder := false
	sawSubstantiveAsst := false
	var scratch strings.Builder

	// Walk newest-first so compaction always retains the latest turns and
	// stops once the budget, turn cap, or a /clear Fresh session boundary is reached.
	for i := len(turns) - 1; i >= 0; i-- {
		t := turns[i]
		sysNote := strings.TrimSpace(t.SystemNote)
		trimmedAsst := strings.TrimSpace(t.AssistantMD)
		isNonSubstantive := isNonSubstantiveAssistant(t, trimmedAsst)
		isSubstantive := !isNonSubstantive
		isRecent := len(selected) == 0 || (!sawSubstantiveAsst && isSubstantive)

		userCap := compactedSummaryOlderUserBytes
		asstCap := compactedSummaryOlderAsstBytes
		if isRecent {
			userCap = compactedSummaryRecentUserBytes
			asstCap = compactedSummaryRecentAsstBytes
		}
		p := collapseInlineWhitespace(t.Prompt, userCap)
		a := collapseInlineWhitespace(t.AssistantMD, asstCap)
		edited := joinEditedFilesBounded(t.EditedFiles, compactedSummaryMaxEditedFilesLen)
		stepSummary := ""
		if sysNote == "Shell command" || (isNonSubstantive && len(t.Steps) > 0) {
			stepSummary = summarizeTurnStepsForContext(t, 320)
		}
		if p == "" && a == "" && edited == "" && stepSummary == "" {
			if sysNote == "Fresh session" {
				break
			}
			continue
		}

		if len(selected) >= compactedSummaryMaxTurns {
			omittedOlder = true
			break
		}

		scratch.Reset()
		if p != "" {
			scratch.WriteString("- User: ")
			scratch.WriteString(p)
			scratch.WriteByte('\n')
		}
		if edited != "" {
			if p == "" {
				scratch.WriteString("- Edited: ")
			} else {
				scratch.WriteString("  Edited: ")
			}
			scratch.WriteString(edited)
			scratch.WriteByte('\n')
		}
		if stepSummary != "" {
			if p == "" && edited == "" {
				scratch.WriteString("- Tools: ")
			} else {
				scratch.WriteString("  Tools: ")
			}
			scratch.WriteString(stepSummary)
			scratch.WriteByte('\n')
		}
		if a != "" {
			if p == "" && edited == "" && stepSummary == "" {
				scratch.WriteString("- Assistant: ")
			} else {
				scratch.WriteString("  Assistant: ")
			}
			scratch.WriteString(a)
			scratch.WriteByte('\n')
		}
		entry := scratch.String()
		if len(selected) > 0 && usedBytes+len(entry) > bodyBudget {
			omittedOlder = true
			break
		}
		if isSubstantive {
			sawSubstantiveAsst = true
		}
		selected = append(selected, selectedEntry{idx: i, entry: entry})
		usedBytes += len(entry)

		if sysNote == "Fresh session" {
			break
		}
	}

	var b strings.Builder
	b.Grow(len(headerStr) + omittedReserve + usedBytes)
	b.WriteString(headerStr)
	if len(selected) > 0 {
		if omittedOlder {
			firstIdx := selected[len(selected)-1].idx
			// Count only non-empty turns after the most recent /clear Fresh session boundary.
			omittedCount := 0
			for i := firstIdx - 1; i >= 0; i-- {
				if strings.TrimSpace(turns[i].SystemNote) == "Fresh session" {
					if strings.TrimSpace(turns[i].Prompt) != "" || strings.TrimSpace(turns[i].AssistantMD) != "" || len(turns[i].EditedFiles) > 0 {
						omittedCount++
					}
					break
				}
				if strings.TrimSpace(turns[i].Prompt) != "" || strings.TrimSpace(turns[i].AssistantMD) != "" || len(turns[i].EditedFiles) > 0 {
					omittedCount++
				}
			}
			if omittedCount == 1 {
				b.WriteString("(1 earlier turn summarized out)\n")
			} else if omittedCount > 1 {
				fmt.Fprintf(&b, "(%d earlier turns summarized out)\n", omittedCount)
			}
		}
		for i := len(selected) - 1; i >= 0; i-- {
			b.WriteString(selected[i].entry)
		}
		b.WriteString(compactedSummaryFooter)
	}
	return b.String()
}

// inlineShellCommandTimeout bounds inline `!cmd` execution strictly below the
// hosted API reverse-proxy ResponseHeaderTimeout (60s) so slow commands return
// an inline timeout step instead of triggering a hosted 503/504 proxy error.
const inlineShellCommandTimeout = 50 * time.Second

func execInlineShellCommand(ctx context.Context, workDir, command string) (output string, exitCode int, durationMs int64) {
	start := time.Now()
	runCtx, cancel := context.WithTimeout(ctx, inlineShellCommandTimeout)
	defer cancel()

	cmd := exec.CommandContext(runCtx, "/bin/bash", "-lc", command)
	if workDir != "" {
		cmd.Dir = workDir
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	// Kill the entire process group on timeout/cancel and cap pipe drain wait so
	// orphaned background children never hold stdout/stderr open and hang cmd.Run.
	cmd.Cancel = func() error {
		if cmd.Process != nil && cmd.Process.Pid > 0 {
			return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		}
		return nil
	}
	cmd.WaitDelay = 500 * time.Millisecond
	limited := &limitedBuffer{max: maxToolOutputLen}
	cmd.Stdout = limited
	cmd.Stderr = limited

	err := cmd.Run()
	dur := time.Since(start).Milliseconds()
	out := strings.TrimRight(limited.buf.String(), "\r\n")
	if err == nil {
		return out, 0, dur
	}
	if runCtx.Err() == context.DeadlineExceeded {
		if out != "" {
			out += "\n"
		}
		out += fmt.Sprintf("Command timed out after %ds.", int(inlineShellCommandTimeout/time.Second))
		return truncateUTF8(out, maxToolOutputLen), 124, dur
	}
	var exitErr *exec.ExitError
	if ok := isExitError(err, &exitErr); ok && exitErr != nil {
		return truncateUTF8(out, maxToolOutputLen), exitErr.ExitCode(), dur
	}
	if out == "" {
		out = err.Error()
	}
	return truncateUTF8(out, maxToolOutputLen), 1, dur
}

func isExitError(err error, target **exec.ExitError) bool {
	if err == nil {
		return false
	}
	if ee, ok := err.(*exec.ExitError); ok {
		*target = ee
		return true
	}
	return false
}
