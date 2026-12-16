package ops

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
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

// Freeze runs an explicit FreezeGuest op for projectID and waits for it
// to finish (DECISIONS I-2581). When it returns nil error, Postgres
// already has resting_tier = 'frozen' and resting_tier_at >= resting_since
// committed so a subsequent LockPlanMemory check immediately sees the
// freed memory.
func (e *Engine) Freeze(ctx context.Context, projectID uuid.UUID, reason string) (FreezeOutcome, error) {
	if reason == "" {
		reason = "freeze"
	}
	id, err := e.Enqueue(ctx, e.pool, NewOp{
		Kind:      KindFreeze,
		ProjectID: &projectID,
		Params:    map[string]any{"reason": reason},
		Phases:    PlanFreeze(),
	}, false)
	if err != nil {
		return FreezeOutcome{}, err
	}
	e.Kick()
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
		code, _ := op.Error["code"].(string)
		msg, _ := op.Error["message"].(string)
		if code == "freeze_refused" {
			return FreezeOutcome{}, &FreezeRefused{
				ProjectID: projectID,
				WhyNot:    msg,
				Message:   freezeRefusalMessage(msg),
			}
		}
		if msg == "" {
			msg = code
		}
		return FreezeOutcome{}, &FreezeRefused{
			ProjectID: projectID,
			WhyNot:    code,
			Message:   msg,
		}
	}
	already, _ := op.Result["already_frozen"].(bool)
	atF, _ := op.Result["at"].(float64)
	return FreezeOutcome{AlreadyFrozen: already, At: int64(atF)}, nil
}

func freezeRefusalMessage(why string) string {
	switch why {
	case "no_key":
		return "this host cannot freeze machines because no encryption key is configured"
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
	case "parked":
		return "this machine is being parked for a host restart; try again shortly"
	default:
		return "this machine could not be frozen right now"
	}
}
