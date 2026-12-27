package hostupdate

import (
	"context"
	"strings"
	"time"

	"github.com/google/uuid"

	hostdv1 "github.com/heracraft/repose/internal/gen/hostd/v1"
)

// defaultFreezeApplyWait bounds how long PUT /hosts/{id}/freeze waits for a
// connected hostd to apply SetHostFreeze and send its immediate Heartbeat so
// callers see the updated freeze.state right away (DECISIONS I-2722).
const defaultFreezeApplyWait = 1500 * time.Millisecond

// FeatureHostFreeze is the Hello feature of a hostd that takes
// SetHostFreeze (hostd's guest.FeatureHostFreeze).
const FeatureHostFreeze = "host_freeze"

// FreezePrefix starts the command id of every SetHostFreeze.
const FreezePrefix = "host-freeze-"

// freezeStates are the words a host may say (hostd.proto, Hello.freeze_state).
var freezeStates = map[string]bool{"on": true, "off": true, "no_tpm": true, "no_tools": true, "no_key": true}

// recordFreeze stores whether an owned host saves machines' memory, the
// owner's choice as the host keeps it, and whether its key is TPM-sealed.
func (s *Service) recordFreeze(ctx context.Context, hostID uuid.UUID, state, choice string, tpm bool) {
	if !freezeStates[state] {
		return
	}
	if choice != "on" && choice != "off" {
		choice = ""
	}
	if _, err := s.Pool.Exec(ctx, `update hosts set freeze_state = $2, freeze_sent = nullif($3, ''), freeze_tpm = $4
		where id = $1 and (freeze_state is distinct from $2 or freeze_sent is distinct from nullif($3, '') or freeze_tpm is distinct from $4)`, hostID, state, choice, tpm); err != nil {
		s.Log.Error("host freeze state not stored", "event", "host_freeze", "host_id", hostID.String(), "err", err.Error())
	}
}

// SetFreeze stores the owner's choice, on or off, and wakes the loop.
func (s *Service) SetFreeze(ctx context.Context, hostID uuid.UUID, choice string) error {
	if _, err := s.Pool.Exec(ctx, "update hosts set freeze_choice = $2 where id = $1", hostID, choice); err != nil {
		return err
	}
	_, err := s.Pool.Exec(ctx, "select pg_notify($1, '')", NotifyChannel)
	return err
}

// WaitFreeze waits briefly for an online hostd to apply choice and report the
// new freeze_state via its immediate Heartbeat. Returns immediately when no
// state transition is expected (e.g. no_tools) or once freeze_state matches.
func (s *Service) WaitFreeze(ctx context.Context, hostID uuid.UUID, prevState, choice string) {
	wait := s.FreezeApplyWait
	if wait < 0 {
		return
	}
	if wait == 0 {
		wait = defaultFreezeApplyWait
	}
	expectChange := (choice == "off" && prevState != "off") || (choice == "on" && (prevState == "off" || prevState == "no_tpm"))
	if !expectChange {
		return
	}
	deadline := time.Now().Add(wait)
	for {
		var state *string
		if err := s.Pool.QueryRow(ctx, "select freeze_state from hosts where id = $1", hostID).Scan(&state); err != nil || (state != nil && *state == choice) {
			return
		}
		left := time.Until(deadline)
		if left <= 0 {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(min(left, 25*time.Millisecond)):
		}
	}
}

// onFreezeResult takes a SetHostFreeze's answer. A host that could not keep
// the choice is sent it again.
func (s *Service) onFreezeResult(ctx context.Context, hostID uuid.UUID, r *hostdv1.Result) {
	if r.GetOk() {
		return
	}
	s.Log.Warn("host freeze setting refused", "event", "host_freeze", "host_id", hostID.String(), "code", r.GetError().GetCode())
	if _, err := s.Pool.Exec(ctx, "update hosts set freeze_sent = null where id = $1", hostID); err != nil {
		s.Log.Error("host freeze retry mark failed", "event", "host_freeze", "host_id", hostID.String(), "err", err.Error())
	}
}

// deliverFreeze sends each owned host the choice it does not have yet.
func (s *Service) deliverFreeze(ctx context.Context, only *uuid.UUID) {
	rows, err := s.Pool.Query(ctx, `select id, freeze_choice from hosts
		where state in ('ready','draining') and owner_account_id is not null and $1 = any(features)
		and ($2::uuid is null or id = $2)
		and freeze_choice is not null and freeze_sent is distinct from freeze_choice`, FeatureHostFreeze, only)
	if err != nil {
		s.Log.Error("host freeze settings not read", "event", "host_freeze", "err", err.Error())
		return
	}
	pending := map[uuid.UUID]string{}
	for rows.Next() {
		var id uuid.UUID
		var choice string
		if rows.Scan(&id, &choice) == nil {
			pending[id] = choice
		}
	}
	rows.Close()
	for id, choice := range pending {
		cmd := &hostdv1.Command{CommandId: FreezePrefix + uuid.NewString(), Cmd: &hostdv1.Command_SetHostFreeze{SetHostFreeze: &hostdv1.SetHostFreeze{Freeze: choice}}}
		if s.Send.Send(ctx, id, cmd) != nil {
			continue // not connected here; its next Hello or tick sends it
		}
		if _, err := s.Pool.Exec(ctx, "update hosts set freeze_sent = $2 where id = $1", id, choice); err != nil {
			s.Log.Error("host freeze setting sent but not recorded", "event", "host_freeze", "host_id", id.String(), "err", err.Error())
		}
	}
}

func isFreezeResult(r *hostdv1.Result) bool { return strings.HasPrefix(r.GetCommandId(), FreezePrefix) }
