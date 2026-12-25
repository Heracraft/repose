package events

import (
	"context"
	"time"

	"github.com/heracraft/repose/internal/api/store"
)

// WakeFailedKind is the event of a frozen machine that did not wake. Its
// memory is kept, so nothing about the project's state changes; only its
// owner can decide to go on without it (DECISIONS I-2733).
const WakeFailedKind = "wake_failed"

// WakeFailedEvery is how often one project's owner hears it: each wake
// tries again, and a webhook may wake a machine many times an hour.
const WakeFailedEvery = 6 * time.Hour

// WakeFailedMessage is the sentence the owner reads.
func WakeFailedMessage(slug string) string {
	return slug + " is frozen and did not wake. repose keeps its saved memory, and each wake tries again. `repose restart " + slug + "` starts it without that memory."
}

func (i *Ingest) wakeFailed(ctx context.Context, p *store.Project) error {
	var recent bool
	if err := i.pool.QueryRow(ctx, "select exists (select 1 from events where project_id = $1 and kind = $2 and ts > $3)",
		p.ID, WakeFailedKind, i.now().Add(-WakeFailedEvery)).Scan(&recent); err != nil || recent {
		return err
	}
	return i.Platform(ctx, p.ID, WakeFailedKind, WakeFailedMessage(p.Slug))
}
