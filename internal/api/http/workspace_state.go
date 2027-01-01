package httpapi

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/heracraft/repose/internal/api/store"
	"github.com/heracraft/repose/internal/db"
	"github.com/heracraft/repose/internal/obs"
)

// Account-wide Workspace UI state sync (DECISIONS I-2349): custom thread
// groups, sidebar organization, sort/group modes, collapsed machines,
// visited/unread timestamps, and global display/default-model preferences.
//
// Privacy invariant: never log group names, thread keys, or state JSON bodies;
// only log user_id, revision, group count, and byte length.

const (
	workspaceStateMaxBodyBytes     = 128 << 10 // 128 KiB raw JSON body cap
	workspaceStateMaxGroups        = 40
	workspaceStateMaxGoalGroups    = 200
	workspaceStateMaxGroupIDChars  = 64
	workspaceStateMaxGroupName     = 48
	workspaceStateMaxGroupMembers  = 100
	workspaceStateMaxThreadKey     = 256
	workspaceStateMaxVisited       = 500
	workspaceStateMaxCompleted     = 200
	workspaceStateMaxCollapsed     = 200
	workspaceStateMaxModelMachines = 64
	workspaceStateMaxSlugChars     = 128
	workspaceStateMaxModelChars    = 128
	workspaceStateMinFontPx        = 12
	workspaceStateMaxFontPx        = 22
	workspaceStateDefaultFontPx    = 14
	workspaceStateMaxGoalUIEntries     = 200
	workspaceStateMaxGoalKeyChars      = 256
	workspaceStateMaxShortcutOverrides = 128
	workspaceStateMaxShortcutIDChars   = 64
	workspaceStateMaxShortcutCombos    = 4
	workspaceStateMaxShortcutComboRune = 32
)

type workspaceThreadGroup struct {
	ID         string   `json:"id"`
	Name       string   `json:"name"`
	Pinned     bool     `json:"pinned"`
	Collapsed  bool     `json:"collapsed"`
	ThreadKeys []string `json:"thread_keys"`
	CreatedAt  string   `json:"created_at"`
	UpdatedAt  string   `json:"updated_at"`
}

type workspaceDefaultModelEntry struct {
	Agent  string `json:"agent"`
	Model  string `json:"model"`
	Effort string `json:"effort,omitempty"`
}

type workspaceDefaultModelStore struct {
	Global    *workspaceDefaultModelEntry           `json:"global,omitempty"`
	ByMachine map[string]workspaceDefaultModelEntry `json:"by_machine"`
}

type workspaceGoalUIPrefs struct {
	View           string `json:"view"`                      // "page" or "log"
	WordsOpen      bool   `json:"words_open,omitempty"`
	DoneFoldOpen   bool   `json:"done_fold_open,omitempty"`
	DecisionFilter string `json:"decision_filter,omitempty"` // "", "all", "you", "agent"
	FoldOpen       bool   `json:"fold_open,omitempty"`
	UpdatedAt      int64  `json:"updated_at"` // epoch ms >= 0
}

type workspaceGoalUIState struct {
	BesideCollapsed bool                            `json:"beside_collapsed,omitempty"`
	ByGoal          map[string]workspaceGoalUIPrefs `json:"by_goal,omitempty"`
}

type workspaceShortcutsPrefs struct {
	Preset          string              `json:"preset"`
	DefaultFollowUp string              `json:"default_follow_up,omitempty"`
	SendKey         string              `json:"send_key,omitempty"`
	Overrides       map[string][]string `json:"overrides,omitempty"`
	UpdatedAt       int64               `json:"updated_at,omitempty"`
}

type workspaceSyncedState struct {
	Version              int                        `json:"version"`
	RailGroupMode        string                     `json:"rail_group_mode"`
	SortMode             string                     `json:"sort_mode"`
	ShowWorkingShelf     bool                       `json:"show_working_shelf"`
	Groups               []workspaceThreadGroup     `json:"groups"`
	CollapsedMachines    map[string]bool            `json:"collapsed_machines"`
	VisitedAt            map[string]int64           `json:"visited_at"`
	CompletedUnseenAt    map[string]int64           `json:"completed_unseen_at"`
	AlwaysExpandThinking bool                       `json:"always_expand_thinking"`
	ChatFontSize         int                        `json:"chat_font_size"`
	DefaultModel         workspaceDefaultModelStore `json:"default_model"`
	GoalUI               *workspaceGoalUIState      `json:"goal_ui,omitempty"`
	Shortcuts            *workspaceShortcutsPrefs   `json:"shortcuts,omitempty"`
}

var (
	workspaceValidAgents = map[string]bool{
		"claude":   true,
		"codex":    true,
		"opencode": true,
		"gemini":   true,
		"agy":      true,
		"pi":       true,
	}
	workspaceValidEfforts = map[string]bool{
		"low":    true,
		"medium": true,
		"high":   true,
		"max":    true,
	}
)

func workspaceStateETag(revision int64) string {
	return fmt.Sprintf(`"ws-rev-%d"`, revision)
}

func etagMatches(ifNoneMatch, etag string) bool {
	if strings.TrimSpace(ifNoneMatch) == "" {
		return false
	}
	for _, part := range strings.Split(ifNoneMatch, ",") {
		cand := strings.TrimSpace(part)
		if cand == "*" || cand == etag || cand == "W/"+etag {
			return true
		}
	}
	return false
}

func workspaceStateEnvelope(userID string, row *store.UserWorkspaceState) map[string]any {
	if row == nil {
		return map[string]any{
			"user_id":    userID,
			"revision":   int64(0),
			"updated_at": nil,
			"state":      nil,
		}
	}
	return map[string]any{
		"user_id":    userID,
		"revision":   row.Revision,
		"updated_at": row.UpdatedAt.UTC(),
		"state":      json.RawMessage(row.State),
	}
}

// getWorkspaceState answers GET /v1/me/workspace-state (DECISIONS I-2349).
// Returns revision 0 and state null when the account has not synced yet, and
// honors If-None-Match with 304 Not Modified so periodic sync polls stay light.
func (s *Server) getWorkspaceState(w http.ResponseWriter, r *http.Request) error {
	u := userFrom(r.Context())
	row, err := store.GetUserWorkspaceState(r.Context(), s.d.Pool, u.ID)
	if errors.Is(err, db.ErrNotFound) {
		row = nil
		err = nil
	}
	if err != nil {
		return err
	}
	var rev int64
	if row != nil {
		rev = row.Revision
	}
	etag := workspaceStateETag(rev)
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("ETag", etag)
	if etagMatches(r.Header.Get("If-None-Match"), etag) {
		w.WriteHeader(http.StatusNotModified)
		return nil
	}
	writeJSON(w, http.StatusOK, workspaceStateEnvelope(u.ID.String(), row))
	return nil
}

// putWorkspaceState answers PUT /v1/me/workspace-state (DECISIONS I-2349).
// Enforces optimistic concurrency via base_revision (returning 409 conflict
// with the server's latest revision and state in error.detail on mismatch),
// normalizes and bounds every field, and treats identical writes as an
// idempotent no-op without bumping revision.
func (s *Server) putWorkspaceState(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	u := userFrom(ctx)
	if u.CancelledAt != nil {
		return errf("forbidden", "account is cancelled")
	}

	rawBody, err := io.ReadAll(http.MaxBytesReader(w, r.Body, workspaceStateMaxBodyBytes))
	if err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			return errf("invalid", "workspace state exceeds 128 KB")
		}
		return errf("invalid", "could not read workspace state body")
	}
	var req struct {
		BaseRevision *int64                `json:"base_revision"`
		State        *workspaceSyncedState `json:"state"`
	}
	if err := json.Unmarshal(rawBody, &req); err != nil {
		return errf("invalid", "malformed workspace state body")
	}
	if req.BaseRevision == nil || *req.BaseRevision < 0 {
		return errf("invalid", "base_revision must be a non-negative integer")
	}
	if req.State == nil {
		return errf("invalid", "state is required")
	}

	normalized, err := normalizeWorkspaceState(req.State, time.Now().UTC())
	if err != nil {
		return err
	}
	canonicalBytes, err := json.Marshal(normalized)
	if err != nil {
		return err
	}
	if len(canonicalBytes) > workspaceStateMaxBodyBytes {
		return errf("invalid", "workspace state exceeds 128 KB")
	}

	var (
		saved     *store.UserWorkspaceState
		unchanged bool
	)
	err = db.InTx(ctx, s.d.Pool, func(tx db.Tx) error {
		// Serialize concurrent saves for one account on the user row lock.
		if _, err := tx.Exec(ctx, "select id from users where id = $1 for update", u.ID); err != nil {
			return err
		}
		cur, err := store.GetUserWorkspaceState(ctx, tx, u.ID)
		if errors.Is(err, db.ErrNotFound) {
			cur = nil
			err = nil
		}
		if err != nil {
			return err
		}
		var curRev int64
		if cur != nil {
			curRev = cur.Revision
		}
		if *req.BaseRevision != curRev {
			return withDetail(
				errf("conflict", "workspace state changed on another device"),
				workspaceStateEnvelope(u.ID.String(), cur),
			)
		}
		if cur != nil && workspaceStateJSONEqual(cur.State, canonicalBytes) {
			saved = cur
			unchanged = true
			return nil
		}
		nextRev := curRev + 1
		saved, err = store.SaveUserWorkspaceState(ctx, tx, u.ID, nextRev, canonicalBytes)
		return err
	})
	if err != nil {
		return err
	}

	if !unchanged {
		obs.Logger(ctx, s.d.Log).Info("workspace state saved",
			"event", "workspace_state_save",
			"user_id", u.ID.String(),
			"revision", saved.Revision,
			"groups", len(normalized.Groups),
			"bytes", len(canonicalBytes),
		)
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("ETag", workspaceStateETag(saved.Revision))
	writeJSON(w, http.StatusOK, workspaceStateEnvelope(u.ID.String(), saved))
	return nil
}

func workspaceStateJSONEqual(a, b []byte) bool {
	var va, vb workspaceSyncedState
	if err := json.Unmarshal(a, &va); err != nil {
		return false
	}
	if err := json.Unmarshal(b, &vb); err != nil {
		return false
	}
	ba, err := json.Marshal(va)
	if err != nil {
		return false
	}
	bb, err := json.Marshal(vb)
	if err != nil {
		return false
	}
	return bytes.Equal(ba, bb)
}

func normalizeWorkspaceState(in *workspaceSyncedState, now time.Time) (workspaceSyncedState, error) {
	if in.Version != 0 && in.Version != 1 {
		return workspaceSyncedState{}, errf("invalid", "unsupported workspace state version %d", in.Version)
	}
	railGroupMode := in.RailGroupMode
	switch railGroupMode {
	case "machine", "groups", "recent":
	case "":
		railGroupMode = "machine"
	default:
		return workspaceSyncedState{}, errf("invalid", "rail_group_mode must be machine, groups, or recent")
	}
	sortMode := in.SortMode
	switch sortMode {
	case "updated_at", "created_at":
	case "":
		sortMode = "updated_at"
	default:
		return workspaceSyncedState{}, errf("invalid", "sort_mode must be updated_at or created_at")
	}

	fontSize := in.ChatFontSize
	if fontSize == 0 {
		fontSize = workspaceStateDefaultFontPx
	}
	if fontSize < workspaceStateMinFontPx {
		fontSize = workspaceStateMinFontPx
	}
	if fontSize > workspaceStateMaxFontPx {
		fontSize = workspaceStateMaxFontPx
	}

	nowISO := now.UTC().Format(time.RFC3339Nano)
	groups := make([]workspaceThreadGroup, 0, min(len(in.Groups), workspaceStateMaxGroups+workspaceStateMaxGoalGroups))
	seenGroupIDs := make(map[string]struct{}, len(in.Groups))
	claimedThreads := make(map[string]struct{})
	userGroupCount := 0
	goalGroupCount := 0
	for _, g := range in.Groups {
		id := strings.TrimSpace(g.ID)
		if id == "" || len(id) > workspaceStateMaxGroupIDChars {
			continue
		}
		if _, dup := seenGroupIDs[id]; dup {
			continue
		}
		name := sanitizeWorkspaceGroupName(g.Name)
		if name == "" {
			continue
		}
		if strings.HasPrefix(id, "goal-") {
			if goalGroupCount >= workspaceStateMaxGoalGroups {
				continue
			}
			goalGroupCount++
		} else {
			if userGroupCount >= workspaceStateMaxGroups {
				continue
			}
			userGroupCount++
		}
		seenGroupIDs[id] = struct{}{}
		keys := make([]string, 0, min(len(g.ThreadKeys), workspaceStateMaxGroupMembers))
		for _, k := range g.ThreadKeys {
			if len(keys) >= workspaceStateMaxGroupMembers {
				break
			}
			k = strings.TrimSpace(k)
			if k == "" || len(k) > workspaceStateMaxThreadKey || !strings.Contains(k, ":") {
				continue
			}
			if _, taken := claimedThreads[k]; taken {
				continue
			}
			claimedThreads[k] = struct{}{}
			keys = append(keys, k)
		}
		createdAt := strings.TrimSpace(g.CreatedAt)
		if createdAt == "" {
			createdAt = nowISO
		}
		updatedAt := strings.TrimSpace(g.UpdatedAt)
		if updatedAt == "" {
			updatedAt = createdAt
		}
		groups = append(groups, workspaceThreadGroup{
			ID:         id,
			Name:       name,
			Pinned:     g.Pinned,
			Collapsed:  g.Collapsed,
			ThreadKeys: keys,
			CreatedAt:  createdAt,
			UpdatedAt:  updatedAt,
		})
	}

	collapsedMachines := make(map[string]bool)
	if len(in.CollapsedMachines) > 0 {
		slugs := make([]string, 0, len(in.CollapsedMachines))
		for k, v := range in.CollapsedMachines {
			if !v {
				continue
			}
			k = strings.TrimSpace(k)
			if k == "" || len(k) > workspaceStateMaxSlugChars {
				continue
			}
			slugs = append(slugs, k)
		}
		sort.Strings(slugs)
		if len(slugs) > workspaceStateMaxCollapsed {
			slugs = slugs[:workspaceStateMaxCollapsed]
		}
		for _, k := range slugs {
			collapsedMachines[k] = true
		}
	}

	visitedAt := clampWorkspaceTimestampMap(in.VisitedAt, workspaceStateMaxVisited)
	completedUnseenAt := clampWorkspaceTimestampMap(in.CompletedUnseenAt, workspaceStateMaxCompleted)
	// Never keep an unseen marker that is already superseded by a visit.
	for k, unseenTs := range completedUnseenAt {
		if visitedTs, ok := visitedAt[k]; ok && visitedTs >= unseenTs {
			delete(completedUnseenAt, k)
		}
	}

	defaultModel := normalizeWorkspaceDefaultModel(in.DefaultModel)
	goalUI := normalizeWorkspaceGoalUI(in.GoalUI)
	shortcuts := normalizeWorkspaceShortcuts(in.Shortcuts)

	return workspaceSyncedState{
		Version:              1,
		RailGroupMode:        railGroupMode,
		SortMode:             sortMode,
		ShowWorkingShelf:     in.ShowWorkingShelf,
		Groups:               groups,
		CollapsedMachines:    collapsedMachines,
		VisitedAt:            visitedAt,
		CompletedUnseenAt:    completedUnseenAt,
		AlwaysExpandThinking: in.AlwaysExpandThinking,
		ChatFontSize:         fontSize,
		DefaultModel:         defaultModel,
		GoalUI:               goalUI,
		Shortcuts:            shortcuts,
	}, nil
}

func sanitizeWorkspaceGroupName(raw string) string {
	fields := strings.Fields(raw)
	if len(fields) == 0 {
		return ""
	}
	joined := strings.Join(fields, " ")
	if utf8.RuneCountInString(joined) <= workspaceStateMaxGroupName {
		return joined
	}
	var b strings.Builder
	count := 0
	for _, r := range joined {
		if count >= workspaceStateMaxGroupName {
			break
		}
		b.WriteRune(r)
		count++
	}
	return b.String()
}

func clampWorkspaceTimestampMap(raw map[string]int64, maxEntries int) map[string]int64 {
	if len(raw) == 0 {
		return map[string]int64{}
	}
	type pair struct {
		k string
		v int64
	}
	items := make([]pair, 0, len(raw))
	for k, v := range raw {
		k = strings.TrimSpace(k)
		if k == "" || len(k) > workspaceStateMaxThreadKey || v < 0 {
			continue
		}
		items = append(items, pair{k: k, v: v})
	}
	if len(items) > maxEntries {
		sort.Slice(items, func(i, j int) bool {
			if items[i].v != items[j].v {
				return items[i].v > items[j].v
			}
			return items[i].k < items[j].k
		})
		items = items[:maxEntries]
	}
	out := make(map[string]int64, len(items))
	for _, it := range items {
		out[it.k] = it.v
	}
	return out
}

func normalizeWorkspaceDefaultModelEntry(in *workspaceDefaultModelEntry) *workspaceDefaultModelEntry {
	if in == nil {
		return nil
	}
	agent := strings.TrimSpace(in.Agent)
	if !workspaceValidAgents[agent] {
		return nil
	}
	model := strings.TrimSpace(in.Model)
	if model == "" || len(model) > workspaceStateMaxModelChars {
		return nil
	}
	effort := strings.TrimSpace(in.Effort)
	if !workspaceValidEfforts[effort] {
		effort = ""
	}
	return &workspaceDefaultModelEntry{
		Agent:  agent,
		Model:  model,
		Effort: effort,
	}
}

func normalizeWorkspaceDefaultModel(in workspaceDefaultModelStore) workspaceDefaultModelStore {
	out := workspaceDefaultModelStore{
		Global:    normalizeWorkspaceDefaultModelEntry(in.Global),
		ByMachine: make(map[string]workspaceDefaultModelEntry),
	}
	if len(in.ByMachine) == 0 {
		return out
	}
	slugs := make([]string, 0, len(in.ByMachine))
	for slug := range in.ByMachine {
		trimmed := strings.TrimSpace(slug)
		if trimmed == "" || len(trimmed) > workspaceStateMaxSlugChars {
			continue
		}
		slugs = append(slugs, slug)
	}
	sort.Strings(slugs)
	if len(slugs) > workspaceStateMaxModelMachines {
		slugs = slugs[:workspaceStateMaxModelMachines]
	}
	for _, slug := range slugs {
		raw := in.ByMachine[slug]
		if norm := normalizeWorkspaceDefaultModelEntry(&raw); norm != nil {
			out.ByMachine[strings.TrimSpace(slug)] = *norm
		}
	}
	return out
}

func normalizeWorkspaceGoalUI(in *workspaceGoalUIState) *workspaceGoalUIState {
	if in == nil {
		return nil
	}
	out := &workspaceGoalUIState{
		BesideCollapsed: in.BesideCollapsed,
	}
	if len(in.ByGoal) == 0 {
		if !out.BesideCollapsed {
			return nil
		}
		return out
	}
	rawKeys := make([]string, 0, len(in.ByGoal))
	for rawKey := range in.ByGoal {
		rawKeys = append(rawKeys, rawKey)
	}
	sort.Strings(rawKeys)

	dedup := make(map[string]workspaceGoalUIPrefs, len(in.ByGoal))
	for _, rawKey := range rawKeys {
		raw := in.ByGoal[rawKey]
		k := strings.TrimSpace(rawKey)
		if len(k) == 0 || len(k) > workspaceStateMaxGoalKeyChars || !strings.Contains(k, ":") {
			continue
		}
		view := "page"
		if strings.TrimSpace(raw.View) == "log" {
			view = "log"
		}
		filter := ""
		switch strings.TrimSpace(raw.DecisionFilter) {
		case "you", "agent":
			filter = strings.TrimSpace(raw.DecisionFilter)
		}
		updatedAt := raw.UpdatedAt
		if updatedAt < 0 {
			updatedAt = 0
		}
		norm := workspaceGoalUIPrefs{
			View:           view,
			WordsOpen:      raw.WordsOpen,
			DoneFoldOpen:   raw.DoneFoldOpen,
			DecisionFilter: filter,
			FoldOpen:       raw.FoldOpen,
			UpdatedAt:      updatedAt,
		}
		if prev, exists := dedup[k]; !exists || norm.UpdatedAt > prev.UpdatedAt {
			dedup[k] = norm
		}
	}
	if len(dedup) == 0 {
		if !out.BesideCollapsed {
			return nil
		}
		return out
	}
	type item struct {
		k string
		v workspaceGoalUIPrefs
	}
	items := make([]item, 0, len(dedup))
	for k, v := range dedup {
		items = append(items, item{k: k, v: v})
	}
	if len(items) > workspaceStateMaxGoalUIEntries {
		sort.Slice(items, func(i, j int) bool {
			if items[i].v.UpdatedAt != items[j].v.UpdatedAt {
				return items[i].v.UpdatedAt > items[j].v.UpdatedAt
			}
			return items[i].k < items[j].k
		})
		items = items[:workspaceStateMaxGoalUIEntries]
	}
	byGoal := make(map[string]workspaceGoalUIPrefs, len(items))
	for _, it := range items {
		byGoal[it.k] = it.v
	}
	out.ByGoal = byGoal
	return out
}

func validShortcutActionID(id string) bool {
	if len(id) == 0 || len(id) > workspaceStateMaxShortcutIDChars {
		return false
	}
	for i := 0; i < len(id); i++ {
		c := id[i]
		isLower := c >= 'a' && c <= 'z'
		isDigit := c >= '0' && c <= '9'
		if i == 0 {
			if !isLower && !isDigit {
				return false
			}
			continue
		}
		if !isLower && !isDigit && c != '-' && c != '_' && c != '.' {
			return false
		}
	}
	return true
}

func normalizeWorkspaceShortcuts(in *workspaceShortcutsPrefs) *workspaceShortcutsPrefs {
	if in == nil {
		return nil
	}
	preset := strings.TrimSpace(in.Preset)
	switch preset {
	case "repose", "claude", "t3code", "orca":
	default:
		preset = "repose"
	}
	defaultFollowUp := ""
	if strings.TrimSpace(in.DefaultFollowUp) == "queue" {
		defaultFollowUp = "queue"
	}
	sendKey := ""
	if strings.TrimSpace(in.SendKey) == "mod-enter" {
		sendKey = "mod-enter"
	}
	updatedAt := in.UpdatedAt
	if updatedAt < 0 {
		updatedAt = 0
	}

	var overrides map[string][]string
	if len(in.Overrides) > 0 {
		keys := make([]string, 0, len(in.Overrides))
		for rawK := range in.Overrides {
			k := strings.TrimSpace(rawK)
			if !validShortcutActionID(k) {
				continue
			}
			keys = append(keys, rawK)
		}
		sort.Strings(keys)
		if len(keys) > workspaceStateMaxShortcutOverrides {
			keys = keys[:workspaceStateMaxShortcutOverrides]
		}
		overrides = make(map[string][]string, len(keys))
		for _, rawK := range keys {
			k := strings.TrimSpace(rawK)
			rawList := in.Overrides[rawK]
			if rawList == nil {
				continue
			}
			seen := make(map[string]struct{}, len(rawList))
			combos := make([]string, 0, min(len(rawList), workspaceStateMaxShortcutCombos))
			for _, rawCombo := range rawList {
				if len(combos) >= workspaceStateMaxShortcutCombos {
					break
				}
				c := strings.TrimSpace(rawCombo)
				if c == "" || utf8.RuneCountInString(c) > workspaceStateMaxShortcutComboRune {
					continue
				}
				if _, dup := seen[c]; dup {
					continue
				}
				seen[c] = struct{}{}
				combos = append(combos, c)
			}
			overrides[k] = combos
		}
		if len(overrides) == 0 {
			overrides = nil
		}
	}

	if preset == "repose" && defaultFollowUp == "" && sendKey == "" && len(overrides) == 0 && updatedAt == 0 {
		return nil
	}
	return &workspaceShortcutsPrefs{
		Preset:          preset,
		DefaultFollowUp: defaultFollowUp,
		SendKey:         sendKey,
		Overrides:       overrides,
		UpdatedAt:       updatedAt,
	}
}
