package ops

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"

	"github.com/heracraft/repose/internal/api/store"
)

// FreezeWait is how long Engine.Freeze waits for a FreezeGuest op to
// complete (bounded by hostd's 60 s snapshot budget plus Key Vault wrap,
// fsync, and queue time; DECISIONS I-2581).
const FreezeWait = 90 * time.Second

// ErrFreezeTimeout is returned when a freeze op does not finish within
// FreezeWait.
var ErrFreezeTimeout = errors.New("freezing the machine did not finish in time")

// FreezeRefused is returned when hostd or the op refused to freeze a
// machine without losing it (no_key, no_room, too_large,
// command_in_flight, host_stopping, not_running, screen_locked, etc.).
type FreezeRefused struct {
	ProjectID uuid.UUID
	WhyNot    string
	Message   string
}

func (e *FreezeRefused) Error() string {
	if e.Message != "" {
		return e.Message
	}
	return fmt.Sprintf("could not freeze machine: %s", e.WhyNot)
}

// FreezeOutcome is the result of a completed Freeze call.
type FreezeOutcome struct {
	AlreadyFrozen bool
	At            int64
}

// StartFreeze enqueues an explicit FreezeGuest op for projectID without
// waiting for the encrypted disk snapshot to finish (DECISIONS I-2587).
// If projectID already has an open freeze op, StartFreeze returns that
// op's ID with alreadyFreezing=true so repeat calls stay idempotent.
func (e *Engine) StartFreeze(ctx context.Context, projectID uuid.UUID, reason string) (opID uuid.UUID, alreadyFreezing bool, err error) {
	if reason == "" {
		reason = "freeze"
	}
	if open, oerr := store.OpenOpsForProject(ctx, e.pool, projectID); oerr == nil && len(open) > 0 {
		var freezeID uuid.UUID
		other := false
		for _, o := range open {
			if o.Kind == KindFreeze {
				freezeID = o.ID
			} else {
				other = true
			}
		}
		if freezeID != uuid.Nil && !other {
			e.Kick()
			return freezeID, true, nil
		}
	}
	id, err := e.Enqueue(ctx, e.pool, NewOp{
		Kind:      KindFreeze,
		ProjectID: &projectID,
		Params:    map[string]any{"reason": reason},
		Phases:    PlanFreeze(),
	}, false)
	if err != nil {
		var oe *OpInProgressError
		if errors.As(err, &oe) && oe.Kind == KindFreeze {
			if open, oerr := store.OpenOpsForProject(ctx, e.pool, projectID); oerr == nil {
				for _, o := range open {
					if o.Kind == KindFreeze {
						return o.ID, true, nil
					}
				}
			}
		}
		return uuid.Nil, false, err
	}
	e.Kick()
	return id, false, nil
}

// WaitFreezePreflight waits up to maxWait for a newly enqueued freeze op to
// report an immediate refusal or fast completion, returning early with nil
// error once maxWait elapses while the op runs in the background
// (DECISIONS I-2587).
func (e *Engine) WaitFreezePreflight(ctx context.Context, projectID, opID uuid.UUID, maxWait time.Duration) (*store.Op, error) {
	if maxWait <= 0 {
		return store.GetOp(ctx, e.pool, opID)
	}
	deadline := time.Now().Add(maxWait)
	for {
		op, err := store.GetOp(ctx, e.pool, opID)
		if err != nil {
			return nil, err
		}
		if op.State == "error" {
			return op, e.FreezeOpError(ctx, projectID, op)
		}
		if op.State == "done" {
			return op, nil
		}
		left := time.Until(deadline)
		if left <= 0 {
			return op, nil
		}
		ch := make(chan struct{})
		e.mu.Lock()
		e.waiters[opID] = append(e.waiters[opID], ch)
		e.mu.Unlock()
		removeWaiter := func() {
			e.mu.Lock()
			ws := e.waiters[opID]
			for i, w := range ws {
				if w == ch {
					ws = append(ws[:i], ws[i+1:]...)
					break
				}
			}
			if len(ws) == 0 {
				delete(e.waiters, opID)
			} else {
				e.waiters[opID] = ws
			}
			e.mu.Unlock()
		}
		tick := min(left, 25*time.Millisecond)
		select {
		case <-ctx.Done():
			removeWaiter()
			return op, ctx.Err()
		case <-ch:
		case <-time.After(tick):
			removeWaiter()
		}
	}
}

// FreezeOpError converts a failed KindFreeze op into a *FreezeRefused.
func (e *Engine) FreezeOpError(ctx context.Context, projectID uuid.UUID, op *store.Op) error {
	if op == nil || op.State != "error" {
		return nil
	}
	code, _ := op.Error["code"].(string)
	msg, _ := op.Error["message"].(string)
	if code == "freeze_refused" {
		return &FreezeRefused{
			ProjectID: projectID,
			WhyNot:    msg,
			Message:   freezeRefusalMessage(msg, e.ownHostName(ctx, projectID)),
		}
	}
	if msg == "" {
		msg = code
	}
	return &FreezeRefused{
		ProjectID: projectID,
		WhyNot:    code,
		Message:   msg,
	}
}

// Freeze runs an explicit FreezeGuest op for projectID and waits for it
// to finish (DECISIONS I-2581). When it returns nil error, Postgres
// already has resting_tier = 'frozen' and resting_tier_at >= resting_since
// committed so a subsequent LockPlanMemory check immediately sees the
// freed memory.
func (e *Engine) Freeze(ctx context.Context, projectID uuid.UUID, reason string) (FreezeOutcome, error) {
	id, _, err := e.StartFreeze(ctx, projectID, reason)
	if err != nil {
		return FreezeOutcome{}, err
	}
	wctx, cancel := context.WithTimeout(ctx, FreezeWait)
	defer cancel()
	op, err := e.Wait(wctx, id)
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) && ctx.Err() == nil {
			return FreezeOutcome{}, ErrFreezeTimeout
		}
		return FreezeOutcome{}, err
	}
	if op.State == "error" {
		return FreezeOutcome{}, e.FreezeOpError(ctx, projectID, op)
	}
	already, _ := op.Result["already_frozen"].(bool)
	atF, _ := op.Result["at"].(float64)
	return FreezeOutcome{AlreadyFrozen: already, At: int64(atF)}, nil
}

// ownHostName is the account's own host that a project runs on, for a
// sentence that names a command on it.
func (e *Engine) ownHostName(ctx context.Context, projectID uuid.UUID) string {
	name := "NAME"
	_ = e.pool.QueryRow(ctx, "select h.name from projects p join hosts h on h.id = p.host_id where p.id = $1 and h.owner_account_id is not null", projectID).Scan(&name) // a host of repose's own gets none of these sentences
	return name
}

func freezeRefusalMessage(why, host string) string {
	switch why {
	case "no_key":
		return "this host cannot freeze machines because no encryption key is configured"
	case "no_tpm":
		return host + " has no TPM chip, so anyone with its disk could read what a frozen machine had in memory, secrets included; `repose host set " + host + " --freeze on` freezes machines there anyway"
	case "no_tools":
		return host + " lacks a package that freezing needs; run repose's installer on it again"
	case "off":
		return "you turned freezing off on " + host + "; `repose host set " + host + " --freeze on` turns it on"
	case "no_room":
		return "this host's disk pool has no room for a freeze save right now"
	case "too_large":
		return "this machine's memory image is too large to freeze within the host write budget"
	case "command_in_flight":
		return "this machine has another operation in progress; try again in a moment"
	case "screen_locked":
		return "this Mac's screen is locked; unlock it before freezing"
	case "not_running":
		return "this machine is not running"
	case "host_stopping":
		return "this host is restarting; try again shortly"
	case "guest_unreachable":
		return "this machine is not answering; stop it instead"
	case "image_arriving":
		return "Ubuntu is still downloading to this machine's host; try again in a few minutes"
	case "parked":
		return "this machine is being parked for a host restart; try again shortly"
	default:
		return "this machine could not be frozen right now"
	}
}
