package workspace

import (
	"fmt"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	maxGoalWorkerPool         = 20
	maxGoalPoolLabel          = 80
	maxGoalContextInstructions = 4000
	maxGoalContextSkills      = 15
	maxGoalContextSkillLen    = 120
	maxGoalContextFiles       = 30
	maxGoalContextFileLen     = 260
	maxGoalContextAttachments = 20
	maxGoalContextThreads     = 10
)

// GoalWorkerMode controls how a goal's lead chooses worker models.
// - "auto" (or omitted with no pool/agent): any healthy harness/model family dynamically.
// - "pool": dynamically choose strength & effort from workers.pool entries.
// - "pinned": legacy single default (or strict lock when strict: true).
type GoalWorkerMode string

const (
	GoalWorkerModeAuto   GoalWorkerMode = "auto"
	GoalWorkerModePool   GoalWorkerMode = "pool"
	GoalWorkerModePinned GoalWorkerMode = "pinned"
)

// GoalWorkerPoolEntry names one harness, model family, or specific model a lead
// may dynamically schedule workers onto.
type GoalWorkerPoolEntry struct {
	Agent  AgentKind   `json:"agent"`
	Family string      `json:"family,omitempty"`
	Model  string      `json:"model,omitempty"`
	Effort EffortLevel `json:"effort,omitempty"`
	Label  string      `json:"label,omitempty"`
}

// GoalContext holds shared inputs attached to a goal (standing instructions,
// machine skills, repo files, uploaded/pasted images & files, and prior
// Workspace threads). The daemon gives these to the lead on turn 1 and
// automatically propagates them to every spawned worker thread.
type GoalContext struct {
	Instructions string          `json:"instructions,omitempty"`
	Skills       []string        `json:"skills,omitempty"`
	Files        []string        `json:"files,omitempty"`
	Attachments  []AttachmentRef `json:"attachments,omitempty"`
	ThreadIDs    []string        `json:"thread_ids,omitempty"`
}

// IsEmpty reports whether GoalContext carries no user-supplied context.
func (c *GoalContext) IsEmpty() bool {
	if c == nil {
		return true
	}
	return strings.TrimSpace(c.Instructions) == "" &&
		len(c.Skills) == 0 &&
		len(c.Files) == 0 &&
		len(c.Attachments) == 0 &&
		len(c.ThreadIDs) == 0
}

// SkillOption describes one discoverable skill on the machine for the Start/Edit Goal picker.
type SkillOption struct {
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	Source      string `json:"source,omitempty"` // "repo" | "user"
	Path        string `json:"path,omitempty"`
}

// GoalRosterEntry summarizes one harness/family bucket for the lead's dynamic routing table.
type GoalRosterEntry struct {
	Agent       AgentKind `json:"agent"`
	AgentLabel  string    `json:"agent_label"`
	Family      string    `json:"family"`
	Healthy     bool      `json:"healthy"`
	StatusNote  string    `json:"status_note,omitempty"`
	Fast        []string  `json:"fast,omitempty"`
	Balanced    []string  `json:"balanced,omitempty"`
	Frontier    []string  `json:"frontier,omitempty"`
	EffortRange string    `json:"effort_range,omitempty"`
	Selected    bool      `json:"selected,omitempty"`
}

// GoalRoster is the live capability & quota snapshot for a goal.
type GoalRoster struct {
	Mode          GoalWorkerMode    `json:"mode"`
	Strict        bool              `json:"strict,omitempty"`
	AllowFallback bool              `json:"allow_fallback"`
	Entries       []GoalRosterEntry `json:"entries"`
	Text          string            `json:"roster_text"`
}

func cloneGoalWorkers(w *GoalWorkers) *GoalWorkers {
	if w == nil {
		return nil
	}
	out := *w
	if len(w.Pool) > 0 {
		out.Pool = append([]GoalWorkerPoolEntry(nil), w.Pool...)
	}
	if w.AllowFallback != nil {
		v := *w.AllowFallback
		out.AllowFallback = &v
	}
	return &out
}

func equalGoalWorkers(a, b *GoalWorkers) bool {
	if a == nil && b == nil {
		return true
	}
	if a == nil || b == nil {
		return false
	}
	if a.Agent != b.Agent || a.Model != b.Model || a.Effort != b.Effort || a.Strict != b.Strict || a.Mode != b.Mode {
		return false
	}
	af := a.allowFallbackEnabled()
	bf := b.allowFallbackEnabled()
	if af != bf {
		return false
	}
	return slices.Equal(a.Pool, b.Pool)
}

func (w *GoalWorkers) effectiveMode() GoalWorkerMode {
	if w == nil {
		return GoalWorkerModeAuto
	}
	if w.Mode == GoalWorkerModeAuto || w.Mode == GoalWorkerModePool || w.Mode == GoalWorkerModePinned {
		return w.Mode
	}
	if len(w.Pool) > 0 {
		return GoalWorkerModePool
	}
	if w.Agent != "" {
		return GoalWorkerModePinned
	}
	return GoalWorkerModeAuto
}

func (w *GoalWorkers) allowFallbackEnabled() bool {
	if w == nil {
		return true
	}
	if w.Strict {
		return false
	}
	if w.AllowFallback != nil {
		return *w.AllowFallback
	}
	return true
}

func cloneGoalContext(c *GoalContext) *GoalContext {
	if c == nil || c.IsEmpty() {
		return nil
	}
	out := &GoalContext{
		Instructions: c.Instructions,
	}
	if len(c.Skills) > 0 {
		out.Skills = append([]string(nil), c.Skills...)
	}
	if len(c.Files) > 0 {
		out.Files = append([]string(nil), c.Files...)
	}
	if len(c.Attachments) > 0 {
		out.Attachments = append([]AttachmentRef(nil), c.Attachments...)
	}
	if len(c.ThreadIDs) > 0 {
		out.ThreadIDs = append([]string(nil), c.ThreadIDs...)
	}
	return out
}

func equalGoalContext(a, b *GoalContext) bool {
	ae, be := a.IsEmpty(), b.IsEmpty()
	if ae && be {
		return true
	}
	if ae || be {
		return false
	}
	if a.Instructions != b.Instructions ||
		!slices.Equal(a.Skills, b.Skills) ||
		!slices.Equal(a.Files, b.Files) ||
		!slices.Equal(a.ThreadIDs, b.ThreadIDs) ||
		len(a.Attachments) != len(b.Attachments) {
		return false
	}
	for i := range a.Attachments {
		if a.Attachments[i].ID != b.Attachments[i].ID ||
			a.Attachments[i].Name != b.Attachments[i].Name ||
			a.Attachments[i].Path != b.Attachments[i].Path {
			return false
		}
	}
	return true
}

// checkGoalContext validates and normalizes user-supplied GoalContext.
func checkGoalContext(c *GoalContext) (*GoalContext, error) {
	if c == nil {
		return nil, nil
	}
	inst := strings.TrimSpace(c.Instructions)
	if utf8.RuneCountInString(inst) > maxGoalContextInstructions {
		return nil, &goalBadRequest{fmt.Sprintf("goal instructions hold at most %d characters", maxGoalContextInstructions)}
	}
	if len(c.Skills) > maxGoalContextSkills {
		return nil, &goalBadRequest{fmt.Sprintf("a goal holds at most %d skills", maxGoalContextSkills)}
	}
	var skills []string
	seenSkill := make(map[string]bool, len(c.Skills))
	for _, raw := range c.Skills {
		s := strings.ToLower(strings.TrimPrefix(strings.TrimSpace(raw), "/"))
		if s == "" {
			continue
		}
		if utf8.RuneCountInString(s) > maxGoalContextSkillLen || strings.ContainsAny(s, "\r\n\x00") {
			return nil, &goalBadRequest{"invalid skill name in goal context"}
		}
		if !seenSkill[s] {
			seenSkill[s] = true
			skills = append(skills, s)
		}
	}
	if len(c.Files) > maxGoalContextFiles {
		return nil, &goalBadRequest{fmt.Sprintf("a goal holds at most %d files", maxGoalContextFiles)}
	}
	var files []string
	seenFile := make(map[string]bool, len(c.Files))
	for _, raw := range c.Files {
		f := strings.TrimSpace(raw)
		if f == "" {
			continue
		}
		if utf8.RuneCountInString(f) > maxGoalContextFileLen || strings.ContainsAny(f, "\r\n\x00") {
			return nil, &goalBadRequest{"invalid file path in goal context"}
		}
		cleaned := filepath.Clean(f)
		if cleaned == ".." || strings.HasPrefix(cleaned, ".."+string(filepath.Separator)) {
			return nil, &goalBadRequest{"goal context file path cannot traverse outside checkout"}
		}
		if !seenFile[cleaned] {
			seenFile[cleaned] = true
			files = append(files, cleaned)
		}
	}
	if len(c.Attachments) > maxGoalContextAttachments {
		return nil, &goalBadRequest{fmt.Sprintf("a goal holds at most %d attachments", maxGoalContextAttachments)}
	}
	atts := normalizeAttachmentRefs(c.Attachments)
	if len(c.ThreadIDs) > maxGoalContextThreads {
		return nil, &goalBadRequest{fmt.Sprintf("a goal holds at most %d reference threads", maxGoalContextThreads)}
	}
	var tids []string
	seenTID := make(map[string]bool, len(c.ThreadIDs))
	for _, raw := range c.ThreadIDs {
		tid := strings.TrimSpace(raw)
		if tid == "" {
			continue
		}
		if !isSafeThreadID(tid) {
			return nil, &goalBadRequest{"invalid reference thread id in goal context"}
		}
		if !seenTID[tid] {
			seenTID[tid] = true
			tids = append(tids, tid)
		}
	}
	out := &GoalContext{
		Instructions: inst,
		Skills:       skills,
		Files:        files,
		Attachments:  atts,
		ThreadIDs:    tids,
	}
	if out.IsEmpty() {
		return nil, nil
	}
	return out, nil
}

// DiscoverAllSkills returns portable repo and user skills discovered on the machine.
func DiscoverAllSkills(workDir, homeDir string) []SkillOption {
	raw := scanDiscoveredSkills("", workDir, homeDir)
	seen := make(map[string]bool, len(raw))
	out := make([]SkillOption, 0, len(raw))
	for _, sk := range raw {
		name := strings.TrimSpace(sk.Option.Name)
		if name == "" {
			continue
		}
		key := strings.ToLower(name)
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, SkillOption{
			Name:        name,
			Description: strings.TrimSpace(sk.Option.Description),
			Source:      strings.TrimSpace(sk.Option.Source),
			Path:        strings.TrimSpace(sk.Path),
		})
	}
	// Also scan agent-specific skill directories (e.g. .codex/skills, .gemini/skills, .pi/skills)
	// so skills installed for any harness appear once in the Goal picker.
	for _, ag := range []AgentKind{AgentClaude, AgentAgy, AgentCodex, AgentGemini, AgentOpenCode, AgentPi} {
		for _, sk := range scanDiscoveredSkills(ag, workDir, homeDir) {
			name := strings.TrimSpace(sk.Option.Name)
			if name == "" {
				continue
			}
			key := strings.ToLower(name)
			if seen[key] {
				continue
			}
			seen[key] = true
			out = append(out, SkillOption{
				Name:        name,
				Description: strings.TrimSpace(sk.Option.Description),
				Source:      strings.TrimSpace(sk.Option.Source),
				Path:        strings.TrimSpace(sk.Path),
			})
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Source != out[j].Source {
			// Repo skills sort ahead of user skills.
			return out[i].Source == "repo"
		}
		return out[i].Name < out[j].Name
	})
	return out
}

// ---------- live model normalization & resolution ----------

var effortSuffixRe = []string{"-xhigh", "-high", "-medium", "-low", "-max"}

func stripModelEffortSuffix(id string) (base string, embedded EffortLevel) {
	lower := strings.ToLower(strings.TrimSpace(id))
	for _, suf := range effortSuffixRe {
		if strings.HasSuffix(lower, suf) && len(lower) > len(suf) {
			rawBase := strings.TrimSpace(id)[:len(strings.TrimSpace(id))-len(suf)]
			return rawBase, EffortLevel(strings.TrimPrefix(suf, "-"))
		}
	}
	return strings.TrimSpace(id), ""
}

type modelFamilyTier int

const (
	tierFast modelFamilyTier = iota
	tierBalanced
	tierFrontier
)

func classifyModelTier(id, label string) modelFamilyTier {
	s := strings.ToLower(id + " " + label)
	switch {
	case strings.Contains(s, "haiku"),
		strings.Contains(s, "flash"),
		strings.Contains(s, "helium"),
		strings.Contains(s, "lite"),
		strings.Contains(s, "-mini"),
		strings.Contains(s, " mini"),
		strings.Contains(s, "-nano"),
		strings.Contains(s, " nano"),
		strings.Contains(s, "luna"):
		return tierFast
	case strings.Contains(s, "opus"),
		strings.Contains(s, "fable"),
		strings.Contains(s, "neon"),
		strings.Contains(s, "hydrogen"),
		strings.Contains(s, "gpt-6.2"),
		strings.Contains(s, "gpt-6.1"),
		strings.Contains(s, "astra"),
		strings.Contains(s, "deepseek-v4-pro"),
		strings.Contains(s, "deepseek-pro"),
		strings.Contains(s, "2.5-pro"),
		strings.Contains(s, "o3"),
		strings.Contains(s, "o1"):
		return tierFrontier
	default:
		return tierBalanced
	}
}

func modelFamilyKey(agent AgentKind, id, label, provider string) string {
	s := strings.ToLower(id + " " + label + " " + provider)
	switch agent {
	case AgentAgy:
		if strings.Contains(s, "claude") || strings.Contains(s, "opus") || strings.Contains(s, "sonnet") || strings.Contains(s, "haiku") {
			return "claude"
		}
		return "gemini"
	case AgentClaude:
		return "claude"
	case AgentCodex:
		return "codex"
	case AgentGemini:
		return "gemini"
	case AgentPi, AgentOpenCode:
		if strings.Contains(s, "deepseek") {
			return "deepseek"
		}
		if strings.Contains(s, "claude") || strings.Contains(s, "anthropic") {
			return "claude"
		}
		if strings.Contains(s, "gemini") || strings.Contains(s, "google") {
			return "gemini"
		}
		if strings.Contains(s, "gpt") || strings.Contains(s, "openai") {
			return "openai"
		}
		return string(agent)
	default:
		return string(agent)
	}
}

// resolveSpawnModelAndEffort normalizes model aliases, strips conflicting
// effort suffixes (e.g. `gemini-4-neon-high` + `effort: low` -> `gemini-4-neon-low`),
// and maps hallucinated tier shorthands (like `gemini-3-flash` on `agy`) to a
// real catalog model ID for `agent`.
func resolveSpawnModelAndEffort(agents []AgentOption, agent AgentKind, rawModel string, effort EffortLevel) (string, EffortLevel) {
	m, eff, _ := resolveSpawnModelAndEffortDetailed(agents, agent, rawModel, effort, false)
	return m, eff
}

// resolveEffectiveDefaultForAgent returns the user's saved Workspace preference
// for agent when valid in the live catalog, or ("", explicitEffort, false) when
// no valid preference applies so callers fall through to the provider's live
// default (DECISIONS I-2813).
func resolveEffectiveDefaultForAgent(agents []AgentOption, prefs MachinePreferences, agent AgentKind, explicitEffort EffortLevel) (string, EffortLevel, bool) {
	prefModel, prefEffort, ok := prefs.DefaultForAgent(agent)
	if !ok || prefModel == "" {
		return "", explicitEffort, false
	}
	wantEff := explicitEffort
	if wantEff == "" {
		wantEff = prefEffort
	}

	var opt *AgentOption
	for i := range agents {
		if agents[i].Kind == agent {
			opt = &agents[i]
			break
		}
	}
	if opt == nil || opt.Degraded || len(opt.Models) == 0 {
		return prefModel, wantEff, true
	}

	if id, eff, matched := resolveCatalogVariant(opt, prefModel, wantEff); matched {
		return id, eff, true
	}
	if base, emb := stripModelEffortSuffix(prefModel); base != prefModel {
		effWant := wantEff
		if effWant == "" {
			effWant = emb
		}
		if id, eff, matched := resolveCatalogVariant(opt, base, effWant); matched {
			return id, eff, true
		}
	}
	// Saved preference is no longer present in the live non-degraded catalog
	// (removed, deprecated, or version-gated); ignore it and use live default.
	return "", explicitEffort, false
}

func resolveCatalogVariant(opt *AgentOption, candidateBase string, want EffortLevel) (string, EffortLevel, bool) {
	if opt == nil || len(opt.Models) == 0 {
		return "", "", false
	}
	wantNorm := normalizeEffort(want)
	var matches []AgentModelOption
	for _, m := range opt.Models {
		if strings.EqualFold(m.ID, candidateBase) {
			b, emb := stripModelEffortSuffix(m.ID)
			if emb != "" && wantNorm != "" && wantNorm != emb {
				// Look for sibling with wantNorm first.
				for _, sib := range opt.Models {
					sb, semb := stripModelEffortSuffix(sib.ID)
					if strings.EqualFold(sb, b) && semb == wantNorm {
						return sib.ID, wantNorm, true
					}
				}
			}
			if emb != "" && wantNorm == "" {
				return m.ID, emb, true
			}
			return m.ID, clampEffortForModel(m, wantNorm), true
		}
		b, emb := stripModelEffortSuffix(m.ID)
		if emb != "" && strings.EqualFold(b, candidateBase) {
			matches = append(matches, m)
		}
	}
	if len(matches) == 0 {
		return "", "", false
	}
	// Pick exact effort variant if available.
	if wantNorm != "" {
		for _, m := range matches {
			_, emb := stripModelEffortSuffix(m.ID)
			if emb == wantNorm {
				return m.ID, wantNorm, true
			}
		}
		// If max requested on xhigh-only family, map to xhigh.
		if wantNorm == EffortMax {
			for _, m := range matches {
				_, emb := stripModelEffortSuffix(m.ID)
				if emb == EffortXHigh {
					return m.ID, EffortXHigh, true
				}
			}
		}
	}
	// Fallback to high -> medium -> first variant.
	for _, pref := range []EffortLevel{EffortHigh, EffortMedium, EffortLow, EffortXHigh} {
		for _, m := range matches {
			_, emb := stripModelEffortSuffix(m.ID)
			if emb == pref {
				return m.ID, emb, true
			}
		}
	}
	_, emb := stripModelEffortSuffix(matches[0].ID)
	return matches[0].ID, emb, true
}

func formatAvailableModelIDs(opt *AgentOption, limit int) string {
	if opt == nil || len(opt.Models) == 0 {
		return ""
	}
	if limit <= 0 {
		limit = 6
	}
	ids := make([]string, 0, min(limit, len(opt.Models)))
	seen := make(map[string]bool, limit)
	add := func(id string) {
		if id == "" || seen[id] || len(ids) >= limit {
			return
		}
		seen[id] = true
		ids = append(ids, id)
	}
	if opt.DefaultModel != "" {
		add(opt.DefaultModel)
	}
	for _, m := range opt.Models {
		if m.Section == "" || m.Section == "main" {
			add(m.ID)
		}
	}
	for _, m := range opt.Models {
		add(m.ID)
	}
	if len(opt.Models) > len(ids) {
		return strings.Join(ids, ", ") + fmt.Sprintf(" (+%d more; call agents_list with include_models=true)", len(opt.Models)-len(ids))
	}
	return strings.Join(ids, ", ")
}

func matchVersionGatedModel(opt *AgentOption, rawModel string) (VersionGatedModel, bool) {
	if opt == nil || len(opt.VersionGated) == 0 {
		return VersionGatedModel{}, false
	}
	want := strings.ToLower(strings.TrimSpace(rawModel))
	wantBase, _ := stripModelEffortSuffix(want)
	for _, vg := range opt.VersionGated {
		vgLow := strings.ToLower(strings.TrimSpace(vg.ID))
		if vgLow == want || vgLow == wantBase {
			return vg, true
		}
	}
	return VersionGatedModel{}, false
}

func gatedModelSameFamily(opt *AgentOption, defaultModel string) (VersionGatedModel, bool) {
	if opt == nil || len(opt.VersionGated) == 0 || defaultModel == "" {
		return VersionGatedModel{}, false
	}
	defLow := strings.ToLower(defaultModel)
	for _, fam := range []string{"opus", "sonnet", "fable", "haiku", "gpt-"} {
		if !strings.Contains(defLow, fam) {
			continue
		}
		for _, vg := range opt.VersionGated {
			if strings.Contains(strings.ToLower(vg.ID), fam) {
				return vg, true
			}
		}
	}
	return VersionGatedModel{}, false
}

// resolveSpawnModelAndEffortDetailed resolves model/effort against the live
// catalog and returns an optional diagnostic note whenever a requested or
// default model was remapped or version-gated (DECISIONS I-2813).
func resolveSpawnModelAndEffortDetailed(agents []AgentOption, agent AgentKind, rawModel string, effort EffortLevel, allowGatedDefaultNote bool) (string, EffortLevel, string) {
	model := strings.TrimSpace(rawModel)
	var opt *AgentOption
	for i := range agents {
		if agents[i].Kind == agent {
			opt = &agents[i]
			break
		}
	}
	if opt == nil || len(opt.Models) == 0 {
		return model, effort, ""
	}

	if model == "" {
		// Nothing requested: resolve agent default with caller's requested effort.
		if def := strings.TrimSpace(opt.DefaultModel); def != "" {
			base, _ := stripModelEffortSuffix(def)
			resolved, eff, ok := resolveCatalogVariant(opt, base, effort)
			if !ok {
				resolved, eff, ok = resolveCatalogVariant(opt, def, effort)
			}
			if ok {
				var note string
				if allowGatedDefaultNote {
					if vg, hasVG := gatedModelSameFamily(opt, resolved); hasVG {
						verInfo := string(agent)
						if opt.InstalledVersion != "" {
							verInfo = fmt.Sprintf("%s %s", agent, opt.InstalledVersion)
						}
						note = fmt.Sprintf("%s gates %s (requires %s+); using %s (available: %s)", verInfo, vg.ID, vg.MinVersion, resolved, formatAvailableModelIDs(opt, 6))
					}
				}
				return resolved, eff, note
			}
		}
		return model, effort, ""
	}

	// 1. Exact ID or exact base ID match (also repairs conflicting `-high` + `effort: low`).
	if id, eff, ok := resolveCatalogVariant(opt, model, effort); ok {
		return id, eff, ""
	}
	base, emb := stripModelEffortSuffix(model)
	wantEff := effort
	if wantEff == "" {
		wantEff = emb
	}
	if base != model {
		if id, eff, ok := resolveCatalogVariant(opt, base, wantEff); ok {
			return id, eff, ""
		}
	}

	// 2. Family/shorthand alias match (e.g. "opus", "sonnet", "haiku", "fable",
	//    "neon", "carbon", "helium", "hydrogen", "sol", "astra", "deepseek-flash").
	//    Prefer opt.DefaultModel, then main-section models, before overflow.
	lower := strings.ToLower(base)
	matchModel := func(m AgentModelOption) (string, EffortLevel, bool) {
		ml := strings.ToLower(m.ID + " " + m.Label)
		if !strings.Contains(ml, lower) {
			return "", "", false
		}
		mb, _ := stripModelEffortSuffix(m.ID)
		if id, eff, ok := resolveCatalogVariant(opt, mb, wantEff); ok {
			return id, eff, true
		}
		return m.ID, clampEffortForModel(m, wantEff), true
	}
	if opt.DefaultModel != "" {
		for _, m := range opt.Models {
			if m.ID == opt.DefaultModel {
				if id, eff, ok := matchModel(m); ok {
					return id, eff, ""
				}
				break
			}
		}
	}
	for _, m := range opt.Models {
		if m.Section == "" || m.Section == "main" {
			if id, eff, ok := matchModel(m); ok {
				return id, eff, ""
			}
		}
	}
	for _, m := range opt.Models {
		if id, eff, ok := matchModel(m); ok {
			return id, eff, ""
		}
	}

	// 3. Tier intent fallback for unknown or version-gated model IDs
	//    (e.g. "gemini-3-flash" on agy, or "claude-opus-5-6" on claude 2.1.332):
	//    map to a real model in this agent's catalog and return a clear note so
	//    callers never get silently downgraded without visibility (I-2813).
	wantTier := classifyModelTier(lower, lower)
	if strings.Contains(lower, "flash") || strings.Contains(lower, "lite") || strings.Contains(lower, "fast") || strings.Contains(lower, "mini") || strings.Contains(lower, "haiku") {
		wantTier = tierFast
	} else if strings.Contains(lower, "pro") || strings.Contains(lower, "opus") || strings.Contains(lower, "fable") || strings.Contains(lower, "frontier") || strings.Contains(lower, "max") {
		wantTier = tierFrontier
	}
	resolved := ""
	resolvedEff := effort
	pickTierMatch := func(m AgentModelOption) bool {
		if strings.Contains(strings.ToLower(m.ID), "orchestrator") {
			return false
		}
		if classifyModelTier(m.ID, m.Label) != wantTier {
			return false
		}
		mb, _ := stripModelEffortSuffix(m.ID)
		if id, eff, ok := resolveCatalogVariant(opt, mb, wantEff); ok {
			resolved, resolvedEff = id, eff
		} else {
			resolved, resolvedEff = m.ID, clampEffortForModel(m, wantEff)
		}
		return true
	}
	if opt.DefaultModel != "" {
		for _, m := range opt.Models {
			if m.ID == opt.DefaultModel && pickTierMatch(m) {
				break
			}
		}
	}
	if resolved == "" {
		for _, m := range opt.Models {
			if (m.Section == "" || m.Section == "main") && pickTierMatch(m) {
				break
			}
		}
	}
	if resolved == "" {
		for _, m := range opt.Models {
			if pickTierMatch(m) {
				break
			}
		}
	}
	if resolved == "" {
		return model, effort, ""
	}
	avail := formatAvailableModelIDs(opt, 6)
	if vg, ok := matchVersionGatedModel(opt, model); ok {
		inst := ""
		if opt.InstalledVersion != "" {
			inst = " (installed " + opt.InstalledVersion + ")"
		}
		return resolved, resolvedEff, fmt.Sprintf("requested model %s requires %s %s+%s; using %s instead (available: %s)", model, agent, vg.MinVersion, inst, resolved, avail)
	}
	return resolved, resolvedEff, fmt.Sprintf("requested model %s is not in %s's catalog; using %s instead (available: %s)", model, agent, resolved, avail)
}

func clampEffortForModel(m AgentModelOption, want EffortLevel) EffortLevel {
	norm := normalizeEffort(want)
	if norm == "" {
		return ""
	}
	if len(m.EffortLevels) == 0 {
		return norm
	}
	if slices.Contains(m.EffortLevels, norm) {
		return norm
	}
	if norm == EffortMax && slices.Contains(m.EffortLevels, EffortXHigh) {
		return EffortXHigh
	}
	if norm == EffortXHigh && slices.Contains(m.EffortLevels, EffortHigh) {
		return EffortHigh
	}
	return m.DefaultEffort
}

// ---------- live capability & quota roster ----------

func accountStatusFor(accounts []AccountUsage, agent AgentKind, family string, now time.Time) (bool, string) {
	var bestPct float64 = -1
	var bestWin string
	for _, a := range accounts {
		if a.Agent != agent {
			continue
		}
		// Match provider bucket for Antigravity ("gemini" vs "claude_gpt").
		if agent == AgentAgy && a.Provider != "" {
			prov := strings.ToLower(a.Provider)
			if family == "gemini" && !strings.Contains(prov, "gemini") {
				continue
			}
			if family == "claude" && !strings.Contains(prov, "claude") {
				continue
			}
		}
		if a.Limit != nil {
			resets := parseRFC3339(a.Limit.ResetsAt)
			if resets.IsZero() || resets.After(now) {
				when := ""
				if !resets.IsZero() {
					when = " until " + resets.UTC().Format("Mon 15:04 UTC")
				}
				win := a.Limit.Window
				if win == "" {
					win = "usage"
				}
				return false, fmt.Sprintf("RATE-LIMITED (%s%s)", win, when)
			}
		}
		for _, w := range a.Windows {
			resets := parseRFC3339(w.ResetsAt)
			if !resets.IsZero() && !resets.After(now) {
				continue
			}
			if w.UsedPercent >= 99.5 && !a.Extra {
				when := ""
				if !resets.IsZero() {
					when = " until " + resets.UTC().Format("Mon 15:04 UTC")
				}
				win := w.Window
				if w.Model != "" {
					win = w.Model
				}
				return false, fmt.Sprintf("RATE-LIMITED (%s 100%%%s)", win, when)
			}
			if w.UsedPercent > bestPct {
				bestPct = w.UsedPercent
				bestWin = w.Window
			}
		}
	}
	if bestPct >= 0 {
		winLabel := bestWin
		switch bestWin {
		case "five_hour":
			winLabel = "5h"
		case "weekly":
			winLabel = "weekly"
		}
		if winLabel != "" {
			return true, fmt.Sprintf("%.0f%% %s used", bestPct, winLabel)
		}
		return true, fmt.Sprintf("%.0f%% used", bestPct)
	}
	return true, ""
}

// buildGoalRoster builds a tight, live, quota-aware routing table for the Goal Lead.
func buildGoalRoster(agents []AgentOption, accounts []AccountUsage, workers *GoalWorkers, now time.Time) GoalRoster {
	mode := workers.effectiveMode()
	allowFallback := workers.allowFallbackEnabled()
	roster := GoalRoster{
		Mode:          mode,
		Strict:        workers != nil && workers.Strict,
		AllowFallback: allowFallback,
	}

	// Build collapsed base model entries per (agent, family).
	type bucketKey struct {
		agent  AgentKind
		family string
	}
	type bucketData struct {
		agentLabel string
		fast       []string
		balanced   []string
		frontier   []string
		efforts    map[EffortLevel]bool
	}
	buckets := make(map[bucketKey]*bucketData)
	var order []bucketKey

	addBucket := func(k bucketKey, label string) *bucketData {
		if b, ok := buckets[k]; ok {
			return b
		}
		b := &bucketData{agentLabel: label, efforts: make(map[EffortLevel]bool)}
		buckets[k] = b
		order = append(order, k)
		return b
	}

	for _, ag := range agents {
		if !ag.Installed || len(ag.Models) == 0 {
			continue
		}
		// Keep opencode/pi focused on primary curated models (e.g. non-openrouter or default + top 6)
		// so the prompt stays crisp instead of dumping 400 OpenRouter rows.
		seenBase := make(map[string]bool)
		limitPerAgent := 14
		if ag.Kind == AgentOpenCode || ag.Kind == AgentPi {
			limitPerAgent = 6
		}
		added := 0
		for _, m := range ag.Models {
			if added >= limitPerAgent {
				break
			}
			lowID := strings.ToLower(m.ID)
			if strings.Contains(lowID, "orchestrator") || strings.Contains(lowID, ":batch") {
				continue
			}
			// For opencode/pi, skip noisy OpenRouter duplicates once we have primary models unless it's a latest alias.
			if (ag.Kind == AgentOpenCode || ag.Kind == AgentPi) && strings.HasPrefix(lowID, "openrouter/") && !strings.Contains(lowID, "-latest") {
				continue
			}
			base, emb := stripModelEffortSuffix(m.ID)
			if seenBase[strings.ToLower(base)] {
				// Still record effort levels across sibling variants.
				fam := modelFamilyKey(ag.Kind, m.ID, m.Label, m.Provider)
				if b, ok := buckets[bucketKey{ag.Kind, fam}]; ok {
					if emb != "" {
						b.efforts[emb] = true
					}
					for _, el := range m.EffortLevels {
						b.efforts[el] = true
					}
				}
				continue
			}
			seenBase[strings.ToLower(base)] = true
			added++

			fam := modelFamilyKey(ag.Kind, m.ID, m.Label, m.Provider)
			b := addBucket(bucketKey{ag.Kind, fam}, ag.Label)
			if emb != "" {
				b.efforts[emb] = true
			}
			for _, el := range m.EffortLevels {
				b.efforts[el] = true
			}

			switch classifyModelTier(base, m.Label) {
			case tierFast:
				if len(b.fast) < 3 {
					b.fast = append(b.fast, base)
				}
			case tierFrontier:
				if len(b.frontier) < 3 {
					b.frontier = append(b.frontier, base)
				}
			default:
				if len(b.balanced) < 3 {
					b.balanced = append(b.balanced, base)
				}
			}
		}
	}

	isSelected := func(agent AgentKind, fam string) bool {
		if mode != GoalWorkerModePool || workers == nil || len(workers.Pool) == 0 {
			return false
		}
		for _, p := range workers.Pool {
			if p.Agent != agent {
				continue
			}
			if p.Family == "" && p.Model == "" {
				return true
			}
			if p.Family != "" && strings.EqualFold(p.Family, fam) {
				return true
			}
			if p.Model != "" && modelFamilyKey(agent, p.Model, p.Model, "") == fam {
				return true
			}
		}
		return false
	}

	for _, k := range order {
		b := buckets[k]
		healthy, note := accountStatusFor(accounts, k.agent, k.family, now)
		effStr := formatEffortRange(b.efforts)
		roster.Entries = append(roster.Entries, GoalRosterEntry{
			Agent:       k.agent,
			AgentLabel:  b.agentLabel,
			Family:      k.family,
			Healthy:     healthy,
			StatusNote:  note,
			Fast:        b.fast,
			Balanced:    b.balanced,
			Frontier:    b.frontier,
			EffortRange: effStr,
			Selected:    isSelected(k.agent, k.family),
		})
	}

	// Sort: selected first (in pool mode), then healthy ahead of rate-limited.
	sort.SliceStable(roster.Entries, func(i, j int) bool {
		if roster.Entries[i].Selected != roster.Entries[j].Selected {
			return roster.Entries[i].Selected
		}
		if roster.Entries[i].Healthy != roster.Entries[j].Healthy {
			return roster.Entries[i].Healthy
		}
		return false
	})

	roster.Text = formatGoalRosterText(roster, workers)
	return roster
}

func formatEffortRange(m map[EffortLevel]bool) string {
	order := []EffortLevel{EffortLow, EffortMedium, EffortHigh, EffortXHigh, EffortMax}
	var present []EffortLevel
	for _, lvl := range order {
		if m[lvl] {
			present = append(present, lvl)
		}
	}
	if len(present) == 0 {
		return ""
	}
	if len(present) == 1 {
		return string(present[0])
	}
	return string(present[0]) + ".." + string(present[len(present)-1])
}

func formatGoalRosterText(r GoalRoster, workers *GoalWorkers) string {
	var b strings.Builder
	switch r.Mode {
	case GoalWorkerModePinned:
		if workers != nil && workers.Agent != "" {
			desc := string(workers.Agent)
			if workers.Model != "" {
				desc += "/" + workers.Model
			}
			if workers.Effort != "" {
				desc += " (" + string(workers.Effort) + " effort)"
			}
			if workers.Strict {
				b.WriteString("\nWorker policy (strict): every spawned worker runs on " + desc + ".\n")
				return b.String()
			}
			b.WriteString("\nWorker default: omitted agent/model/effort uses " + desc + "; you may pick another model or effort from the live roster below when a step needs it.\n")
		}
	case GoalWorkerModePool:
		var tags []string
		if workers != nil {
			for _, p := range workers.Pool {
				t := strings.TrimSpace(p.Label)
				if t == "" {
					t = string(p.Agent)
					if p.Model != "" {
						t += "/" + p.Model
					} else if p.Family != "" {
						t += " (" + p.Family + ")"
					}
					if p.Effort != "" {
						t += " [" + string(p.Effort) + "]"
					}
				}
				tags = append(tags, t)
			}
		}
		b.WriteString("\nWorker pool (preferred): " + strings.Join(tags, ", ") + ".")
		if r.AllowFallback {
			b.WriteString(" Mix models and effort dynamically across these; if one is rate-limited or errors, fail over to another healthy entry.\n")
		} else {
			b.WriteString(" Mix models and effort dynamically strictly within this pool.\n")
		}
	default:
		b.WriteString("\nWorker models (dynamic — mix any healthy harness, model tier, and effort per step):\n")
	}

	if len(r.Entries) > 0 {
		if r.Mode != GoalWorkerModeAuto {
			b.WriteString("Available harnesses & exact model IDs (live on this machine):\n")
		}
		for _, e := range r.Entries {
			// In strict pool mode without fallback, only list selected entries.
			if r.Mode == GoalWorkerModePool && !r.AllowFallback && !e.Selected {
				continue
			}
			status := "healthy"
			if !e.Healthy {
				status = e.StatusNote
			} else if e.StatusNote != "" {
				status = "healthy, " + e.StatusNote
			}
			mark := ""
			if e.Selected {
				mark = " [selected]"
			}
			fmt.Fprintf(&b, "- agent=%s (%s/%s, %s)%s:", e.Agent, e.AgentLabel, e.Family, status, mark)
			if !e.Healthy {
				b.WriteString(" skip until reset\n")
				continue
			}
			var parts []string
			if len(e.Fast) > 0 {
				parts = append(parts, "fast="+strings.Join(e.Fast, "|"))
			}
			if len(e.Balanced) > 0 {
				parts = append(parts, "balanced="+strings.Join(e.Balanced, "|"))
			}
			if len(e.Frontier) > 0 {
				parts = append(parts, "frontier="+strings.Join(e.Frontier, "|"))
			}
			if e.EffortRange != "" {
				parts = append(parts, "effort="+e.EffortRange)
			}
			if len(parts) > 0 {
				b.WriteString(" " + strings.Join(parts, "; "))
			}
			b.WriteByte('\n')
		}
		b.WriteString("Dynamic routing rules:\n")
		b.WriteString("- Quick 1-2 step goals: do them yourself; do not spawn workers.\n")
		b.WriteString("- Match tier & effort to step difficulty: fast models at low/medium effort for reads, boilerplate, docs, or simple edits; balanced models at medium/high for standard features; frontier models at high/xhigh for architecture, tricky concurrency/debugging, or visual craft.\n")
		b.WriteString("- Use exact agent and model IDs from the list above (never invent a model name). Prefer a different model family for independent review on complex work. If a worker fails on quota or auth, reassign that step to a healthy harness above.\n")
	}
	return b.String()
}

// formatGoalContextBlock renders attached goal context cleanly for the lead or a spawned worker.
func formatGoalContextBlock(ctx *GoalContext, workDir, homeDir string, threads map[string]ThreadSummary, forWorker bool) string {
	if ctx == nil || ctx.IsEmpty() {
		return ""
	}
	var b strings.Builder
	if forWorker {
		b.WriteString("[Goal context — inherited from your goal]\n")
	} else {
		b.WriteString("\nGoal context (automatically shared with every worker you spawn):\n")
	}
	if inst := strings.TrimSpace(ctx.Instructions); inst != "" {
		b.WriteString("Standing instructions:\n")
		b.WriteString(inst)
		b.WriteByte('\n')
	}
	if len(ctx.Skills) > 0 {
		skillPaths := make(map[string]string)
		for _, sk := range DiscoverAllSkills(workDir, homeDir) {
			skillPaths[strings.ToLower(sk.Name)] = sk.Path
		}
		b.WriteString("Required skills (read SKILL.md before acting):\n")
		for _, name := range ctx.Skills {
			if p := skillPaths[strings.ToLower(name)]; p != "" {
				fmt.Fprintf(&b, "- %s (%s)\n", name, p)
			} else {
				fmt.Fprintf(&b, "- %s\n", name)
			}
		}
	}
	if len(ctx.Files) > 0 {
		b.WriteString("Focus files:\n")
		for _, f := range ctx.Files {
			b.WriteString("- " + f + "\n")
		}
	}
	if len(ctx.Attachments) > 0 {
		b.WriteString("Attached images/files (inspect from disk):\n")
		for _, att := range ctx.Attachments {
			label := att.Name
			if label == "" {
				label = att.ID
			}
			kind := att.Kind
			if kind == "" && att.IsImage {
				kind = "image"
			}
			if att.Path != "" {
				fmt.Fprintf(&b, "- %s [%s]: %s\n", label, kind, att.Path)
			} else {
				fmt.Fprintf(&b, "- %s [%s]\n", label, kind)
			}
		}
	}
	if len(ctx.ThreadIDs) > 0 {
		b.WriteString("Reference Workspace threads:\n")
		for _, tid := range ctx.ThreadIDs {
			if sum, ok := threads[tid]; ok && strings.TrimSpace(sum.Title) != "" {
				fmt.Fprintf(&b, "- %s (%s, peer %s)\n", sum.Title, tid, wsPeerID(tid))
			} else {
				fmt.Fprintf(&b, "- %s (peer %s)\n", tid, wsPeerID(tid))
			}
		}
	}
	if forWorker {
		b.WriteByte('\n')
	}
	return b.String()
}
