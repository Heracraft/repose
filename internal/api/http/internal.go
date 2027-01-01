package httpapi

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/heracraft/repose/internal/api/hostmgr"
	"github.com/heracraft/repose/internal/api/resting"
	"github.com/heracraft/repose/internal/api/store"
	"github.com/heracraft/repose/internal/ca/sshca"
	"github.com/heracraft/repose/internal/db"
	"github.com/heracraft/repose/internal/obs"
)

// internalRoute resolves <slug>.<handle> for the gateway, or a project
// id for a webhook delivery, which knows the project the URL names and
// no login at all (DECISIONS I-1110).
func (s *Server) internalRoute(w http.ResponseWriter, r *http.Request) error {
	var p *store.Project
	if pidParam := r.URL.Query().Get("project_id"); pidParam != "" {
		pid, err := uuid.Parse(pidParam)
		if err != nil {
			return errf("invalid", "project_id is not valid")
		}
		if p, err = store.GetProject(r.Context(), s.d.Pool, pid); err != nil {
			return err
		}
		if p.DestroyedAt != nil {
			return db.ErrNotFound
		}
		// The login the guest's host certificate is issued for
		// (<slug>.<handle>, I-42). A delivery has no login of its own
		// and still has to check the host key against that principal.
		u, err := store.GetUser(r.Context(), s.d.Pool, p.UserID)
		if err != nil {
			return err
		}
		out, err := s.routeAnswer(r.Context(), p)
		if err != nil {
			return err
		}
		out["login"] = p.Slug + "." + u.Handle
		writeJSON(w, http.StatusOK, out)
		return nil
	}
	login := r.URL.Query().Get("login")
	i := strings.LastIndexByte(login, '.')
	if i <= 0 || i == len(login)-1 {
		return errf("invalid", "login must be <project>.<user>")
	}
	slug, handle := login[:i], login[i+1:]
	p, err := store.GetProjectByLogin(r.Context(), s.d.Pool, slug, handle)
	if err != nil {
		return err
	}
	out, err := s.routeAnswer(r.Context(), p)
	if err != nil {
		return err
	}
	out["login"] = login
	// resting (DECISIONS I-818) tells the gateway to ask for a wake
	// before it dials. The state stays `running`, so nothing in the
	// gateway refuses on this flag: its route cache holds an answer for
	// five seconds, which makes the flag stale in both directions, and
	// the wake is idempotent precisely so that does not matter.
	writeJSON(w, http.StatusOK, out)
	return nil
}

// routeAnswer is the body both forms of GET /internal/route return.
// `host_owner_id` is the account that owns the project's host, null for
// a host repose runs, and `user_id` the project's owner (DECISIONS
// I-1368): the gateway routes a connection to an owned host only for its
// owner, checked against the certificate on a login and against these
// two ids on a webhook delivery.
func (s *Server) routeAnswer(ctx context.Context, p *store.Project) (map[string]any, error) {
	out := map[string]any{"project_id": p.ID, "guest_ip": nil, "state": p.State, "principals": []string{p.ID.String()},
		"host_unreachable": p.HostUnreachable, "resting": p.State == "running" && p.RestingSince != nil,
		"host_owner_id": nil, "user_id": p.UserID}
	if p.GuestIP != nil {
		out["guest_ip"] = p.GuestIP.String()
	}
	if p.HostID != nil {
		h, err := store.GetHost(ctx, s.d.Pool, *p.HostID)
		if err != nil && !errors.Is(err, db.ErrNotFound) {
			return nil, err
		}
		if err == nil && h.OwnerAccountID != nil {
			out["host_owner_id"] = *h.OwnerAccountID
		}
	}
	return out, nil
}

// internalWake resumes a machine that rests and answers when it is awake
// (DECISIONS I-818). The gateway holds its dial on this call, so it
// answers within resting.WakeTimeout either way; it is idempotent, and a
// machine that was already awake is answered `was_resting: false`.
//
// Not an op: the op that needs the machine awake is itself the project's
// one open op (internal/api/resting).
func (s *Server) internalWake(w http.ResponseWriter, r *http.Request) error {
	var body struct {
		ProjectID string `json:"project_id"`
		// Reason is a lower_snake word for the host's log line; the
		// gateway sends `connect`.
		Reason string `json:"reason"`
	}
	if err := decode(r, &body); err != nil {
		return err
	}
	pid, err := uuid.Parse(body.ProjectID)
	if err != nil {
		return errf("invalid", "project_id is not valid")
	}
	if s.d.Resting == nil {
		return errf("internal", "waking is not configured on this api")
	}
	p, err := store.GetProject(r.Context(), s.d.Pool, pid)
	if err != nil {
		return err
	}
	if p.DestroyedAt != nil {
		return db.ErrNotFound
	}
	reason := resting.ReasonConnect
	if body.Reason != "" && lowerSnake(body.Reason) {
		reason = body.Reason
	}
	res, err := s.d.Resting.Wake(r.Context(), pid, reason)
	if rerr := thawRefused(err); rerr != nil {
		// Frozen, and the plan's memory is in use (I-1934): the gateway
		// shows the sentence as it shows a start's.
		return rerr
	}
	if isHostBusy(err) {
		return withDetail(errf("host_busy", "%s could not thaw: its host has too little free memory. Try again shortly; on your own server, freeze or stop another machine first", p.Slug),
			map[string]any{"reason": "host_busy", "retry_after_s": hostBusyRetryAfterS})
	}
	if err != nil {
		// The machine is paused or frozen and did not wake: a failure, and the one
		// thing about a pause the user is told (the brief's S6). The
		// metric is raised inside resting.Wake, where every caller of it
		// passes -- this route is one of four (I-822).
		obs.Logger(r.Context(), s.d.Log).Warn("wake failed", "event", "guest_wake_fail", "project_id", pid.String(), "reason", reason, "err", err.Error())
		return errf("internal", "%s did not wake", p.Slug)
	}
	if wf := res.GetWaitsFor(); wf != "" {
		return withDetail(errf("conflict", "%s", waitsSentence(r.Context(), s, p, wf)), map[string]any{"reason": "waits_for_" + wf})
	}
	writeJSON(w, http.StatusOK, map[string]any{"was_resting": res.GetWasResting(), "wake_ms": res.GetWakeMs()})
	return nil
}

// waitsSentence is what a user reads for a wake held because the
// machine's Mac cannot read its save now (DECISIONS I-1712).
func waitsSentence(ctx context.Context, s *Server, p *store.Project, waits string) string {
	where := "its Mac"
	if p.HostID != nil {
		var name string
		if err := s.d.Pool.QueryRow(ctx, "select name from hosts where id = $1 and owner_account_id is not null", *p.HostID).Scan(&name); err == nil && name != "" {
			where = name
		}
	}
	if waits == "login" {
		return p.Slug + " is frozen and wakes once you log in to " + where + "; its memory is kept"
	}
	return p.Slug + " is frozen and wakes once you unlock " + where + "; its memory is kept"
}

// lowerSnake accepts the reason words a client may send: up to 32
// lower-case letters and underscores, so nothing from a request reaches a
// log line in any other shape.
func lowerSnake(s string) bool {
	if s == "" || len(s) > 32 {
		return false
	}
	for _, c := range s {
		if (c < 'a' || c > 'z') && c != '_' {
			return false
		}
	}
	return true
}

func (s *Server) internalRevoked(w http.ResponseWriter, r *http.Request) error {
	since := sinceParam(r)
	serials, err := s.d.CA.RevokedSince(r.Context(), since)
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, serials)
	return nil
}

func (s *Server) internalCA(w http.ResponseWriter, r *http.Request) error {
	writeJSON(w, http.StatusOK, map[string]any{"user_ca_pub": s.d.CA.UserCAPub(), "host_ca_pub": s.d.CA.HostCAPub()})
	return nil
}

func (s *Server) internalSessions(w http.ResponseWriter, r *http.Request) error {
	var body struct {
		ProjectID  string `json:"project_id"`
		Event      string `json:"event"`
		CertSerial int64  `json:"cert_serial"`
		// SessionID is the gateway's id for the relay (I-176); absent
		// from a gateway older than that, accepted for one release.
		SessionID string `json:"session_id"`
	}
	if err := decode(r, &body); err != nil {
		return err
	}
	pid, err := uuid.Parse(body.ProjectID)
	if err != nil {
		return errf("invalid", "project_id is not valid")
	}
	if !validSessionID(body.SessionID) {
		return errf("invalid", "session_id must be up to 64 letters, digits or dashes")
	}
	if body.Event != "opened" && body.Event != "closed" {
		return errf("invalid", "event must be opened or closed")
	}
	opened := body.Event == "opened"
	closed := !opened
	if err := s.sessions.update(r.Context(), pid, body.CertSerial, body.SessionID, opened); err != nil {
		return err
	}
	ev := "session_open"
	if closed {
		ev = "session_close"
	}
	obs.Logger(r.Context(), s.d.Log).Info("gateway session", "event", ev, "project_id", pid.String(), "cert_serial", body.CertSerial)
	writeJSON(w, http.StatusOK, map[string]any{"open": s.sessions.Count(r.Context(), pid)})
	return nil
}

// internalHosts is the edge's WireGuard peer list. With `wait` the answer
// also names a version, and an ask whose `since` is that version is held
// until the list changes or wait passes, so the edge knows a host at once
// (DECISIONS I-2734). Without it, as an older edge asks, it is the bare
// list.
func (s *Server) internalHosts(w http.ResponseWriter, r *http.Request) error {
	v := r.URL.Query().Get("wait")
	if v == "" {
		rows, _, err := s.edgePeers(r.Context(), s.d.Pool)
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, rows)
		return nil
	}
	wait, err := time.ParseDuration(v)
	if err != nil || wait < 0 {
		return errf("invalid", "wait is not a duration")
	}
	rows, version, err := s.waitEdgePeers(r.Context(), r.URL.Query().Get("since"), min(wait, edgePeersWaitMax))
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, map[string]any{"version": version, "hosts": rows})
	return nil
}

// edgePeersWaitMax caps how long one ask is held. A change nobody
// announced (a join token that ran out) is found when it ends.
// edgePeersWaitersMax caps concurrent held asks so a burst of edge
// requests cannot exhaust the Postgres pool (MaxConns = 16).
const (
	edgePeersWaitMax    = 25 * time.Second
	edgePeersWaitersMax = 4
)

// waitEdgePeers reads the list, and while it is the one since names, waits
// for hostmgr.NotifyPeers. It listens before it reads, so a change between
// the two is not missed. The connection is closed at the end, because one
// given back would go on listening or carry buffered notifications.
func (s *Server) waitEdgePeers(ctx context.Context, since string, wait time.Duration) ([]map[string]any, string, error) {
	if since == "" || wait == 0 || s.draining.Load() {
		return s.edgePeers(ctx, s.d.Pool)
	}
	if s.peerWaiters.Add(1) > edgePeersWaitersMax {
		s.peerWaiters.Add(-1)
		return s.edgePeers(ctx, s.d.Pool)
	}
	defer s.peerWaiters.Add(-1)
	end := time.Now().Add(wait)
	conn, err := s.d.Pool.Acquire(ctx)
	if err != nil {
		return nil, "", err
	}
	defer func() {
		cctx, ccancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer ccancel()
		_ = conn.Conn().Close(cctx) // it only listened
		conn.Release()
	}()
	if _, err := conn.Exec(ctx, "listen "+hostmgr.PeersChannel); err != nil {
		return nil, "", err
	}
	drain := s.drainSignal()
	for {
		rows, version, err := s.edgePeers(ctx, conn)
		if err != nil || version != since || s.draining.Load() || !time.Now().Before(end) {
			return rows, version, err
		}
		wctx, cancel := context.WithDeadline(ctx, end)
		stopDrain := make(chan struct{})
		if drain != nil {
			go func() {
				select {
				case <-drain:
					cancel()
				case <-wctx.Done():
				}
				close(stopDrain)
			}()
		} else {
			close(stopDrain)
		}
		_, err = conn.Conn().WaitForNotification(wctx)
		cancel()
		<-stopDrain
		if err != nil {
			if s.draining.Load() && ctx.Err() == nil {
				return rows, version, nil
			}
			if ctx.Err() == nil && errors.Is(err, context.DeadlineExceeded) {
				// Re-read once at the deadline so an unannounced change
				// (an expired join token) leaves at 25 s instead of 50.
				return s.edgePeers(ctx, conn)
			}
			return nil, "", err
		}
	}
}

// retiredPeerGrace is how long the edge keeps a removed host's
// tunnel: two heartbeats and a slow line. The held ask reads the list again
// at its deadline, so the peer goes at most edgePeersWaitMax later.
const retiredPeerGrace = time.Minute

// edgePeers is the list and its version, which moves with what the edge
// acts on and not with a host's heartbeats.
func (s *Server) edgePeers(ctx context.Context, q store.Querier) ([]map[string]any, string, error) {
	hosts, err := store.ListHosts(ctx, q)
	if err != nil {
		return nil, "", err
	}
	out := []map[string]any{}
	sum := sha256.New()
	now := time.Now()
	for _, h := range hosts {
		// A host with a public key is a peer, registered or not: a host
		// the user owns gets its key at `host add` (hostmgr.PrepareHub,
		// DECISIONS I-1380) and registers over the tunnel the edge builds
		// from this list. A row with no key has nothing to peer, and one
		// that never registered before its token expired is not kept on
		// the hub for a registration that can no longer happen: the
		// bootstrap key in a lost install bundle dies with its token.
		if h.WGPubkey == nil {
			continue
		}
		if h.RegisteredAt == nil && (h.JoinTokenHash == nil || (h.JoinTokenExpiresAt != nil && now.After(*h.JoinTokenExpiresAt))) {
			continue
		}
		// A host hears that it was removed in the refusal of its next
		// heartbeat, so the edge keeps its tunnel until that has had time
		// to cross. The api refuses the host from the moment it is
		// retired; only the tunnel stays.
		state := h.State
		if state == "retired" && h.RegisteredAt != nil && now.Sub(h.UpdatedAt) < retiredPeerGrace {
			state = "draining"
		}
		row := map[string]any{"host_id": h.ID, "name": h.Name, "wg_pubkey": *h.WGPubkey, "state": state}
		if h.WGIP != nil {
			row["wg_ip"] = h.WGIP.String()
		}
		if h.GuestCIDR != nil {
			row["guest_cidr"] = h.GuestCIDR.String()
		}
		out = append(out, row)
		_, _ = fmt.Fprintln(sum, h.ID, *h.WGPubkey, row["wg_ip"], row["guest_cidr"], state == "retired") // a hash never fails
	}
	return out, hex.EncodeToString(sum.Sum(nil)[:8]), nil
}

func (s *Server) internalGatewayCerts(w http.ResponseWriter, r *http.Request) error {
	var body struct {
		PublicKey string `json:"public_key"`
		ProjectID string `json:"project_id"`
	}
	if err := decode(r, &body); err != nil {
		return err
	}
	pub, err := sshca.ParsePublicKey(body.PublicKey)
	if err != nil {
		return errf("invalid", "public_key is not an OpenSSH public key")
	}
	pid, err := uuid.Parse(body.ProjectID)
	if err != nil {
		return errf("invalid", "project_id is not valid")
	}
	p, err := store.GetProject(r.Context(), s.d.Pool, pid)
	if err != nil {
		return err
	}
	if p.DestroyedAt != nil {
		return db.ErrNotFound
	}
	issued, err := s.d.CA.IssueGatewayCert(r.Context(), pub, p)
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, map[string]any{"certificate": issued.Certificate, "expires_at": issued.ExpiresAt})
	return nil
}

func (s *Server) internalEvents(w http.ResponseWriter, r *http.Request) error {
	var body struct {
		SourceIP string `json:"source_ip"`
		Agent    string `json:"agent"`
		Kind     string `json:"kind"`
		Summary  string `json:"summary"`
		Window   string `json:"window"`
	}
	if err := decode(r, &body); err != nil {
		return err
	}
	id, err := s.d.Events.FromEdge(r.Context(), body.SourceIP, body.Agent, body.Kind, body.Summary)
	if err != nil {
		if errors.Is(err, db.ErrNotFound) {
			return errf("not_found", "no project at that address")
		}
		return errf("invalid", "%v", err)
	}
	writeJSON(w, http.StatusAccepted, map[string]any{"event_id": id, "ts": time.Now().UTC()})
	return nil
}

// validSessionID accepts the gateway's relay ids (hex today) and the empty
// id of an older gateway; anything else is not an id.
func validSessionID(id string) bool {
	if len(id) > 64 {
		return false
	}
	for _, c := range id {
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9', c == '-':
		default:
			return false
		}
	}
	return true
}
