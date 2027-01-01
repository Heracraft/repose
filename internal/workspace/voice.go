package workspace

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"
)

// MaxVoiceAudioBytes caps a single dictation clip to 16 MiB (~8.5 minutes of
// 16 kHz mono 16-bit PCM WAV), preventing unbounded buffering in memory.
const MaxVoiceAudioBytes = 16 << 20

const (
	defaultVoiceModel    = "parakeet_unified_en"
	defaultVoiceLanguage = "en"
	defaultVoiceTimeout  = 60 * time.Second
	defaultWarmTimeout   = 3 * time.Minute
	maxVoiceInFlight     = 2
)

// VoiceConfig configures local or host-offloaded GPU speech-to-text backed by
// Hex's headless `hex service --embedded` local API (anomalyco/hex API v2).
//
// Privacy invariant: audio bytes, transcripts, and bearer tokens are never
// logged.
type VoiceConfig struct {
	// HexURL is the base URL of a reachable Hex local API (e.g. http://127.0.0.1:18421).
	HexURL string
	// HexToken is the bearer token for HexURL.
	HexToken string
	// HexDiscoveryFile points to Hex's local-api.json so restarts rotate port/token cleanly.
	HexDiscoveryFile string
	// Model selects the Hex model id (defaults to "parakeet_unified_en").
	Model string
	// Language selects the BCP-47 language code or "auto" (defaults to "en").
	Language string
	// HostLabel is an optional short label for the backing GPU host (e.g. "Mac mini · M4 Metal").
	HostLabel string
	// Timeout caps a single transcription call (defaults to 60s).
	Timeout time.Duration
}

// VoiceStatus reports whether local GPU voice dictation is configured and ready.
type VoiceStatus struct {
	Available bool   `json:"available"`
	Ready     bool   `json:"ready"`
	Backend   string `json:"backend,omitempty"`
	Model     string `json:"model,omitempty"`
	Language  string `json:"language,omitempty"`
	HostLabel string `json:"host_label,omitempty"`
}

// VoiceWarmResponse reports the result of pre-warming the speech model.
type VoiceWarmResponse struct {
	Ready  bool   `json:"ready"`
	Model  string `json:"model"`
	WarmMS int64  `json:"warm_ms"`
}

// VoiceTranscribeResponse returns the transcribed text and timing telemetry.
type VoiceTranscribeResponse struct {
	Transcript  string `json:"transcript"`
	DurationMS  int64  `json:"duration_ms"`
	InferenceMS int64  `json:"inference_ms"`
	Backend     string `json:"backend"`
	Model       string `json:"model"`
	HostLabel   string `json:"host_label,omitempty"`
}

type hexDiscoveryDoc struct {
	Port  int    `json:"port"`
	Token string `json:"token"`
}

type voiceService struct {
	cfg    VoiceConfig
	client *http.Client
	sem    chan struct{}

	warmMu sync.Mutex
}

func newVoiceService(cfg VoiceConfig) *voiceService {
	cfg.HexURL = strings.TrimRight(strings.TrimSpace(cfg.HexURL), "/")
	cfg.HexToken = strings.TrimSpace(cfg.HexToken)
	cfg.HexDiscoveryFile = strings.TrimSpace(cfg.HexDiscoveryFile)
	cfg.Model = strings.TrimSpace(cfg.Model)
	if cfg.Model == "" {
		cfg.Model = defaultVoiceModel
	}
	cfg.Language = strings.TrimSpace(cfg.Language)
	if cfg.Language == "" {
		cfg.Language = defaultVoiceLanguage
	}
	cfg.HostLabel = strings.TrimSpace(cfg.HostLabel)
	if cfg.Timeout <= 0 {
		cfg.Timeout = defaultVoiceTimeout
	}
	if cfg.HexURL == "" && cfg.HexDiscoveryFile == "" {
		return nil
	}
	return &voiceService{
		cfg: cfg,
		client: &http.Client{
			Transport: &http.Transport{
				MaxIdleConns:        4,
				MaxIdleConnsPerHost: 4,
				IdleConnTimeout:     60 * time.Second,
			},
		},
		sem: make(chan struct{}, maxVoiceInFlight),
	}
}

func (v *voiceService) resolveEndpoint() (baseURL, token string, err error) {
	if v == nil {
		return "", "", errors.New("voice backend not configured")
	}
	if v.cfg.HexDiscoveryFile != "" {
		raw, rerr := os.ReadFile(v.cfg.HexDiscoveryFile)
		if rerr == nil {
			var doc hexDiscoveryDoc
			if jerr := json.Unmarshal(raw, &doc); jerr == nil && doc.Port > 0 && doc.Token != "" {
				return fmt.Sprintf("http://127.0.0.1:%d", doc.Port), doc.Token, nil
			}
		}
		if v.cfg.HexURL == "" {
			return "", "", fmt.Errorf("hex discovery file unavailable")
		}
	}
	if v.cfg.HexURL == "" {
		return "", "", errors.New("hex url not configured")
	}
	return v.cfg.HexURL, v.cfg.HexToken, nil
}

func setHexLoopbackHost(req *http.Request, baseURL string) {
	u, err := url.Parse(baseURL)
	if err != nil {
		return
	}
	if port := u.Port(); port != "" {
		req.Host = "127.0.0.1:" + port
	} else {
		req.Host = "127.0.0.1"
	}
}

func (v *voiceService) Status(ctx context.Context) VoiceStatus {
	if v == nil {
		return VoiceStatus{Available: false}
	}
	st := VoiceStatus{
		Available: true,
		Backend:   "hex-local-gpu",
		Model:     v.cfg.Model,
		Language:  v.cfg.Language,
		HostLabel: v.cfg.HostLabel,
	}
	baseURL, token, err := v.resolveEndpoint()
	if err != nil {
		return st
	}
	probeCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(probeCtx, http.MethodGet, baseURL+"/health", nil)
	if err != nil {
		return st
	}
	setHexLoopbackHost(req, baseURL)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := v.client.Do(req)
	if err != nil {
		return st
	}
	defer func() { _ = resp.Body.Close() }()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	if resp.StatusCode != http.StatusOK {
		return st
	}
	// Verify Hex API v2 handshake when apiVersion is advertised so silent
	// upstream protocol drift fails health instead of failing mid-dictation.
	var health struct {
		APIVersion any `json:"apiVersion"`
	}
	if json.Unmarshal(body, &health) == nil && health.APIVersion != nil {
		switch v := health.APIVersion.(type) {
		case float64:
			if int(v) != 2 {
				return st
			}
		case string:
			if v != "2" {
				return st
			}
		}
	}
	st.Ready = true
	return st
}

// Warm prepares and loads the configured model on Hex via POST /models/{id}/prepare.
// Hex streams SSE progress until the model is ready (or returns immediately if already loaded).
func (v *voiceService) Warm(ctx context.Context) (VoiceWarmResponse, error) {
	v.warmMu.Lock()
	defer v.warmMu.Unlock()

	start := time.Now()
	baseURL, token, err := v.resolveEndpoint()
	if err != nil {
		return VoiceWarmResponse{}, err
	}
	warmCtx, cancel := context.WithTimeout(ctx, defaultWarmTimeout)
	defer cancel()

	endpoint := fmt.Sprintf("%s/models/%s/prepare?language=%s",
		baseURL,
		url.PathEscape(v.cfg.Model),
		url.QueryEscape(v.cfg.Language),
	)
	req, err := http.NewRequestWithContext(warmCtx, http.MethodPost, endpoint, nil)
	if err != nil {
		return VoiceWarmResponse{}, err
	}
	setHexLoopbackHost(req, baseURL)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	req.Header.Set("Accept", "text/event-stream, application/json")
	resp, err := v.client.Do(req)
	if err != nil {
		return VoiceWarmResponse{}, fmt.Errorf("hex unreachable: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode == http.StatusConflict {
		// Another prepare is already in progress on Hex; treat warm hint as accepted.
		return VoiceWarmResponse{
			Ready:  false,
			Model:  v.cfg.Model,
			WarmMS: time.Since(start).Milliseconds(),
		}, nil
	}
	if resp.StatusCode != http.StatusOK {
		return VoiceWarmResponse{}, fmt.Errorf("hex model prepare returned status %d", resp.StatusCode)
	}

	// Drain SSE stream until EOF or a terminal ready/error event.
	scanner := bufio.NewScanner(io.LimitReader(resp.Body, 1<<20))
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if !strings.HasPrefix(line, "data:") {
			continue
		}
		payload := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
		var ev struct {
			Type    string `json:"type"`
			Code    string `json:"code"`
			Message string `json:"message"`
		}
		if json.Unmarshal([]byte(payload), &ev) == nil {
			if ev.Type == "error" || ev.Type == "failed" {
				if ev.Code != "" {
					return VoiceWarmResponse{}, fmt.Errorf("hex model prepare failed: %s", ev.Code)
				}
				return VoiceWarmResponse{}, errors.New("hex model prepare failed")
			}
			if ev.Type == "ok" || ev.Type == "ready" || ev.Type == "done" {
				break
			}
		}
	}

	return VoiceWarmResponse{
		Ready:  true,
		Model:  v.cfg.Model,
		WarmMS: time.Since(start).Milliseconds(),
	}, nil
}

type hexTranscriptionResult struct {
	Transcript string `json:"transcript"`
	DurationMS int64  `json:"durationMs"`
}

func isValidWavHeader(b []byte) bool {
	return len(b) >= 44 &&
		bytes.Equal(b[0:4], []byte("RIFF")) &&
		bytes.Equal(b[8:12], []byte("WAVE"))
}

// Transcribe sends raw 16 kHz mono WAV bytes to Hex's POST /transcriptions endpoint.
// If Hex reports 409 model-not-ready (e.g. after idle unload), it prepares the model once and retries.
func (v *voiceService) Transcribe(ctx context.Context, wav []byte) (VoiceTranscribeResponse, int, error) {
	if v == nil {
		return VoiceTranscribeResponse{}, http.StatusServiceUnavailable, errors.New("voice transcription is not configured on this host")
	}
	if !isValidWavHeader(wav) {
		return VoiceTranscribeResponse{}, http.StatusBadRequest, errors.New("audio payload must be a valid WAV recording")
	}

	select {
	case v.sem <- struct{}{}:
		defer func() { <-v.sem }()
	default:
		return VoiceTranscribeResponse{}, http.StatusTooManyRequests, errors.New("voice transcription is busy")
	}

	start := time.Now()
	res, status, code, err := v.postTranscription(ctx, wav)
	if err != nil && status == http.StatusConflict && code == "model-not-ready" {
		if _, werr := v.Warm(ctx); werr != nil {
			return VoiceTranscribeResponse{}, http.StatusServiceUnavailable, fmt.Errorf("could not load speech model: %w", werr)
		}
		start = time.Now()
		res, status, _, err = v.postTranscription(ctx, wav)
	}
	if err != nil {
		if status == 0 {
			status = http.StatusBadGateway
		}
		return VoiceTranscribeResponse{}, status, err
	}

	return VoiceTranscribeResponse{
		Transcript:  strings.TrimSpace(res.Transcript),
		DurationMS:  res.DurationMS,
		InferenceMS: time.Since(start).Milliseconds(),
		Backend:     "hex-local-gpu",
		Model:       v.cfg.Model,
		HostLabel:   v.cfg.HostLabel,
	}, http.StatusOK, nil
}

func (v *voiceService) postTranscription(ctx context.Context, wav []byte) (hexTranscriptionResult, int, string, error) {
	baseURL, token, err := v.resolveEndpoint()
	if err != nil {
		return hexTranscriptionResult{}, http.StatusServiceUnavailable, "", err
	}
	reqCtx, cancel := context.WithTimeout(ctx, v.cfg.Timeout)
	defer cancel()

	endpoint := fmt.Sprintf("%s/transcriptions?model=%s&language=%s",
		baseURL,
		url.QueryEscape(v.cfg.Model),
		url.QueryEscape(v.cfg.Language),
	)
	req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, endpoint, bytes.NewReader(wav))
	if err != nil {
		return hexTranscriptionResult{}, http.StatusInternalServerError, "", err
	}
	setHexLoopbackHost(req, baseURL)
	req.ContentLength = int64(len(wav))
	req.Header.Set("Content-Type", "audio/wav")
	req.Header.Set("Accept", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}

	resp, err := v.client.Do(req)
	if err != nil {
		return hexTranscriptionResult{}, http.StatusBadGateway, "", errors.New("could not reach speech engine")
	}
	defer func() { _ = resp.Body.Close() }()

	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return hexTranscriptionResult{}, http.StatusBadGateway, "", errors.New("could not read speech engine response")
	}
	if resp.StatusCode != http.StatusOK {
		var hexErr struct {
			Error string `json:"error"`
			Code  string `json:"code"`
		}
		_ = json.Unmarshal(body, &hexErr)
		code := hexErr.Code
		if code == "" {
			code = hexErr.Error
		}
		switch resp.StatusCode {
		case http.StatusTooManyRequests:
			return hexTranscriptionResult{}, http.StatusTooManyRequests, code, errors.New("speech engine is busy")
		case http.StatusConflict:
			return hexTranscriptionResult{}, http.StatusConflict, code, errors.New("speech model is not loaded")
		case http.StatusRequestEntityTooLarge:
			return hexTranscriptionResult{}, http.StatusRequestEntityTooLarge, code, errors.New("recording is too long")
		default:
			return hexTranscriptionResult{}, http.StatusBadGateway, code, fmt.Errorf("speech engine failed (status %d)", resp.StatusCode)
		}
	}

	var out hexTranscriptionResult
	if err := json.Unmarshal(body, &out); err != nil {
		return hexTranscriptionResult{}, http.StatusBadGateway, "", errors.New("invalid response from speech engine")
	}
	return out, http.StatusOK, "", nil
}

// ---------- Server HTTP Handlers ----------

func (s *Server) handleVoiceStatus(w http.ResponseWriter, r *http.Request) {
	if s.voice == nil {
		writeJSON(w, http.StatusOK, VoiceStatus{Available: false})
		return
	}
	writeJSON(w, http.StatusOK, s.voice.Status(r.Context()))
}

func (s *Server) handleVoiceWarm(w http.ResponseWriter, r *http.Request) {
	if s.voice == nil {
		writeJSONErrorWithCode(w, http.StatusServiceUnavailable, "voice_unavailable", "Voice transcription is not enabled on this host.")
		return
	}
	res, err := s.voice.Warm(r.Context())
	if err != nil {
		s.log.Warn("voice warm failed", "event", "voice_warm_fail", "model", s.voice.cfg.Model, "err", err)
		writeJSONErrorWithCode(w, http.StatusBadGateway, "voice_warm_failed", "Could not load speech model on host GPU.")
		return
	}
	s.log.Info("voice model warmed", "event", "voice_warm_ok", "model", res.Model, "warm_ms", res.WarmMS)
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleVoiceTranscribe(w http.ResponseWriter, r *http.Request) {
	if s.voice == nil {
		writeJSONErrorWithCode(w, http.StatusServiceUnavailable, "voice_unavailable", "Voice transcription is not enabled on this host.")
		return
	}
	if r.ContentLength > MaxVoiceAudioBytes {
		writeJSONErrorWithCode(w, http.StatusRequestEntityTooLarge, "voice_too_large", "Recording is too long to transcribe.")
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, MaxVoiceAudioBytes)
	wav, err := io.ReadAll(r.Body)
	if err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			writeJSONErrorWithCode(w, http.StatusRequestEntityTooLarge, "voice_too_large", "Recording is too long to transcribe.")
			return
		}
		writeJSONErrorWithCode(w, http.StatusBadRequest, "voice_read_error", "Could not read audio upload.")
		return
	}

	res, status, err := s.voice.Transcribe(r.Context(), wav)
	if err != nil {
		// Privacy invariant: never log audio bytes or transcripts.
		s.log.Warn("voice transcribe failed", "event", "voice_transcribe_fail", "status", status, "audio_bytes", len(wav))
		code := "voice_failed"
		switch status {
		case http.StatusBadRequest:
			code = "voice_invalid_audio"
		case http.StatusTooManyRequests:
			code = "voice_busy"
		case http.StatusRequestEntityTooLarge:
			code = "voice_too_large"
		case http.StatusServiceUnavailable:
			code = "voice_unavailable"
		}
		writeJSONErrorWithCode(w, status, code, err.Error())
		return
	}

	// Privacy invariant: log only sizes and timings, never transcript text.
	s.log.Info("voice transcribed",
		"event", "voice_transcribe_ok",
		"audio_bytes", len(wav),
		"duration_ms", res.DurationMS,
		"inference_ms", res.InferenceMS,
		"model", res.Model,
	)
	writeJSON(w, http.StatusOK, res)
}
