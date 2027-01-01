// Package voice supervises a pinned, headless Hex speech-to-text sidecar
// (`hex service --embedded`, anomalyco/hex API v2) on an owned Apple silicon
// Mac host (DECISIONS I-2819, amended by I-2822).
//
// Lifecycle invariants:
//   - Preload on Workspace open: when choice is unset on an eligible desktop
//     Mac (>= 20 GiB free, < 70% disk, not a MacBook, no Ubuntu base download,
//     not memory_short, not expired), Warm starts a background download, runs
//     one test load, evicts Hex (0 RAM at rest), and writes prepared.json.
//   - Explicit enable ("on"): uses the 5 GiB / < 70% disk floor (I-1992),
//     retries download failures with backoff, and serves transcriptions.
//   - Unused preloaded files expire after 30 days (deleted + expired marker).
//   - Explicit disable ("off"): stops Hex, deletes all files, and stays off
//     across updates.
//   - Pinned release + SHA-256 verification before atomic symlink swap; new
//     pinned versions upgrade side-by-side and prune old versions.
//   - Unprivileged execution (--mac-user UID/GID), stdin pipe lease, 5-minute
//     idle eviction, immediate eviction on memory_short.
//   - Privacy: audio bytes, transcripts, and bearer tokens are never logged
//     or written to disk.
package voice

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	StateOff        = "off"
	StateInstalling = "installing"
	StateOn         = "on"
	StateNoRoom     = "no_room"
	StateError      = "error"

	ChoiceOn  = "on"
	ChoiceOff = "off"

	FeatureHostVoice = "host_voice"

	MaxAudioBytes = 16 << 20

	DefaultHexVersion           = "3.9.1"
	DefaultHexDarwinArm64URL    = "https://github.com/anomalyco/hex/releases/download/v3.9.1/hex-3.9.1-macos-arm64.zip"
	DefaultHexDarwinArm64SHA256 = "5ff121c1438710d85830904ccf0c7100b607acbdca07272166e6235ff250e277"

	DefaultModel    = "parakeet_unified_en"
	DefaultLanguage = "en"

	DefaultIdleTimeout      = 5 * time.Minute
	DefaultTranscribeTimout = 60 * time.Second
	DefaultWarmTimeout      = 3 * time.Minute
	DefaultStartupTimeout   = 20 * time.Second
	DefaultDownloadTimeout  = 10 * time.Minute

	MinDiskFreeBytes        uint64 = 5 << 30  // 5 GiB floor for explicit opt-in (I-1992)
	PreloadMinDiskFreeBytes uint64 = 20 << 30 // 20 GiB floor for background preload (I-2822)
	MaxDiskUsedPct                 = 70.0     // 70% ceiling (I-1992)

	DefaultPreloadExpireAfter = 30 * 24 * time.Hour
	DefaultRetryInitial       = 5 * time.Second
	DefaultRetryMax           = 10 * time.Minute
	DefaultRetryWindow        = 24 * time.Hour
	defaultExpirySweepEvery   = 6 * time.Hour

	maxInFlight       = 2
	maxCrashStreak    = 3
	crashCooldownBase = 10 * time.Second
)

// Error codes returned via CodedError so hostd maps them cleanly to gRPC errors.
const (
	CodeUnavailable  = "voice_unavailable"
	CodeInstalling   = "voice_installing"
	CodeNoRoom       = "voice_no_room"
	CodeMemoryShort  = "memory_short"
	CodeBusy         = "voice_busy"
	CodeInvalidAudio = "voice_invalid_audio"
	CodeTooLarge     = "voice_too_large"
	CodeUpstream     = "voice_failed"
	CodeInvalidArg   = "invalid_argument"
)

// CodedError carries a machine-readable code alongside a safe user-facing message.
type CodedError struct {
	Code    string
	Message string
}

func (e *CodedError) Error() string { return e.Message }

func coded(code, msg string) error { return &CodedError{Code: code, Message: msg} }

// WarmResult reports model pre-warming timing or preload status.
type WarmResult struct {
	Ready  bool
	Model  string
	WarmMS int64
}

// TranscribeResult reports transcribed text and timing telemetry.
type TranscribeResult struct {
	Transcript  string
	DurationMS  int64
	InferenceMS int64
	Model       string
}

// Process represents a running headless Hex process (abstracted for tests).
type Process interface {
	Endpoint() (baseURL, token string, apiVersion int)
	Wait() error
	Stop() error
}

// StartFunc spawns the headless Hex binary and waits for its startup handshake.
type StartFunc func(ctx context.Context, binPath string, env []string, uid, gid int) (Process, error)

type preparedMarker struct {
	HexVersion string    `json:"hex_version"`
	Model      string    `json:"model"`
	PreparedAt time.Time `json:"prepared_at"`
}

// Config configures the host voice sidecar manager.
type Config struct {
	Dir string

	RunUID  int
	RunGID  int
	RunUser string

	HexVersion string
	HexURL     string
	HexSHA256  string

	Model    string
	Language string

	IdleTimeout       time.Duration
	TranscribeTimeout time.Duration
	WarmTimeout       time.Duration
	DownloadTimeout   time.Duration

	PreloadMinFreeBytes uint64
	PreloadExpireAfter  time.Duration
	RetryInitial        time.Duration
	RetryMax            time.Duration
	RetryWindow         time.Duration

	HTTPClient         *http.Client
	DownloadClient     *http.Client
	DiskFree           func(dir string) (free, total uint64, err error)
	MemoryShort        func() bool
	BaseDownloadActive func() bool
	IsMacBook          func() bool
	OnChange           func()
	StartProcess       StartFunc
	Now                func() time.Time
	Log                *slog.Logger
}

// Manager supervises the pinned headless Hex sidecar on a GPU host.
type Manager struct {
	cfg Config
	log *slog.Logger

	httpClient     *http.Client
	downloadClient *http.Client
	sem            chan struct{}
	warmMu         sync.Mutex

	mu            sync.Mutex
	choice        string
	state         string
	ready         bool
	proc          Process
	procDone      chan struct{}
	idleTimer     *time.Timer
	installCancel context.CancelFunc
	retryTimer    *time.Timer
	retryStarted  time.Time
	retryDelay    time.Duration
	closed        bool
	crashStreak   int
	cooldownUntil time.Time
	baseCtx       context.Context
	baseCancel    context.CancelFunc
}

// NewManager creates a host voice manager and loads any persisted state.
func NewManager(cfg Config) *Manager {
	if cfg.HexVersion == "" {
		cfg.HexVersion = DefaultHexVersion
	}
	if cfg.HexURL == "" {
		cfg.HexURL = DefaultHexDarwinArm64URL
	}
	if cfg.HexSHA256 == "" {
		cfg.HexSHA256 = DefaultHexDarwinArm64SHA256
	}
	if cfg.Model == "" {
		cfg.Model = DefaultModel
	}
	if cfg.Language == "" {
		cfg.Language = DefaultLanguage
	}
	if cfg.IdleTimeout <= 0 {
		cfg.IdleTimeout = DefaultIdleTimeout
	}
	if cfg.TranscribeTimeout <= 0 {
		cfg.TranscribeTimeout = DefaultTranscribeTimout
	}
	if cfg.WarmTimeout <= 0 {
		cfg.WarmTimeout = DefaultWarmTimeout
	}
	if cfg.DownloadTimeout <= 0 {
		cfg.DownloadTimeout = DefaultDownloadTimeout
	}
	if cfg.PreloadMinFreeBytes == 0 {
		cfg.PreloadMinFreeBytes = PreloadMinDiskFreeBytes
	}
	if cfg.PreloadExpireAfter <= 0 {
		cfg.PreloadExpireAfter = DefaultPreloadExpireAfter
	}
	if cfg.RetryInitial <= 0 {
		cfg.RetryInitial = DefaultRetryInitial
	}
	if cfg.RetryMax <= 0 {
		cfg.RetryMax = DefaultRetryMax
	}
	if cfg.RetryWindow <= 0 {
		cfg.RetryWindow = DefaultRetryWindow
	}
	if cfg.DiskFree == nil {
		cfg.DiskFree = defaultDiskFree
	}
	if cfg.StartProcess == nil {
		cfg.StartProcess = defaultStartProcess
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	log := cfg.Log
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	hc := cfg.HTTPClient
	if hc == nil {
		hc = &http.Client{
			Transport: &http.Transport{
				MaxIdleConns:        4,
				MaxIdleConnsPerHost: 4,
				IdleConnTimeout:     60 * time.Second,
			},
		}
	}
	dc := cfg.DownloadClient
	if dc == nil {
		dc = &http.Client{Timeout: cfg.DownloadTimeout}
	}

	baseCtx, baseCancel := context.WithCancel(context.Background())
	m := &Manager{
		cfg:            cfg,
		log:            log,
		httpClient:     hc,
		downloadClient: dc,
		sem:            make(chan struct{}, maxInFlight),
		state:          StateOff,
		baseCtx:        baseCtx,
		baseCancel:     baseCancel,
	}
	m.loadInitialState()
	return m
}

func (m *Manager) choicePath() string   { return filepath.Join(m.cfg.Dir, "choice") }
func (m *Manager) preparedPath() string { return filepath.Join(m.cfg.Dir, "prepared.json") }
func (m *Manager) expiredPath() string  { return filepath.Join(m.cfg.Dir, "expired") }
func (m *Manager) versionsDir() string  { return filepath.Join(m.cfg.Dir, "versions") }
func (m *Manager) currentLink() string  { return filepath.Join(m.cfg.Dir, "current") }
func (m *Manager) dataDir() string      { return filepath.Join(m.cfg.Dir, "data") }
func (m *Manager) homeDir() string      { return filepath.Join(m.cfg.Dir, "home") }

func (m *Manager) currentBinPath() string {
	return filepath.Join(m.currentLink(), "Hex.app", "Contents", "MacOS", "hex")
}

func (m *Manager) readPrepared() (preparedMarker, bool) {
	raw, err := os.ReadFile(m.preparedPath())
	if err != nil {
		return preparedMarker{}, false
	}
	var pm preparedMarker
	if json.Unmarshal(raw, &pm) != nil {
		return preparedMarker{}, false
	}
	return pm, true
}

// hasPreparedMatch reports whether current/hex exists and prepared.json matches
// the pinned HexVersion and Model (DECISIONS I-2822).
func (m *Manager) hasPreparedMatch() (preparedMarker, bool) {
	if _, err := os.Stat(m.currentBinPath()); err != nil {
		return preparedMarker{}, false
	}
	pm, ok := m.readPrepared()
	if !ok {
		return preparedMarker{}, false
	}
	if pm.HexVersion != m.cfg.HexVersion || pm.Model != m.cfg.Model {
		return preparedMarker{}, false
	}
	return pm, true
}

func (m *Manager) isExpired() bool {
	_, err := os.Stat(m.expiredPath())
	return err == nil
}

func (m *Manager) loadInitialState() {
	raw, err := os.ReadFile(m.choicePath())
	c := ""
	if err == nil {
		s := strings.TrimSpace(string(raw))
		if s == ChoiceOn || s == ChoiceOff {
			c = s
		}
	}
	m.choice = c
	switch c {
	case ChoiceOff:
		m.state = StateOff
		m.ready = false
		return
	case "":
		if pm, ok := m.hasPreparedMatch(); ok {
			if !pm.PreparedAt.IsZero() && m.cfg.Now().Sub(pm.PreparedAt) >= m.cfg.PreloadExpireAfter {
				m.removeBundleFiles()
				_ = m.writeMarkerFile(m.expiredPath(), m.cfg.Now().UTC().Format(time.RFC3339)+"\n")
				m.state = StateOff
				m.ready = false
				return
			}
			// Preloaded on the wire: choice unset, state off, ready true.
			m.state = StateOff
			m.ready = true
			return
		}
		m.state = StateOff
		m.ready = false
		return
	case ChoiceOn:
		if _, ok := m.hasPreparedMatch(); ok {
			m.state = StateOn
			m.ready = true
			return
		}
		// If a previous pinned version was prepared, keep serving it until
		// Start() completes the side-by-side upgrade to the new version.
		if _, binErr := os.Stat(m.currentBinPath()); binErr == nil {
			if pm, ok := m.readPrepared(); ok && pm.HexVersion != "" && pm.Model != "" {
				m.state = StateOn
				m.ready = true
				return
			}
		}
		// Interrupted before model prepare completed; resume on Start().
		m.state = StateInstalling
		m.ready = false
	}
}

// Start resumes an interrupted install or side-by-side upgrade when choice is
// "on", and runs periodic 30-day expiry cleanup for unused preloaded files.
func (m *Manager) Start(ctx context.Context) {
	m.sweepExpired()

	m.mu.Lock()
	closed := m.closed
	choice := m.choice
	running := m.installCancel != nil
	m.mu.Unlock()
	if closed {
		return
	}

	if choice == ChoiceOn && !running {
		if _, ok := m.hasPreparedMatch(); !ok {
			m.beginInstall(ctx, false)
		}
	}

	go func() {
		t := time.NewTicker(defaultExpirySweepEvery)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-m.baseCtx.Done():
				return
			case <-t.C:
				m.sweepExpired()
			}
		}
	}()
}

// sweepExpired deletes preloaded files if choice is still unset after 30 days
// and records the expired marker so background preload does not re-fetch them.
func (m *Manager) sweepExpired() bool {
	m.mu.Lock()
	if m.closed || m.choice != "" || m.installCancel != nil {
		m.mu.Unlock()
		return false
	}
	m.mu.Unlock()

	pm, ok := m.hasPreparedMatch()
	if !ok || pm.PreparedAt.IsZero() {
		return false
	}
	if m.cfg.Now().Sub(pm.PreparedAt) < m.cfg.PreloadExpireAfter {
		return false
	}

	m.mu.Lock()
	if m.closed || m.choice != "" || m.installCancel != nil {
		m.mu.Unlock()
		return false
	}
	m.ready = false
	proc := m.stopLocked()
	m.mu.Unlock()

	if proc != nil {
		_ = proc.Stop()
	}
	m.removeBundleFiles()
	_ = m.writeMarkerFile(m.expiredPath(), m.cfg.Now().UTC().Format(time.RFC3339)+"\n")
	m.log.Info("host voice preload expired and disk reclaimed", "event", "host_voice_expired")
	m.notifyChange()
	return true
}

// Status returns the current voice state, persisted choice, active model, and readiness.
func (m *Manager) Status() (state, choice, model string, ready bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.state, m.choice, m.cfg.Model, m.ready
}

// SetChoice persists the owner's voice setting ("on" or "off"), installs/warms
// on enable, or stops and reclaims all disk space on disable.
func (m *Manager) SetChoice(ctx context.Context, choice string) error {
	if choice != ChoiceOn && choice != ChoiceOff {
		return coded(CodeInvalidArg, "voice must be on or off")
	}
	if err := m.writeChoice(choice); err != nil {
		return coded(CodeUpstream, fmt.Sprintf("write voice choice: %v", err))
	}

	if choice == ChoiceOff {
		m.disableAndReclaim()
		return nil
	}

	_ = os.Remove(m.expiredPath())

	// Enabling voice.
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return coded(CodeUnavailable, "host voice manager is closed")
	}
	m.choice = ChoiceOn
	m.crashStreak = 0
	m.cooldownUntil = time.Time{}
	m.stopRetryLocked()
	if _, ok := m.hasPreparedMatch(); ok {
		m.state = StateOn
		m.ready = true
		m.mu.Unlock()
		m.notifyChange()
		m.log.Info("host voice enabled", "event", "host_voice", "state", StateOn, "model", m.cfg.Model)
		return nil
	}
	if m.installCancel != nil {
		// Promote any in-flight background preload to an explicit install.
		m.state = StateInstalling
		m.ready = false
		m.mu.Unlock()
		m.notifyChange()
		return nil
	}
	m.mu.Unlock()

	if !m.hasDiskRoom(MinDiskFreeBytes) {
		m.mu.Lock()
		m.state = StateNoRoom
		m.ready = false
		m.mu.Unlock()
		m.notifyChange()
		m.log.Warn("host voice refused: low disk space", "event", "host_voice", "state", StateNoRoom)
		return nil
	}

	m.beginInstall(m.baseCtx, false)
	return nil
}

func (m *Manager) disableAndReclaim() {
	m.mu.Lock()
	m.choice = ChoiceOff
	m.state = StateOff
	m.ready = false
	m.crashStreak = 0
	m.cooldownUntil = time.Time{}
	m.stopRetryLocked()
	if m.installCancel != nil {
		m.installCancel()
		m.installCancel = nil
	}
	proc := m.stopLocked()
	m.mu.Unlock()

	if proc != nil {
		_ = proc.Stop()
	}

	m.removeBundleFiles()
	_ = os.Remove(m.expiredPath())
	m.log.Info("host voice disabled and disk reclaimed", "event", "host_voice", "state", StateOff)
	m.notifyChange()
}

func (m *Manager) removeBundleFiles() {
	for _, p := range []string{m.currentLink(), m.versionsDir(), m.dataDir(), m.homeDir(), m.preparedPath()} {
		_ = os.RemoveAll(p)
	}
}

func (m *Manager) hasDiskRoom(minFree uint64) bool {
	if err := os.MkdirAll(m.cfg.Dir, 0o755); err != nil {
		return false
	}
	free, total, err := m.cfg.DiskFree(m.cfg.Dir)
	if err != nil {
		// If statfs is unavailable in a stub environment, do not falsely block.
		return true
	}
	if free < minFree {
		return false
	}
	if total > 0 {
		usedPct := float64(total-min(free, total)) / float64(total) * 100.0
		if usedPct >= MaxDiskUsedPct {
			return false
		}
	}
	return true
}

func (m *Manager) preloadGuardsPass() bool {
	if m.cfg.IsMacBook != nil && m.cfg.IsMacBook() {
		return false
	}
	if m.cfg.BaseDownloadActive != nil && m.cfg.BaseDownloadActive() {
		return false
	}
	if m.cfg.MemoryShort != nil && m.cfg.MemoryShort() {
		return false
	}
	return m.hasDiskRoom(m.cfg.PreloadMinFreeBytes)
}

func (m *Manager) beginInstall(parent context.Context, preload bool) {
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return
	}
	if preload && m.choice != "" {
		m.mu.Unlock()
		return
	}
	if !preload && m.choice != ChoiceOn {
		m.mu.Unlock()
		return
	}
	if m.installCancel != nil {
		m.mu.Unlock()
		return
	}
	m.stopRetryLocked()
	installCtx, cancel := context.WithCancel(parent)
	m.installCancel = cancel
	changed := false
	if m.choice == ChoiceOn {
		// If an older prepared binary is already serving during a version upgrade,
		// keep reporting StateOn until the new version swaps in.
		if _, binErr := os.Stat(m.currentBinPath()); binErr != nil || !m.ready {
			m.state = StateInstalling
			m.ready = false
			changed = true
		}
	}
	m.mu.Unlock()
	if changed {
		m.notifyChange()
	}

	go func() {
		defer func() {
			m.mu.Lock()
			m.installCancel = nil
			m.mu.Unlock()
			cancel()
		}()
		m.runInstall(installCtx)
	}()
}

func (m *Manager) isPreloadMode() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.choice == ""
}

func (m *Manager) runInstall(ctx context.Context) {
	preload := m.isPreloadMode()
	m.log.Info("installing pinned Hex voice sidecar", "event", "host_voice_install", "version", m.cfg.HexVersion, "model", m.cfg.Model, "preload", preload)

	if preload {
		if !m.preloadGuardsPass() {
			return
		}
	} else if !m.hasDiskRoom(MinDiskFreeBytes) {
		m.setInstallOutcome(StateNoRoom, false)
		m.log.Warn("host voice install aborted: low disk space", "event", "host_voice_install", "state", StateNoRoom)
		return
	}

	verDir, err := m.downloadAndVerifyHex(ctx)
	if err != nil {
		if ctx.Err() != nil {
			return
		}
		m.handleInstallError("host voice binary install failed", err)
		return
	}

	preload = m.isPreloadMode()
	if preload {
		if !m.preloadGuardsPass() {
			return
		}
	} else if !m.hasDiskRoom(MinDiskFreeBytes) {
		m.setInstallOutcome(StateNoRoom, false)
		m.log.Warn("host voice model prepare skipped: low disk space", "event", "host_voice_install", "state", StateNoRoom)
		return
	}

	if m.cfg.MemoryShort != nil && m.cfg.MemoryShort() {
		if preload {
			m.scheduleRetry()
			return
		}
		m.setInstallOutcome(StateError, false)
		m.scheduleRetry()
		m.log.Info("host voice deferring model load during memory pressure", "event", "host_voice_install")
		return
	}

	// Atomically point current -> verDir (stopping any older running version first)
	// and run a model prepare to verify the model loads cleanly on this Mac.
	if curTarget, err := os.Readlink(m.currentLink()); err == nil && curTarget != verDir {
		m.Evict("upgrade")
	}
	if err := atomicSymlink(verDir, m.currentLink()); err != nil {
		m.handleInstallError("host voice symlink swap failed", err)
		return
	}
	m.pruneOldVersions(m.cfg.HexVersion)

	proc, err := m.ensureProcess(ctx)
	if err != nil {
		if ctx.Err() != nil {
			return
		}
		m.handleInstallError("host voice sidecar start failed during install", err)
		return
	}
	if err := m.prepareModel(ctx, proc, m.cfg.Model, m.cfg.Language); err != nil {
		if ctx.Err() != nil {
			return
		}
		m.handleInstallError("host voice model prepare failed", err)
		return
	}

	if err := m.writePrepared(); err != nil {
		m.handleInstallError("host voice prepared marker write failed", err)
		return
	}

	m.mu.Lock()
	if m.closed || m.choice == ChoiceOff {
		m.mu.Unlock()
		return
	}
	m.resetRetryLocked()
	if m.choice == "" {
		// Preload succeeded: test load passed, now evict Hex so 0 MB RAM stays held
		// until the user taps the mic (DECISIONS I-2822).
		m.state = StateOff
		m.ready = true
		p := m.stopLocked()
		m.mu.Unlock()
		if p != nil {
			_ = p.Stop()
		}
		m.notifyChange()
		m.log.Info("host voice preloaded and verified", "event", "host_voice_preload", "version", m.cfg.HexVersion, "model", m.cfg.Model)
		return
	}
	m.state = StateOn
	m.ready = true
	m.mu.Unlock()
	m.notifyChange()
	m.resetIdleTimer()
	m.log.Info("host voice sidecar ready", "event", "host_voice_install", "state", StateOn, "version", m.cfg.HexVersion, "model", m.cfg.Model)
}

func (m *Manager) handleInstallError(msg string, err error) {
	m.mu.Lock()
	if m.closed || m.choice == ChoiceOff {
		m.mu.Unlock()
		return
	}
	if m.choice == ChoiceOn {
		// Preserve StateOn if an older version is already serving during an upgrade.
		if _, binErr := os.Stat(m.currentBinPath()); binErr != nil || !m.ready {
			m.state = StateError
			m.ready = false
		}
		m.mu.Unlock()
		m.notifyChange()
		m.log.Warn(msg, "event", "host_voice_install", "state", StateError, "err", err.Error())
		m.scheduleRetry()
		return
	}
	// Preload stays silent on failure (I-2822).
	m.mu.Unlock()
	m.log.Info(msg+" (preload silent)", "event", "host_voice_preload", "err", err.Error())
	m.scheduleRetry()
}

func (m *Manager) scheduleRetry() {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed || m.choice == ChoiceOff {
		return
	}
	now := m.cfg.Now()
	if m.retryStarted.IsZero() {
		m.retryStarted = now
		m.retryDelay = m.cfg.RetryInitial
	} else {
		if m.choice == "" && now.Sub(m.retryStarted) >= m.cfg.RetryWindow {
			// Background preload stops retrying after 24 h (I-2822).
			return
		}
		m.retryDelay = min(m.retryDelay*2, m.cfg.RetryMax)
	}
	if m.retryTimer != nil {
		m.retryTimer.Stop()
	}
	delay := m.retryDelay
	isPreload := m.choice == ""
	m.retryTimer = time.AfterFunc(delay, func() {
		m.mu.Lock()
		closed := m.closed
		choice := m.choice
		m.mu.Unlock()
		if closed || choice == ChoiceOff {
			return
		}
		if choice == "" {
			if m.isExpired() || !m.preloadGuardsPass() {
				return
			}
			m.beginInstall(m.baseCtx, true)
			return
		}
		if choice == ChoiceOn {
			m.beginInstall(m.baseCtx, false)
		}
	})
	_ = isPreload
}

func (m *Manager) stopRetryLocked() {
	if m.retryTimer != nil {
		m.retryTimer.Stop()
		m.retryTimer = nil
	}
}

func (m *Manager) resetRetryLocked() {
	m.stopRetryLocked()
	m.retryStarted = time.Time{}
	m.retryDelay = 0
}

func (m *Manager) setInstallOutcome(state string, ready bool) {
	m.mu.Lock()
	if m.choice != ChoiceOn || m.closed {
		m.mu.Unlock()
		return
	}
	m.state = state
	m.ready = ready
	m.mu.Unlock()
	m.notifyChange()
}

// downloadAndVerifyHex ensures versions/<HexVersion>/Hex.app/... exists and is
// SHA-256 verified, returning the version directory path without swapping current.
func (m *Manager) downloadAndVerifyHex(ctx context.Context) (string, error) {
	if err := os.MkdirAll(m.versionsDir(), 0o755); err != nil {
		return "", err
	}
	if err := m.chownDir(m.cfg.Dir); err != nil {
		return "", err
	}
	if err := m.chownDir(m.versionsDir()); err != nil {
		return "", err
	}

	verDir := filepath.Join(m.versionsDir(), m.cfg.HexVersion)
	binPath := filepath.Join(verDir, "Hex.app", "Contents", "MacOS", "hex")
	if _, err := os.Stat(binPath); err == nil {
		return verDir, nil
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, m.cfg.HexURL, nil)
	if err != nil {
		return "", err
	}
	resp, err := m.downloadClient.Do(req)
	if err != nil {
		return "", fmt.Errorf("download hex: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("download hex returned status %d", resp.StatusCode)
	}

	tmpZip, err := os.CreateTemp(m.versionsDir(), ".hex-download-*.zip")
	if err != nil {
		return "", err
	}
	tmpZipPath := tmpZip.Name()
	defer func() { _ = os.Remove(tmpZipPath) }()

	h := sha256.New()
	if _, err := io.Copy(io.MultiWriter(tmpZip, h), resp.Body); err != nil {
		_ = tmpZip.Close()
		return "", fmt.Errorf("read hex archive: %w", err)
	}
	if err := tmpZip.Close(); err != nil {
		return "", err
	}

	gotSHA := hex.EncodeToString(h.Sum(nil))
	wantSHA := strings.ToLower(strings.TrimSpace(m.cfg.HexSHA256))
	if wantSHA != "" && gotSHA != wantSHA {
		return "", fmt.Errorf("hex archive sha256 mismatch: got %s want %s", gotSHA, wantSHA)
	}

	tmpExtract := verDir + ".tmp-" + strconv.FormatInt(m.cfg.Now().UnixNano(), 10)
	_ = os.RemoveAll(tmpExtract)
	defer func() { _ = os.RemoveAll(tmpExtract) }()

	if err := extractZipSafe(tmpZipPath, tmpExtract); err != nil {
		return "", fmt.Errorf("extract hex archive: %w", err)
	}
	extractedBin := filepath.Join(tmpExtract, "Hex.app", "Contents", "MacOS", "hex")
	if _, err := os.Stat(extractedBin); err != nil {
		return "", fmt.Errorf("extracted archive missing Hex.app/Contents/MacOS/hex: %w", err)
	}
	if err := m.chownTree(tmpExtract); err != nil {
		return "", err
	}

	_ = os.RemoveAll(verDir)
	if err := os.Rename(tmpExtract, verDir); err != nil {
		return "", err
	}
	return verDir, nil
}

func (m *Manager) pruneOldVersions(keep string) {
	entries, err := os.ReadDir(m.versionsDir())
	if err != nil {
		return
	}
	for _, e := range entries {
		if e.Name() == keep || strings.HasPrefix(e.Name(), ".") {
			continue
		}
		_ = os.RemoveAll(filepath.Join(m.versionsDir(), e.Name()))
	}
}

// Evict immediately stops the Hex sidecar to release RAM (called on idle timeout
// or macOS memory_short). Installed files remain on disk so the next dictation
// wakes Hex cleanly once memory pressure clears.
func (m *Manager) Evict(reason string) {
	m.mu.Lock()
	proc := m.stopLocked()
	m.mu.Unlock()
	if proc != nil {
		_ = proc.Stop()
		m.log.Info("host voice sidecar evicted", "event", "host_voice_evict", "reason", reason)
	}
}

// Close shuts down any active install, retry timers, and the Hex sidecar.
func (m *Manager) Close() {
	m.baseCancel()
	m.mu.Lock()
	m.closed = true
	m.stopRetryLocked()
	if m.installCancel != nil {
		m.installCancel()
		m.installCancel = nil
	}
	proc := m.stopLocked()
	m.mu.Unlock()
	if proc != nil {
		_ = proc.Stop()
	}
}

func (m *Manager) stopLocked() Process {
	if m.idleTimer != nil {
		m.idleTimer.Stop()
		m.idleTimer = nil
	}
	proc := m.proc
	m.proc = nil
	m.procDone = nil
	return proc
}

func (m *Manager) resetIdleTimer() {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.proc == nil || m.closed {
		return
	}
	if m.idleTimer != nil {
		m.idleTimer.Stop()
	}
	d := m.cfg.IdleTimeout
	m.idleTimer = time.AfterFunc(d, func() {
		m.Evict("idle")
	})
}

func (m *Manager) checkOperational() error {
	m.mu.Lock()
	state := m.state
	choice := m.choice
	closed := m.closed
	cooldown := m.cooldownUntil
	m.mu.Unlock()

	if closed {
		return coded(CodeUnavailable, "host voice is shutting down")
	}
	if choice != ChoiceOn {
		return coded(CodeUnavailable, "voice dictation is not enabled on this host")
	}
	switch state {
	case StateInstalling:
		return coded(CodeInstalling, "speech engine is still installing on this host")
	case StateNoRoom:
		return coded(CodeNoRoom, "host disk is too full for the speech model")
	case StateError:
		return coded(CodeUnavailable, "speech engine failed to install on this host")
	}
	if m.cfg.MemoryShort != nil && m.cfg.MemoryShort() {
		m.Evict("memory_short")
		return coded(CodeMemoryShort, "host is short of memory; pausing voice dictation")
	}
	if !cooldown.IsZero() && m.cfg.Now().Before(cooldown) {
		return coded(CodeUnavailable, "speech engine is recovering after a crash; try again shortly")
	}
	return nil
}

func (m *Manager) ensureProcess(ctx context.Context) (Process, error) {
	m.mu.Lock()
	if m.proc != nil {
		select {
		case <-m.procDone:
			m.proc = nil
			m.procDone = nil
		default:
			p := m.proc
			m.mu.Unlock()
			return p, nil
		}
	}
	if m.closed {
		m.mu.Unlock()
		return nil, coded(CodeUnavailable, "host voice manager is closed")
	}
	m.mu.Unlock()

	bin := m.currentBinPath()
	if _, err := os.Stat(bin); err != nil {
		return nil, coded(CodeUnavailable, "speech engine binary is not installed")
	}

	for _, d := range []string{m.dataDir(), m.homeDir()} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			return nil, coded(CodeUpstream, fmt.Sprintf("prepare voice dir: %v", err))
		}
		if err := m.chownDir(d); err != nil {
			return nil, coded(CodeUpstream, fmt.Sprintf("chown voice dir: %v", err))
		}
	}

	env := []string{
		"PATH=/usr/bin:/bin:/usr/sbin:/sbin",
		"HOME=" + m.homeDir(),
		"HEX_APPLICATION_SUPPORT_DIR=" + m.dataDir(),
		"HEX_DISABLE_UPDATES=1",
		"HEX_TELEMETRY=0",
	}
	if m.cfg.RunUser != "" {
		env = append(env, "USER="+m.cfg.RunUser)
	}

	startCtx, cancel := context.WithTimeout(ctx, DefaultStartupTimeout)
	defer cancel()

	m.warmMu.Lock()
	defer m.warmMu.Unlock()

	// Re-check under warmMu so two concurrent requests don't spawn two Hex copies.
	m.mu.Lock()
	if m.proc != nil {
		select {
		case <-m.procDone:
			m.proc = nil
			m.procDone = nil
		default:
			p := m.proc
			m.mu.Unlock()
			return p, nil
		}
	}
	m.mu.Unlock()

	proc, err := m.cfg.StartProcess(startCtx, bin, env, m.cfg.RunUID, m.cfg.RunGID)
	if err != nil {
		m.recordCrash()
		return nil, coded(CodeUpstream, fmt.Sprintf("start speech engine: %v", err))
	}

	baseURL, token, apiVersion := proc.Endpoint()
	if apiVersion != 0 && apiVersion != 2 {
		_ = proc.Stop()
		m.recordCrash()
		return nil, coded(CodeUpstream, fmt.Sprintf("unsupported hex api version %d", apiVersion))
	}
	if err := m.verifyHealthV2(startCtx, baseURL, token); err != nil {
		_ = proc.Stop()
		m.recordCrash()
		return nil, coded(CodeUpstream, fmt.Sprintf("hex health check failed: %v", err))
	}

	done := make(chan struct{})
	go func() {
		_ = proc.Wait()
		close(done)
		m.mu.Lock()
		if m.proc == proc {
			m.proc = nil
			m.procDone = nil
		}
		m.mu.Unlock()
	}()

	m.mu.Lock()
	m.proc = proc
	m.procDone = done
	m.crashStreak = 0
	m.cooldownUntil = time.Time{}
	m.mu.Unlock()

	m.resetIdleTimer()
	return proc, nil
}

func (m *Manager) recordCrash() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.crashStreak++
	if m.crashStreak >= maxCrashStreak {
		shift := min(m.crashStreak-maxCrashStreak, 4)
		m.cooldownUntil = m.cfg.Now().Add(crashCooldownBase << shift)
	}
}

func (m *Manager) verifyHealthV2(ctx context.Context, baseURL, token string) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(baseURL, "/")+"/health", nil)
	if err != nil {
		return err
	}
	setLoopbackHost(req, baseURL)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := m.httpClient.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 4096))
	if err != nil {
		return err
	}
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("status %d", resp.StatusCode)
	}
	var doc struct {
		APIVersion any `json:"apiVersion"`
	}
	if json.Unmarshal(body, &doc) == nil && doc.APIVersion != nil {
		switch v := doc.APIVersion.(type) {
		case float64:
			if int(v) != 2 {
				return fmt.Errorf("unexpected apiVersion %v", v)
			}
		case string:
			if v != "2" {
				return fmt.Errorf("unexpected apiVersion %q", v)
			}
		}
	}
	return nil
}

// Warm advances the host one step based on its stored choice (DECISIONS I-2822):
//   - off: refuses.
//   - unset + missing (not expired): starts background preload if guards pass; returns ready=false.
//   - unset + prepared or expired: no-op (does not load Hex into RAM).
//   - on + missing/error/no_room: retries install in the background (used by Retry).
//   - on + prepared: spawns Hex if idle-evicted and loads the speech model.
func (m *Manager) Warm(ctx context.Context, model, language string) (WarmResult, error) {
	model = firstNonEmpty(strings.TrimSpace(model), m.cfg.Model)
	language = firstNonEmpty(strings.TrimSpace(language), m.cfg.Language)

	m.mu.Lock()
	closed := m.closed
	choice := m.choice
	state := m.state
	installing := m.installCancel != nil
	m.mu.Unlock()

	if closed {
		return WarmResult{}, coded(CodeUnavailable, "host voice is shutting down")
	}
	if choice == ChoiceOff {
		return WarmResult{}, coded(CodeUnavailable, "voice dictation is not enabled on this host")
	}

	// Unset choice: silent preload path (no RAM held at rest).
	if choice == "" {
		m.sweepExpired()
		if _, ok := m.hasPreparedMatch(); ok {
			return WarmResult{Ready: true, Model: model}, nil
		}
		if m.isExpired() {
			return WarmResult{Ready: false, Model: model}, nil
		}
		if !installing && m.preloadGuardsPass() {
			m.beginInstall(m.baseCtx, true)
		}
		return WarmResult{Ready: false, Model: model}, nil
	}

	// Explicit choice == "on": if files are missing, errored, or previously no_room,
	// kick off install/retry cleanly instead of leaving the host stuck.
	if _, ok := m.hasPreparedMatch(); !ok {
		if installing || state == StateInstalling {
			return WarmResult{Ready: false, Model: model}, nil
		}
		if !m.hasDiskRoom(MinDiskFreeBytes) {
			m.setInstallOutcome(StateNoRoom, false)
			return WarmResult{}, coded(CodeNoRoom, "host disk is too full for the speech model")
		}
		m.beginInstall(m.baseCtx, false)
		return WarmResult{Ready: false, Model: model}, nil
	}

	if err := m.checkOperational(); err != nil {
		return WarmResult{}, err
	}

	start := m.cfg.Now()
	proc, err := m.ensureProcess(ctx)
	if err != nil {
		return WarmResult{}, err
	}
	if err := m.prepareModel(ctx, proc, model, language); err != nil {
		return WarmResult{}, err
	}
	m.mu.Lock()
	wasReady := m.ready
	m.ready = true
	m.mu.Unlock()
	if !wasReady {
		m.notifyChange()
	}
	m.resetIdleTimer()
	return WarmResult{
		Ready:  true,
		Model:  model,
		WarmMS: m.cfg.Now().Sub(start).Milliseconds(),
	}, nil
}

// Transcribe sends raw 16 kHz mono WAV bytes to the pinned Hex sidecar.
func (m *Manager) Transcribe(ctx context.Context, wav []byte, model, language string) (TranscribeResult, error) {
	if err := m.checkOperational(); err != nil {
		return TranscribeResult{}, err
	}
	if len(wav) > MaxAudioBytes {
		return TranscribeResult{}, coded(CodeTooLarge, "recording is too long to transcribe")
	}
	if !isValidWavHeader(wav) {
		return TranscribeResult{}, coded(CodeInvalidAudio, "audio payload must be a valid WAV recording")
	}
	model = firstNonEmpty(strings.TrimSpace(model), m.cfg.Model)
	language = firstNonEmpty(strings.TrimSpace(language), m.cfg.Language)

	select {
	case m.sem <- struct{}{}:
		defer func() { <-m.sem }()
	default:
		return TranscribeResult{}, coded(CodeBusy, "voice transcription is busy on this host")
	}

	proc, err := m.ensureProcess(ctx)
	if err != nil {
		return TranscribeResult{}, err
	}

	start := m.cfg.Now()
	res, status, code, err := m.postTranscription(ctx, proc, wav, model, language)
	if err != nil && status == http.StatusConflict && code == "model-not-ready" {
		if perr := m.prepareModel(ctx, proc, model, language); perr != nil {
			return TranscribeResult{}, perr
		}
		start = m.cfg.Now()
		res, _, _, err = m.postTranscription(ctx, proc, wav, model, language)
	}
	if err != nil {
		return TranscribeResult{}, err
	}

	m.resetIdleTimer()
	// Privacy invariant: log only sizes and timings, never transcript text.
	m.log.Info("host voice transcribed",
		"event", "host_voice_transcribe",
		"audio_bytes", len(wav),
		"duration_ms", res.DurationMS,
		"inference_ms", m.cfg.Now().Sub(start).Milliseconds(),
		"model", model,
	)
	return TranscribeResult{
		Transcript:  strings.TrimSpace(res.Transcript),
		DurationMS:  res.DurationMS,
		InferenceMS: m.cfg.Now().Sub(start).Milliseconds(),
		Model:       model,
	}, nil
}

type hexTranscriptionResult struct {
	Transcript string `json:"transcript"`
	DurationMS int64  `json:"durationMs"`
}

func (m *Manager) prepareModel(ctx context.Context, proc Process, model, language string) error {
	m.warmMu.Lock()
	defer m.warmMu.Unlock()

	baseURL, token, _ := proc.Endpoint()
	warmCtx, cancel := context.WithTimeout(ctx, m.cfg.WarmTimeout)
	defer cancel()

	endpoint := fmt.Sprintf("%s/models/%s/prepare?language=%s",
		strings.TrimRight(baseURL, "/"),
		url.PathEscape(model),
		url.QueryEscape(language),
	)
	req, err := http.NewRequestWithContext(warmCtx, http.MethodPost, endpoint, nil)
	if err != nil {
		return coded(CodeUpstream, "build model prepare request")
	}
	setLoopbackHost(req, baseURL)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	req.Header.Set("Accept", "text/event-stream, application/json")
	resp, err := m.httpClient.Do(req)
	if err != nil {
		return coded(CodeUpstream, "could not reach speech engine")
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode == http.StatusConflict {
		return nil // another prepare already in flight
	}
	if resp.StatusCode != http.StatusOK {
		return coded(CodeUpstream, fmt.Sprintf("speech model prepare returned status %d", resp.StatusCode))
	}

	scanner := bufio.NewScanner(io.LimitReader(resp.Body, 1<<20))
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if !strings.HasPrefix(line, "data:") {
			continue
		}
		payload := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
		var ev struct {
			Type string `json:"type"`
			Code string `json:"code"`
		}
		if json.Unmarshal([]byte(payload), &ev) == nil {
			if ev.Type == "error" || ev.Type == "failed" {
				if ev.Code != "" {
					return coded(CodeUpstream, fmt.Sprintf("speech model prepare failed: %s", ev.Code))
				}
				return coded(CodeUpstream, "speech model prepare failed")
			}
			if ev.Type == "ok" || ev.Type == "ready" || ev.Type == "done" {
				break
			}
		}
	}
	return nil
}

func (m *Manager) postTranscription(ctx context.Context, proc Process, wav []byte, model, language string) (hexTranscriptionResult, int, string, error) {
	baseURL, token, _ := proc.Endpoint()
	reqCtx, cancel := context.WithTimeout(ctx, m.cfg.TranscribeTimeout)
	defer cancel()

	endpoint := fmt.Sprintf("%s/transcriptions?model=%s&language=%s",
		strings.TrimRight(baseURL, "/"),
		url.PathEscape(model),
		url.QueryEscape(language),
	)
	req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, endpoint, bytes.NewReader(wav))
	if err != nil {
		return hexTranscriptionResult{}, 0, "", coded(CodeUpstream, "build transcription request")
	}
	setLoopbackHost(req, baseURL)
	req.ContentLength = int64(len(wav))
	req.Header.Set("Content-Type", "audio/wav")
	req.Header.Set("Accept", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}

	resp, err := m.httpClient.Do(req)
	if err != nil {
		return hexTranscriptionResult{}, http.StatusBadGateway, "", coded(CodeUpstream, "could not reach speech engine")
	}
	defer func() { _ = resp.Body.Close() }()

	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return hexTranscriptionResult{}, http.StatusBadGateway, "", coded(CodeUpstream, "could not read speech engine response")
	}
	if resp.StatusCode != http.StatusOK {
		var hexErr struct {
			Error string `json:"error"`
			Code  string `json:"code"`
		}
		_ = json.Unmarshal(body, &hexErr)
		code := firstNonEmpty(hexErr.Code, hexErr.Error)
		switch resp.StatusCode {
		case http.StatusTooManyRequests:
			return hexTranscriptionResult{}, resp.StatusCode, code, coded(CodeBusy, "speech engine is busy")
		case http.StatusConflict:
			return hexTranscriptionResult{}, resp.StatusCode, code, coded(CodeUpstream, "speech model is not loaded")
		case http.StatusRequestEntityTooLarge:
			return hexTranscriptionResult{}, resp.StatusCode, code, coded(CodeTooLarge, "recording is too long")
		default:
			return hexTranscriptionResult{}, resp.StatusCode, code, coded(CodeUpstream, fmt.Sprintf("speech engine failed (status %d)", resp.StatusCode))
		}
	}

	var out hexTranscriptionResult
	if err := json.Unmarshal(body, &out); err != nil {
		return hexTranscriptionResult{}, http.StatusBadGateway, "", coded(CodeUpstream, "invalid response from speech engine")
	}
	return out, http.StatusOK, "", nil
}

func (m *Manager) writePrepared() error {
	pm := preparedMarker{
		HexVersion: m.cfg.HexVersion,
		Model:      m.cfg.Model,
		PreparedAt: m.cfg.Now().UTC(),
	}
	b, err := json.Marshal(pm)
	if err != nil {
		return err
	}
	return m.writeMarkerFile(m.preparedPath(), string(b)+"\n")
}

func (m *Manager) writeChoice(choice string) error {
	return m.writeMarkerFile(m.choicePath(), choice+"\n")
}

func (m *Manager) writeMarkerFile(path, content string) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".voice-tmp-*")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(f.Name()) }()
	if _, err := f.WriteString(content); err != nil {
		_ = f.Close()
		return err
	}
	if err := errors.Join(f.Sync(), f.Close()); err != nil {
		return err
	}
	if err := os.Rename(f.Name(), path); err != nil {
		return err
	}
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer func() { _ = d.Close() }()
	return d.Sync()
}

func (m *Manager) notifyChange() {
	if m.cfg.OnChange != nil {
		m.cfg.OnChange()
	}
}

func (m *Manager) chownDir(path string) error {
	if m.cfg.RunUID <= 0 || os.Getuid() != 0 {
		return nil
	}
	return os.Chown(path, m.cfg.RunUID, m.cfg.RunGID)
}

func (m *Manager) chownTree(root string) error {
	if m.cfg.RunUID <= 0 || os.Getuid() != 0 {
		return nil
	}
	return filepath.Walk(root, func(p string, _ os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		return os.Lchown(p, m.cfg.RunUID, m.cfg.RunGID)
	})
}

func setLoopbackHost(req *http.Request, baseURL string) {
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
