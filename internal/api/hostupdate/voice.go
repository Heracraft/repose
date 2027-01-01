package hostupdate

import (
	"context"
	"strings"
	"time"

	"github.com/google/uuid"

	hostdv1 "github.com/heracraft/repose/internal/gen/hostd/v1"
)

// defaultVoiceApplyWait bounds how long PUT /hosts/{id}/voice waits for a
// connected hostd to apply SetHostVoice and send its immediate Heartbeat so
// callers see the updated voice.state right away (DECISIONS I-2819).
const defaultVoiceApplyWait = 1500 * time.Millisecond

// FeatureHostVoice is the Hello feature of a hostd that takes SetHostVoice,
// VoiceWarm, and VoiceTranscribe (hostd's guest.FeatureHostVoice).
const FeatureHostVoice = "host_voice"

// VoicePrefix starts the command id of every SetHostVoice.
const VoicePrefix = "host-voice-"

// voiceStates are the words a host may report (hostd.proto, Hello.voice_state).
var voiceStates = map[string]bool{
	"off":        true,
	"installing": true,
	"on":         true,
	"no_room":    true,
	"error":      true,
}

// recordVoice stores an owned GPU host's reported voice dictation state.
func (s *Service) recordVoice(ctx context.Context, hostID uuid.UUID, state, choice, model string, ready bool) {
	if !voiceStates[state] {
		return
	}
	if choice != "on" && choice != "off" {
		choice = ""
	}
	model = clip(model)
	if _, err := s.Pool.Exec(ctx, `update hosts
		set voice_state = $2,
		    voice_sent = nullif($3, ''),
		    voice_model = nullif($4, ''),
		    voice_ready = $5
		where id = $1
		  and (voice_state is distinct from $2
		       or voice_sent is distinct from nullif($3, '')
		       or voice_model is distinct from nullif($4, '')
		       or voice_ready is distinct from $5)`,
		hostID, state, choice, model, ready); err != nil {
		s.Log.Error("host voice state not stored", "event", "host_voice", "host_id", hostID.String(), "err", err.Error())
	}
}

// SetVoice stores the owner's voice choice ("on" or "off") and wakes the loop.
func (s *Service) SetVoice(ctx context.Context, hostID uuid.UUID, choice string) error {
	if _, err := s.Pool.Exec(ctx, "update hosts set voice_choice = $2 where id = $1", hostID, choice); err != nil {
		return err
	}
	_, err := s.Pool.Exec(ctx, "select pg_notify($1, '')", NotifyChannel)
	return err
}

// WaitVoice waits briefly for an online hostd to apply choice and report its
// updated voice_state via its immediate Heartbeat.
func (s *Service) WaitVoice(ctx context.Context, hostID uuid.UUID, prevState, choice string) {
	wait := s.FreezeApplyWait
	if wait < 0 {
		return
	}
	if wait == 0 {
		wait = defaultVoiceApplyWait
	}
	expectChange := (choice == "off" && prevState != "off") || (choice == "on" && prevState != "on")
	if !expectChange {
		return
	}
	deadline := time.Now().Add(wait)
	for {
		var state *string
		if err := s.Pool.QueryRow(ctx, "select voice_state from hosts where id = $1", hostID).Scan(&state); err != nil {
			return
		}
		if state != nil {
			if choice == "off" && *state == "off" {
				return
			}
			if choice == "on" && (*state == "on" || *state == "installing" || *state == "no_room" || *state == "error") {
				return
			}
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

// onVoiceResult handles a SetHostVoice result; clears voice_sent on failure so
// the next delivery tick retries.
func (s *Service) onVoiceResult(ctx context.Context, hostID uuid.UUID, r *hostdv1.Result) {
	if r.GetOk() {
		return
	}
	s.Log.Warn("host voice setting refused", "event", "host_voice", "host_id", hostID.String(), "code", r.GetError().GetCode())
	if _, err := s.Pool.Exec(ctx, "update hosts set voice_sent = null where id = $1", hostID); err != nil {
		s.Log.Error("host voice retry mark failed", "event", "host_voice", "host_id", hostID.String(), "err", err.Error())
	}
}

// deliverVoice sends SetHostVoice to each owned host whose persisted choice
// differs from voice_sent.
func (s *Service) deliverVoice(ctx context.Context, only *uuid.UUID) {
	rows, err := s.Pool.Query(ctx, `select id, voice_choice from hosts
		where state in ('ready','draining') and owner_account_id is not null and $1 = any(features)
		and ($2::uuid is null or id = $2)
		and voice_choice is not null and voice_sent is distinct from voice_choice`, FeatureHostVoice, only)
	if err != nil {
		s.Log.Error("host voice settings not read", "event", "host_voice", "err", err.Error())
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
		cmd := &hostdv1.Command{
			CommandId: VoicePrefix + uuid.NewString(),
			Cmd:       &hostdv1.Command_SetHostVoice{SetHostVoice: &hostdv1.SetHostVoice{Voice: choice}},
		}
		if s.Send.Send(ctx, id, cmd) != nil {
			continue // not connected here; next Hello or tick delivers
		}
		if _, err := s.Pool.Exec(ctx, "update hosts set voice_sent = $2 where id = $1", id, choice); err != nil {
			s.Log.Error("host voice setting sent but not recorded", "event", "host_voice", "host_id", id.String(), "err", err.Error())
		}
	}
}

func isVoiceResult(r *hostdv1.Result) bool { return strings.HasPrefix(r.GetCommandId(), VoicePrefix) }
