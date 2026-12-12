package workspace

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"
)

const slashCommandsCacheTTL = 30 * time.Second

type slashCommandsCache struct {
	mu      sync.Mutex
	entries map[string]cachedSlashCommands
}

type cachedSlashCommands struct {
	at   time.Time
	cmds []SlashCommandOption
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

func (c *slashCommandsCache) Discover(workDir, homeDir string, agyACP *agyACPManager) []SlashCommandOption {
	key := workDir + "\x00" + homeDir
	if c != nil {
		c.mu.Lock()
		if hit, ok := c.entries[key]; ok && time.Since(hit.at) < slashCommandsCacheTTL {
			out := make([]SlashCommandOption, len(hit.cmds))
			copy(out, hit.cmds)
			c.mu.Unlock()
			return mergeLiveACPCommands(out, agyACP)
		}
		c.mu.Unlock()
	}

	discovered := scanWorkspaceSkills(workDir, homeDir)
	if c != nil {
		c.mu.Lock()
		// Bound cache size against unbounded growth across many worktrees.
		if len(c.entries) > 32 {
			c.entries = make(map[string]cachedSlashCommands)
		}
		c.entries[key] = cachedSlashCommands{at: time.Now(), cmds: discovered}
		c.mu.Unlock()
	}
	return mergeLiveACPCommands(discovered, agyACP)
}

func mergeLiveACPCommands(base []SlashCommandOption, agyACP *agyACPManager) []SlashCommandOption {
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
	if agyACP != nil {
		for _, cmd := range agyACP.AvailableCommands() {
			k := strings.ToLower(strings.TrimPrefix(strings.TrimSpace(cmd.Name), "/"))
			if k == "" || seen[k] {
				continue
			}
			// Skip commands already handled as first-class Workspace built-ins so the menu never shows duplicates.
			switch k {
			case "plan", "compact", "clear", "model", "side", "btw", "aside", "browser", "new", "preview", "refresh", "wake", "freeze", "snapshot", "done", "settle", "ask", "supervised", "default", "yolo", "full", "auto", "effort", "thinking", "zoom":
				continue
			}
			seen[k] = true
			out = append(out, SlashCommandOption{
				Name:        k,
				Description: truncateUTF8(strings.TrimSpace(cmd.Description), 140),
				Category:    "agent",
				Source:      "agy",
			})
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Category != out[j].Category {
			return out[i].Category < out[j].Category
		}
		return out[i].Name < out[j].Name
	})
	return out
}

func scanWorkspaceSkills(workDir, homeDir string) []SlashCommandOption {
	type skillRoot struct {
		dir    string
		source string
	}
	var roots []skillRoot
	if workDir != "" {
		roots = append(roots,
			skillRoot{filepath.Join(workDir, ".agents", "skills"), "repo"},
			skillRoot{filepath.Join(workDir, ".claude", "skills"), "repo"},
		)
	}
	if homeDir != "" {
		roots = append(roots,
			skillRoot{filepath.Join(homeDir, ".agents", "skills"), "user"},
			skillRoot{filepath.Join(homeDir, ".claude", "skills"), "user"},
			skillRoot{filepath.Join(homeDir, ".gemini", "config", "skills"), "user"},
			skillRoot{filepath.Join(homeDir, ".gemini", "antigravity-cli", "builtin", "skills"), "builtin"},
		)
	}

	seen := make(map[string]bool)
	var out []SlashCommandOption
	for _, root := range roots {
		entries, err := os.ReadDir(root.dir)
		if err != nil {
			continue
		}
		for _, ent := range entries {
			if len(out) >= 64 {
				return out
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
			if len(raw) > 8192 {
				raw = raw[:8192]
			}
			fmName, fmDesc := parseSkillFrontmatter(string(raw))
			slug := strings.TrimSpace(fmName)
			if slug == "" {
				slug = name
			}
			slug = strings.ToLower(strings.TrimPrefix(slug, "/"))
			// Filter internal/monitor-only skills that shouldn't clutter a user's slash menu.
			if slug == "" || seen[slug] || strings.HasPrefix(slug, "swarm_") {
				continue
			}
			seen[slug] = true
			out = append(out, SlashCommandOption{
				Name:        slug,
				Description: truncateUTF8(firstSentence(fmDesc), 120),
				Category:    "skill",
				Source:      root.source,
			})
		}
	}
	return out
}

func parseSkillFrontmatter(content string) (name, description string) {
	lines := strings.Split(strings.ReplaceAll(content, "\r\n", "\n"), "\n")
	if len(lines) < 3 || strings.TrimSpace(lines[0]) != "---" {
		return "", ""
	}
	for i := 1; i < len(lines); i++ {
		line := lines[i]
		trimmed := strings.TrimSpace(line)
		if trimmed == "---" {
			break
		}
		if k, v, ok := strings.Cut(trimmed, ":"); ok {
			key := strings.ToLower(strings.TrimSpace(k))
			val := strings.Trim(strings.TrimSpace(v), `"'`)
			switch key {
			case "name":
				if val != "" {
					name = val
				}
			case "description":
				if val != "" && val != "|" && val != ">" {
					description = val
				}
			}
		}
	}
	return name, description
}

func firstSentence(s string) string {
	s = strings.Join(strings.Fields(strings.TrimSpace(s)), " ")
	if s == "" {
		return ""
	}
	if idx := strings.Index(s, ". "); idx > 10 && idx < 110 {
		return s[:idx+1]
	}
	return s
}

func buildCompactedThreadSummary(turns []Turn, instructions string) string {
	var b strings.Builder
	b.WriteString("Compacted context from earlier turns in this thread")
	if inst := strings.TrimSpace(instructions); inst != "" {
		b.WriteString(" (focus: ")
		b.WriteString(truncateUTF8(inst, 160))
		b.WriteString(")")
	}
	b.WriteString(":\n\n")

	start := 0
	if len(turns) > 12 {
		start = len(turns) - 12
		b.WriteString(fmt.Sprintf("(%d older turns omitted)\n", start))
	}
	for i := start; i < len(turns); i++ {
		t := turns[i]
		p := strings.Join(strings.Fields(t.Prompt), " ")
		a := strings.Join(strings.Fields(t.AssistantMD), " ")
		if p != "" {
			b.WriteString("- User: ")
			b.WriteString(truncateUTF8(p, 240))
			b.WriteByte('\n')
		}
		if len(t.EditedFiles) > 0 {
			b.WriteString("  Edited: ")
			b.WriteString(strings.Join(t.EditedFiles, ", "))
			b.WriteByte('\n')
		}
		if a != "" {
			b.WriteString("  Assistant: ")
			b.WriteString(truncateUTF8(a, 320))
			b.WriteByte('\n')
		}
	}
	return truncateUTF8(b.String(), 4000)
}

func execInlineShellCommand(ctx context.Context, workDir, command string) (output string, exitCode int, durationMs int64) {
	start := time.Now()
	runCtx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()

	cmd := exec.CommandContext(runCtx, "/bin/bash", "-lc", command)
	if workDir != "" {
		cmd.Dir = workDir
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	var combined bytes.Buffer
	limited := &limitedBuffer{max: maxToolOutputLen}
	cmd.Stdout = limited
	cmd.Stderr = limited
	_ = combined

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
		out += "Command timed out after 60s."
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
