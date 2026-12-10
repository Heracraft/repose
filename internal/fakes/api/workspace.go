package api

import (
	"crypto/rand"
	"encoding/base64"
	"net/http"
	"strings"
	"time"

	"github.com/heracraft/repose/internal/previewtoken"
)

// Hosted Workspace and Option A1 app preview routes (DECISIONS I-2083,
// I-2087). The fake mints stream tickets with the real cookie attributes so
// dashboard tests can exercise the flow; it serves no guest workspace daemon
// or preview signing key, so proxy, stream and preview mint routes answer the
// documented 503 codes once ownership and running state pass.

// FakeWorkspaceTicketTTL matches the real api's 2-minute stream ticket TTL.
const FakeWorkspaceTicketTTL = 2 * time.Minute

func (f *Fake) proxyWorkspace(w http.ResponseWriter, r *http.Request) *apiError {
	p, e := f.project(userFrom(r), r.PathValue("id"))
	if e != nil {
		return e
	}
	if p.State != "running" || p.Resting != nil {
		writeFakeMachineNotRunning(w, p)
		return nil
	}
	writeFakeWorkspaceUnavailable(w, p)
	return nil
}

func fakeWorkspaceProjectStreamCookie(projectID string) string {
	return "repose_ws_stream_" + strings.ReplaceAll(projectID, "-", "")
}

func fakeWorkspaceStreamCookieName(r *http.Request) (string, *apiError) {
	if rawPID := strings.TrimSpace(r.URL.Query().Get("project_id")); rawPID != "" {
		clean := strings.ReplaceAll(rawPID, "-", "")
		if len(clean) != 32 {
			return "", invalid("project_id is not a valid id")
		}
		for _, ch := range clean {
			if (ch < '0' || ch > '9') && (ch < 'a' || ch > 'f') && (ch < 'A' || ch > 'F') {
				return "", invalid("project_id is not a valid id")
			}
		}
		return "repose_ws_stream_" + strings.ToLower(clean), nil
	}
	return "repose_ws_stream", nil
}

func (f *Fake) mintWorkspaceStreamTicket(w http.ResponseWriter, r *http.Request) *apiError {
	p, e := f.project(userFrom(r), r.PathValue("id"))
	if e != nil {
		return e
	}
	if p.State != "running" || p.Resting != nil {
		writeFakeMachineNotRunning(w, p)
		return nil
	}
	var b [32]byte
	if _, err := rand.Read(b[:]); err != nil {
		return errf("internal", "%v", err)
	}
	val := base64.RawURLEncoding.EncodeToString(b[:])
	expires := f.now().Add(FakeWorkspaceTicketTTL).UTC()
	http.SetCookie(w, &http.Cookie{
		Name:     "repose_ws_stream",
		Value:    val,
		Path:     "/v1/workspace/stream",
		MaxAge:   int(FakeWorkspaceTicketTTL.Seconds()),
		HttpOnly: true,
		Secure:   true,
		SameSite: http.SameSiteStrictMode,
	})
	http.SetCookie(w, &http.Cookie{
		Name:     fakeWorkspaceProjectStreamCookie(p.ID),
		Value:    val,
		Path:     "/v1/workspace/stream",
		MaxAge:   int(FakeWorkspaceTicketTTL.Seconds()),
		HttpOnly: true,
		Secure:   true,
		SameSite: http.SameSiteStrictMode,
	})
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":          true,
		"events_path": "/v1/workspace/stream/events",
		"pty_path":    "/v1/workspace/stream/pty",
		"expires_at":  expires.Format(time.RFC3339),
	})
	return nil
}

func (f *Fake) workspaceStreamEvents(w http.ResponseWriter, r *http.Request) *apiError {
	name, e := fakeWorkspaceStreamCookieName(r)
	if e != nil {
		return e
	}
	if c, err := r.Cookie(name); err != nil || c.Value == "" {
		return errf("workspace_expired", "mint a workspace stream ticket first")
	}
	writeFakeWorkspaceUnavailable(w, nil)
	return nil
}

func (f *Fake) workspaceStreamPTY(w http.ResponseWriter, r *http.Request) *apiError {
	if !strings.EqualFold(r.Header.Get("Upgrade"), "websocket") {
		return invalid("this route takes a websocket upgrade")
	}
	name, e := fakeWorkspaceStreamCookieName(r)
	if e != nil {
		return e
	}
	if c, err := r.Cookie(name); err != nil || c.Value == "" {
		return errf("workspace_expired", "mint a workspace stream ticket first")
	}
	writeFakeWorkspaceUnavailable(w, nil)
	return nil
}

func (f *Fake) mintPreview(w http.ResponseWriter, r *http.Request) *apiError {
	var body struct {
		Port int `json:"port"`
	}
	if e := decodeBody(r, &body, false); e != nil {
		return e
	}
	p, e := f.project(userFrom(r), r.PathValue("id"))
	if e != nil {
		return e
	}
	if p.State != "running" || p.Resting != nil {
		writeFakeMachineNotRunning(w, p)
		return nil
	}
	if !previewtoken.IsPortAllowed(body.Port) {
		return invalid("port must be between 1024 and 65535 and not reserved by the platform")
	}
	return errf("preview_unconfigured", "app previews are not configured on this api")
}

func writeFakeMachineNotRunning(w http.ResponseWriter, p *project) {
	var tier any
	if p.Resting != nil && p.Resting.Tier != "" {
		tier = p.Resting.Tier
	}
	writeJSON(w, http.StatusConflict, map[string]any{
		"error":        p.Slug + " is not running",
		"code":         "machine_not_running",
		"state":        p.State,
		"resting_tier": tier,
	})
}

func writeFakeWorkspaceUnavailable(w http.ResponseWriter, p *project) {
	var pending any
	if p != nil && p.PendingBaseVersion != nil && *p.PendingBaseVersion != "" {
		pending = *p.PendingBaseVersion
	}
	writeJSON(w, http.StatusServiceUnavailable, map[string]any{
		"error":                "workspace relay is not configured",
		"code":                 "workspace_unavailable",
		"pending_base_version": pending,
	})
}
