package events

import (
	"context"
	"time"

	"github.com/heracraft/repose/internal/api/store"
)

// ConsoleBlockedKind is hostd's warning for a machine whose programs wait
// on a console nobody reads and that hostd could not release, and the
// event the owner gets for it (DECISIONS I-2714).
const ConsoleBlockedKind = "console_blocked"

// ConsoleBlockedEvery is how often one machine's owner hears it.
const ConsoleBlockedEvery = 24 * time.Hour

// ConsoleBlockedMessage is the event's sentence.
func ConsoleBlockedMessage(slug string) string {
	return slug + " hangs and takes no logins. `repose restart " + slug + "` brings it back; programs in it end"
}

func (i *Ingest) consoleBlocked(ctx context.Context, p *store.Project) error {
	var recent bool
	if err := i.pool.QueryRow(ctx, "select exists (select 1 from events where project_id = $1 and kind = $2 and ts > $3)",
		p.ID, ConsoleBlockedKind, i.now().Add(-ConsoleBlockedEvery)).Scan(&recent); err != nil {
		return err
	}
	if recent {
		return nil
	}
	return i.Platform(ctx, p.ID, ConsoleBlockedKind, ConsoleBlockedMessage(p.Slug))
}
