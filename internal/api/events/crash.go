package events

import (
	"context"

	"github.com/google/uuid"

	"github.com/heracraft/repose/internal/api/store"
)

// The GuestStateChanged reasons hostd sends with `error` for a machine
// that keeps crashing (grpc-hostd.md, DECISIONS I-2683): once when its
// quick restarts are used up, at each later try that did not last, and
// when hostd can try no more.
const (
	CrashLoopReason    = "crash_loop"
	CrashedAgainReason = "crashed_again"
	CrashGaveUpReason  = "crash_gave_up"
)

// MachineCrashedKind is the event, which notifies. It is also the
// last_error code of a machine hostd goes on trying: it counts against the
// plan while it waits, and billing stops it (store.CrashRetryCode). One
// hostd tries no more has CrashedDownCode.
const (
	MachineCrashedKind = store.CrashRetryCode
	CrashedDownCode    = "machine_down"
)

// MachineCrashedMessage is the sentence after the code. tries is whether
// repose goes on by itself.
func MachineCrashedMessage(slug string, tries bool) string {
	if tries {
		return slug + " keeps crashing, so repose now tries it every 10 minutes. `repose start " + slug + "` tries at once"
	}
	return slug + " crashed and is down. `repose start " + slug + "` starts it"
}

// crashed records such a state: last_error each time, and an event for
// the first and the last. known is false for any other reason.
func (i *Ingest) crashed(ctx context.Context, hostID uuid.UUID, p *store.Project, reason, hostEventID string) (known bool, err error) {
	tries := reason != CrashGaveUpReason
	if reason != CrashLoopReason && reason != CrashedAgainReason && tries {
		return false, nil
	}
	msg := MachineCrashedMessage(p.Slug, tries)
	code := MachineCrashedKind
	if !tries {
		code = CrashedDownCode
	}
	if _, err := i.pool.Exec(ctx, "update projects set last_error = $2 where id = $1 and state = 'error'", p.ID, code+": "+msg); err != nil {
		return true, err
	}
	i.log.Warn("machine keeps crashing", "event", "guest_state", "project_id", p.ID.String(), "host_id", hostID.String(), "reason", reason)
	if reason == CrashedAgainReason {
		return true, nil
	}
	_, _, err = i.Insert(ctx, Incoming{ProjectID: p.ID, TS: i.now(), Kind: MachineCrashedKind, Summary: msg, Source: "api", HostEventID: hostEventID + "-notice"})
	return true, err
}
