// Package localedge manages control-plane synchronization for owned-host direct
// LAN/VPN SSH listeners (DECISIONS I-3041): signing per-host <host-id>.host.repose
// host certificates, pushing account-scoped revocation lists over the hostd gRPC
// stream on Hello and on PostgreSQL cert_revoked notifications, and recording
// host-reported local SSH sessions in gateway_sessions after verifying project
// placement on the reporting host (DECISIONS I-1368).
package localedge

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"io"
	"log/slog"
	"regexp"
	"slices"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/heracraft/repose/internal/api/ca"
	"github.com/heracraft/repose/internal/api/hostmgr"
	"github.com/heracraft/repose/internal/ca/sshca"
	"github.com/heracraft/repose/internal/db"
	hostdv1 "github.com/heracraft/repose/internal/gen/hostd/v1"
	"github.com/heracraft/repose/internal/obs"
)

// Feature is the Hello.features tag advertised by hostd when local SSH edge is enabled.
const Feature = "local_edge"

// RevokeChannel is the PostgreSQL LISTEN/NOTIFY channel fired on cert revocation.
const RevokeChannel = "cert_revoked"

// SafetySyncInterval is the low-frequency fallback sweep for re-checking
// revocations, suspensions, and 15-day host-cert renewals. Normal revocation
// and host-removal updates arrive immediately via PostgreSQL LISTEN/NOTIFY
// (RevokeChannel), and a reconnect of that listener triggers an immediate sync.
const SafetySyncInterval = 10 * time.Minute

// Sender sends commands down a host's gRPC stream.
type Sender interface {
	Send(ctx context.Context, hostID uuid.UUID, cmd *hostdv1.Command) error
	Connected(hostID uuid.UUID) bool
}

type hostPubRecord struct {
	ownerID     uuid.UUID
	sshPub      string
	lastDigest  [32]byte
	hasPushed   bool
	certRenewAt time.Time
}

// certRenewWindow re-signs a 30-day owned-host certificate halfway through its
// lifetime so long-lived streams never approach certificate expiry.
const certRenewWindow = 15 * 24 * time.Hour

// Service pushes local-edge config and revocations to connected owned hosts and
// records host-reported local SSH sessions.
type Service struct {
	Pool *db.Pool
	CA   *ca.CA
	Send Sender
	Log  *slog.Logger

	mu    sync.Mutex
	hosts map[uuid.UUID]hostPubRecord
}

// New constructs a localedge Service.
func New(pool *db.Pool, c *ca.CA, send Sender, log *slog.Logger) *Service {
	if log == nil {
		log = obs.NewLogger(obs.LogOptions{Component: obs.ComponentAPI, Writer: io.Discard})
	}
	return &Service{
		Pool:  pool,
		CA:    c,
		Send:  send,
		Log:   log.With("component", "api"),
		hosts: make(map[uuid.UUID]hostPubRecord),
	}
}

// OnHello handles an owned host's Hello: clears stale local session rows for
// projects on that host, signs its <host-id>.host.repose host certificate when
// it advertises Feature and a valid SSH host public key, and pushes
// SyncLocalEdge.
func (s *Service) OnHello(ctx context.Context, hostID uuid.UUID, h *hostdv1.Hello) {
	if s == nil || s.Pool == nil || s.CA == nil || s.Send == nil || h == nil {
		return
	}
	// Clear stale local:* sessions left by a previous hostd process on this host.
	if _, err := s.Pool.Exec(ctx, `delete from gateway_sessions gs using projects p
		where gs.project_id = p.id and p.host_id = $1 and gs.session_id like 'local:%'`, hostID); err != nil {
		s.Log.Warn("local_edge: failed to clear stale local sessions", "event", "local_edge_sync", "host_id", hostID.String(), "err", err.Error())
	}
	if !slices.Contains(h.GetFeatures(), Feature) {
		s.forgetHost(hostID)
		return
	}
	var ownerID *uuid.UUID
	var hostState string
	err := s.Pool.QueryRow(ctx, "select owner_account_id, state from hosts where id = $1", hostID).Scan(&ownerID, &hostState)
	if err != nil || ownerID == nil {
		// Fleet hosts never receive SyncLocalEdge.
		s.forgetHost(hostID)
		return
	}
	pubStr := h.GetLocalEdgeSshPub()
	if pubStr == "" {
		s.forgetHost(hostID)
		return
	}
	if _, err := sshca.ParsePublicKey(pubStr); err != nil {
		s.Log.Warn("local_edge: invalid host ssh public key in Hello", "event", "local_edge_sync", "host_id", hostID.String(), "err", err.Error())
		return
	}
	s.mu.Lock()
	s.hosts[hostID] = hostPubRecord{ownerID: *ownerID, sshPub: pubStr}
	s.mu.Unlock()

	if err := s.pushHost(ctx, hostID, *ownerID, pubStr, hostState, true); err != nil {
		s.Log.Warn("local_edge: SyncLocalEdge push on Hello failed", "event", "local_edge_sync", "host_id", hostID.String(), "err", err.Error())
	}
}

func (s *Service) forgetHost(hostID uuid.UUID) {
	s.mu.Lock()
	delete(s.hosts, hostID)
	s.mu.Unlock()
}

func syncDigest(enabled bool, ownerID uuid.UUID, handle, userCAPub, hostCAPub string, revoked []int64) [32]byte {
	h := sha256.New()
	if enabled {
		h.Write([]byte{1})
	} else {
		h.Write([]byte{0})
	}
	h.Write(ownerID[:])
	h.Write([]byte(handle))
	h.Write([]byte{0})
	h.Write([]byte(userCAPub))
	h.Write([]byte{0})
	h.Write([]byte(hostCAPub))
	h.Write([]byte{0})
	sorted := slices.Clone(revoked)
	slices.Sort(sorted)
	var buf [8]byte
	for _, ser := range sorted {
		binary.BigEndian.PutUint64(buf[:], uint64(ser))
		h.Write(buf[:])
	}
	var sum [32]byte
	h.Sum(sum[:0])
	return sum
}

func (s *Service) pushHost(ctx context.Context, hostID, ownerID uuid.UUID, sshPub, hostState string, force bool) error {
	var handle string
	var suspendedAt, deletedAt *time.Time
	err := s.Pool.QueryRow(ctx, "select handle, suspended_at, deleted_at from users where id = $1", ownerID).Scan(&handle, &suspendedAt, &deletedAt)
	if err != nil {
		return err
	}
	enabled := hostState != "retired" && hostState != "lost" && suspendedAt == nil && deletedAt == nil && handle != ""
	var revoked []int64
	if enabled {
		revoked, err = s.CA.RevokedForUser(ctx, ownerID)
		if err != nil {
			return err
		}
	}
	return s.pushHostWithData(ctx, hostID, ownerID, sshPub, handle, enabled, revoked, force)
}

func (s *Service) pushHostWithData(ctx context.Context, hostID, ownerID uuid.UUID, sshPub, handle string, enabled bool, revoked []int64, force bool) error {
	userCAPub := s.CA.UserCAPub()
	hostCAPub := s.CA.HostCAPub()
	digest := syncDigest(enabled, ownerID, handle, userCAPub, hostCAPub, revoked)
	now := time.Now()
	if !force {
		s.mu.Lock()
		rec, ok := s.hosts[hostID]
		unchanged := ok && rec.hasPushed && rec.lastDigest == digest && (!enabled || now.Before(rec.certRenewAt))
		s.mu.Unlock()
		if unchanged {
			return nil
		}
	}
	var hostCert string
	if enabled {
		pub, err := sshca.ParsePublicKey(sshPub)
		if err != nil {
			return err
		}
		hostCert, err = s.CA.SignOwnedHostCert(ctx, hostID, pub)
		if err != nil {
			return err
		}
	}
	cmd := &hostdv1.Command{
		CommandId: uuid.NewString(),
		Cmd: &hostdv1.Command_SyncLocalEdge{
			SyncLocalEdge: &hostdv1.SyncLocalEdge{
				Enabled:        enabled,
				UserCaPub:      userCAPub,
				HostCaPub:      hostCAPub,
				HostCert:       hostCert,
				OwnerId:        ownerID.String(),
				OwnerHandle:    handle,
				RevokedSerials: revoked,
				SyncedAt:       now.Unix(),
			},
		},
	}
	if err := s.Send.Send(ctx, hostID, cmd); err != nil {
		if errors.Is(err, hostmgr.ErrHostNotConnected) {
			s.forgetHost(hostID)
		}
		return err
	}
	s.mu.Lock()
	if rec, ok := s.hosts[hostID]; ok {
		rec.lastDigest = digest
		rec.hasPushed = true
		if enabled {
			rec.certRenewAt = now.Add(certRenewWindow)
		}
		s.hosts[hostID] = rec
	}
	s.mu.Unlock()
	return nil
}

// SyncUser pushes fresh SyncLocalEdge (including updated revocations) to every
// connected owned host belonging to userID.
func (s *Service) SyncUser(ctx context.Context, userID uuid.UUID) {
	if s == nil {
		return
	}
	s.mu.Lock()
	var targets []struct {
		hostID uuid.UUID
		rec    hostPubRecord
	}
	for hid, rec := range s.hosts {
		if rec.ownerID == userID {
			targets = append(targets, struct {
				hostID uuid.UUID
				rec    hostPubRecord
			}{hid, rec})
		}
	}
	s.mu.Unlock()
	for _, t := range targets {
		if !s.Send.Connected(t.hostID) {
			s.forgetHost(t.hostID)
			continue
		}
		var hostState string
		if err := s.Pool.QueryRow(ctx, "select state from hosts where id = $1", t.hostID).Scan(&hostState); err != nil {
			continue
		}
		if err := s.pushHost(ctx, t.hostID, t.rec.ownerID, t.rec.sshPub, hostState, false); err != nil {
			s.Log.Warn("local_edge: SyncLocalEdge push failed", "event", "local_edge_sync", "host_id", t.hostID.String(), "err", err.Error())
		}
	}
}

// SyncAllConnected reconciles every connected owned host in two batched SQL
// queries (hosts+users and active revoked serials) rather than 3*N per-host
// queries, pushing SyncLocalEdge only to hosts whose digest or cert renewal
// window changed.
func (s *Service) SyncAllConnected(ctx context.Context) {
	if s == nil {
		return
	}
	s.mu.Lock()
	var hostIDs []uuid.UUID
	recs := make(map[uuid.UUID]hostPubRecord, len(s.hosts))
	ownerSet := make(map[uuid.UUID]struct{})
	for hid, rec := range s.hosts {
		if !s.Send.Connected(hid) {
			delete(s.hosts, hid)
			continue
		}
		hostIDs = append(hostIDs, hid)
		recs[hid] = rec
		ownerSet[rec.ownerID] = struct{}{}
	}
	s.mu.Unlock()
	if len(hostIDs) == 0 {
		return
	}
	ownerIDs := make([]uuid.UUID, 0, len(ownerSet))
	for uid := range ownerSet {
		ownerIDs = append(ownerIDs, uid)
	}

	// Query 1: host states + owner handle/suspension for all connected owned hosts.
	type hostMeta struct {
		state       string
		ownerID     uuid.UUID
		handle      string
		suspendedAt *time.Time
		deletedAt   *time.Time
	}
	metas := make(map[uuid.UUID]hostMeta, len(hostIDs))
	rows, err := s.Pool.Query(ctx, `
		select h.id, h.state, u.id, u.handle, u.suspended_at, u.deleted_at
		from hosts h
		join users u on u.id = h.owner_account_id
		where h.id = any($1)`, hostIDs)
	if err != nil {
		s.Log.Warn("local_edge: batched host/user sync query failed", "event", "local_edge_sync", "err", err.Error())
		return
	}
	for rows.Next() {
		var hid uuid.UUID
		var hm hostMeta
		if err := rows.Scan(&hid, &hm.state, &hm.ownerID, &hm.handle, &hm.suspendedAt, &hm.deletedAt); err != nil {
			continue
		}
		metas[hid] = hm
	}
	rows.Close()

	// Query 2: active revoked cert serials for all represented owners.
	revByOwner := make(map[uuid.UUID][]int64, len(ownerIDs))
	rrows, err := s.Pool.Query(ctx, `
		select user_id, serial from certificates
		where user_id = any($1)
		  and kind = 'user'
		  and revoked_at is not null
		  and expires_at > now() - interval '1 hour'
		order by serial`, ownerIDs)
	if err != nil {
		s.Log.Warn("local_edge: batched revocations sync query failed", "event", "local_edge_sync", "err", err.Error())
		return
	}
	for rrows.Next() {
		var uid uuid.UUID
		var ser int64
		if err := rrows.Scan(&uid, &ser); err != nil {
			continue
		}
		revByOwner[uid] = append(revByOwner[uid], ser)
	}
	rrows.Close()

	for _, hid := range hostIDs {
		rec := recs[hid]
		hm, ok := metas[hid]
		if !ok {
			continue
		}
		enabled := hm.state != "retired" && hm.state != "lost" && hm.suspendedAt == nil && hm.deletedAt == nil && hm.handle != ""
		var rev []int64
		if enabled {
			rev = revByOwner[hm.ownerID]
		}
		if err := s.pushHostWithData(ctx, hid, hm.ownerID, rec.sshPub, hm.handle, enabled, rev, false); err != nil {
			s.Log.Warn("local_edge: batched SyncLocalEdge push failed", "event", "local_edge_sync", "host_id", hid.String(), "err", err.Error())
		}
	}
}

// Run listens on PostgreSQL cert_revoked notifications and runs a low-frequency
// batched safety sync until ctx is cancelled. Reconnecting the LISTEN session
// after a drop triggers an immediate SyncAllConnected so no event is missed.
func (s *Service) Run(ctx context.Context) {
	if s == nil || s.Pool == nil {
		return
	}
	go s.safetyLoop(ctx)
	reconnected := false
	for ctx.Err() == nil {
		if err := s.listenOnce(ctx, reconnected); err != nil && ctx.Err() == nil {
			reconnected = true
			s.Log.Warn("local_edge: cert_revoked listen disconnected", "event", "local_edge_listen", "err", err.Error())
			select {
			case <-ctx.Done():
				return
			case <-time.After(2 * time.Second):
			}
		}
	}
}

func (s *Service) safetyLoop(ctx context.Context) {
	t := time.NewTicker(SafetySyncInterval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			s.SyncAllConnected(ctx)
		}
	}
}

func (s *Service) listenOnce(ctx context.Context, syncAfterListen bool) error {
	conn, err := s.Pool.Acquire(ctx)
	if err != nil {
		return err
	}
	defer conn.Release()
	if _, err := conn.Exec(ctx, "listen "+RevokeChannel); err != nil {
		return err
	}
	if syncAfterListen {
		s.SyncAllConnected(ctx)
	}
	for {
		n, err := conn.Conn().WaitForNotification(ctx)
		if err != nil {
			return err
		}
		uid, err := uuid.Parse(n.Payload)
		if err != nil {
			continue
		}
		s.SyncUser(ctx, uid)
	}
}

var sessionIDRe = regexp.MustCompile(`^[a-fA-F0-9_-]{8,64}$`)

// OnEvent records host-reported local SSH session open/close events in
// gateway_sessions after verifying project placement on hostID (DECISIONS I-1368).
func (s *Service) OnEvent(ctx context.Context, hostID uuid.UUID, ev *hostdv1.Event) bool {
	if s == nil || ev == nil {
		return false
	}
	ls := ev.GetLocalSession()
	if ls == nil {
		return false
	}
	pid, err := uuid.Parse(ls.GetProjectId())
	if err != nil || !sessionIDRe.MatchString(ls.GetSessionId()) {
		s.Log.Warn("local_edge: malformed local_session event", "event", "local_session_drop", "host_id", hostID.String())
		return true
	}
	// Hostile-host boundary (DECISIONS I-1368): accept session reports ONLY for
	// projects actually placed on this host and whose host is owned.
	var placedHost *uuid.UUID
	var ownerID *uuid.UUID
	err = s.Pool.QueryRow(ctx, `select p.host_id, h.owner_account_id from projects p join hosts h on h.id = p.host_id where p.id = $1 and p.destroyed_at is null`, pid).Scan(&placedHost, &ownerID)
	if err != nil {
		if !errors.Is(err, pgx.ErrNoRows) {
			s.Log.Warn("local_edge: local_session lookup failed", "event", "local_session_drop", "host_id", hostID.String(), "err", err.Error())
		}
		return true
	}
	if placedHost == nil || *placedHost != hostID || ownerID == nil {
		s.Log.Warn("local_edge: refused foreign_guest local_session", "event", "foreign_guest", "host_id", hostID.String(), "project_id", pid.String())
		return true
	}
	sid := "local:" + ls.GetSessionId()
	if ls.GetOpened() {
		_, err = s.Pool.Exec(ctx, "insert into gateway_sessions (project_id, cert_serial, session_id) values ($1, $2, $3) on conflict (project_id, cert_serial, session_id) do update set opened_at = now()", pid, int64(ls.GetCertSerial()), sid)
	} else {
		_, err = s.Pool.Exec(ctx, "delete from gateway_sessions where project_id = $1 and cert_serial = $2 and session_id = $3", pid, int64(ls.GetCertSerial()), sid)
	}
	if err != nil {
		s.Log.Warn("local_edge: failed to persist local_session", "event", "local_session_err", "host_id", hostID.String(), "project_id", pid.String(), "err", err.Error())
		return false
	}
	return true
}
