package httpapi

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"regexp"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/heracraft/repose/internal/api/store"
	"github.com/heracraft/repose/internal/obs"
)

// Workspace thread index (DECISIONS I-2609, amends I-2349). A Workspace client
// saves the short list it drew from a machine's live thread list; another
// device reads it to draw that machine's threads while the machine rests and
// cannot answer. The index holds what a sidebar row shows and nothing a
// thread contains.
//
// Privacy invariant: never log thread ids or titles; only log project_id,
// thread count, and byte length.

const (
	workspaceThreadsMaxBodyBytes = 64 << 10 // 64 KiB raw JSON body cap
	workspaceThreadsMaxEntries   = 50
	workspaceThreadsMaxIDChars   = 128
	workspaceThreadsMaxTitle     = 200
)

var workspaceThreadAgentRE = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,31}$`)

type workspaceThreadIndexEntry struct {
	ID        string `json:"id"`
	Title     string `json:"title"`
	Agent     string `json:"agent"`
	Pinned    bool   `json:"pinned"`
	Settled   bool   `json:"settled"`
	UpdatedAt string `json:"updated_at"`
	CreatedAt string `json:"created_at,omitempty"`
}

func workspaceThreadsView(row store.ProjectWorkspaceThreads) map[string]any {
	return map[string]any{
		"project_id": row.ProjectID.String(),
		"slug":       row.Slug,
		"updated_at": row.UpdatedAt.UTC(),
		"threads":    json.RawMessage(row.Threads),
	}
}

// listWorkspaceThreads answers GET /v1/me/workspace-threads: the saved thread
// index of each live project the account owns, in one read.
func (s *Server) listWorkspaceThreads(w http.ResponseWriter, r *http.Request) error {
	u := userFrom(r.Context())
	rows, err := store.ListUserWorkspaceThreads(r.Context(), s.d.Pool, u.ID)
	if err != nil {
		return err
	}
	out := make([]map[string]any, 0, len(rows))
	for _, row := range rows {
		out = append(out, workspaceThreadsView(row))
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]any{"projects": out})
	return nil
}

// putWorkspaceThreads answers PUT /v1/projects/{id}/workspace-threads: it
// replaces one project's thread index. The last save wins; the guest's own
// list is the truth the next time the machine answers.
func (s *Server) putWorkspaceThreads(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	u := userFrom(ctx)
	if u.CancelledAt != nil {
		return errf("forbidden", "account is cancelled")
	}
	p, err := s.userProject(r)
	if err != nil {
		return err
	}
	// Only a machine that runs has a live list to save. This also keeps a
	// row from appearing for a project that never started.
	if p.State != "running" {
		return errf("conflict", "the machine is not running")
	}
	rawBody, err := io.ReadAll(http.MaxBytesReader(w, r.Body, workspaceThreadsMaxBodyBytes))
	if err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			return errf("invalid", "thread index exceeds 64 KB")
		}
		return errf("invalid", "could not read thread index body")
	}
	var req struct {
		Threads *[]workspaceThreadIndexEntry `json:"threads"`
	}
	if err := json.Unmarshal(rawBody, &req); err != nil {
		return errf("invalid", "malformed thread index body")
	}
	if req.Threads == nil {
		return errf("invalid", "threads is required")
	}
	normalized := normalizeWorkspaceThreadIndex(*req.Threads)
	canonical, err := json.Marshal(normalized)
	if err != nil {
		return err
	}
	changed, err := store.SaveProjectWorkspaceThreads(ctx, s.d.Pool, p.ID, canonical)
	if err != nil {
		return err
	}
	// No row here means the project was destroyed between the lookup and the
	// save, which the save refuses: the answer is the 404 of a missing project.
	row, err := store.GetProjectWorkspaceThreads(ctx, s.d.Pool, p.ID)
	if err != nil {
		return err
	}
	if changed {
		obs.Logger(ctx, s.d.Log).Info("workspace threads saved",
			"event", "workspace_threads_save",
			"project_id", p.ID.String(),
			"threads", len(normalized),
			"bytes", len(canonical),
		)
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, workspaceThreadsView(*row))
	return nil
}

// normalizeWorkspaceThreadIndex bounds a saved index: at most 50 entries,
// each with an id free of whitespace and control characters, an agent kind
// and a parseable updated_at; a duplicate id
// keeps its first entry. An entry that fails a bound is dropped, since one
// odd thread must not cost a device the rest of the list.
func normalizeWorkspaceThreadIndex(in []workspaceThreadIndexEntry) []workspaceThreadIndexEntry {
	out := make([]workspaceThreadIndexEntry, 0, min(len(in), workspaceThreadsMaxEntries))
	seen := make(map[string]struct{}, len(in))
	for _, e := range in {
		if len(out) >= workspaceThreadsMaxEntries {
			break
		}
		id := strings.TrimSpace(e.ID)
		if id == "" || len(id) > workspaceThreadsMaxIDChars || strings.ContainsFunc(id, func(r rune) bool {
			return unicode.IsSpace(r) || unicode.IsControl(r)
		}) {
			continue
		}
		if _, dup := seen[id]; dup {
			continue
		}
		agent := strings.TrimSpace(e.Agent)
		if !workspaceThreadAgentRE.MatchString(agent) {
			continue
		}
		updatedAt, ok := workspaceThreadTime(e.UpdatedAt)
		if !ok {
			continue
		}
		createdAt, _ := workspaceThreadTime(e.CreatedAt)
		seen[id] = struct{}{}
		out = append(out, workspaceThreadIndexEntry{
			ID:        id,
			Title:     sanitizeWorkspaceThreadTitle(e.Title),
			Agent:     agent,
			Pinned:    e.Pinned,
			Settled:   e.Settled,
			UpdatedAt: updatedAt,
			CreatedAt: createdAt,
		})
	}
	return out
}

func workspaceThreadTime(raw string) (string, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" || len(raw) > 64 {
		return "", false
	}
	t, err := time.Parse(time.RFC3339Nano, raw)
	if err != nil {
		return "", false
	}
	return t.UTC().Format(time.RFC3339Nano), true
}

// sanitizeWorkspaceThreadTitle collapses whitespace and control characters
// (a NUL among them, which jsonb refuses) to single spaces and cuts the
// title at 200 runes.
func sanitizeWorkspaceThreadTitle(raw string) string {
	raw = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, raw)
	joined := strings.Join(strings.Fields(raw), " ")
	if utf8.RuneCountInString(joined) <= workspaceThreadsMaxTitle {
		return joined
	}
	return string([]rune(joined)[:workspaceThreadsMaxTitle])
}
