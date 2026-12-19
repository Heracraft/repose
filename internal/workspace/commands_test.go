package workspace

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeSkillFile(t *testing.T, root, dirName, content string) string {
	t.Helper()
	dir := filepath.Join(root, dirName)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(dir, "SKILL.md")
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

func writeCmdFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func optionNames(opts []SlashCommandOption) map[string]SlashCommandOption {
	m := make(map[string]SlashCommandOption, len(opts))
	for _, o := range opts {
		m[o.Name] = o
	}
	return m
}

func TestParseSkillFrontmatterAndScan(t *testing.T) {
	workDir := t.TempDir()
	homeDir := t.TempDir()

	// Repo skill
	writeSkillFile(t, filepath.Join(workDir, ".agents", "skills"), "custom-check",
		"---\nname: custom-check\ndescription: Run repo verification. Extra details.\n---\n# Body\n")

	// Agy builtin skills (including generative_ui, swarm_monitor, conversations) must NEVER appear
	writeSkillFile(t, filepath.Join(homeDir, ".gemini", "antigravity-cli", "builtin", "skills"), "swarm_monitor",
		"---\nname: swarm_monitor\ndescription: Internal monitor.\ndisable-slash-command: true\n---\n")
	writeSkillFile(t, filepath.Join(homeDir, ".gemini", "antigravity-cli", "builtin", "skills"), "generative_ui",
		"---\nname: generative_ui\ndescription: Render inline HTML widgets.\n---\n")

	// Duplicate skill in user home should not shadow repo skill
	writeSkillFile(t, filepath.Join(homeDir, ".claude", "skills"), "custom-check",
		"---\nname: custom-check\ndescription: Shadowed copy.\n---\n")

	got := scanWorkspaceSkills(workDir, homeDir)
	if len(got) != 1 {
		t.Fatalf("expected 1 skill, got %d: %+v", len(got), got)
	}
	if got[0].Name != "custom-check" || got[0].Source != "repo" {
		t.Fatalf("unexpected skill: %+v", got[0])
	}
	if got[0].Description != "Run repo verification." {
		t.Fatalf("expected first sentence description, got %q", got[0].Description)
	}
}

func TestParseSkillFrontmatterMultilineAndVisibilityFlags(t *testing.T) {
	// Multiline folded block scalar (>-) must not return ">-" as description
	fm := parseSkillFrontmatterMeta(`---
name: repose-pitch
description: >-
  Use when creating or reviewing any Repose pitch deck.
  Enforces founder positioning and honesty invariants.
argument-hint: "[deck-path]"
disable-model-invocation: true
---
# Body
`)
	if fm.Name != "repose-pitch" {
		t.Fatalf("unexpected name: %q", fm.Name)
	}
	if strings.HasPrefix(fm.Description, ">") || !strings.Contains(fm.Description, "Repose pitch deck") {
		t.Fatalf("expected folded multiline description, got %q", fm.Description)
	}
	if fm.ArgHint != "[deck-path]" {
		t.Fatalf("expected argument-hint, got %q", fm.ArgHint)
	}
	if !fm.DisableModelInvocation {
		t.Fatalf("expected disable-model-invocation true")
	}
	if !fm.isUserVisible() {
		t.Fatalf("disable-model-invocation: true must remain user-visible")
	}

	// Each agent-only / hidden frontmatter flag must hide the skill from user menus
	hiddenCases := []struct {
		name string
		raw  string
	}{
		{"user-invocable false", "---\nname: bg\ndescription: Background.\nuser-invocable: false\n---\n"},
		{"user_invocable false", "---\nname: bg\ndescription: Background.\nuser_invocable: false\n---\n"},
		{"disable-slash-command true", "---\nname: conv\ndescription: Internal.\ndisable-slash-command: true\n---\n"},
		{"hidden true", "---\nname: h\ndescription: Hidden.\nhidden: true\n---\n"},
		{"internal true", "---\nname: int\ndescription: Internal.\ninternal: true\n---\n"},
		{"opencode slash false", "---\nname: oc\ndescription: Tool only.\nmetadata:\n  opencode/slash: \"false\"\n---\n"},
		{"surfaces excluding cli", "---\nname: ide-only\ndescription: IDE only.\nmetadata:\n  surfaces:\n    - ide\n---\n"},
	}
	for _, tc := range hiddenCases {
		parsed := parseSkillFrontmatterMeta(tc.raw)
		if parsed.isUserVisible() {
			t.Errorf("%s: expected isUserVisible() == false", tc.name)
		}
	}

	// metadata.short-description and metadata.surfaces including cli
	codexFM := parseSkillFrontmatterMeta(`---
name: ship-check
description: Long detailed description that should be overridden by short description.
metadata:
  short-description: Verify release gates
  surfaces: [cli, ide]
---
`)
	if !codexFM.isUserVisible() {
		t.Fatalf("expected surfaces:[cli, ide] to be visible")
	}
	if codexFM.ShortDescription != "Verify release gates" {
		t.Fatalf("expected short-description, got %q", codexFM.ShortDescription)
	}
}

func TestHarnessScopedDiscoveryAllSixHarnesses(t *testing.T) {
	workDir := t.TempDir()
	homeDir := t.TempDir()

	// Shared portable repo skill (visible to all 6 harnesses)
	writeSkillFile(t, filepath.Join(workDir, ".agents", "skills"), "shared-skill",
		"---\nname: shared-skill\ndescription: Portable repo skill.\n---\n")

	// Agent-only repo skill (hidden across all 6 harnesses)
	writeSkillFile(t, filepath.Join(workDir, ".agents", "skills"), "agent-only",
		"---\nname: agent-only\ndescription: Model background context.\nuser-invocable: false\n---\n")

	// Manual-only repo skill (visible across all 6 harnesses with ManualOnly=true)
	writeSkillFile(t, filepath.Join(workDir, ".agents", "skills"), "deploy-prod",
		"---\nname: deploy-prod\ndescription: Deploy release.\ndisable-model-invocation: true\n---\n")

	// Claude-specific skill & nested command
	writeSkillFile(t, filepath.Join(workDir, ".claude", "skills"), "claude-skill",
		"---\nname: claude-skill\ndescription: Claude repo skill.\n---\n")
	writeCmdFile(t, filepath.Join(workDir, ".claude", "commands", "git", "ship.md"),
		"---\ndescription: Ship current branch.\nargument-hint: \"[target]\"\n---\nRun ship.\n")

	// Codex-specific skill, .system skill (must be hidden), and user prompt
	writeSkillFile(t, filepath.Join(homeDir, ".codex", "skills"), "codex-user-skill",
		"---\nname: codex-user-skill\ndescription: Codex user skill.\n---\n")
	writeSkillFile(t, filepath.Join(homeDir, ".codex", "skills", ".system"), "openai-docs",
		"---\nname: openai-docs\ndescription: System skill.\n---\n")
	writeCmdFile(t, filepath.Join(homeDir, ".codex", "prompts", "triage.md"),
		"Triage failing CI runs.\n")

	// Agy-specific user skill + builtin skills (must be hidden from BOTH scan and ACP)
	writeSkillFile(t, filepath.Join(homeDir, ".gemini", "config", "skills"), "agy-user-skill",
		"---\nname: agy-user-skill\ndescription: >-\n  Personal Antigravity workflow.\n---\n")
	writeSkillFile(t, filepath.Join(homeDir, ".gemini", "antigravity-cli", "builtin", "skills"), "generative_ui",
		"---\nname: generative_ui\ndescription: Built-in widget helper.\n---\n")
	writeSkillFile(t, filepath.Join(homeDir, ".gemini", "antigravity-cli", "builtin", "skills"), "antigravity_guide",
		"---\nname: antigravity-guide\ndescription: Built-in guide.\n---\n")

	// Gemini-specific skill + nested TOML command
	writeSkillFile(t, filepath.Join(workDir, ".gemini", "skills"), "gemini-skill",
		"---\nname: gemini-skill\ndescription: Gemini repo skill.\n---\n")
	writeCmdFile(t, filepath.Join(workDir, ".gemini", "commands", "git", "commit.toml"),
		"description = \"Create conventional commit\"\nprompt = \"Commit {{args}}\"\n")

	// OpenCode-specific skill (one hidden via metadata.opencode/slash) + custom command
	writeSkillFile(t, filepath.Join(workDir, ".opencode", "skills"), "oc-skill",
		"---\nname: oc-skill\ndescription: OpenCode repo skill.\n---\n")
	writeSkillFile(t, filepath.Join(workDir, ".opencode", "skills"), "oc-hidden",
		"---\nname: oc-hidden\ndescription: Hidden in OpenCode.\nmetadata:\n  opencode/slash: \"false\"\n---\n")
	writeCmdFile(t, filepath.Join(workDir, ".opencode", "commands", "lint-fix.md"),
		"---\ndescription: Run repo linters.\n---\nRun lint.\n")

	// Pi-specific skill + user prompt template
	writeSkillFile(t, filepath.Join(homeDir, ".pi", "agent", "skills"), "pi-skill",
		"---\nname: pi-skill\ndescription: Pi personal skill.\n---\n")
	writeCmdFile(t, filepath.Join(homeDir, ".pi", "agent", "prompts", "review-diff.md"),
		"---\ndescription: Review staged diff.\nargument-hint: \"[focus]\"\n---\nReview $1.\n")

	// Live ACP managers for agy, gemini, opencode
	agyACP := &agyACPManager{agent: AgentAgy}
	agyACP.setAvailableCommands([]SlashCommandOption{
		{Name: "goal", Description: "Run until goal is complete."},
		{Name: "antigravity-guide", Description: "Built-in guide advertised over ACP."},
		{Name: "agent-only", Description: "Explicitly user-invocable:false skill."},
		{Name: "compact", Description: "Workspace builtin duplicate."},
	})
	geminiACP := &agyACPManager{agent: AgentGemini}
	geminiACP.setAvailableCommands([]SlashCommandOption{
		{Name: "memory", Description: "Inspect Gemini memory."},
	})
	opencodeACP := &agyACPManager{agent: AgentOpenCode}
	opencodeACP.setAvailableCommands([]SlashCommandOption{
		{Name: "review", Description: "Review changes."},
		{Name: "lint-fix", Description: "Duplicate of .opencode/commands/lint-fix.md"},
	})

	cache := newSlashCommandsCache()

	// 1. Claude
	claudeMap := optionNames(cache.DiscoverForAgent(AgentClaude, workDir, homeDir, nil))
	for _, want := range []string{"shared-skill", "deploy-prod", "claude-skill", "git:ship"} {
		if _, ok := claudeMap[want]; !ok {
			t.Errorf("claude missing %q (got: %+v)", want, claudeMap)
		}
	}
	for _, forbid := range []string{"agent-only", "generative_ui", "openai-docs", "codex-user-skill", "pi-skill", "goal", "oc-skill", "git:commit"} {
		if _, ok := claudeMap[forbid]; ok {
			t.Errorf("claude should not expose %q", forbid)
		}
	}
	if !claudeMap["deploy-prod"].ManualOnly {
		t.Errorf("claude deploy-prod expected ManualOnly=true")
	}
	if claudeMap["git:ship"].Category != "command" || claudeMap["git:ship"].ArgHint != "[target]" {
		t.Errorf("unexpected claude command metadata: %+v", claudeMap["git:ship"])
	}

	// 2. Codex
	codexMap := optionNames(cache.DiscoverForAgent(AgentCodex, workDir, homeDir, nil))
	for _, want := range []string{"shared-skill", "deploy-prod", "codex-user-skill", "prompts:triage"} {
		if _, ok := codexMap[want]; !ok {
			t.Errorf("codex missing %q (got: %+v)", want, codexMap)
		}
	}
	for _, forbid := range []string{"agent-only", "openai-docs", "generative_ui", "claude-skill", "goal", "pi-skill"} {
		if _, ok := codexMap[forbid]; ok {
			t.Errorf("codex should not expose %q", forbid)
		}
	}

	// 3. Agy
	agyMap := optionNames(cache.DiscoverForAgent(AgentAgy, workDir, homeDir, agyACP))
	for _, want := range []string{"shared-skill", "deploy-prod", "agy-user-skill", "claude-skill", "gemini-skill", "goal"} {
		if _, ok := agyMap[want]; !ok {
			t.Errorf("agy missing %q (got: %+v)", want, agyMap)
		}
	}
	for _, forbid := range []string{"agent-only", "generative_ui", "antigravity-guide", "compact", "openai-docs", "pi-skill"} {
		if _, ok := agyMap[forbid]; ok {
			t.Errorf("agy should not expose %q", forbid)
		}
	}
	if agyMap["agy-user-skill"].Description != "Personal Antigravity workflow." {
		t.Errorf("unexpected agy multiline description: %q", agyMap["agy-user-skill"].Description)
	}

	// 4. Gemini
	geminiMap := optionNames(cache.DiscoverForAgent(AgentGemini, workDir, homeDir, geminiACP))
	for _, want := range []string{"shared-skill", "deploy-prod", "gemini-skill", "git:commit", "memory"} {
		if _, ok := geminiMap[want]; !ok {
			t.Errorf("gemini missing %q (got: %+v)", want, geminiMap)
		}
	}
	if geminiMap["git:commit"].Category != "command" || geminiMap["git:commit"].Description != "Create conventional commit" {
		t.Errorf("unexpected gemini TOML command: %+v", geminiMap["git:commit"])
	}
	for _, forbid := range []string{"agent-only", "generative_ui", "goal", "claude-skill", "pi-skill"} {
		if _, ok := geminiMap[forbid]; ok {
			t.Errorf("gemini should not expose %q", forbid)
		}
	}

	// 5. OpenCode
	ocMap := optionNames(cache.DiscoverForAgent(AgentOpenCode, workDir, homeDir, opencodeACP))
	for _, want := range []string{"shared-skill", "deploy-prod", "oc-skill", "claude-skill", "lint-fix", "review"} {
		if _, ok := ocMap[want]; !ok {
			t.Errorf("opencode missing %q (got: %+v)", want, ocMap)
		}
	}
	if ocMap["lint-fix"].Category != "command" {
		t.Errorf("opencode custom command should take precedence over ACP duplicate: %+v", ocMap["lint-fix"])
	}
	for _, forbid := range []string{"agent-only", "oc-hidden", "generative_ui", "goal", "pi-skill"} {
		if _, ok := ocMap[forbid]; ok {
			t.Errorf("opencode should not expose %q", forbid)
		}
	}

	// 6. Pi
	piMap := optionNames(cache.DiscoverForAgent(AgentPi, workDir, homeDir, nil))
	for _, want := range []string{"shared-skill", "deploy-prod", "pi-skill", "review-diff"} {
		if _, ok := piMap[want]; !ok {
			t.Errorf("pi missing %q (got: %+v)", want, piMap)
		}
	}
	if piMap["review-diff"].Category != "command" || piMap["review-diff"].ArgHint != "[focus]" {
		t.Errorf("unexpected pi prompt template: %+v", piMap["review-diff"])
	}
	for _, forbid := range []string{"agent-only", "generative_ui", "goal", "claude-skill", "oc-skill"} {
		if _, ok := piMap[forbid]; ok {
			t.Errorf("pi should not expose %q", forbid)
		}
	}
}

func TestResolvePromptSkillDispatchAllSixHarnesses(t *testing.T) {
	workDir := t.TempDir()
	homeDir := t.TempDir()

	skillA := writeSkillFile(t, filepath.Join(workDir, ".agents", "skills"), "ui-council",
		"---\nname: ui-council\ndescription: Run UI council.\n---\n")
	skillB := writeSkillFile(t, filepath.Join(workDir, ".agents", "skills"), "stop-slop",
		"---\nname: stop-slop\ndescription: Clean copy.\n---\n")

	// Leading `/ui-council check mobile` across all 6 harnesses
	cases := []struct {
		agent        AgentKind
		wantExact    string
		wantContains string
		wantRefs     int
	}{
		{AgentClaude, "/ui-council check mobile", "", 1},
		{AgentAgy, "/ui-council check mobile", "", 1},
		{AgentPi, "/skill:ui-council check mobile", "", 1},
		{AgentCodex, "$ui-council check mobile", "", 1},
		{AgentOpenCode, "", skillA, 1},
		{AgentGemini, "", skillA, 1},
	}
	for _, tc := range cases {
		gotPrompt, refs := resolvePromptSkillDispatch(tc.agent, workDir, homeDir, "/ui-council check mobile", false)
		if len(refs) != tc.wantRefs || refs[0].Name != "ui-council" || refs[0].Path != skillA {
			t.Errorf("%s leading /skill: unexpected refs %+v", tc.agent, refs)
		}
		if tc.wantExact != "" && gotPrompt != tc.wantExact {
			t.Errorf("%s leading /skill: got %q, want %q", tc.agent, gotPrompt, tc.wantExact)
		}
		if tc.wantContains != "" && (!strings.Contains(gotPrompt, tc.wantContains) || !strings.Contains(gotPrompt, "check mobile")) {
			t.Errorf("%s leading /skill: expected %q and args in %q", tc.agent, tc.wantContains, gotPrompt)
		}
	}

	// Leading `$ui-council check mobile` across all 6 harnesses
	for _, tc := range cases {
		gotPrompt, refs := resolvePromptSkillDispatch(tc.agent, workDir, homeDir, "$ui-council check mobile", false)
		if len(refs) != 1 || refs[0].Path != skillA {
			t.Errorf("%s leading $skill: unexpected refs %+v", tc.agent, refs)
		}
		if tc.wantExact != "" && gotPrompt != tc.wantExact {
			t.Errorf("%s leading $skill: got %q, want %q", tc.agent, gotPrompt, tc.wantExact)
		}
	}

	// Multi-skill inline `$ui-council ... $stop-slop` across all 6 harnesses
	multi := "Redesign the sidebar with $ui-council and audit copy with $stop-slop"
	for _, agent := range []AgentKind{AgentClaude, AgentCodex, AgentAgy, AgentGemini, AgentOpenCode, AgentPi} {
		gotPrompt, refs := resolvePromptSkillDispatch(agent, workDir, homeDir, multi, false)
		if len(refs) != 2 || refs[0].Name != "ui-council" || refs[1].Name != "stop-slop" {
			t.Fatalf("%s multi $skill: unexpected refs %+v", agent, refs)
		}
		if agent == AgentCodex {
			if gotPrompt != multi {
				t.Errorf("codex multi $skill should keep native prompt, got %q", gotPrompt)
			}
			// Verify buildCodexTurnInput attaches both structured skill items
			items := buildCodexTurnInput(gotPrompt, nil, nil, refs...)
			if len(items) != 3 || items[1]["type"] != "skill" || items[1]["path"] != skillA || items[2]["path"] != skillB {
				t.Errorf("codex turn input missing structured skills: %+v", items)
			}
		} else {
			if !strings.Contains(gotPrompt, skillA) || !strings.Contains(gotPrompt, skillB) {
				t.Errorf("%s multi $skill should append skill paths, got %q", agent, gotPrompt)
			}
		}
	}

	// Prior context forces explicit cue even on claude/agy/pi so leading slash isn't buried
	for _, agent := range []AgentKind{AgentClaude, AgentAgy, AgentPi} {
		gotPrompt, refs := resolvePromptSkillDispatch(agent, workDir, homeDir, "/ui-council polish", true)
		if len(refs) != 1 || !strings.Contains(gotPrompt, skillA) {
			t.Errorf("%s with priorCtx should emit explicit skill path cue, got %q", agent, gotPrompt)
		}
	}

	// Currency, unknown commands, code spans, and !shell must NEVER be rewritten
	untouched := []string{
		"Budget is $50 and $10k/mo",
		"Run `!echo $ui-council` inside code: `$ui-council`",
		"```\n$ui-council\n```",
		"!echo $ui-council",
		"/unknown-command arg",
	}
	for _, p := range untouched {
		got, refs := resolvePromptSkillDispatch(AgentClaude, workDir, homeDir, p, false)
		if got != p || len(refs) != 0 {
			t.Errorf("prompt %q should stay untouched, got %q refs=%+v", p, got, refs)
		}
	}
}

func TestHandleCommandsEndpointAgentQuery(t *testing.T) {
	workDir := t.TempDir()
	homeDir := t.TempDir()
	writeSkillFile(t, filepath.Join(workDir, ".claude", "skills"), "claude-only",
		"---\nname: claude-only\ndescription: Claude skill.\n---\n")
	writeSkillFile(t, filepath.Join(workDir, ".pi", "skills"), "pi-only",
		"---\nname: pi-only\ndescription: Pi skill.\n---\n")
	writeSkillFile(t, filepath.Join(homeDir, ".gemini", "antigravity-cli", "builtin", "skills"), "generative_ui",
		"---\nname: generative_ui\ndescription: Hidden builtin.\n---\n")

	srv := NewServer(Config{
		Mode:     "local",
		HomeDir:  homeDir,
		RepoRoot: workDir,
	})
	t.Cleanup(srv.Close)
	slug := srv.fleet.LocalSlug()

	req := httptest.NewRequest(http.MethodGet, "/api/v1/machines/"+slug+"/commands?agent=pi", nil)
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rec.Code)
	}
	var payload struct {
		Commands []SlashCommandOption `json:"commands"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	got := optionNames(payload.Commands)
	if _, ok := got["pi-only"]; !ok {
		t.Fatalf("expected pi-only in ?agent=pi response, got %+v", payload.Commands)
	}
	if _, ok := got["claude-only"]; ok {
		t.Fatalf("claude-only leaked into ?agent=pi response")
	}
	if _, ok := got["generative_ui"]; ok {
		t.Fatalf("agy builtin generative_ui leaked into ?agent=pi response")
	}
}

func TestSymlinkedSkillsAndRepoOverrideOfBuiltin(t *testing.T) {
	workDir := t.TempDir()
	homeDir := t.TempDir()
	extDir := t.TempDir()

	// Real skill stored outside repo, symlinked into .agents/skills (standard `skills add` pattern)
	target := writeSkillFile(t, extDir, "linked-skill",
		"---\nname: linked-skill\ndescription: Symlinked skill.\n---\n")
	if err := os.MkdirAll(filepath.Join(workDir, ".agents", "skills"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Dir(target), filepath.Join(workDir, ".agents", "skills", "linked-skill")); err != nil {
		t.Fatal(err)
	}

	// User/repo intentionally overrides a slug that also exists in agy builtin skills
	writeSkillFile(t, filepath.Join(homeDir, ".gemini", "antigravity-cli", "builtin", "skills"), "swarm",
		"---\nname: swarm\ndescription: Agy builtin swarm.\n---\n")
	writeSkillFile(t, filepath.Join(workDir, ".agents", "skills"), "swarm",
		"---\nname: swarm\ndescription: Repo custom swarm.\n---\n")

	agyACP := &agyACPManager{agent: AgentAgy}
	agyACP.setAvailableCommands([]SlashCommandOption{
		{Name: "swarm", Description: "Agy builtin swarm."},
	})

	cache := newSlashCommandsCache()
	got := optionNames(cache.DiscoverForAgent(AgentAgy, workDir, homeDir, agyACP))
	if _, ok := got["linked-skill"]; !ok {
		t.Fatalf("expected symlinked skill to be discovered, got %+v", got)
	}
	sw, ok := got["swarm"]
	if !ok || sw.Source != "repo" || sw.Description != "Repo custom swarm." {
		t.Fatalf("expected repo skill to override builtin swarm, got %+v", sw)
	}
}

func TestBuildCompactedThreadSummary(t *testing.T) {
	turns := []Turn{
		{
			Prompt:      "Add OAuth login",
			AssistantMD: "Implemented OAuth callback handler and tests.",
			EditedFiles: []string{"internal/auth/oauth.go"},
		},
	}
	summary := buildCompactedThreadSummary(turns, "keep auth routes")
	if !strings.Contains(summary, "focus: keep auth routes") {
		t.Fatalf("missing focus instruction in summary: %s", summary)
	}
	if !strings.Contains(summary, "internal/auth/oauth.go") {
		t.Fatalf("missing edited files in summary: %s", summary)
	}
}

func TestExecInlineShellCommand(t *testing.T) {
	dir := t.TempDir()
	out, code, dur := execInlineShellCommand(context.Background(), dir, "pwd && echo ok_marker")
	if code != 0 {
		t.Fatalf("expected exit 0, got %d (out=%q)", code, out)
	}
	if !strings.Contains(out, "ok_marker") || !strings.Contains(out, dir) {
		t.Fatalf("unexpected output: %q", out)
	}
	if dur < 0 {
		t.Fatalf("expected non-negative duration, got %d", dur)
	}

	outErr, codeErr, _ := execInlineShellCommand(context.Background(), dir, "echo fail_marker >&2; exit 7")
	if codeErr != 7 {
		t.Fatalf("expected exit 7, got %d (out=%q)", codeErr, outErr)
	}
	if !strings.Contains(outErr, "fail_marker") {
		t.Fatalf("expected stderr captured, got %q", outErr)
	}
}

func TestRepoDesktopUXDogfoodSkillDiscoveredByAllSixHarnesses(t *testing.T) {
	repoRoot, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}

	// Verify the canonical .agents skill file exists, and when .claude is present
	// (private checkout; public-export omits .claude) verify the relative symlink resolves.
	canonical := filepath.Join(repoRoot, ".agents", "skills", "desktop-ux-dogfood", "SKILL.md")
	if info, err := os.Stat(canonical); err != nil || info.Size() == 0 {
		t.Fatalf("expected non-empty skill file at %s: err=%v", canonical, err)
	}
	if _, err := os.Stat(filepath.Join(repoRoot, ".claude")); err == nil {
		claudeLink := filepath.Join(repoRoot, ".claude", "skills", "desktop-ux-dogfood")
		target, err := os.Readlink(claudeLink)
		if err != nil {
			t.Fatalf("expected symlink at %s: %v", claudeLink, err)
		}
		if target != filepath.Join("..", "..", ".agents", "skills", "desktop-ux-dogfood") {
			t.Fatalf("unexpected symlink target at %s: got %q", claudeLink, target)
		}
		if info, err := os.Stat(filepath.Join(claudeLink, "SKILL.md")); err != nil || info.Size() == 0 {
			t.Fatalf("expected symlinked SKILL.md under %s: err=%v", claudeLink, err)
		}
	}

	agents := []AgentKind{AgentClaude, AgentCodex, AgentAgy, AgentGemini, AgentOpenCode, AgentPi}
	if len(agents) != 6 {
		t.Fatalf("expected 6 agents, got %d", len(agents))
	}
	homeDir := t.TempDir()
	cache := newSlashCommandsCache()

	for _, agent := range agents {
		opts := optionNames(cache.DiscoverForAgent(agent, repoRoot, homeDir, nil))
		got, ok := opts["desktop-ux-dogfood"]
		if !ok {
			t.Errorf("agent %q did not discover repo skill desktop-ux-dogfood (got %d commands)", agent, len(opts))
			continue
		}
		if got.Category != "skill" || got.Source != "repo" || strings.TrimSpace(got.Description) == "" {
			t.Errorf("agent %q returned unexpected desktop-ux-dogfood metadata: %+v", agent, got)
		}
		_, refs := resolvePromptSkillDispatch(agent, repoRoot, homeDir, "/desktop-ux-dogfood", false)
		if len(refs) != 1 || refs[0].Name != "desktop-ux-dogfood" {
			t.Errorf("agent %q failed to dispatch /desktop-ux-dogfood: refs=%+v", agent, refs)
		}
	}
}
