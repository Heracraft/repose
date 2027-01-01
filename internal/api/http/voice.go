package httpapi

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"

	"github.com/google/uuid"

	"github.com/heracraft/repose/internal/api/hostupdate"
	"github.com/heracraft/repose/internal/api/voice"
	"github.com/heracraft/repose/internal/obs"
)

const maxVoiceJSONBytes = 24 << 20 // base64 envelope for up to 16 MiB WAV

// setHostVoice is PUT /v1/hosts/{id}/voice with {"voice": "on"|"off"}
// (DECISIONS I-2819): whether an owned GPU host runs the opt-in pinned
// headless Hex sidecar for account-wide Workspace speech-to-text.
func (s *Server) setHostVoice(w http.ResponseWriter, r *http.Request) error {
	if s.d.HostUpdates == nil {
		return errf("internal", "host updates are not configured")
	}
	h, err := s.accountHost(r, userFrom(r.Context()))
	if err != nil {
		return err
	}
	if h.State == "retired" || h.State == "lost" {
		return errf("not_found", "host not found")
	}
	var body struct {
		Voice string `json:"voice"`
	}
	if err := decode(r, &body); err != nil {
		return err
	}
	if body.Voice != "on" && body.Voice != "off" {
		return withDetail(errf("invalid", "voice is on or off"), map[string]any{"reason": "voice"})
	}
	if h.State == "registering" {
		return withDetail(errf("conflict", "%s has not joined yet.", h.Name), map[string]any{"reason": "host_not_registered"})
	}
	var takes bool
	var prevState *string
	if err := s.d.Pool.QueryRow(r.Context(), "select $2 = any(features), voice_state from hosts where id = $1", h.ID, hostupdate.FeatureHostVoice).Scan(&takes, &prevState); err != nil {
		return err
	}
	if !takes {
		return withDetail(errf("conflict", "%s does not support host GPU voice dictation; enable it on an Apple Silicon Mac host.", h.Name),
			map[string]any{"reason": "voice_setting_unsupported"})
	}
	if err := s.d.HostUpdates.SetVoice(r.Context(), h.ID, body.Voice); err != nil {
		return err
	}
	if h.State == "ready" && prevState != nil {
		s.d.HostUpdates.WaitVoice(r.Context(), h.ID, *prevState, body.Voice)
	}
	v, err := s.hostVoice(r, h.ID)
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, map[string]any{"voice": v})
	return nil
}

// hostVoice returns OwnedHost.voice (state, choice, model, ready) or nil when
// the host does not advertise host_voice.
func (s *Server) hostVoice(r *http.Request, id uuid.UUID) (map[string]any, error) {
	var state, choice, model *string
	var ready bool
	if err := s.d.Pool.QueryRow(r.Context(), "select voice_state, voice_choice, voice_model, voice_ready from hosts where id = $1", id).
		Scan(&state, &choice, &model, &ready); err != nil {
		return nil, err
	}
	if state == nil {
		return nil, nil
	}
	out := map[string]any{"state": *state, "ready": ready}
	if choice != nil {
		out["choice"] = *choice
	}
	if model != nil {
		out["model"] = *model
	}
	return out, nil
}

// voiceStatus is GET /v1/voice/status (DECISIONS I-2819): reports whether the
// account has an online owned GPU host serving Workspace voice dictation across
// all machines (Mac mini, x86, cloud, Web, mobile, and Desktop).
func (s *Server) voiceStatus(w http.ResponseWriter, r *http.Request) error {
	if s.d.Voice == nil {
		writeJSON(w, http.StatusOK, voice.Status{Available: false})
		return nil
	}
	u := userFrom(r.Context())
	st, err := s.d.Voice.Status(r.Context(), u.ID)
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, st)
	return nil
}

// voiceWarm is POST /v1/voice/warm (DECISIONS I-2819): pre-warms the speech
// model on the account's active GPU host when the user opens dictation.
func (s *Server) voiceWarm(w http.ResponseWriter, r *http.Request) error {
	if s.d.Voice == nil {
		return errf("unavailable", "Voice dictation is not configured.")
	}
	var body struct {
		Model    string `json:"model"`
		Language string `json:"language"`
	}
	if r.ContentLength != 0 {
		_ = decode(r, &body)
	}
	u := userFrom(r.Context())
	res, err := s.d.Voice.Warm(r.Context(), u.ID, body.Model, body.Language)
	if err != nil {
		return mapVoiceHTTPError(err)
	}
	obs.Logger(r.Context(), s.d.Log).Info("voice warmed", "event", "voice_warm_ok", "user_id", u.ID.String(), "host_id", res.HostID, "warm_ms", res.WarmMS, "model", res.Model)
	writeJSON(w, http.StatusOK, res)
	return nil
}

// voiceTranscribe is POST /v1/voice/transcribe (DECISIONS I-2819): transcribes
// a 16 kHz mono WAV clip on the account's active GPU host. Accepts either raw
// Content-Type: audio/wav (web/mobile) or JSON {"audio_base64": "..."}
// (Desktop control relay). Privacy invariant: never logs audio or transcript.
func (s *Server) voiceTranscribe(w http.ResponseWriter, r *http.Request) error {
	if s.d.Voice == nil {
		return errf("unavailable", "Voice dictation is not configured.")
	}
	var wav []byte
	var model, language string

	ct := strings.ToLower(strings.TrimSpace(r.Header.Get("Content-Type")))
	if strings.HasPrefix(ct, "application/json") {
		if r.ContentLength > maxVoiceJSONBytes {
			return withDetail(errf("invalid", "Recording is too long to transcribe."), map[string]any{"reason": "voice_too_large"})
		}
		r.Body = http.MaxBytesReader(w, r.Body, maxVoiceJSONBytes)
		var body struct {
			AudioBase64 string `json:"audio_base64"`
			Model       string `json:"model"`
			Language    string `json:"language"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			return withDetail(errf("invalid", "Invalid voice transcription request."), map[string]any{"reason": "voice_invalid_audio"})
		}
		decoded, err := base64.StdEncoding.DecodeString(strings.TrimSpace(body.AudioBase64))
		if err != nil {
			return withDetail(errf("invalid", "Audio payload must be valid base64 WAV."), map[string]any{"reason": "voice_invalid_audio"})
		}
		if len(decoded) > voice.MaxAudioBytes {
			return withDetail(errf("invalid", "Recording is too long to transcribe."), map[string]any{"reason": "voice_too_large"})
		}
		wav = decoded
		model = body.Model
		language = body.Language
	} else {
		if r.ContentLength > voice.MaxAudioBytes {
			return withDetail(errf("invalid", "Recording is too long to transcribe."), map[string]any{"reason": "voice_too_large"})
		}
		r.Body = http.MaxBytesReader(w, r.Body, voice.MaxAudioBytes)
		raw, err := io.ReadAll(r.Body)
		if err != nil {
			var maxErr *http.MaxBytesError
			if errors.As(err, &maxErr) {
				return withDetail(errf("invalid", "Recording is too long to transcribe."), map[string]any{"reason": "voice_too_large"})
			}
			return withDetail(errf("invalid", "Could not read audio upload."), map[string]any{"reason": "voice_read_error"})
		}
		wav = raw
		model = r.URL.Query().Get("model")
		language = r.URL.Query().Get("language")
	}

	u := userFrom(r.Context())
	res, err := s.d.Voice.Transcribe(r.Context(), u.ID, wav, model, language)
	if err != nil {
		obs.Logger(r.Context(), s.d.Log).Warn("voice transcribe failed", "event", "voice_transcribe_fail", "user_id", u.ID.String(), "audio_bytes", len(wav))
		return mapVoiceHTTPError(err)
	}
	obs.Logger(r.Context(), s.d.Log).Info("voice transcribed",
		"event", "voice_transcribe_ok",
		"user_id", u.ID.String(),
		"host_id", res.HostID,
		"audio_bytes", len(wav),
		"duration_ms", res.DurationMS,
		"inference_ms", res.InferenceMS,
		"model", res.Model,
	)
	writeJSON(w, http.StatusOK, res)
	return nil
}

func mapVoiceHTTPError(err error) error {
	var ce *voice.ErrCoded
	if !errors.As(err, &ce) {
		return err
	}
	switch ce.Code {
	case "voice_invalid_audio", "voice_too_large", "invalid_argument":
		return withDetail(errf("invalid", "%s", ce.Message), map[string]any{"reason": ce.Code})
	case "voice_busy":
		return withDetail(errf("rate_limited", "%s", ce.Message), map[string]any{"reason": ce.Code})
	case "voice_unavailable", "voice_installing", "voice_no_room", "memory_short", "host_not_connected":
		return withDetail(errf("unavailable", "%s", ce.Message), map[string]any{"reason": ce.Code})
	default:
		return withDetail(errf("unavailable", "%s", ce.Message), map[string]any{"reason": ce.Code})
	}
}
