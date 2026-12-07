package connectors

import (
	"context"

	"github.com/google/uuid"

	cn "github.com/heracraft/repose/internal/connectors"
)

// Op kinds the engine reports (internal/api/ops, whose package this one
// does not import).
const (
	opCreate  = "create"
	opStart   = "start"
	opStop    = "stop"
	opDestroy = "destroy"
	opRestore = "restore"
)

// OpFinished is the ops engine's hook at an op's successful end: a stop or
// a destroy ends the machine's grants (DECISIONS I-1852); a restore ends
// the old guest's; a create, start or restore issues the standing grants.
func (s *Service) OpFinished(ctx context.Context, kind string, projectID uuid.UUID) {
	var err error
	switch kind {
	case opStop:
		err = s.EndForProject(ctx, projectID, cn.EndStopped)
	case opDestroy:
		err = s.EndForProject(ctx, projectID, cn.EndDestroyed)
	case opCreate, opStart, opRestore:
		err = s.OnStart(ctx, projectID)
	}
	if err != nil {
		s.log().Warn("connector grants not updated after an op", "event", "connector_op_finished", "project_id", projectID.String(), "kind", kind, "err", err.Error())
	}
}

// OnHello re-pushes the set to every running machine on the host that has
// a connector, after hostd's reconcile (hostd keeps none of it).
func (s *Service) OnHello(ctx context.Context, hostID uuid.UUID) {
	if s.Push == nil {
		return
	}
	rows, err := s.Pool.Query(ctx, `select p.id from projects p join users u on u.id = p.user_id
		where p.host_id = $1 and p.state = 'running' and p.guest_id is not null and p.destroyed_at is null
		and (u.connectors_enabled or not $2) and exists (select 1 from connectors c where c.user_id = p.user_id)`, hostID, s.Gate.Load())
	if err != nil {
		return
	}
	var ids []uuid.UUID
	for rows.Next() {
		var id uuid.UUID
		if rows.Scan(&id) == nil {
			ids = append(ids, id)
		}
	}
	rows.Close()
	for _, id := range ids {
		s.push(ctx, id)
	}
}

// GuestAuthFailed is a guest's connector_auth_failed, which a guest could
// send for any id: it counts only for a connector of the project's account
// that the project may use.
func (s *Service) GuestAuthFailed(ctx context.Context, projectID, connectorID uuid.UUID) {
	var userID uuid.UUID
	if err := s.Pool.QueryRow(ctx, "select user_id from projects where id = $1", projectID).Scan(&userID); err != nil {
		return
	}
	ok, err := s.allowed(ctx, s.Pool, connectorID, projectID, userID)
	if err != nil || !ok {
		s.log().Warn("connector auth failure for another account's connector", "event", "connector_broken", "project_id", projectID.String(), "connector_id", connectorID.String())
		return
	}
	// A direct connector's token on this machine: its live grant here.
	var grantID *uuid.UUID
	var g uuid.UUID
	if s.Pool.QueryRow(ctx, `select g.id from connector_grants g join projects p on p.guest_id = g.guest_id
		where p.id = $1 and g.connector_id = $2 and g.ended_at is null`, projectID, connectorID).Scan(&g) == nil {
		grantID = &g
	}
	if err := s.authFailed(ctx, connectorID, grantID); err != nil {
		s.log().Warn("connector not marked broken", "event", "connector_broken", "connector_id", connectorID.String(), "err", err.Error())
	}
}
