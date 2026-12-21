package api

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"time"
)

// The Workspace thread index (DECISIONS I-2609) on the fake api: one list per
// project, replaced whole by a save, read back for every live project the
// account owns. The fake keeps at most 50 entries as they were sent; the
// api's per-entry bounds are not applied.

const (
	workspaceThreadsMaxBody    = 64 << 10
	workspaceThreadsMaxEntries = 50
)

type fakeWorkspaceThreads struct {
	updatedAt time.Time
	threads   json.RawMessage
}

func (f *Fake) registerWorkspaceThreads() {
	f.handle("GET /v1/me/workspace-threads", f.listWorkspaceThreads)
	f.handle("PUT /v1/projects/{id}/workspace-threads", f.putWorkspaceThreads)
}

func workspaceThreadsView(p *project) map[string]any {
	return map[string]any{
		"project_id": p.ID,
		"slug":       p.Slug,
		"updated_at": p.workspaceThreads.updatedAt,
		"threads":    p.workspaceThreads.threads,
	}
}

func (f *Fake) listWorkspaceThreads(w http.ResponseWriter, r *http.Request) *apiError {
	out := []map[string]any{}
	for _, p := range f.userProjects(userFrom(r)) {
		if p.workspaceThreads != nil {
			out = append(out, workspaceThreadsView(p))
		}
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]any{"projects": out})
	return nil
}

func (f *Fake) putWorkspaceThreads(w http.ResponseWriter, r *http.Request) *apiError {
	p, e := f.project(userFrom(r), r.PathValue("id"))
	if e != nil {
		return e
	}
	if p.State != "running" {
		return errf("conflict", "the machine is not running")
	}
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, workspaceThreadsMaxBody))
	if err != nil {
		var tooBig *http.MaxBytesError
		if errors.As(err, &tooBig) {
			return invalid("thread index exceeds 64 KB")
		}
		return invalid("could not read thread index body")
	}
	var body struct {
		Threads *[]json.RawMessage `json:"threads"`
	}
	if err := json.Unmarshal(raw, &body); err != nil {
		return invalid("malformed thread index body")
	}
	if body.Threads == nil {
		return invalid("threads is required")
	}
	entries := *body.Threads
	if len(entries) > workspaceThreadsMaxEntries {
		entries = entries[:workspaceThreadsMaxEntries]
	}
	threads, err := json.Marshal(entries)
	if err != nil {
		return invalid("malformed thread index body")
	}
	// The same list again saves nothing and keeps its time.
	if p.workspaceThreads == nil || !bytes.Equal(p.workspaceThreads.threads, threads) {
		p.workspaceThreads = &fakeWorkspaceThreads{updatedAt: f.now().UTC(), threads: threads}
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, workspaceThreadsView(p))
	return nil
}
