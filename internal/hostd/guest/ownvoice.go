package guest

import (
	"context"
	"errors"

	hostdv1 "github.com/heracraft/repose/internal/gen/hostd/v1"
	"github.com/heracraft/repose/internal/hostd/voice"
)

// FeatureHostVoice is the Hello feature of a hostd that supervises an opt-in
// pinned headless Hex speech-to-text sidecar (DECISIONS I-2819).
const FeatureHostVoice = voice.FeatureHostVoice

// hostVoice returns the voice state, choice, model, and ready flag for Hello
// and Heartbeat. Empty state means this host does not offer host GPU voice.
func (m *Manager) hostVoice() (state, choice, model string, ready bool) {
	if m.d.Voice == nil {
		return "", "", "", false
	}
	return m.d.Voice.Status()
}

// StartVoice resumes any interrupted Hex sidecar install after hostd starts.
func (m *Manager) StartVoice(ctx context.Context) {
	if m.d.Voice != nil {
		m.d.Voice.Start(ctx)
	}
}

func (m *Manager) setHostVoice(ctx context.Context, c *hostdv1.SetHostVoice) *Error {
	if m.d.Voice == nil {
		return errf(CodeInvalidArgument, "this host takes no voice setting")
	}
	if err := m.d.Voice.SetChoice(ctx, c.GetVoice()); err != nil {
		return mapVoiceError(err)
	}
	return nil
}

func (m *Manager) voiceWarm(ctx context.Context, c *hostdv1.VoiceWarm) (*hostdv1.VoiceWarmResult, *Error) {
	if m.d.Voice == nil {
		return nil, errf(CodeInvalidArgument, "this host does not serve voice transcription")
	}
	res, err := m.d.Voice.Warm(ctx, c.GetModel(), c.GetLanguage())
	if err != nil {
		return nil, mapVoiceError(err)
	}
	return &hostdv1.VoiceWarmResult{
		Ready:  res.Ready,
		Model:  res.Model,
		WarmMs: res.WarmMS,
	}, nil
}

func (m *Manager) voiceTranscribe(ctx context.Context, c *hostdv1.VoiceTranscribe) (*hostdv1.VoiceTranscribeResult, *Error) {
	if m.d.Voice == nil {
		return nil, errf(CodeInvalidArgument, "this host does not serve voice transcription")
	}
	res, err := m.d.Voice.Transcribe(ctx, c.GetAudioWav(), c.GetModel(), c.GetLanguage())
	if err != nil {
		return nil, mapVoiceError(err)
	}
	return &hostdv1.VoiceTranscribeResult{
		Transcript:  res.Transcript,
		DurationMs:  res.DurationMS,
		InferenceMs: res.InferenceMS,
		Model:       res.Model,
	}, nil
}

func mapVoiceError(err error) *Error {
	var ce *voice.CodedError
	if errors.As(err, &ce) {
		return &Error{Code: ce.Code, Message: ce.Message}
	}
	return errf(CodeInternal, "%v", err)
}
