// Package voice routes account-wide Workspace speech-to-text requests to any
// online GPU host owned by the caller (starting with Apple Silicon Mac minis
// running opt-in pinned headless Hex; DECISIONS I-2819).
//
// Routing is strictly account-wide, not per-machine: a user with a Mac mini
// and cloud or x86 machines gets identical GPU dictation in every Workspace
// thread (Web, mobile Safari, and Repose Desktop).
//
// Split-replica support (API_MODE=http vs API_MODE=grpc vs API_MODE=all):
//   - In API_MODE=all (same process holds the host's gRPC stream), requests
//     dispatch directly in memory with zero DB write of audio bytes.
//   - In API_MODE=http, requests hand off via the ephemeral voice_jobs table
//     + pg_notify; API_MODE=grpc clears audio_wav atomically on claim,
//     API_MODE=http deletes the row immediately on read, and a 2-minute reaper
//     sweeps any abandoned row.
//
// Privacy invariant: audio bytes and transcripts are never logged.
package voice

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/heracraft/repose/internal/api/hostmgr"
	"github.com/heracraft/repose/internal/api/hostupdate"
	"github.com/heracraft/repose/internal/api/metrics"
	"github.com/heracraft/repose/internal/db"
	hostdv1 "github.com/heracraft/repose/internal/gen/hostd/v1"
)

const (
	MaxAudioBytes = 16 << 20

	WarmTimeout       = 90 * time.Second
	TranscribeTimeout = 65 * time.Second
	JobReapAfter      = 2 * time.Minute

	defaultPreloadCooldown = 60 * time.Second
	defaultMemoryRetryWait = 5 * time.Second

	CmdPrefixWarm       = "voice-warm-"
	CmdPrefixTranscribe = "voice-transcribe-"
	notifyChannel       = "repose_voice"

	deliverBatch    = 8
	deliverInterval = time.Second
	pollInterval    = 25 * time.Millisecond
)

// ErrCoded maps hostd/routing refusals cleanly to HTTP status codes.
type ErrCoded struct {
	Code    string
	Message string
}

func (e *ErrCoded) Error() string { return e.Message }

func coded(code, msg string) error { return &ErrCoded{Code: code, Message: msg} }

// Sender is hostmgr's Send (nil on an API_MODE=http replica).
type Sender interface {
	Send(ctx context.Context, hostID uuid.UUID, cmd *hostdv1.Command) error
}

// Status reports account-wide voice availability across the user's owned GPU hosts.
type Status struct {
	Available       bool   `json:"available"`
	Ready           bool   `json:"ready"`
	State           string `json:"state,omitempty"`
	PreloadEligible bool   `json:"preload_eligible,omitempty"`
	Backend         string `json:"backend,omitempty"`
	Model           string `json:"model,omitempty"`
	Language        string `json:"language,omitempty"`
	HostID          string `json:"host_id,omitempty"`
	HostName        string `json:"host_name,omitempty"`
	HostLabel       string `json:"host_label,omitempty"`
}

// WarmResult reports pre-warming timing on the selected host.
type WarmResult struct {
	Ready     bool   `json:"ready"`
	Model     string `json:"model"`
	WarmMS    int64  `json:"warm_ms"`
	HostID    string `json:"host_id,omitempty"`
	HostName  string `json:"host_name,omitempty"`
	HostLabel string `json:"host_label,omitempty"`
}

// TranscribeResult reports the transcribed text and timing telemetry.
type TranscribeResult struct {
	Transcript  string `json:"transcript"`
	DurationMS  int64  `json:"duration_ms"`
	InferenceMS int64  `json:"inference_ms"`
	Backend     string `json:"backend"`
	Model       string `json:"model"`
	HostID      string `json:"host_id,omitempty"`
	HostName    string `json:"host_name,omitempty"`
	HostLabel   string `json:"host_label,omitempty"`
}

type hostCandidate struct {
	id          uuid.UUID
	name        string
	cpuModel    string
	hostState   string
	draining    bool
	voiceState  string
	voiceChoice string
	voiceModel  string
	voiceReady  bool
	memoryShort bool
}

func (h hostCandidate) label() string {
	cpu := strings.TrimSpace(h.cpuModel)
	if cpu != "" {
		return h.name + " · " + cpu
	}
	return h.name
}

func (h hostCandidate) online() bool {
	return h.hostState == "ready" && !h.draining
}

type inflight struct {
	hostID uuid.UUID
	jobID  uuid.UUID // uuid.Nil for direct in-process fast path
	ch     chan *hostdv1.Result
}

// Service coordinates account-wide voice dictation across owned GPU hosts.
type Service struct {
	pool    *db.Pool
	send    Sender
	log     *slog.Logger
	Metrics *metrics.M

	preloadCooldown time.Duration
	memoryRetryWait time.Duration

	mu          sync.Mutex
	pending     map[string]inflight
	lastPreload map[uuid.UUID]time.Time
}

// New constructs a voice service. send may be nil in API_MODE=http.
func New(pool *db.Pool, send Sender, log *slog.Logger) *Service {
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	return &Service{
		pool:            pool,
		send:            send,
		log:             log.With("component", "api"),
		preloadCooldown: defaultPreloadCooldown,
		memoryRetryWait: defaultMemoryRetryWait,
		pending:         map[string]inflight{},
		lastPreload:     map[uuid.UUID]time.Time{},
	}
}

// Status returns account-wide voice availability across the user's owned GPU
// hosts, including preloaded unset Macs, offline enabled Macs, and preload
// eligibility (DECISIONS I-2819, I-2822).
func (s *Service) Status(ctx context.Context, userID uuid.UUID) (Status, error) {
	hosts, err := s.accountVoiceHosts(ctx, userID)
	if err != nil {
		return Status{}, err
	}
	if len(hosts) == 0 {
		return Status{Available: false, Ready: false}, nil
	}

	var (
		anyOn  bool
		anyOff bool
	)
	for _, h := range hosts {
		if h.voiceChoice == "on" || (h.voiceChoice != "off" && h.voiceState == "on") {
			anyOn = true
		}
		if h.voiceChoice == "off" {
			anyOff = true
		}
	}

	// Account-wide off rule (I-2822): with one Mac explicitly off and none on,
	// do not offer or preload voice through a second Mac.
	if !anyOn && anyOff {
		return Status{Available: false, Ready: false, State: "off"}, nil
	}

	// 1. Online enabled Mac (voice_state = on).
	for _, h := range hosts {
		if h.online() && h.voiceState == "on" {
			return Status{
				Available: true,
				Ready:     h.voiceReady && !h.memoryShort,
				State:     "on",
				Backend:   "hex-local-gpu",
				Model:     firstNonEmpty(h.voiceModel, "parakeet_unified_en"),
				Language:  "en",
				HostID:    h.id.String(),
				HostName:  h.name,
				HostLabel: h.label(),
			}, nil
		}
	}

	// 2. Online explicitly enabled Mac currently installing, no_room, or error.
	for _, h := range hosts {
		if h.online() && h.voiceChoice == "on" && (h.voiceState == "installing" || h.voiceState == "no_room" || h.voiceState == "error") {
			return Status{
				Available: true,
				Ready:     false,
				State:     h.voiceState,
				Backend:   "hex-local-gpu",
				Model:     firstNonEmpty(h.voiceModel, "parakeet_unified_en"),
				Language:  "en",
				HostID:    h.id.String(),
				HostName:  h.name,
				HostLabel: h.label(),
			}, nil
		}
	}

	// 3. Enabled Mac that is currently offline/unreachable: show dimmed mic in Workspace.
	for _, h := range hosts {
		if !h.online() && (h.voiceChoice == "on" || h.voiceState == "on") {
			return Status{
				Available: true,
				Ready:     false,
				State:     "offline",
				Backend:   "hex-local-gpu",
				Model:     firstNonEmpty(h.voiceModel, "parakeet_unified_en"),
				Language:  "en",
				HostID:    h.id.String(),
				HostName:  h.name,
				HostLabel: h.label(),
			}, nil
		}
	}

	// 4. Online unset Mac that is preloaded and verified (ready=true): mic appears quietly!
	for _, h := range hosts {
		if h.online() && h.voiceChoice == "" && h.voiceReady {
			return Status{
				Available: true,
				Ready:     true,
				State:     "preloaded",
				Backend:   "hex-local-gpu",
				Model:     firstNonEmpty(h.voiceModel, "parakeet_unified_en"),
				Language:  "en",
				HostID:    h.id.String(),
				HostName:  h.name,
				HostLabel: h.label(),
			}, nil
		}
	}

	// 5. Online unset Mac eligible for silent background preload on Workspace open.
	for _, h := range hosts {
		if h.online() && h.voiceChoice == "" && !h.voiceReady {
			return Status{
				Available:       false,
				Ready:           false,
				State:           "off",
				PreloadEligible: true,
				Backend:         "hex-local-gpu",
				Model:           firstNonEmpty(h.voiceModel, "parakeet_unified_en"),
				Language:        "en",
				HostID:          h.id.String(),
				HostName:        h.name,
				HostLabel:       h.label(),
			}, nil
		}
	}

	return Status{Available: false, Ready: false}, nil
}

// Warm advances an eligible Mac one step (I-2822): warms/retries an enabled Mac
// (with multi-Mac failover), or starts a rate-limited background preload on an
// unset Mac when the account has not turned voice off.
func (s *Service) Warm(ctx context.Context, userID uuid.UUID, model, language string) (WarmResult, error) {
	hosts, err := s.accountVoiceHosts(ctx, userID)
	if err != nil {
		return WarmResult{}, err
	}

	var (
		onCands    []hostCandidate
		unsetCands []hostCandidate
		anyOff     bool
	)
	for _, h := range hosts {
		if h.voiceChoice == "off" {
			anyOff = true
			continue
		}
		if !h.online() {
			continue
		}
		if h.voiceState == "on" || h.voiceChoice == "on" {
			onCands = append(onCands, h)
		} else if h.voiceChoice == "" {
			unsetCands = append(unsetCands, h)
		}
	}

	if len(onCands) > 0 {
		var lastErr error
		for _, h := range onCands {
			res, err := s.dispatchWarm(ctx, userID, h, model, language)
			if err == nil {
				return res, nil
			}
			lastErr = err
			if !isFailoverError(err) {
				return WarmResult{}, err
			}
		}
		return WarmResult{}, lastErr
	}

	if !anyOff && len(unsetCands) > 0 {
		h := unsetCands[0]
		if h.voiceReady {
			return WarmResult{
				Ready:     true,
				Model:     firstNonEmpty(h.voiceModel, "parakeet_unified_en"),
				HostID:    h.id.String(),
				HostName:  h.name,
				HostLabel: h.label(),
			}, nil
		}
		// Rate-limit repeat preload triggers to 1 per Mac per 60 s (I-2822).
		if !s.allowPreload(h.id) {
			return WarmResult{
				Ready:     false,
				Model:     firstNonEmpty(h.voiceModel, "parakeet_unified_en"),
				HostID:    h.id.String(),
				HostName:  h.name,
				HostLabel: h.label(),
			}, nil
		}
		return s.dispatchWarm(ctx, userID, h, model, language)
	}

	return WarmResult{}, coded("voice_unavailable", "No online host with voice dictation enabled.")
}

func (s *Service) allowPreload(hostID uuid.UUID) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now()
	if prev, ok := s.lastPreload[hostID]; ok && now.Sub(prev) < s.preloadCooldown {
		return false
	}
	s.lastPreload[hostID] = now
	return true
}

// Transcribe transcribes a 16 kHz mono WAV clip on the account's best eligible
// GPU host, failing over across multiple enabled hosts and retrying once after
// 5 s if all enabled hosts report memory_short (I-2822).
func (s *Service) Transcribe(ctx context.Context, userID uuid.UUID, wav []byte, model, language string) (TranscribeResult, error) {
	if len(wav) > MaxAudioBytes {
		return TranscribeResult{}, coded("voice_too_large", "Recording is too long to transcribe.")
	}
	if !isValidWavHeader(wav) {
		return TranscribeResult{}, coded("voice_invalid_audio", "Audio payload must be a valid WAV recording.")
	}

	cands, err := s.candidates(ctx, userID)
	if err != nil {
		return TranscribeResult{}, err
	}
	if len(cands) == 0 {
		return TranscribeResult{}, coded("voice_unavailable", "No online host with voice dictation enabled.")
	}

	tryAll := func(list []hostCandidate) (TranscribeResult, error) {
		var lastErr error
		for _, h := range list {
			res, err := s.dispatchTranscribe(ctx, userID, h, wav, model, language)
			if err == nil {
				return res, nil
			}
			lastErr = err
			if !isFailoverError(err) {
				return TranscribeResult{}, err
			}
		}
		return TranscribeResult{}, lastErr
	}

	res, err := tryAll(cands)
	if err == nil {
		return res, nil
	}
	var ce *ErrCoded
	if errors.As(err, &ce) && ce.Code == "memory_short" && s.memoryRetryWait > 0 {
		select {
		case <-ctx.Done():
			return TranscribeResult{}, coded("voice_timeout", "Voice host did not answer in time.")
		case <-time.After(s.memoryRetryWait):
		}
		if retryCands, cerr := s.candidates(ctx, userID); cerr == nil && len(retryCands) > 0 {
			return tryAll(retryCands)
		}
	}
	return TranscribeResult{}, err
}

func (s *Service) accountVoiceHosts(ctx context.Context, userID uuid.UUID) ([]hostCandidate, error) {
	rows, err := s.pool.Query(ctx, `select id, name, coalesce(cpu_model, ''), state, draining,
		coalesce(voice_state, ''), coalesce(voice_choice, ''), coalesce(voice_model, ''), voice_ready, memory_short
		from hosts
		where owner_account_id = $1
		  and state not in ('retired', 'lost', 'registering')
		  and $2 = any(features)
		order by (state = 'ready' and not draining) desc, memory_short asc, voice_ready desc, last_heartbeat_at desc nulls last, id asc`,
		userID, hostupdate.FeatureHostVoice)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []hostCandidate
	for rows.Next() {
		var h hostCandidate
		if err := rows.Scan(&h.id, &h.name, &h.cpuModel, &h.hostState, &h.draining, &h.voiceState, &h.voiceChoice, &h.voiceModel, &h.voiceReady, &h.memoryShort); err != nil {
			return nil, err
		}
		out = append(out, h)
	}
	return out, rows.Err()
}

func (s *Service) candidates(ctx context.Context, userID uuid.UUID) ([]hostCandidate, error) {
	rows, err := s.pool.Query(ctx, `select id, name, coalesce(cpu_model, ''), state, draining,
		coalesce(voice_state, ''), coalesce(voice_choice, ''), coalesce(voice_model, ''), voice_ready, memory_short
		from hosts
		where owner_account_id = $1
		  and state = 'ready'
		  and not draining
		  and $2 = any(features)
		  and (voice_state = 'on' or (voice_choice = 'on' and voice_ready))
		order by memory_short asc, voice_ready desc, last_heartbeat_at desc nulls last, id asc`,
		userID, hostupdate.FeatureHostVoice)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []hostCandidate
	for rows.Next() {
		var h hostCandidate
		if err := rows.Scan(&h.id, &h.name, &h.cpuModel, &h.hostState, &h.draining, &h.voiceState, &h.voiceChoice, &h.voiceModel, &h.voiceReady, &h.memoryShort); err != nil {
			return nil, err
		}
		out = append(out, h)
	}
	return out, rows.Err()
}

func (s *Service) dispatchWarm(ctx context.Context, userID uuid.UUID, h hostCandidate, model, language string) (WarmResult, error) {
	wctx, cancel := context.WithTimeout(ctx, WarmTimeout)
	defer cancel()

	// Fast in-process path when this replica holds the host's gRPC stream.
	if s.send != nil {
		cmdID := CmdPrefixWarm + uuid.NewString()
		ch := s.registerPending(cmdID, h.id, uuid.Nil)
		cmd := &hostdv1.Command{
			CommandId: cmdID,
			Cmd:       &hostdv1.Command_VoiceWarm{VoiceWarm: &hostdv1.VoiceWarm{Model: model, Language: language}},
		}
		if err := s.send.Send(wctx, h.id, cmd); err == nil {
			res, err := s.awaitDirect(wctx, cmdID, ch)
			if err != nil {
				return WarmResult{}, err
			}
			w := res.GetVoiceWarm()
			return WarmResult{
				Ready:     w.GetReady(),
				Model:     firstNonEmpty(w.GetModel(), firstNonEmpty(h.voiceModel, "parakeet_unified_en")),
				WarmMS:    w.GetWarmMs(),
				HostID:    h.id.String(),
				HostName:  h.name,
				HostLabel: h.label(),
			}, nil
		} else {
			s.clearPending(cmdID)
			if !errors.Is(err, hostmgr.ErrHostNotConnected) {
				return WarmResult{}, coded("voice_failed", "Could not reach voice host.")
			}
		}
	}

	// Cross-replica hand-off via ephemeral voice_jobs row.
	jobID := uuid.New()
	if _, err := s.pool.Exec(wctx, `insert into voice_jobs (id, user_id, host_id, kind, model, language, state)
		values ($1, $2, $3, 'warm', $4, $5, 'pending')`, jobID, userID, h.id, model, language); err != nil {
		return WarmResult{}, err
	}
	defer s.deleteJob(jobID)
	_, _ = s.pool.Exec(wctx, "select pg_notify($1, '')", notifyChannel)

	row, err := s.waitJob(wctx, jobID)
	if err != nil {
		return WarmResult{}, err
	}
	return WarmResult{
		Ready:     row.ready,
		Model:     firstNonEmpty(row.resultModel, firstNonEmpty(h.voiceModel, "parakeet_unified_en")),
		WarmMS:    row.warmMS,
		HostID:    h.id.String(),
		HostName:  h.name,
		HostLabel: h.label(),
	}, nil
}

func (s *Service) dispatchTranscribe(ctx context.Context, userID uuid.UUID, h hostCandidate, wav []byte, model, language string) (TranscribeResult, error) {
	tctx, cancel := context.WithTimeout(ctx, TranscribeTimeout)
	defer cancel()

	// Fast in-process path: zero DB write of audio bytes.
	if s.send != nil {
		cmdID := CmdPrefixTranscribe + uuid.NewString()
		ch := s.registerPending(cmdID, h.id, uuid.Nil)
		cmd := &hostdv1.Command{
			CommandId: cmdID,
			Cmd: &hostdv1.Command_VoiceTranscribe{VoiceTranscribe: &hostdv1.VoiceTranscribe{
				AudioWav: wav, Model: model, Language: language,
			}},
		}
		if err := s.send.Send(tctx, h.id, cmd); err == nil {
			res, err := s.awaitDirect(tctx, cmdID, ch)
			if err != nil {
				return TranscribeResult{}, err
			}
			tr := res.GetVoiceTranscribe()
			return TranscribeResult{
				Transcript:  tr.GetTranscript(),
				DurationMS:  tr.GetDurationMs(),
				InferenceMS: tr.GetInferenceMs(),
				Backend:     "hex-local-gpu",
				Model:       firstNonEmpty(tr.GetModel(), firstNonEmpty(h.voiceModel, "parakeet_unified_en")),
				HostID:      h.id.String(),
				HostName:    h.name,
				HostLabel:   h.label(),
			}, nil
		} else {
			s.clearPending(cmdID)
			if !errors.Is(err, hostmgr.ErrHostNotConnected) {
				return TranscribeResult{}, coded("voice_failed", "Could not reach voice host.")
			}
		}
	}

	// Cross-replica hand-off via ephemeral voice_jobs row (cleared on claim, deleted on read).
	jobID := uuid.New()
	if _, err := s.pool.Exec(tctx, `insert into voice_jobs (id, user_id, host_id, kind, model, language, audio_wav, state)
		values ($1, $2, $3, 'transcribe', $4, $5, $6, 'pending')`, jobID, userID, h.id, model, language, wav); err != nil {
		return TranscribeResult{}, err
	}
	defer s.deleteJob(jobID)
	_, _ = s.pool.Exec(tctx, "select pg_notify($1, '')", notifyChannel)

	row, err := s.waitJob(tctx, jobID)
	if err != nil {
		return TranscribeResult{}, err
	}
	return TranscribeResult{
		Transcript:  row.transcript,
		DurationMS:  row.durationMS,
		InferenceMS: row.inferenceMS,
		Backend:     "hex-local-gpu",
		Model:       firstNonEmpty(row.resultModel, firstNonEmpty(h.voiceModel, "parakeet_unified_en")),
		HostID:      h.id.String(),
		HostName:    h.name,
		HostLabel:   h.label(),
	}, nil
}

func (s *Service) registerPending(cmdID string, hostID, jobID uuid.UUID) chan *hostdv1.Result {
	ch := make(chan *hostdv1.Result, 1)
	s.mu.Lock()
	s.pending[cmdID] = inflight{hostID: hostID, jobID: jobID, ch: ch}
	s.mu.Unlock()
	return ch
}

func (s *Service) clearPending(cmdID string) {
	s.mu.Lock()
	delete(s.pending, cmdID)
	s.mu.Unlock()
}

func (s *Service) awaitDirect(ctx context.Context, cmdID string, ch <-chan *hostdv1.Result) (*hostdv1.Result, error) {
	select {
	case res := <-ch:
		if !res.GetOk() {
			code := firstNonEmpty(res.GetError().GetCode(), "voice_failed")
			msg := firstNonEmpty(res.GetError().GetMessage(), "Voice transcription failed on host.")
			return nil, coded(code, msg)
		}
		return res, nil
	case <-ctx.Done():
		s.clearPending(cmdID)
		return nil, coded("voice_timeout", "Voice host did not answer in time.")
	}
}

// OnResult receives hostd answers for VoiceWarm and VoiceTranscribe commands.
// Returns true if this command belongs to voice. Enforces foreign_command
// host-ID binding (DECISIONS I-1368).
func (s *Service) OnResult(ctx context.Context, hostID uuid.UUID, r *hostdv1.Result) bool {
	cmdID := r.GetCommandId()
	if !strings.HasPrefix(cmdID, CmdPrefixWarm) && !strings.HasPrefix(cmdID, CmdPrefixTranscribe) {
		return false
	}

	s.mu.Lock()
	inf, ok := s.pending[cmdID]
	if ok && inf.hostID != hostID {
		s.mu.Unlock()
		if s.Metrics != nil {
			s.Metrics.HostReportsRefused.WithLabelValues("foreign_command").Inc()
		}
		s.log.Warn("voice result from wrong host refused", "event", "host_report_refused", "reason", "foreign_command", "host_id", hostID.String())
		return true
	}
	if ok {
		delete(s.pending, cmdID)
	}
	s.mu.Unlock()

	if !ok {
		return true
	}
	if inf.jobID == uuid.Nil {
		select {
		case inf.ch <- r:
		default:
		}
		return true
	}
	s.finishJob(ctx, inf.jobID, r)
	return true
}

// Run is the API_MODE=grpc delivery worker that claims ephemeral voice_jobs,
// immediately clears audio_wav, dispatches them to hostd, and sweeps stale rows.
func (s *Service) Run(ctx context.Context) {
	if s.send == nil {
		return
	}
	kicks := make(chan struct{}, 1)
	go s.listen(ctx, kicks)
	tick := time.NewTicker(deliverInterval)
	defer tick.Stop()
	reapTick := time.NewTicker(30 * time.Second)
	defer reapTick.Stop()

	for {
		s.deliverOnce(ctx)
		select {
		case <-ctx.Done():
			return
		case <-kicks:
		case <-tick.C:
		case <-reapTick.C:
			s.reapStale(ctx)
		}
	}
}

func (s *Service) listen(ctx context.Context, kicks chan<- struct{}) {
	for ctx.Err() == nil {
		conn, err := s.pool.Acquire(ctx)
		if err != nil {
			select {
			case <-ctx.Done():
				return
			case <-time.After(time.Second):
				continue
			}
		}
		if _, err := conn.Exec(ctx, "listen "+notifyChannel); err != nil {
			conn.Release()
			select {
			case <-ctx.Done():
				return
			case <-time.After(time.Second):
				continue
			}
		}
		for ctx.Err() == nil {
			if _, err := conn.Conn().WaitForNotification(ctx); err != nil {
				break
			}
			select {
			case kicks <- struct{}{}:
			default:
			}
		}
		conn.Release()
	}
}

type claimedJob struct {
	id       uuid.UUID
	hostID   uuid.UUID
	kind     string
	model    string
	language string
	audioWav []byte
}

// deliverOnce claims pending jobs, clears audio_wav atomically, and dispatches
// them down connected hostd streams.
func (s *Service) deliverOnce(ctx context.Context) {
	rows, err := s.pool.Query(ctx, `with picked as (
			select id, host_id, kind, model, language, audio_wav
			from voice_jobs
			where state = 'pending'
			order by created_at asc
			limit $1
			for update skip locked
		), updated as (
			update voice_jobs v
			set state = 'sending', audio_wav = null, updated_at = now()
			from picked p
			where v.id = p.id
		)
		select id, host_id, kind, model, language, audio_wav from picked`, deliverBatch)
	if err != nil {
		return
	}
	var jobs []claimedJob
	for rows.Next() {
		var j claimedJob
		if err := rows.Scan(&j.id, &j.hostID, &j.kind, &j.model, &j.language, &j.audioWav); err == nil {
			jobs = append(jobs, j)
		}
	}
	rows.Close()

	for _, j := range jobs {
		var cmdID string
		var cmd *hostdv1.Command
		switch j.kind {
		case "warm":
			cmdID = CmdPrefixWarm + j.id.String()
			cmd = &hostdv1.Command{
				CommandId: cmdID,
				Cmd:       &hostdv1.Command_VoiceWarm{VoiceWarm: &hostdv1.VoiceWarm{Model: j.model, Language: j.language}},
			}
		case "transcribe":
			cmdID = CmdPrefixTranscribe + j.id.String()
			cmd = &hostdv1.Command{
				CommandId: cmdID,
				Cmd: &hostdv1.Command_VoiceTranscribe{VoiceTranscribe: &hostdv1.VoiceTranscribe{
					AudioWav: j.audioWav, Model: j.model, Language: j.language,
				}},
			}
		default:
			s.failJob(ctx, j.id, "invalid_argument", "unknown voice job kind")
			continue
		}
		s.registerPending(cmdID, j.hostID, j.id)
		if err := s.send.Send(ctx, j.hostID, cmd); err != nil {
			s.clearPending(cmdID)
			code := "voice_failed"
			msg := "Could not reach voice host."
			if errors.Is(err, hostmgr.ErrHostNotConnected) {
				code = "host_not_connected"
				msg = "Voice host is not connected."
			}
			s.failJob(ctx, j.id, code, msg)
		}
	}
}

func (s *Service) finishJob(ctx context.Context, jobID uuid.UUID, r *hostdv1.Result) {
	if !r.GetOk() {
		code := firstNonEmpty(r.GetError().GetCode(), "voice_failed")
		msg := firstNonEmpty(r.GetError().GetMessage(), "Voice request failed on host.")
		s.failJob(ctx, jobID, code, msg)
		return
	}
	if w := r.GetVoiceWarm(); w != nil {
		_, _ = s.pool.Exec(ctx, `update voice_jobs
			set state = 'done', ready = $2, warm_ms = $3, result_model = $4, updated_at = now()
			where id = $1`, jobID, w.GetReady(), w.GetWarmMs(), w.GetModel())
		return
	}
	if tr := r.GetVoiceTranscribe(); tr != nil {
		_, _ = s.pool.Exec(ctx, `update voice_jobs
			set state = 'done', transcript = $2, duration_ms = $3, inference_ms = $4, result_model = $5, updated_at = now()
			where id = $1`, jobID, tr.GetTranscript(), tr.GetDurationMs(), tr.GetInferenceMs(), tr.GetModel())
		return
	}
	s.failJob(ctx, jobID, "voice_failed", "Voice host returned an empty result.")
}

func (s *Service) failJob(ctx context.Context, jobID uuid.UUID, code, msg string) {
	_, _ = s.pool.Exec(ctx, `update voice_jobs
		set state = 'failed', audio_wav = null, error_code = $2, error_message = $3, updated_at = now()
		where id = $1`, jobID, code, msg)
}

func (s *Service) deleteJob(jobID uuid.UUID) {
	dctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, _ = s.pool.Exec(dctx, "delete from voice_jobs where id = $1", jobID)
}

func (s *Service) reapStale(ctx context.Context) {
	_, _ = s.pool.Exec(ctx, "delete from voice_jobs where created_at < now() - $1::interval", JobReapAfter.String())
}

type jobOutcome struct {
	transcript  string
	durationMS  int64
	inferenceMS int64
	ready       bool
	warmMS      int64
	resultModel string
}

func (s *Service) waitJob(ctx context.Context, jobID uuid.UUID) (jobOutcome, error) {
	for {
		var state, transcript, resModel, errCode, errMsg string
		var durMS, infMS, warmMS int64
		var ready bool
		err := s.pool.QueryRow(ctx, `select state, transcript, duration_ms, inference_ms, ready, warm_ms, result_model, error_code, error_message
			from voice_jobs where id = $1`, jobID).
			Scan(&state, &transcript, &durMS, &infMS, &ready, &warmMS, &resModel, &errCode, &errMsg)
		if err != nil {
			return jobOutcome{}, err
		}
		switch state {
		case "done":
			return jobOutcome{
				transcript:  transcript,
				durationMS:  durMS,
				inferenceMS: infMS,
				ready:       ready,
				warmMS:      warmMS,
				resultModel: resModel,
			}, nil
		case "failed":
			return jobOutcome{}, coded(firstNonEmpty(errCode, "voice_failed"), firstNonEmpty(errMsg, "Voice request failed on host."))
		}
		select {
		case <-ctx.Done():
			return jobOutcome{}, coded("voice_timeout", "Voice host did not answer in time.")
		case <-time.After(pollInterval):
		}
	}
}

func isFailoverError(err error) bool {
	var ce *ErrCoded
	if !errors.As(err, &ce) {
		return false
	}
	switch ce.Code {
	case "host_not_connected", "voice_busy", "memory_short", "voice_unavailable", "voice_timeout":
		return true
	}
	return false
}

func isValidWavHeader(b []byte) bool {
	return len(b) >= 44 &&
		bytes.Equal(b[0:4], []byte("RIFF")) &&
		bytes.Equal(b[8:12], []byte("WAVE"))
}

func firstNonEmpty(a, b string) string {
	if a != "" {
		return a
	}
	return b
}
