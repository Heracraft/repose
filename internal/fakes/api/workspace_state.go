package api

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

// The account's synced Workspace UI state (DECISIONS I-2349) on the fake
// api: one revisioned JSON document per account, saved with optimistic
// concurrency on base_revision, as the api does. The fake keeps the state
// as it was sent; the api's bounds on groups and maps are not applied.

const workspaceStateMaxBody = 128 << 10

type fakeWorkspaceState struct {
	revision  int64
	updatedAt time.Time
	state     json.RawMessage
}

func (f *Fake) registerWorkspaceState() {
	f.handle("GET /v1/me/workspace-state", f.getWorkspaceState)
	f.handle("PUT /v1/me/workspace-state", f.putWorkspaceState)
}

func workspaceStateView(u *userRec) map[string]any {
	if u.workspaceState == nil {
		return map[string]any{"user_id": u.ID, "revision": int64(0), "updated_at": nil, "state": nil}
	}
	ws := u.workspaceState
	return map[string]any{"user_id": u.ID, "revision": ws.revision, "updated_at": ws.updatedAt, "state": ws.state}
}

func workspaceStateETag(u *userRec) string {
	var rev int64
	if u.workspaceState != nil {
		rev = u.workspaceState.revision
	}
	return fmt.Sprintf(`"ws-rev-%d"`, rev)
}

func (f *Fake) getWorkspaceState(w http.ResponseWriter, r *http.Request) *apiError {
	u := userFrom(r)
	etag := workspaceStateETag(u)
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("ETag", etag)
	for _, part := range strings.Split(r.Header.Get("If-None-Match"), ",") {
		if c := strings.TrimSpace(part); c != "" && (c == "*" || c == etag || c == "W/"+etag) {
			w.WriteHeader(http.StatusNotModified)
			return nil
		}
	}
	writeJSON(w, http.StatusOK, workspaceStateView(u))
	return nil
}

func (f *Fake) putWorkspaceState(w http.ResponseWriter, r *http.Request) *apiError {
	u := userFrom(r)
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, workspaceStateMaxBody))
	if err != nil {
		var tooBig *http.MaxBytesError
		if errors.As(err, &tooBig) {
			return invalid("workspace state exceeds 128 KB")
		}
		return invalid("could not read workspace state body")
	}
	var body struct {
		BaseRevision *int64          `json:"base_revision"`
		State        json.RawMessage `json:"state"`
	}
	if err := json.Unmarshal(raw, &body); err != nil {
		return invalid("malformed workspace state body")
	}
	if body.BaseRevision == nil || *body.BaseRevision < 0 {
		return invalid("base_revision must be a non-negative integer")
	}
	var obj map[string]any
	if len(body.State) == 0 || json.Unmarshal(body.State, &obj) != nil || obj == nil {
		return invalid("state is required")
	}
	var cur int64
	if u.workspaceState != nil {
		cur = u.workspaceState.revision
	}
	if *body.BaseRevision != cur {
		return errf("conflict", "workspace state changed on another device").withDetail(workspaceStateView(u))
	}
	var state bytes.Buffer
	if err := json.Compact(&state, body.State); err != nil {
		return invalid("malformed workspace state body")
	}
	// The same state again saves nothing and keeps the revision.
	if u.workspaceState == nil || !bytes.Equal(u.workspaceState.state, state.Bytes()) {
		u.workspaceState = &fakeWorkspaceState{revision: cur + 1, updatedAt: f.now().UTC(), state: state.Bytes()}
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("ETag", workspaceStateETag(u))
	writeJSON(w, http.StatusOK, workspaceStateView(u))
	return nil
}
