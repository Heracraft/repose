package store

import (
	"context"
	"time"

	"github.com/google/uuid"
)

// WorkspaceTicket is a workspace_stream_tickets row (0082, DECISIONS I-2083).
// Hash is sha256(ticket); the raw ticket lives only in the HttpOnly cookie
// set by POST /v1/projects/{id}/workspace/stream-ticket.
type WorkspaceTicket struct {
	ID        uuid.UUID `db:"id"`
	Hash      []byte    `db:"hash"`
	ProjectID uuid.UUID `db:"project_id"`
	UserID    uuid.UUID `db:"user_id"`
	CreatedAt time.Time `db:"created_at"`
	ExpiresAt time.Time `db:"expires_at"`
}

const workspaceTicketCols = "id, hash, project_id, user_id, created_at, expires_at"

// InsertWorkspaceTicket stores a minted workspace stream ticket hash and
// returns the row's id, which is the only identifier about a ticket that may
// be logged.
func InsertWorkspaceTicket(ctx context.Context, q Querier, hash []byte, projectID, userID uuid.UUID, expires time.Time) (uuid.UUID, error) {
	id := NewID()
	_, err := q.Exec(ctx, "insert into workspace_stream_tickets (id, hash, project_id, user_id, expires_at) values ($1, $2, $3, $4, $5)",
		id, hash, projectID, userID, expires)
	return id, err
}

// GetWorkspaceTicket returns a live workspace stream ticket by its sha256 hash,
// or db.ErrNotFound when missing or expired.
func GetWorkspaceTicket(ctx context.Context, q Querier, hash []byte) (*WorkspaceTicket, error) {
	return one[WorkspaceTicket](ctx, q, "select "+workspaceTicketCols+" from workspace_stream_tickets where hash = $1 and expires_at > now()", hash)
}

// DeleteExpiredWorkspaceTickets drops expired rows. Every mint calls it so
// rows never accumulate unboundedly.
func DeleteExpiredWorkspaceTickets(ctx context.Context, q Querier) error {
	_, err := q.Exec(ctx, "delete from workspace_stream_tickets where expires_at <= now()")
	return err
}

// ProjectRestingTier reports a resting project's tier ("paused" or "frozen")
// from projects.resting_tier and projects.resting_tier_at (0073, DECISIONS
// I-1934). Returns "" when p is not resting.
func ProjectRestingTier(ctx context.Context, q Querier, p *Project) (string, error) {
	if p == nil || p.RestingSince == nil {
		return "", nil
	}
	var tier *string
	var tierAt *time.Time
	err := q.QueryRow(ctx, "select resting_tier, resting_tier_at from projects where id = $1", p.ID).Scan(&tier, &tierAt)
	if err != nil {
		return "", err
	}
	if tier != nil && *tier == "frozen" && tierAt != nil && !tierAt.Before(*p.RestingSince) {
		return "frozen", nil
	}
	return "paused", nil
}

// UserWorkspaceState is a user_workspace_state row (0085, DECISIONS I-2349):
// per-account synced Workspace UI organization and preferences.
type UserWorkspaceState struct {
	UserID    uuid.UUID `db:"user_id"`
	Revision  int64     `db:"revision"`
	State     []byte    `db:"state"`
	UpdatedAt time.Time `db:"updated_at"`
}

const userWorkspaceStateCols = "user_id, revision, state, updated_at"

// GetUserWorkspaceState returns the user's synced Workspace state row, or
// db.ErrNotFound when the user has not saved any state yet.
func GetUserWorkspaceState(ctx context.Context, q Querier, userID uuid.UUID) (*UserWorkspaceState, error) {
	return one[UserWorkspaceState](ctx, q, "select "+userWorkspaceStateCols+" from user_workspace_state where user_id = $1", userID)
}

// SaveUserWorkspaceState inserts or updates the user's Workspace state row at
// the given revision and returns the stored row. Callers hold a row lock on
// users(id) and verify optimistic concurrency before calling.
func SaveUserWorkspaceState(ctx context.Context, q Querier, userID uuid.UUID, revision int64, stateJSON []byte) (*UserWorkspaceState, error) {
	return one[UserWorkspaceState](ctx, q, `
		insert into user_workspace_state (user_id, revision, state, updated_at)
		values ($1, $2, $3::jsonb, now())
		on conflict (user_id) do update
		  set revision = excluded.revision,
		      state = excluded.state,
		      updated_at = now()
		returning `+userWorkspaceStateCols, userID, revision, stateJSON)
}

// ProjectWorkspaceThreads is a project_workspace_threads row (0092, DECISIONS
// I-2609): the thread index a Workspace client saved from a live thread list,
// read back to draw a resting machine's threads on another device.
type ProjectWorkspaceThreads struct {
	ProjectID uuid.UUID `db:"project_id"`
	Slug      string    `db:"slug"`
	Threads   []byte    `db:"threads"`
	UpdatedAt time.Time `db:"updated_at"`
}

// ListUserWorkspaceThreads returns the saved thread index of each live project
// the user owns. A project nobody saved an index for has no row.
func ListUserWorkspaceThreads(ctx context.Context, q Querier, userID uuid.UUID) ([]ProjectWorkspaceThreads, error) {
	return many[ProjectWorkspaceThreads](ctx, q, `
		select t.project_id, p.slug, t.threads, t.updated_at
		from project_workspace_threads t
		join projects p on p.id = t.project_id
		where p.user_id = $1 and p.destroyed_at is null
		order by p.created_at`, userID)
}

// SaveProjectWorkspaceThreads replaces a live project's thread index and
// reports whether the stored list changed. An identical list keeps its
// updated_at, so a client comparing times does not take a repeat save for
// news. The share lock on the project row orders the save against a destroy:
// either the destroy waits and then deletes this row, or the project is
// already destroyed and nothing is written.
func SaveProjectWorkspaceThreads(ctx context.Context, q Querier, projectID uuid.UUID, threadsJSON []byte) (bool, error) {
	tag, err := q.Exec(ctx, `
		insert into project_workspace_threads (project_id, threads, updated_at)
		select p.id, $2::jsonb, now() from projects p
		where p.id = $1 and p.destroyed_at is null
		for share of p
		on conflict (project_id) do update
		  set threads = excluded.threads, updated_at = now()
		  where project_workspace_threads.threads is distinct from excluded.threads`,
		projectID, threadsJSON)
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() > 0, nil
}

// GetProjectWorkspaceThreads returns a project's saved thread index row.
func GetProjectWorkspaceThreads(ctx context.Context, q Querier, projectID uuid.UUID) (*ProjectWorkspaceThreads, error) {
	return one[ProjectWorkspaceThreads](ctx, q, `
		select t.project_id, p.slug, t.threads, t.updated_at
		from project_workspace_threads t
		join projects p on p.id = t.project_id
		where t.project_id = $1`, projectID)
}
