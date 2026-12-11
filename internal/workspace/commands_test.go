package workspace

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestParseSkillFrontmatterAndScan(t *testing.T) {
	workDir := t.TempDir()
	homeDir := t.TempDir()

	// Repo skill
	repoSkillDir := filepath.Join(workDir, ".agents", "skills", "custom-check")
	if err := os.MkdirAll(repoSkillDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repoSkillDir, "SKILL.md"), []byte("---\nname: custom-check\ndescription: Run repo verification. Extra details.\n---\n# Body\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	// Internal swarm skill should be excluded
	swarmSkillDir := filepath.Join(homeDir, ".gemini", "antigravity-cli", "builtin", "skills", "swarm_monitor")
	if err := os.MkdirAll(swarmSkillDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(swarmSkillDir, "SKILL.md"), []byte("---\nname: swarm_monitor\ndescription: Internal monitor.\n---\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	// Duplicate skill in user home should not shadow repo skill
	userDupDir := filepath.Join(homeDir, ".claude", "skills", "custom-check")
	if err := os.MkdirAll(userDupDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(userDupDir, "SKILL.md"), []byte("---\nname: custom-check\ndescription: Shadowed copy.\n---\n"), 0o644); err != nil {
		t.Fatal(err)
	}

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
