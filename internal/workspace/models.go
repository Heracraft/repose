package workspace

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

const (
	// modelDiscoveryTTL bounds the freshness window of cached CLI model discovery
	// snapshots in ModelDiscovery; no other operation reads this constant.
	modelDiscoveryTTL = 5 * time.Minute

	// modelDiscoveryRetryTTL bounds the shorter retry window when one or more
	// installed CLIs failed transiently during a probe so recovery does not wait
	// the full 5-minute TTL.
	modelDiscoveryRetryTTL = 30 * time.Second

	// modelProbeTimeout bounds a single CLI model-list subprocess invocation via
	// exec.CommandContext in ModelDiscovery. Warm isolated runs take ~115ms-1.2s,
	// but cold-start parallel probes (especially agy starting its embedded
	// language server, reconciling SQLite, and fetching models over HTTPS) can
	// exceed 4s and get SIGKILLed; 15s gives cold boots plenty of headroom while
	// still bounding hung CLIs. No other operation reads this constant.
	modelProbeTimeout = 15 * time.Second

	// cliVersionProbeTimeout bounds a single `<agent> --version` subprocess
	// invocation used to filter catalog models whose minimum CLI version exceeds
	// the installed binary; no other operation reads this constant.
	cliVersionProbeTimeout = 3 * time.Second

	// modelProbeWaitDelay bounds how long cmd.Wait waits for stdout pipes to close
	// after killing a timed-out probe process group, preventing detached child
	// processes from stalling probe completion.
	modelProbeWaitDelay = 500 * time.Millisecond

	// maxModelProbeOutput caps stdout read from a single CLI model-list probe so
	// an unexpected burst cannot grow memory unboundedly.
	maxModelProbeOutput = 4 << 20

	// modelDiskCacheMaxAge bounds how long persisted last-known-good catalogs in
	// ~/.cache/repose/workspace-models-cache.json remain eligible across
	// repose-workspace idle restarts.
	modelDiskCacheMaxAge = 7 * 24 * time.Hour

	// maxDiskModelCacheBytes caps reads of the persisted model cache file.
	maxDiskModelCacheBytes = 2 << 20

	// agyDirectLibexecBin is the guest image's direct agy shim that skips bash
	// wrapper setup and devshell loading when running non-interactive probes.
	agyDirectLibexecBin = "/usr/local/libexec/repose/agents/agy"
	// agyWrapperBin is that wrapper, the agy a guest's PATH finds.
	agyWrapperBin = "/usr/local/bin/agy"
	// claudeDirectLibexecBin is the guest image's direct claude shim that skips
	// bash wrapper setup and devshell loading when probing --version.
	claudeDirectLibexecBin = "/usr/local/libexec/repose/agents/claude"
	// claudeWrapperBin is the claude wrapper on a guest's PATH.
	claudeWrapperBin = "/usr/local/bin/claude"
	// codexDirectLibexecBin is the guest image's direct codex shim.
	codexDirectLibexecBin = "/usr/local/libexec/repose/agents/codex"
	// codexWrapperBin is the codex wrapper on a guest's PATH.
	codexWrapperBin = "/usr/local/bin/codex"
)

type agentSpec struct {
	kind  AgentKind
	label string
	bin   string
}

var canonicalAgentSpecs = []agentSpec{
	{kind: AgentClaude, label: "Claude Code", bin: "claude"},
	{kind: AgentCodex, label: "Codex", bin: "codex"},
	{kind: AgentAgy, label: "Antigravity", bin: "agy"},
	{kind: AgentGemini, label: "Gemini CLI", bin: "gemini"},
	{kind: AgentOpenCode, label: "opencode", bin: "opencode"},
	{kind: AgentPi, label: "pi", bin: "pi"},
}

type modelProbeFlight struct {
	gen  uint64
	done chan struct{}
	res  []AgentOption
}

type cliVersionCacheEntry struct {
	target  string
	modNano int64
	size    int64
	version string
}

// ModelDiscovery probes installed agent CLIs in parallel to discover live
// available models and default model preferences, with coalesced 5-minute TTL
// caching and per-agent last-known-good fallback.
type ModelDiscovery struct {
	homeDir      string
	cacheTTL     time.Duration
	retryTTL     time.Duration
	probeTimeout time.Duration
	nowFn        func() time.Time
	lookPathFn   func(string) (string, error)
	runCmdFn     func(ctx context.Context, bin string, args ...string) ([]byte, error)
	cliVersionFn func(ctx context.Context, bin string) string

	mu                sync.Mutex
	cached            []AgentOption
	cachedAt          time.Time
	cachedTTL         time.Duration
	hasCached         bool
	diskLoaded        bool
	seededFromDisk    bool
	degradedStreak    int
	gen               uint64
	lastGood          map[AgentKind]AgentOption
	inFlight          *modelProbeFlight
	claudeFingerprint string
	configFingerprint string
	versionCache      map[string]cliVersionCacheEntry
	onUpdated         func([]AgentOption)
}

// NewModelDiscovery creates a ModelDiscovery scoped to homeDir (defaulting to
// the current user's home directory).
func NewModelDiscovery(homeDir string) *ModelDiscovery {
	if homeDir == "" {
		homeDir, _ = os.UserHomeDir()
	}
	return &ModelDiscovery{
		homeDir:      homeDir,
		cacheTTL:     modelDiscoveryTTL,
		retryTTL:     modelDiscoveryRetryTTL,
		probeTimeout: modelProbeTimeout,
		nowFn:        time.Now,
		lookPathFn:   exec.LookPath,
		runCmdFn:     runModelProbeCommand,
		lastGood:     make(map[AgentKind]AgentOption),
		versionCache: make(map[string]cliVersionCacheEntry),
	}
}

var defaultModels = NewModelDiscovery("")

// DiscoverAgents discovers all 6 agent CLIs and their live models using the
// package-level cached ModelDiscovery instance.
func DiscoverAgents() []AgentOption {
	return defaultModels.Discover(context.Background())
}

// defaultModelForAgent returns the best available default model for agent
// without blocking transcript scanning on slow subprocess probes.
func defaultModelForAgent(a AgentKind) string {
	return defaultModels.DefaultModelFast(a)
}

// Warm pre-populates the model cache asynchronously; intended to be launched
// in a goroutine from Server.StartWatchers so the first /agents request is fast.
func (md *ModelDiscovery) Warm(ctx context.Context) {
	if md == nil {
		return
	}
	if ctx == nil {
		ctx = context.Background()
	}
	_ = md.Discover(ctx)
}

// saved reports whether an earlier daemon left its list on the disk.
func (md *ModelDiscovery) saved() bool {
	md.mu.Lock()
	defer md.mu.Unlock()
	md.loadDiskCacheLocked(md.nowFn())
	return md.hasCached || md.seededFromDisk && len(md.lastGood) > 0
}

// SetOnUpdated registers a callback invoked when a completed probe updates the
// discovered agent catalog relative to the previous snapshot.
func (md *ModelDiscovery) SetOnUpdated(fn func([]AgentOption)) {
	if md == nil {
		return
	}
	md.mu.Lock()
	md.onUpdated = fn
	md.mu.Unlock()
}

// Invalidate clears the cached model snapshot so the next Discover re-probes
// live CLI models while preserving lastGood entries solely as error fallbacks.
func (md *ModelDiscovery) Invalidate() {
	if md == nil {
		return
	}
	md.mu.Lock()
	md.gen++
	md.hasCached = false
	md.seededFromDisk = false
	md.cached = nil
	md.cachedTTL = 0
	md.degradedStreak = 0
	md.inFlight = nil
	md.claudeFingerprint = ""
	md.configFingerprint = ""
	clear(md.versionCache)
	md.mu.Unlock()
}

// InvalidateAgent clears the cached model snapshot and drops any cached
// last-known-good catalog for agent (for example after logging into a new
// account or swapping an agent CLI binary) so stale or cross-account entries
// cannot resurface on fallback.
func (md *ModelDiscovery) InvalidateAgent(agent AgentKind) {
	if md == nil {
		return
	}
	md.mu.Lock()
	md.gen++
	md.hasCached = false
	md.seededFromDisk = false
	md.cached = nil
	md.cachedTTL = 0
	md.degradedStreak = 0
	md.inFlight = nil
	md.claudeFingerprint = ""
	md.configFingerprint = ""
	clear(md.versionCache)
	delete(md.lastGood, agent)
	var diskSnap map[AgentKind]AgentOption
	var savedAt time.Time
	homeDir := md.homeDir
	if homeDir != "" {
		if len(md.lastGood) > 0 {
			diskSnap = cloneAgentOptionMap(md.lastGood)
			savedAt = md.nowFn()
		}
	}
	md.mu.Unlock()
	if homeDir != "" {
		if len(diskSnap) > 0 {
			saveModelDiskCache(homeDir, savedAt, diskSnap)
		} else {
			_ = os.Remove(modelDiskCachePath(homeDir))
		}
	}
}

// RefreshIfClaudeCatalogChanged starts a background re-probe when Claude's
// on-disk model catalog or config files changed since the last probe.
func (md *ModelDiscovery) RefreshIfClaudeCatalogChanged() bool {
	if md == nil || md.homeDir == "" {
		return false
	}
	fp := claudeCatalogFingerprint(md.homeDir)
	md.mu.Lock()
	defer md.mu.Unlock()
	if md.hasCached && fp == md.claudeFingerprint {
		return false
	}
	if !md.hasCached && fp == "" {
		return false
	}
	md.gen++
	md.hasCached = false
	md.cachedTTL = 0
	md.inFlight = nil
	md.ensureFlightLocked()
	return true
}

// Discover returns all 6 canonical agent options with live discovered models,
// serving from the 5-minute TTL cache when fresh and coalescing concurrent
// probe runs.
func (md *ModelDiscovery) Discover(ctx context.Context) []AgentOption {
	return md.discover(ctx, false)
}

// DiscoverSWR returns cached agent options immediately when any prior snapshot
// exists and refreshes stale snapshots asynchronously in the background so UI
// loads never block on multi-second CLI subprocess probes.
func (md *ModelDiscovery) DiscoverSWR(ctx context.Context) []AgentOption {
	return md.discover(ctx, true)
}

// Snapshot returns the currently cached or disk-seeded agent catalog without
// blocking on CLI subprocess probes, safe to invoke from lock-sensitive paths.
func (md *ModelDiscovery) Snapshot() []AgentOption {
	if md == nil {
		return nil
	}
	md.mu.Lock()
	defer md.mu.Unlock()
	now := md.nowFn()
	if md.hasCached && len(md.cached) > 0 {
		return normalizeAgents(cloneAgentOptions(md.cached))
	}
	md.loadDiskCacheLocked(now)
	if md.seededFromDisk && len(md.lastGood) > 0 {
		return normalizeAgents(md.buildFallbackFromLastGoodLocked())
	}
	return nil
}

func (md *ModelDiscovery) discover(ctx context.Context, allowStale bool) []AgentOption {
	if md == nil {
		return normalizeAgents(nil)
	}
	if ctx == nil {
		ctx = context.Background()
	}

	md.mu.Lock()
	now := md.nowFn()
	md.loadDiskCacheLocked(now)
	if md.cacheFreshLocked(now) {
		out := cloneAgentOptions(md.cached)
		md.mu.Unlock()
		return normalizeAgents(out)
	}
	if allowStale && md.hasCached {
		stale := cloneAgentOptions(md.cached)
		md.ensureFlightLocked()
		md.mu.Unlock()
		return normalizeAgents(stale)
	}
	if allowStale && md.seededFromDisk && len(md.lastGood) > 0 {
		stale := md.buildFallbackFromLastGoodLocked()
		md.ensureFlightLocked()
		md.mu.Unlock()
		return normalizeAgents(stale)
	}
	if ctx.Err() != nil {
		md.mu.Unlock()
		return md.fallbackAllFromState()
	}

	flight := md.ensureFlightLocked()
	md.mu.Unlock()

	select {
	case <-flight.done:
		return normalizeAgents(cloneAgentOptions(flight.res))
	case <-ctx.Done():
		return md.fallbackAllFromState()
	}
}

func (md *ModelDiscovery) ensureFlightLocked() *modelProbeFlight {
	flight := md.inFlight
	if flight != nil && flight.gen == md.gen {
		return flight
	}
	startGen := md.gen
	flight = &modelProbeFlight{
		gen:  startGen,
		done: make(chan struct{}),
	}
	md.inFlight = flight
	probeTimeout := md.probeTimeout
	if probeTimeout <= 0 {
		probeTimeout = modelProbeTimeout
	}
	flightTimeout := probeTimeout + 2*time.Second
	go func(f *modelProbeFlight, gen uint64, timeout time.Duration) {
		probeCtx, cancel := context.WithTimeout(context.Background(), timeout)
		defer cancel()

		claudeFP := claudeCatalogFingerprint(md.homeDir)
		cfgFP := md.computeConfigFingerprint()
		results, liveOK := md.probeAll(probeCtx)

		md.mu.Lock()
		prevCached := cloneAgentOptions(md.cached)
		anyInstalledFailed := false
		updatedLastGood := false
		for i, opt := range results {
			if opt.Installed {
				if liveOK[i] && len(opt.Models) > 0 {
					clean := cloneAgentOption(opt)
					clean.Degraded = false
					md.lastGood[opt.Kind] = clean
					updatedLastGood = true
				} else if !liveOK[i] {
					anyInstalledFailed = true
				}
			}
		}
		var diskSnap map[AgentKind]AgentOption
		var savedAt time.Time
		if updatedLastGood && md.homeDir != "" {
			diskSnap = cloneAgentOptionMap(md.lastGood)
			savedAt = md.nowFn()
		}
		f.res = results
		var notifyFn func([]AgentOption)
		var notifySnap []AgentOption
		if md.gen == gen {
			ttl := md.cacheTTL
			if anyInstalledFailed {
				md.degradedStreak++
				retry := md.retryTTL
				if retry <= 0 {
					retry = modelDiscoveryRetryTTL
				}
				// Exponentially back off repeated degraded probes (30s -> 60s -> 2m -> 5m)
				// so permanently unauthenticated CLIs do not thrash subprocess probes forever.
				shift := md.degradedStreak - 1
				if shift > 4 {
					shift = 4
				}
				backoff := retry << shift
				if ttl > 0 && backoff > ttl {
					backoff = ttl
				}
				if ttl <= 0 || backoff < ttl {
					ttl = backoff
				}
			} else {
				md.degradedStreak = 0
			}
			md.cached = cloneAgentOptions(results)
			md.cachedAt = md.nowFn()
			md.cachedTTL = ttl
			md.hasCached = true
			md.seededFromDisk = false
			md.claudeFingerprint = claudeFP
			md.configFingerprint = cfgFP
			if md.onUpdated != nil && !agentCatalogEqual(prevCached, results) {
				notifyFn = md.onUpdated
				notifySnap = normalizeAgents(cloneAgentOptions(results))
			}
		}
		if md.inFlight == f {
			md.inFlight = nil
		}
		md.mu.Unlock()
		if len(diskSnap) > 0 {
			saveModelDiskCache(md.homeDir, savedAt, diskSnap)
		}
		close(f.done)
		if notifyFn != nil {
			notifyFn(notifySnap)
		}
	}(flight, startGen, flightTimeout)
	return flight
}

// DefaultModel returns the live discovered default model for agent, checking
// the fresh cache first and probing only the requested agent if the cache is cold.
func (md *ModelDiscovery) DefaultModel(ctx context.Context, agent AgentKind) string {
	if md == nil {
		return minimalFallbackDefault(agent)
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if m := md.cachedDefaultFor(agent); m != "" {
		return m
	}
	if spec, ok := agentSpecFor(agent); ok {
		opt, liveOK := md.probeOne(ctx, spec)
		if opt.Installed && liveOK && len(opt.Models) > 0 {
			md.mu.Lock()
			md.lastGood[opt.Kind] = cloneAgentOption(opt)
			md.mu.Unlock()
		}
		if opt.DefaultModel != "" {
			return opt.DefaultModel
		}
	}
	return minimalFallbackDefault(agent)
}

// DefaultModelFast returns the default model for agent without spawning slow
// subprocess probes: it reads the fresh cache, or for Claude reads the local
// disk catalog (<2ms), or overlays local config-file defaults / lastGood while
// kicking off a background SWR refresh so stale caches converge (I-2813).
func (md *ModelDiscovery) DefaultModelFast(agent AgentKind) string {
	if md == nil {
		return minimalFallbackDefault(agent)
	}
	if m := md.cachedDefaultFor(agent); m != "" {
		return m
	}
	if agent == AgentClaude {
		if spec, ok := agentSpecFor(AgentClaude); ok {
			opt, liveOK := md.probeOne(context.Background(), spec)
			md.mu.Lock()
			if opt.Installed && liveOK && len(opt.Models) > 0 {
				md.lastGood[AgentClaude] = cloneAgentOption(opt)
			}
			md.mergeCachedAgentLocked(opt)
			if md.hasCached || md.seededFromDisk {
				md.ensureFlightLocked()
			}
			md.mu.Unlock()
			if opt.DefaultModel != "" {
				return opt.DefaultModel
			}
		}
	}
	md.mu.Lock()
	md.loadDiskCacheLocked(md.nowFn())
	lg, hasLG := md.lastGood[agent]
	if md.hasCached || md.seededFromDisk {
		md.ensureFlightLocked()
	}
	md.mu.Unlock()
	if cfgDef := readAgentConfigDefault(md.homeDir, agent); cfgDef != "" {
		return cfgDef
	}
	if hasLG && lg.DefaultModel != "" {
		return lg.DefaultModel
	}
	return minimalFallbackDefault(agent)
}

// AgentsForResolve returns an up-to-date agent catalog suitable for resolving
// defaults and model IDs during thread creation, delegation, and model listing
// without letting expired caches or 7-day-old disk snapshots pin stale models
// (DECISIONS I-2813).
func (md *ModelDiscovery) AgentsForResolve(ctx context.Context, agent AgentKind) []AgentOption {
	if md == nil {
		return normalizeAgents(nil)
	}
	if ctx == nil {
		ctx = context.Background()
	}

	md.mu.Lock()
	now := md.nowFn()
	md.loadDiskCacheLocked(now)
	if md.cacheFreshLocked(now) && len(md.cached) > 0 {
		out := cloneAgentOptions(md.cached)
		md.mu.Unlock()
		return normalizeAgents(out)
	}
	var base []AgentOption
	if md.hasCached && len(md.cached) > 0 {
		base = cloneAgentOptions(md.cached)
	} else if md.seededFromDisk && len(md.lastGood) > 0 {
		base = md.buildFallbackFromLastGoodLocked()
	}
	md.mu.Unlock()

	// Completely cold daemon and caller wants the full catalog: run Discover.
	if len(base) == 0 && agent == "" {
		return md.Discover(ctx)
	}

	// Claude discovery reads local files only (<2ms); always refresh it when
	// the cache is not fresh so new catalogs or upgraded binaries take effect
	// immediately instead of returning stale disk snapshots.
	if agent == AgentClaude || agent == "" {
		if spec, ok := agentSpecFor(AgentClaude); ok {
			opt, liveOK := md.probeOne(ctx, spec)
			md.mu.Lock()
			if opt.Installed && liveOK && len(opt.Models) > 0 {
				md.lastGood[AgentClaude] = cloneAgentOption(opt)
			}
			md.mergeCachedAgentLocked(opt)
			md.ensureFlightLocked()
			md.mu.Unlock()
			base = replaceOrAppendAgentOption(base, opt)
		}
		if len(base) > 0 {
			applyLocalConfigDefaultsToCatalog(md.homeDir, base)
			return normalizeAgents(base)
		}
	}

	// Specific non-Claude agent: if we have a cached/disk catalog for it,
	// return immediately with any fresh local config-file default overlaid and
	// trigger a background refresh; if completely cold, probe just this agent.
	if agent != "" {
		hasTarget := false
		for _, opt := range base {
			if opt.Kind == agent && len(opt.Models) > 0 {
				hasTarget = true
				break
			}
		}
		if !hasTarget {
			if spec, ok := agentSpecFor(agent); ok {
				opt, liveOK := md.probeOne(ctx, spec)
				md.mu.Lock()
				if opt.Installed && liveOK && len(opt.Models) > 0 {
					md.lastGood[opt.Kind] = cloneAgentOption(opt)
				}
				md.mergeCachedAgentLocked(opt)
				md.ensureFlightLocked()
				md.mu.Unlock()
				base = replaceOrAppendAgentOption(base, opt)
				return normalizeAgents(base)
			}
		}
		md.mu.Lock()
		md.ensureFlightLocked()
		md.mu.Unlock()
		applyLocalConfigDefaultsToCatalog(md.homeDir, base)
		return normalizeAgents(base)
	}

	return md.DiscoverSWR(ctx)
}

func (md *ModelDiscovery) mergeCachedAgentLocked(opt AgentOption) {
	if !md.hasCached || len(md.cached) == 0 {
		return
	}
	for i := range md.cached {
		if md.cached[i].Kind == opt.Kind {
			md.cached[i] = cloneAgentOption(opt)
			return
		}
	}
}

func replaceOrAppendAgentOption(list []AgentOption, opt AgentOption) []AgentOption {
	for i := range list {
		if list[i].Kind == opt.Kind {
			list[i] = cloneAgentOption(opt)
			return list
		}
	}
	return append(list, cloneAgentOption(opt))
}

func readAgentConfigDefault(homeDir string, agent AgentKind) string {
	if homeDir == "" {
		return ""
	}
	switch agent {
	case AgentCodex:
		if data, err := os.ReadFile(filepath.Join(homeDir, ".codex", "config.toml")); err == nil {
			if m := parseCodexConfigModel(data); isSafeModelArg(m) {
				return m
			}
		}
	case AgentOpenCode:
		if data, err := os.ReadFile(filepath.Join(homeDir, ".config", "opencode", "opencode.json")); err == nil {
			if m := parseOpenCodeConfigModel(data); isSafeModelArg(m) {
				return m
			}
		}
	case AgentPi:
		if data, err := os.ReadFile(filepath.Join(homeDir, ".pi", "agent", "settings.json")); err == nil {
			st := parsePiSettings(data)
			if d := piDefaultFromSettings(st, nil); isSafePiModelArg(d) {
				return d
			}
		}
	}
	return ""
}

func applyLocalConfigDefaultsToCatalog(homeDir string, agents []AgentOption) {
	if homeDir == "" {
		return
	}
	for i := range agents {
		if !agents[i].Installed {
			continue
		}
		switch agents[i].Kind {
		case AgentCodex:
			if cfg := readAgentConfigDefault(homeDir, AgentCodex); cfg != "" {
				agents[i].Models = ensureModelPresent(agents[i].Models, cfg, cfg, "openai")
				agents[i].DefaultModel = cfg
			}
		case AgentOpenCode:
			if cfg := readAgentConfigDefault(homeDir, AgentOpenCode); cfg != "" {
				prov, modPart, hasSlash := strings.Cut(cfg, "/")
				label := cfg
				if hasSlash && prov != "" && modPart != "" {
					label = modPart
				} else {
					prov = ""
				}
				agents[i].Models = ensureModelPresent(agents[i].Models, cfg, label, prov)
				agents[i].DefaultModel = cfg
			}
		case AgentPi:
			if data, err := os.ReadFile(filepath.Join(homeDir, ".pi", "agent", "settings.json")); err == nil {
				st := parsePiSettings(data)
				if d := piDefaultFromSettings(st, agents[i].Models); isSafePiModelArg(d) {
					prov, modPart, hasSlash := strings.Cut(d, "/")
					label := d
					if hasSlash && prov != "" && modPart != "" {
						label = modPart
					} else {
						prov = ""
					}
					agents[i].Models = ensureModelPresent(agents[i].Models, d, label, prov)
					agents[i].DefaultModel = d
				}
			}
		}
	}
}

func (md *ModelDiscovery) cacheFreshLocked(now time.Time) bool {
	if !md.hasCached {
		return false
	}
	if md.homeDir != "" && claudeCatalogFingerprint(md.homeDir) != md.claudeFingerprint {
		return false
	}
	if md.configFingerprint != "" && md.computeConfigFingerprint() != md.configFingerprint {
		return false
	}
	ttl := md.cachedTTL
	if ttl <= 0 {
		ttl = md.cacheTTL
	}
	return now.Sub(md.cachedAt) < ttl
}

func (md *ModelDiscovery) cachedDefaultFor(agent AgentKind) string {
	md.mu.Lock()
	defer md.mu.Unlock()
	if !md.cacheFreshLocked(md.nowFn()) {
		return ""
	}
	for _, opt := range md.cached {
		if opt.Kind == agent {
			return opt.DefaultModel
		}
	}
	return ""
}

func (md *ModelDiscovery) fallbackAllFromState() []AgentOption {
	md.mu.Lock()
	defer md.mu.Unlock()
	md.loadDiskCacheLocked(md.nowFn())
	return normalizeAgents(md.buildFallbackFromLastGoodLocked())
}

func (md *ModelDiscovery) buildFallbackFromLastGoodLocked() []AgentOption {
	out := make([]AgentOption, 0, len(canonicalAgentSpecs))
	for _, sp := range canonicalAgentSpecs {
		_, err := md.lookPathFn(sp.bin)
		installed := err == nil
		if installed {
			if lg, ok := md.lastGood[sp.kind]; ok && len(lg.Models) > 0 {
				cloned := cloneAgentOption(lg)
				cloned.Installed = true
				cloned.Degraded = true
				out = append(out, cloned)
				continue
			}
		}
		opt := AgentOption{
			Kind:      sp.kind,
			Label:     sp.label,
			Installed: installed,
			Degraded:  installed,
			Models:    []AgentModelOption{},
		}
		if installed {
			fbModels, fbDef := minimalFallbackModels(sp.kind)
			opt.Models = applyModelCapabilities(sp.kind, fbModels)
			opt.DefaultModel = fbDef
		}
		out = append(out, opt)
	}
	return out
}

func (md *ModelDiscovery) probeAll(ctx context.Context) ([]AgentOption, []bool) {
	results := make([]AgentOption, len(canonicalAgentSpecs))
	liveOK := make([]bool, len(canonicalAgentSpecs))

	var wg sync.WaitGroup
	for i, sp := range canonicalAgentSpecs {
		wg.Add(1)
		go func(idx int, spec agentSpec) {
			defer wg.Done()
			opt, ok := md.probeOne(ctx, spec)
			results[idx] = opt
			liveOK[idx] = ok
		}(i, sp)
	}
	wg.Wait()
	return results, liveOK
}

func (md *ModelDiscovery) probeOne(ctx context.Context, spec agentSpec) (AgentOption, bool) {
	opt := AgentOption{
		Kind:      spec.kind,
		Label:     spec.label,
		Installed: false,
		Models:    []AgentModelOption{},
	}

	if _, err := md.lookPathFn(spec.bin); err != nil {
		return opt, false
	}
	opt.Installed = true

	var (
		models       []AgentModelOption
		def          string
		installedVer string
		versionGated []VersionGatedModel
		ok           bool
	)
	switch spec.kind {
	case AgentClaude:
		models, def, installedVer, versionGated, ok = md.probeClaudeDetailed(ctx)
	case AgentCodex:
		models, def, installedVer, versionGated, ok = md.probeCodexDetailed(ctx)
	case AgentAgy:
		models, def, ok = md.probeAgy(ctx)
	case AgentGemini:
		models, def, ok = md.probeGemini(ctx)
	case AgentOpenCode:
		models, def, ok = md.probeOpenCode(ctx)
	case AgentPi:
		models, def, ok = md.probePi(ctx)
	}
	opt.InstalledVersion = installedVer
	opt.VersionGated = versionGated

	if ok && len(models) > 0 {
		opt.Models = applyModelCapabilities(spec.kind, models)
		if def == "" {
			def = models[0].ID
		}
		opt.DefaultModel = def
		return opt, true
	}

	// Probe failed or returned no models for an installed binary:
	// fall back cleanly to lastGood -> recent local transcripts -> minimal safe default.
	opt.Degraded = true
	md.mu.Lock()
	md.loadDiskCacheLocked(md.nowFn())
	lg, hasLG := md.lastGood[spec.kind]
	md.mu.Unlock()
	if hasLG && len(lg.Models) > 0 {
		opt.Models = applyModelCapabilities(spec.kind, cloneModelSlice(lg.Models))
		opt.DefaultModel = lg.DefaultModel
		if opt.DefaultModel == "" {
			opt.DefaultModel = opt.Models[0].ID
		}
		return opt, false
	}

	if trModels := scanRecentTranscriptModels(md.homeDir, spec.kind); len(trModels) > 0 {
		opt.Models = applyModelCapabilities(spec.kind, trModels)
		if def != "" {
			opt.DefaultModel = def
		} else {
			opt.DefaultModel = trModels[0].ID
		}
		return opt, false
	}

	if def != "" {
		prov := providerFromModelID(spec.kind, def)
		label := def
		if (spec.kind == AgentOpenCode || spec.kind == AgentPi) && prov != "" {
			label = strings.TrimPrefix(def, prov+"/")
		}
		opt.Models = applyModelCapabilities(spec.kind, []AgentModelOption{{ID: def, Label: label, Provider: prov, Section: "main"}})
		opt.DefaultModel = def
		return opt, false
	}

	fbModels, fbDef := minimalFallbackModels(spec.kind)
	opt.Models = applyModelCapabilities(spec.kind, fbModels)
	opt.DefaultModel = fbDef
	return opt, false
}

// ---------- Per-CLI Probes ----------

func (md *ModelDiscovery) probeClaude() ([]AgentModelOption, string, bool) {
	return md.probeClaudeCtx(context.Background())
}

func (md *ModelDiscovery) probeClaudeCtx(ctx context.Context) ([]AgentModelOption, string, bool) {
	models, def, _, _, ok := md.probeClaudeDetailed(ctx)
	return models, def, ok
}

func (md *ModelDiscovery) probeClaudeDetailed(ctx context.Context) ([]AgentModelOption, string, string, []VersionGatedModel, bool) {
	settingsPref := ""
	if data, err := os.ReadFile(filepath.Join(md.homeDir, ".claude", "settings.json")); err == nil {
		settingsPref = parseClaudeSettingsDefault(data)
	}
	installedVer := md.installedCLIVersion(ctx, "claude")

	// 1. Primary: newest ~/.claude/cache/model-catalog/*-cc.json
	claudeJSONData, claudeJSONErr := os.ReadFile(filepath.Join(md.homeDir, ".claude.json"))
	var extraMinVersions map[string]string
	if claudeJSONErr == nil {
		extraMinVersions = parseClaudeDisabledMinVersions(claudeJSONData)
	}
	if catalogPath := newestMatchingFile(filepath.Join(md.homeDir, ".claude", "cache", "model-catalog", "*-cc.json")); catalogPath != "" {
		if data, err := os.ReadFile(catalogPath); err == nil {
			models, aliases, gated, err := parseClaudeCatalogWithVersionDetails(data, installedVer, extraMinVersions)
			if err == nil && len(models) > 0 {
				def := resolveClaudeDefaultModel(settingsPref, models, aliases)
				return models, def, installedVer, gated, true
			}
		}
	}

	// 2. Fallback: ~/.claude.json .additionalModelOptionsCache.
	// additionalModelOptionsCache only contains extra/preview rows (never Claude's
	// built-in core models), so disabled/placeholder rows are skipped and any
	// surviving extras are combined with recent transcripts and safe base aliases.
	if claudeJSONErr == nil {
		if extras := parseClaudeAdditionalModels(claudeJSONData); len(extras) > 0 {
			combined := mergeClaudeFallbackModels(extras, scanRecentTranscriptModels(md.homeDir, AgentClaude))
			def := resolveClaudeDefaultModel(settingsPref, combined, nil)
			return combined, def, installedVer, nil, true
		}
	}

	// 3. Fallback: recent local Claude JSONL transcripts
	if trModels := scanRecentTranscriptModels(md.homeDir, AgentClaude); len(trModels) > 0 {
		def := resolveClaudeDefaultModel(settingsPref, trModels, nil)
		return trModels, def, installedVer, nil, true
	}

	if base := stripBracketSuffix(settingsPref); isSafeModelArg(base) {
		return nil, base, installedVer, nil, false
	}
	return nil, "", installedVer, nil, false
}

func (md *ModelDiscovery) probeCodexDetailed(ctx context.Context) ([]AgentModelOption, string, string, []VersionGatedModel, bool) {
	cfgModel := ""
	if data, err := os.ReadFile(filepath.Join(md.homeDir, ".codex", "config.toml")); err == nil {
		if m := parseCodexConfigModel(data); isSafeModelArg(m) {
			cfgModel = m
		}
	}

	probeCtx, cancel := context.WithTimeout(ctx, md.probeTimeout)
	defer cancel()

	out, err := md.runCmdFn(probeCtx, "codex", "debug", "models")
	if err != nil {
		return nil, cfgModel, "", nil, false
	}

	installedVer := md.installedCLIVersion(ctx, "codex")
	models, gated, err := parseCodexModelsWithVersionDetails(out, installedVer)
	if err != nil || len(models) == 0 {
		return nil, cfgModel, installedVer, gated, false
	}

	def := models[0].ID
	if cfgModel != "" {
		models = ensureModelPresent(models, cfgModel, cfgModel, "openai")
		def = cfgModel
	}
	return models, def, installedVer, gated, true
}

func (md *ModelDiscovery) probeAgy(ctx context.Context) ([]AgentModelOption, string, bool) {
	probeCtx, cancel := context.WithTimeout(ctx, md.probeTimeout)
	defer cancel()

	out, err := md.runCmdFn(probeCtx, "agy", "models")
	if err != nil {
		return nil, "", false
	}

	models := parseAgyModels(out)
	if len(models) == 0 {
		return nil, "", false
	}
	return models, selectAgyDefault(models), true
}

func (md *ModelDiscovery) probeGemini(ctx context.Context) ([]AgentModelOption, string, bool) {
	probeCtx, cancel := context.WithTimeout(ctx, md.probeTimeout)
	defer cancel()

	out, err := md.runCmdFn(probeCtx, "gemini", "models", "-o", "json")
	if err != nil {
		return nil, "", false
	}

	models, err := parseGeminiModels(out)
	if err != nil || len(models) == 0 {
		return nil, "", false
	}
	return models, models[0].ID, true
}

func (md *ModelDiscovery) probeOpenCode(ctx context.Context) ([]AgentModelOption, string, bool) {
	cfgModel := ""
	if data, err := os.ReadFile(filepath.Join(md.homeDir, ".config", "opencode", "opencode.json")); err == nil {
		if m := parseOpenCodeConfigModel(data); isSafeModelArg(m) {
			cfgModel = m
		}
	}

	probeCtx, cancel := context.WithTimeout(ctx, md.probeTimeout)
	defer cancel()

	// A private server: without the flag this leaves OpenCode's background
	// service running, which goes on with sessions it finds unfinished (I-2669).
	out, err := md.runCmdFn(probeCtx, "opencode", "--standalone", "models")
	if err != nil {
		return nil, cfgModel, false
	}

	models := parseOpenCodeModels(out)
	if len(models) == 0 {
		return nil, cfgModel, false
	}

	def := models[0].ID
	if cfgModel != "" {
		prov, modPart, hasSlash := strings.Cut(cfgModel, "/")
		label := cfgModel
		if hasSlash && prov != "" && modPart != "" {
			label = modPart
		} else {
			prov = ""
		}
		models = ensureModelPresent(models, cfgModel, label, prov)
		def = cfgModel
	}
	return models, def, true
}

func (md *ModelDiscovery) probePi(ctx context.Context) ([]AgentModelOption, string, bool) {
	var st piSettings
	if data, err := os.ReadFile(filepath.Join(md.homeDir, ".pi", "agent", "settings.json")); err == nil {
		st = parsePiSettings(data)
	}
	cfgDefault := ""
	if d := piDefaultFromSettings(st, nil); isSafePiModelArg(d) {
		cfgDefault = d
	}

	probeCtx, cancel := context.WithTimeout(ctx, md.probeTimeout)
	defer cancel()

	out, err := md.runCmdFn(probeCtx, "pi", "--offline", "--list-models")
	if err != nil {
		return nil, cfgDefault, false
	}

	models := parsePiModels(out)
	if len(models) == 0 {
		return nil, cfgDefault, false
	}

	filtered, def := applyPiSettings(models, st)
	return filtered, def, true
}

// ---------- Parsers (Pure, Unit-Testable) ----------

type claudeCatalogFile struct {
	Catalog struct {
		Config struct {
			Models []struct {
				ID                   string          `json:"id"`
				Name                 string          `json:"name"`
				ShortName            string          `json:"short_name"`
				Section              string          `json:"section"`
				Disabled             bool            `json:"disabled"`
				DisabledReason       json.RawMessage `json:"disabled_reason"`
				MinClaudeCodeVersion string          `json:"min_claude_code_version"`
				Runtime              struct {
					Family string `json:"family"`
				} `json:"runtime"`
				Thinking struct {
					Type          string `json:"type"`
					EffortOptions []struct {
						ID string `json:"id"`
					} `json:"effort_options"`
				} `json:"thinking"`
			} `json:"models"`
			ProviderAliasTargets map[string]struct {
				Default string `json:"default"`
			} `json:"provider_alias_targets"`
		} `json:"config"`
	} `json:"catalog"`
}

func canonicalizeEffortSlice(raw []string) []EffortLevel {
	if len(raw) == 0 {
		return nil
	}
	seen := make(map[EffortLevel]bool, len(raw))
	for _, s := range raw {
		if eff := normalizeEffort(EffortLevel(s)); eff != "" {
			seen[eff] = true
		}
	}
	canonical := []EffortLevel{EffortLow, EffortMedium, EffortHigh, EffortXHigh, EffortMax}
	var out []EffortLevel
	for _, lvl := range canonical {
		if seen[lvl] {
			out = append(out, lvl)
		}
	}
	return out
}

func containsEffort(levels []EffortLevel, want EffortLevel) bool {
	for _, lvl := range levels {
		if lvl == want {
			return true
		}
	}
	return false
}

func parseClaudeCatalog(data []byte) ([]AgentModelOption, map[string]string, error) {
	return parseClaudeCatalogWithVersion(data, "", nil)
}

func parseClaudeCatalogWithVersion(data []byte, installedVersion string, extraMinVersions map[string]string) ([]AgentModelOption, map[string]string, error) {
	models, aliases, _, err := parseClaudeCatalogWithVersionDetails(data, installedVersion, extraMinVersions)
	return models, aliases, err
}

func parseClaudeCatalogWithVersionDetails(data []byte, installedVersion string, extraMinVersions map[string]string) ([]AgentModelOption, map[string]string, []VersionGatedModel, error) {
	var doc claudeCatalogFile
	if err := json.Unmarshal(data, &doc); err != nil {
		return nil, nil, nil, err
	}

	aliases := make(map[string]string, len(doc.Catalog.Config.ProviderAliasTargets))
	for k, v := range doc.Catalog.Config.ProviderAliasTargets {
		key := strings.ToLower(strings.TrimSpace(k))
		target := strings.TrimSpace(v.Default)
		if key != "" && target != "" {
			aliases[key] = target
		}
	}

	var mainModels, otherModels []AgentModelOption
	var gated []VersionGatedModel
	seen := make(map[string]bool, len(doc.Catalog.Config.Models))
	for _, m := range doc.Catalog.Config.Models {
		id := strings.TrimSpace(m.ID)
		if id == "" || seen[id] {
			continue
		}
		label := firstNonEmpty(strings.TrimSpace(m.Name), strings.TrimSpace(m.ShortName), id)
		if isDisabledOrPlaceholderClaudeModel(id, label, m.Disabled, m.DisabledReason) {
			continue
		}
		if installedVersion != "" {
			minVer := strings.TrimSpace(m.MinClaudeCodeVersion)
			if minVer == "" && len(extraMinVersions) > 0 {
				minVer = extraMinVersions[strings.ToLower(label)]
			}
			if minVer != "" {
				if cmp, ok := compareSemver(installedVersion, minVer); ok && cmp < 0 {
					gated = append(gated, VersionGatedModel{ID: id, Label: label, MinVersion: minVer})
					continue
				}
			}
		}
		seen[id] = true

		sec := strings.ToLower(strings.TrimSpace(m.Section))
		if sec == "" {
			sec = "main"
		}
		opt := AgentModelOption{
			ID:       id,
			Label:    label,
			Provider: "anthropic",
			Section:  sec,
		}
		thinkType := strings.ToLower(strings.TrimSpace(m.Thinking.Type))
		if thinkType == "none" {
			opt.noEffort = true
		} else if len(m.Thinking.EffortOptions) > 0 {
			rawEfforts := make([]string, 0, len(m.Thinking.EffortOptions))
			for _, eo := range m.Thinking.EffortOptions {
				rawEfforts = append(rawEfforts, eo.ID)
			}
			opt.EffortLevels = canonicalizeEffortSlice(rawEfforts)
		}
		if sec == "main" {
			mainModels = append(mainModels, opt)
			// Also populate family/short_name fallback aliases if not already mapped.
			for _, alias := range []string{strings.ToLower(strings.TrimSpace(m.Runtime.Family)), strings.ToLower(strings.TrimSpace(m.ShortName))} {
				if alias != "" && aliases[alias] == "" {
					aliases[alias] = id
				}
			}
		} else {
			otherModels = append(otherModels, opt)
		}
	}

	out := make([]AgentModelOption, 0, len(mainModels)+len(otherModels))
	out = append(out, mainModels...)
	out = append(out, otherModels...)
	return out, aliases, gated, nil
}

func parseClaudeSettingsDefault(data []byte) string {
	var doc struct {
		Model string `json:"model"`
	}
	if err := json.Unmarshal(data, &doc); err != nil {
		return ""
	}
	return strings.TrimSpace(doc.Model)
}

func resolveClaudeDefaultModel(pref string, models []AgentModelOption, aliases map[string]string) string {
	if len(models) == 0 {
		return ""
	}
	pref = strings.TrimSpace(pref)
	if pref != "" {
		// 1. Exact ID match
		for _, m := range models {
			if m.ID == pref {
				return m.ID
			}
		}
		// 2. Strip optional bracket modifier such as "opus[1m]" or "claude-opus-5-5[1m]"
		base := stripBracketSuffix(pref)
		for _, m := range models {
			if m.ID == base {
				return m.ID
			}
		}
		// 3. Alias lookup (e.g. "opus" -> "claude-opus-5-5")
		if target := aliases[strings.ToLower(base)]; target != "" {
			for _, m := range models {
				if m.ID == target {
					return m.ID
				}
			}
		}
		// 4. Case-insensitive match against main model label prefix (e.g. "sonnet" -> "Sonnet 5.5")
		lowBase := strings.ToLower(base)
		for _, m := range models {
			if m.Section == "main" && strings.HasPrefix(strings.ToLower(m.Label), lowBase) {
				return m.ID
			}
		}
	}
	// Default: first main model (or first model if none marked main)
	for _, m := range models {
		if m.Section == "main" {
			return m.ID
		}
	}
	return models[0].ID
}

// parseClaudeDisabledMinVersions extracts per-model minimum Claude Code
// versions advertised by Anthropic's disabled update-required teasers in
// ~/.claude.json (DECISIONS I-2776; for example {"value":"cc-update-required-1",
// "label":"Opus 5.6 (disabled)","description":"Update to 2.1.354+ to use Opus 5.6",
// "disabled":true}). When model-catalog/*-cc.json omits min_claude_code_version,
// this keeps models that require a newer Claude binary out of the picker until
// the installed binary meets the version floor.
func parseClaudeDisabledMinVersions(data []byte) map[string]string {
	var doc struct {
		Additional []struct {
			Value       string `json:"value"`
			Label       string `json:"label"`
			Description string `json:"description"`
			Disabled    bool   `json:"disabled"`
		} `json:"additionalModelOptionsCache"`
	}
	if err := json.Unmarshal(data, &doc); err != nil {
		return nil
	}
	var out map[string]string
	for _, item := range doc.Additional {
		val := strings.ToLower(strings.TrimSpace(item.Value))
		if !item.Disabled && !strings.HasPrefix(val, "cc-update-required") {
			continue
		}
		minVer := extractSemver(item.Description)
		if minVer == "" {
			continue
		}
		name := strings.TrimSpace(item.Label)
		if idx := strings.Index(strings.ToLower(name), "(disabled)"); idx >= 0 {
			name = strings.TrimSpace(name[:idx])
		}
		if name == "" {
			continue
		}
		if out == nil {
			out = make(map[string]string)
		}
		out[strings.ToLower(name)] = minVer
	}
	return out
}

func parseClaudeAdditionalModels(data []byte) []AgentModelOption {
	var doc struct {
		Additional []struct {
			Value          string          `json:"value"`
			Label          string          `json:"label"`
			Disabled       bool            `json:"disabled"`
			DisabledReason json.RawMessage `json:"disabled_reason"`
		} `json:"additionalModelOptionsCache"`
	}
	if err := json.Unmarshal(data, &doc); err != nil {
		return nil
	}
	seen := make(map[string]bool, len(doc.Additional))
	out := make([]AgentModelOption, 0, len(doc.Additional))
	for _, item := range doc.Additional {
		id := stripBracketSuffix(strings.TrimSpace(item.Value))
		label := firstNonEmpty(strings.TrimSpace(item.Label), id)
		if id == "" || seen[id] || !isSafeModelArg(id) || isDisabledOrPlaceholderClaudeModel(id, label, item.Disabled, item.DisabledReason) {
			continue
		}
		seen[id] = true
		out = append(out, AgentModelOption{
			ID:       id,
			Label:    label,
			Provider: "anthropic",
			Section:  "main",
		})
	}
	return out
}

func mergeClaudeFallbackModels(extras, transcripts []AgentModelOption) []AgentModelOption {
	seen := make(map[string]bool, len(extras)+len(transcripts)+3)
	out := make([]AgentModelOption, 0, len(extras)+len(transcripts)+3)
	add := func(list []AgentModelOption) {
		for _, m := range list {
			if m.ID == "" || seen[m.ID] || isDisabledOrPlaceholderClaudeModel(m.ID, m.Label, false, nil) {
				continue
			}
			seen[m.ID] = true
			out = append(out, m)
		}
	}
	add(extras)
	add(transcripts)
	if len(transcripts) == 0 {
		fb, _ := minimalFallbackModels(AgentClaude)
		add(fb)
	}
	return out
}

func parseCodexModels(data []byte) ([]AgentModelOption, error) {
	return parseCodexModelsWithVersion(data, "")
}

func parseCodexModelsWithVersion(data []byte, installedVersion string) ([]AgentModelOption, error) {
	models, _, err := parseCodexModelsWithVersionDetails(data, installedVersion)
	return models, err
}

func parseCodexModelsWithVersionDetails(data []byte, installedVersion string) ([]AgentModelOption, []VersionGatedModel, error) {
	var doc struct {
		Models []struct {
			Slug                     string `json:"slug"`
			DisplayName              string `json:"display_name"`
			Visibility               string `json:"visibility"`
			Priority                 int    `json:"priority"`
			SupportedInAPI           *bool  `json:"supported_in_api"`
			MinimalClientVersion     string `json:"minimal_client_version"`
			DefaultReasoningLevel    string `json:"default_reasoning_level"`
			SupportedReasoningLevels []struct {
				Effort string `json:"effort"`
			} `json:"supported_reasoning_levels"`
		} `json:"models"`
	}
	payload := extractJSONPayload(data, '{', '}')
	if err := json.Unmarshal(payload, &doc); err != nil {
		return nil, nil, err
	}

	type entry struct {
		opt      AgentModelOption
		priority int
		vis      string
	}
	all := make([]entry, 0, len(doc.Models))
	listed := make([]entry, 0, len(doc.Models))
	var gated []VersionGatedModel
	for _, m := range doc.Models {
		slug := strings.TrimSpace(m.Slug)
		if slug == "" {
			continue
		}
		if m.SupportedInAPI != nil && !*m.SupportedInAPI {
			continue
		}
		if installedVersion != "" && strings.TrimSpace(m.MinimalClientVersion) != "" {
			if cmp, ok := compareSemver(installedVersion, m.MinimalClientVersion); ok && cmp < 0 {
				gated = append(gated, VersionGatedModel{
					ID:         slug,
					Label:      firstNonEmpty(strings.TrimSpace(m.DisplayName), slug),
					MinVersion: strings.TrimSpace(m.MinimalClientVersion),
				})
				continue
			}
		}
		var efforts []EffortLevel
		if len(m.SupportedReasoningLevels) > 0 {
			rawEfforts := make([]string, 0, len(m.SupportedReasoningLevels))
			for _, lvl := range m.SupportedReasoningLevels {
				rawEfforts = append(rawEfforts, lvl.Effort)
			}
			efforts = canonicalizeEffortSlice(rawEfforts)
		}
		defEff := normalizeEffort(EffortLevel(m.DefaultReasoningLevel))
		if defEff != "" && len(efforts) > 0 && !containsEffort(efforts, defEff) {
			defEff = ""
		}
		e := entry{
			opt: AgentModelOption{
				ID:            slug,
				Label:         firstNonEmpty(strings.TrimSpace(m.DisplayName), slug),
				Provider:      "openai",
				Section:       "main",
				EffortLevels:  efforts,
				DefaultEffort: defEff,
			},
			priority: m.Priority,
			vis:      strings.ToLower(strings.TrimSpace(m.Visibility)),
		}
		all = append(all, e)
		if e.vis == "list" {
			listed = append(listed, e)
		}
	}

	chosen := listed
	if len(chosen) == 0 {
		chosen = all
	}
	sort.SliceStable(chosen, func(i, j int) bool {
		return chosen[i].priority < chosen[j].priority
	})

	seen := make(map[string]bool, len(chosen))
	out := make([]AgentModelOption, 0, len(chosen))
	for _, e := range chosen {
		if seen[e.opt.ID] {
			continue
		}
		seen[e.opt.ID] = true
		out = append(out, e.opt)
	}
	return out, gated, nil
}

// parseCodexConfigModel extracts a top-level `model = "..."` assignment from
// ~/.codex/config.toml before any [table] section header.
func parseCodexConfigModel(data []byte) string {
	sc := bufio.NewScanner(bytes.NewReader(data))
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if strings.HasPrefix(line, "[") {
			// Stop at first table header so profile/sub-table models do not override top-level model.
			break
		}
		k, v, ok := strings.Cut(line, "=")
		if !ok || strings.TrimSpace(k) != "model" {
			continue
		}
		val := strings.TrimSpace(v)
		if val == "" {
			continue
		}
		if val[0] == '"' || val[0] == '\'' {
			q := val[0]
			if end := strings.IndexByte(val[1:], q); end >= 0 {
				return strings.TrimSpace(val[1 : 1+end])
			}
			continue
		}
		if hash := strings.IndexByte(val, '#'); hash >= 0 {
			val = val[:hash]
		}
		return strings.TrimSpace(val)
	}
	return ""
}

var agyMultiSpaceRe = regexp.MustCompile(`\s{2,}`)

func parseAgyModels(data []byte) []AgentModelOption {
	seen := make(map[string]bool)
	var out []AgentModelOption
	sc := bufio.NewScanner(bytes.NewReader(data))
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		var idPart, labelPart string
		var ok bool
		if idPart, labelPart, ok = strings.Cut(line, "\t"); !ok {
			if loc := agyMultiSpaceRe.FindStringIndex(line); loc != nil {
				idPart = line[:loc[0]]
				labelPart = line[loc[1]:]
				ok = true
			}
		}
		id := strings.TrimSpace(idPart)
		if !ok || !isSafeModelArg(id) || seen[id] {
			continue
		}
		seen[id] = true
		label := firstNonEmpty(strings.TrimSpace(labelPart), id)
		out = append(out, AgentModelOption{
			ID:       id,
			Label:    label,
			Provider: inferAgyProvider(id),
			Section:  "main",
		})
	}
	// Group Orchestrator models together at the top of the Antigravity list.
	var orchs, rest []AgentModelOption
	for _, m := range out {
		if isAgyOrchestratorModel(m.ID) {
			orchs = append(orchs, m)
		} else {
			rest = append(rest, m)
		}
	}
	if len(orchs) > 0 {
		out = append(orchs, rest...)
	}
	return out
}

func selectAgyDefault(models []AgentModelOption) string {
	for _, m := range models {
		if m.ID == "gemini-4-neon-high" {
			return m.ID
		}
	}
	// Prefer a non-orchestrator high variant so Antigravity never falls back
	// to an effort-less Orchestrator entry when flagship model IDs rotate (I-2813).
	for _, m := range models {
		if !isAgyOrchestratorModel(m.ID) && strings.HasSuffix(strings.ToLower(m.ID), "-high") {
			return m.ID
		}
	}
	for _, m := range models {
		if !isAgyOrchestratorModel(m.ID) {
			return m.ID
		}
	}
	if len(models) > 0 {
		return models[0].ID
	}
	return ""
}

func parseGeminiModels(data []byte) ([]AgentModelOption, error) {
	var items []struct {
		ID          string `json:"id"`
		ModelID     string `json:"modelId"`
		DisplayName string `json:"displayName"`
		Name        string `json:"name"`
	}
	payload := extractJSONPayload(data, '[', ']')
	if err := json.Unmarshal(payload, &items); err != nil {
		return nil, err
	}
	seen := make(map[string]bool, len(items))
	out := make([]AgentModelOption, 0, len(items))
	for _, item := range items {
		id := firstNonEmpty(strings.TrimSpace(item.ID), strings.TrimSpace(item.ModelID))
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		label := firstNonEmpty(strings.TrimSpace(item.DisplayName), strings.TrimSpace(item.Name), id)
		out = append(out, AgentModelOption{
			ID:       id,
			Label:    label,
			Provider: "google",
			Section:  "main",
		})
	}
	return out, nil
}

func parseOpenCodeModels(data []byte) []AgentModelOption {
	seen := make(map[string]bool)
	var out []AgentModelOption
	sc := bufio.NewScanner(bytes.NewReader(data))
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || !strings.Contains(line, "/") || !isSafeModelArg(line) || seen[line] {
			continue
		}
		prov, modelPart, ok := strings.Cut(line, "/")
		if !ok || !isSafeModelArg(prov) || !isSafeModelArg(modelPart) {
			continue
		}
		seen[line] = true
		out = append(out, AgentModelOption{
			ID:       line,
			Label:    modelPart,
			Provider: prov,
		})
	}
	return out
}

func parseOpenCodeConfigModel(data []byte) string {
	var doc struct {
		Model string `json:"model"`
	}
	if err := json.Unmarshal(data, &doc); err != nil {
		return ""
	}
	return strings.TrimSpace(doc.Model)
}

func isSafePiModelArg(model string) bool {
	m := strings.TrimSpace(model)
	if !isSafeModelArg(m) {
		return false
	}
	if prov, mod, ok := strings.Cut(m, "/"); ok {
		return isSafeModelArg(prov) && isSafeModelArg(mod)
	}
	return true
}

func parsePiModels(data []byte) []AgentModelOption {
	seen := make(map[string]bool)
	var out []AgentModelOption
	sc := bufio.NewScanner(bytes.NewReader(data))
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || isTableSeparator(line) {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		if strings.EqualFold(fields[0], "provider") && strings.EqualFold(fields[1], "model") {
			continue
		}
		prov := fields[0]
		mod := fields[1]
		if !isSafeModelArg(prov) || !isSafeModelArg(mod) {
			continue
		}
		id := prov + "/" + mod
		if seen[id] {
			continue
		}
		seen[id] = true
		out = append(out, AgentModelOption{
			ID:       id,
			Label:    mod,
			Provider: prov,
		})
	}
	return out
}

type piSettings struct {
	DefaultProvider string   `json:"defaultProvider"`
	DefaultModel    string   `json:"defaultModel"`
	EnabledModels   []string `json:"enabledModels"`
}

func parsePiSettings(data []byte) piSettings {
	var st piSettings
	if err := json.Unmarshal(data, &st); err != nil {
		return piSettings{}
	}
	st.DefaultProvider = strings.TrimSpace(st.DefaultProvider)
	st.DefaultModel = strings.TrimSpace(st.DefaultModel)
	return st
}

func applyPiSettings(models []AgentModelOption, st piSettings) ([]AgentModelOption, string) {
	filtered := models
	if len(st.EnabledModels) > 0 {
		matched := make([]AgentModelOption, 0, len(models))
		for _, m := range models {
			if matchesAnyPiPattern(m, st.EnabledModels) {
				matched = append(matched, m)
			}
		}
		if len(matched) > 0 {
			filtered = matched
		}
	}

	def := piDefaultFromSettings(st, filtered)
	if def != "" && isSafePiModelArg(def) {
		prov, modPart, hasSlash := strings.Cut(def, "/")
		label := def
		if hasSlash && prov != "" && modPart != "" {
			label = modPart
		} else {
			prov = ""
		}
		filtered = ensureModelPresent(filtered, def, label, prov)
		return filtered, def
	}
	if len(filtered) > 0 {
		return filtered, filtered[0].ID
	}
	return filtered, ""
}

func piDefaultFromSettings(st piSettings, models []AgentModelOption) string {
	if st.DefaultModel == "" {
		return ""
	}
	if st.DefaultProvider != "" {
		if strings.HasPrefix(st.DefaultModel, st.DefaultProvider+"/") {
			return st.DefaultModel
		}
		return st.DefaultProvider + "/" + st.DefaultModel
	}
	// DefaultModel without DefaultProvider: try exact or suffix match in discovered list.
	for _, m := range models {
		if m.ID == st.DefaultModel {
			return m.ID
		}
	}
	suffix := "/" + st.DefaultModel
	for _, m := range models {
		if strings.HasSuffix(m.ID, suffix) {
			return m.ID
		}
	}
	return st.DefaultModel
}

func matchesAnyPiPattern(m AgentModelOption, patterns []string) bool {
	idLow := strings.ToLower(m.ID)
	_, modPart, _ := strings.Cut(idLow, "/")
	for _, raw := range patterns {
		pat := strings.ToLower(strings.TrimSpace(raw))
		if pat == "" {
			continue
		}
		if idLow == pat || modPart == pat {
			return true
		}
		if wildcardMatch(pat, idLow) {
			return true
		}
		if modPart != "" && wildcardMatch(pat, modPart) {
			return true
		}
	}
	return false
}

// wildcardMatch matches '*' (any sequence including '/') and '?' (any single byte).
func wildcardMatch(pattern, s string) bool {
	pi, si := 0, 0
	starIdx, matchIdx := -1, 0
	for si < len(s) {
		if pi < len(pattern) && (pattern[pi] == '?' || pattern[pi] == s[si]) {
			pi++
			si++
		} else if pi < len(pattern) && pattern[pi] == '*' {
			starIdx = pi
			matchIdx = si
			pi++
		} else if starIdx != -1 {
			pi = starIdx + 1
			matchIdx++
			si = matchIdx
		} else {
			return false
		}
	}
	for pi < len(pattern) && pattern[pi] == '*' {
		pi++
	}
	return pi == len(pattern)
}

// ---------- Transcript & Minimal Fallbacks ----------

func scanRecentTranscriptModels(homeDir string, agent AgentKind) []AgentModelOption {
	if homeDir == "" {
		return nil
	}
	var paths []string
	switch agent {
	case AgentClaude:
		for _, fm := range recentFilesGlob(filepath.Join(homeDir, ".claude", "projects", "*", "*.jsonl"), 5) {
			paths = append(paths, fm.path)
		}
	case AgentCodex:
		for _, fm := range recentFilesGlob(filepath.Join(homeDir, ".codex", "sessions", "*", "*", "*", "*.jsonl"), 5) {
			paths = append(paths, fm.path)
		}
	case AgentAgy:
		for _, pat := range []string{
			filepath.Join(homeDir, ".gemini", "antigravity-cli", "brain", "*", ".system_generated", "logs", "transcript.jsonl"),
			filepath.Join(homeDir, ".gemini", "antigravity-cli", "brain", "*", "transcript.jsonl"),
		} {
			for _, fm := range recentFilesGlob(pat, 4) {
				paths = append(paths, fm.path)
			}
		}
	default:
		return nil
	}

	seen := make(map[string]bool)
	var out []AgentModelOption
	for _, p := range paths {
		for _, mod := range extractModelsFromTranscriptFile(p, agent) {
			if mod == "" || mod == "<synthetic>" || !isSafeModelArg(mod) || seen[mod] {
				continue
			}
			seen[mod] = true
			out = append(out, AgentModelOption{
				ID:       mod,
				Label:    mod,
				Provider: providerFromModelID(agent, mod),
				Section:  "main",
			})
			if len(out) >= 8 {
				return out
			}
		}
	}
	return out
}

func extractModelsFromTranscriptFile(path string, agent AgentKind) []string {
	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer func() { _ = f.Close() }()

	br := bufio.NewReaderSize(f, 64<<10)
	var found []string
	for lines := 0; lines < 200; lines++ {
		line, truncated, err := readJSONLine(br)
		if !truncated && len(line) > 0 {
			switch agent {
			case AgentClaude:
				var rec struct {
					Type    string `json:"type"`
					Message struct {
						Model string `json:"model"`
					} `json:"message"`
				}
				if json.Unmarshal(line, &rec) == nil && rec.Type == "assistant" && rec.Message.Model != "" {
					found = append(found, strings.TrimSpace(rec.Message.Model))
				}
			case AgentCodex:
				var rec struct {
					Payload struct {
						Model string `json:"model"`
					} `json:"payload"`
					Model string `json:"model"`
				}
				if json.Unmarshal(line, &rec) == nil {
					if m := firstNonEmpty(strings.TrimSpace(rec.Payload.Model), strings.TrimSpace(rec.Model)); m != "" {
						found = append(found, m)
					}
				}
			case AgentAgy:
				var rec struct {
					Model string `json:"model"`
				}
				if json.Unmarshal(line, &rec) == nil && rec.Model != "" {
					found = append(found, strings.TrimSpace(rec.Model))
				}
			}
		}
		if err != nil {
			break
		}
	}
	return found
}

func minimalFallbackModels(agent AgentKind) ([]AgentModelOption, string) {
	switch agent {
	case AgentClaude:
		return []AgentModelOption{
			{ID: "sonnet", Label: "Sonnet", Provider: "anthropic", Section: "main"},
			{ID: "opus", Label: "Opus", Provider: "anthropic", Section: "main"},
			{ID: "haiku", Label: "Haiku", Provider: "anthropic", Section: "main"},
		}, "sonnet"
	case AgentGemini:
		return []AgentModelOption{{ID: "auto", Label: "Auto", Provider: "google", Section: "main"}}, "auto"
	default:
		return []AgentModelOption{}, ""
	}
}

func minimalFallbackDefault(agent AgentKind) string {
	_, def := minimalFallbackModels(agent)
	return def
}

// ---------- Subprocess & Helpers ----------

type limitedBuffer struct {
	buf bytes.Buffer
	max int
}

func (l *limitedBuffer) Write(p []byte) (int, error) {
	rem := l.max - l.buf.Len()
	if rem > 0 {
		if len(p) > rem {
			_, _ = l.buf.Write(p[:rem])
		} else {
			_, _ = l.buf.Write(p)
		}
	}
	return len(p), nil
}

func resolveProbeBin(bin string) string {
	if bin == "agy" {
		// Another agy earlier on the PATH is the one a turn runs.
		if found, err := exec.LookPath(bin); err == nil && found != agyWrapperBin {
			return bin
		}
		if st, err := os.Stat(agyDirectLibexecBin); err == nil && !st.IsDir() && st.Mode()&0o111 != 0 {
			return agyDirectLibexecBin
		}
	}
	return bin
}

func runModelProbeCommand(ctx context.Context, bin string, args ...string) ([]byte, error) {
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	cmd := exec.CommandContext(ctx, resolveProbeBin(bin), args...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		if cmd.Process != nil {
			return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		}
		return nil
	}
	cmd.WaitDelay = modelProbeWaitDelay
	stdout := &limitedBuffer{max: maxModelProbeOutput}
	cmd.Stdout = stdout
	cmd.Stderr = io.Discard
	if err := cmd.Run(); err != nil {
		return nil, err
	}
	return stdout.buf.Bytes(), nil
}

func newestMatchingFile(pattern string) string {
	matches, err := filepath.Glob(pattern)
	if err != nil || len(matches) == 0 {
		return ""
	}
	var bestPath string
	var bestMod time.Time
	for _, p := range matches {
		st, err := os.Stat(p)
		if err != nil || st.IsDir() {
			continue
		}
		if bestPath == "" || st.ModTime().After(bestMod) || (st.ModTime().Equal(bestMod) && p > bestPath) {
			bestPath = p
			bestMod = st.ModTime()
		}
	}
	return bestPath
}

func stripBracketSuffix(s string) string {
	if idx := strings.IndexByte(s, '['); idx > 0 {
		return strings.TrimSpace(s[:idx])
	}
	return s
}

func extractJSONPayload(data []byte, openCh, closeCh byte) []byte {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) > 0 && trimmed[0] == openCh {
		return trimmed
	}
	start := bytes.IndexByte(trimmed, openCh)
	end := bytes.LastIndexByte(trimmed, closeCh)
	if start >= 0 && end > start {
		return trimmed[start : end+1]
	}
	return trimmed
}

func isTableSeparator(line string) bool {
	hasSep := false
	for _, r := range line {
		switch r {
		case '-', '=', '─', '━', ' ', '\t':
			if r != ' ' && r != '\t' {
				hasSep = true
			}
		default:
			return false
		}
	}
	return hasSep
}

func inferAgyProvider(id string) string {
	low := strings.ToLower(id)
	switch {
	case strings.HasPrefix(low, "claude-"):
		return "anthropic"
	case strings.HasPrefix(low, "gemini-"):
		return "google"
	case strings.HasPrefix(low, "gpt-") || strings.HasPrefix(low, "o1") || strings.HasPrefix(low, "o3") || strings.HasPrefix(low, "o4"):
		return "openai"
	default:
		return ""
	}
}

func providerFromModelID(agent AgentKind, id string) string {
	switch agent {
	case AgentClaude:
		return "anthropic"
	case AgentCodex:
		return "openai"
	case AgentGemini:
		return "google"
	case AgentAgy:
		return inferAgyProvider(id)
	case AgentOpenCode, AgentPi:
		if prov, _, ok := strings.Cut(id, "/"); ok {
			return prov
		}
		return ""
	default:
		return ""
	}
}

func ensureModelPresent(models []AgentModelOption, id, label, provider string) []AgentModelOption {
	for _, m := range models {
		if m.ID == id {
			return models
		}
	}
	out := make([]AgentModelOption, 0, len(models)+1)
	out = append(out, AgentModelOption{
		ID:       id,
		Label:    firstNonEmpty(label, id),
		Provider: provider,
		Section:  "main",
	})
	out = append(out, models...)
	return out
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if v != "" {
			return v
		}
	}
	return ""
}

func agentSpecFor(kind AgentKind) (agentSpec, bool) {
	for _, sp := range canonicalAgentSpecs {
		if sp.kind == kind {
			return sp, true
		}
	}
	return agentSpec{}, false
}

func parseAgyEffortVariant(modelID string) (baseID string, effort EffortLevel, ok bool) {
	low := strings.ToLower(strings.TrimSpace(modelID))
	for _, pair := range []struct {
		suffix string
		eff    EffortLevel
	}{
		{"-xhigh", EffortXHigh},
		{"-max", EffortMax},
		{"-high", EffortHigh},
		{"-medium", EffortMedium},
		{"-low", EffortLow},
	} {
		if strings.HasSuffix(low, pair.suffix) && len(low) > len(pair.suffix) {
			return low[:len(low)-len(pair.suffix)], pair.eff, true
		}
	}
	return "", "", false
}

func isAgyOrchestratorModel(modelID string) bool {
	return strings.Contains(strings.ToLower(strings.TrimSpace(modelID)), "orchestrator")
}

func applyModelCapabilities(agent AgentKind, models []AgentModelOption) []AgentModelOption {
	if len(models) == 0 {
		return models
	}
	// Pre-index discovered agy sibling effort variants so each model only advertises
	// the effort levels it actually supports (Orchestrator models support NONE;
	// Carbon/Claude support low/medium/high; Neon/Helium/Hydrogen support low/medium/high/xhigh).
	agyFamilyEfforts := make(map[string]map[EffortLevel]bool)
	if agent == AgentAgy {
		for _, m := range models {
			if base, eff, ok := parseAgyEffortVariant(m.ID); ok {
				if agyFamilyEfforts[base] == nil {
					agyFamilyEfforts[base] = make(map[EffortLevel]bool)
				}
				agyFamilyEfforts[base][eff] = true
			}
		}
	}
	canonicalEfforts := []EffortLevel{EffortLow, EffortMedium, EffortHigh, EffortXHigh, EffortMax}

	out := make([]AgentModelOption, len(models))
	for i, m := range models {
		m.SupportsImages = true
		switch agent {
		case AgentClaude:
			if m.noEffort {
				m.EffortLevels = nil
				m.DefaultEffort = ""
			} else {
				if len(m.EffortLevels) == 0 {
					m.EffortLevels = []EffortLevel{EffortLow, EffortMedium, EffortHigh, EffortXHigh, EffortMax}
				}
				if m.DefaultEffort == "" || !containsEffort(m.EffortLevels, m.DefaultEffort) {
					if containsEffort(m.EffortLevels, EffortHigh) {
						m.DefaultEffort = EffortHigh
					} else {
						m.DefaultEffort = m.EffortLevels[0]
					}
				}
			}
		case AgentCodex:
			if len(m.EffortLevels) == 0 {
				m.EffortLevels = []EffortLevel{EffortLow, EffortMedium, EffortHigh, EffortXHigh}
			}
			if m.DefaultEffort == "" || !containsEffort(m.EffortLevels, m.DefaultEffort) {
				if containsEffort(m.EffortLevels, EffortMedium) {
					m.DefaultEffort = EffortMedium
				} else {
					m.DefaultEffort = m.EffortLevels[0]
				}
			}
		case AgentAgy:
			if isAgyOrchestratorModel(m.ID) {
				m.EffortLevels = nil
				m.DefaultEffort = ""
			} else if base, eff, ok := parseAgyEffortVariant(m.ID); ok {
				fam := agyFamilyEfforts[base]
				if len(fam) >= 2 {
					var levels []EffortLevel
					for _, lvl := range canonicalEfforts {
						if fam[lvl] {
							levels = append(levels, lvl)
						}
					}
					m.EffortLevels = levels
				} else {
					m.EffortLevels = []EffortLevel{EffortLow, EffortMedium, EffortHigh, EffortXHigh}
				}
				if m.DefaultEffort == "" || !containsEffort(m.EffortLevels, m.DefaultEffort) {
					m.DefaultEffort = eff
				}
			} else {
				// Non-orchestrator singleton without discovered effort variants.
				m.EffortLevels = nil
				m.DefaultEffort = ""
			}
		case AgentPi:
			if len(m.EffortLevels) == 0 {
				m.EffortLevels = []EffortLevel{EffortLow, EffortMedium, EffortHigh, EffortXHigh, EffortMax}
			}
			if m.DefaultEffort == "" || !containsEffort(m.EffortLevels, m.DefaultEffort) {
				m.DefaultEffort = EffortMedium
			}
		case AgentGemini, AgentOpenCode:
			m.EffortLevels = nil
			m.DefaultEffort = ""
		}
		out[i] = m
	}
	return out
}

func cloneModelSlice(in []AgentModelOption) []AgentModelOption {
	if in == nil {
		return []AgentModelOption{}
	}
	out := make([]AgentModelOption, len(in))
	for i, m := range in {
		if len(m.EffortLevels) > 0 {
			m.EffortLevels = cloneSlice(m.EffortLevels)
		} else {
			m.EffortLevels = nil
		}
		out[i] = m
	}
	return out
}

func cloneAgentOption(in AgentOption) AgentOption {
	in.Models = cloneModelSlice(in.Models)
	if len(in.VersionGated) > 0 {
		in.VersionGated = cloneSlice(in.VersionGated)
	} else {
		in.VersionGated = nil
	}
	return in
}

func cloneAgentOptions(in []AgentOption) []AgentOption {
	out := make([]AgentOption, len(in))
	for i, opt := range in {
		out[i] = cloneAgentOption(opt)
	}
	return out
}

func cloneAgentOptionMap(in map[AgentKind]AgentOption) map[AgentKind]AgentOption {
	out := make(map[AgentKind]AgentOption, len(in))
	for k, v := range in {
		out[k] = cloneAgentOption(v)
	}
	return out
}

type diskModelCache struct {
	Version int                       `json:"version"`
	SavedAt time.Time                 `json:"saved_at"`
	Agents  map[AgentKind]AgentOption `json:"agents"`
}

func modelDiskCachePath(homeDir string) string {
	if homeDir == "" {
		return ""
	}
	return filepath.Join(homeDir, ".cache", "repose", "workspace-models-cache.json")
}

func (md *ModelDiscovery) loadDiskCacheLocked(now time.Time) {
	if md.diskLoaded || md.homeDir == "" {
		return
	}
	md.diskLoaded = true
	path := modelDiskCachePath(md.homeDir)
	st, err := os.Stat(path)
	if err != nil || st.IsDir() || st.Size() <= 0 || st.Size() > maxDiskModelCacheBytes {
		return
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return
	}
	var doc diskModelCache
	if err := json.Unmarshal(data, &doc); err != nil || doc.Version != 1 || len(doc.Agents) == 0 {
		return
	}
	if !doc.SavedAt.IsZero() && now.Sub(doc.SavedAt) > modelDiskCacheMaxAge {
		return
	}
	loadedAny := false
	for kind, opt := range doc.Agents {
		if !isValidAgentKind(kind) || len(opt.Models) == 0 {
			continue
		}
		if existing, ok := md.lastGood[kind]; ok && len(existing.Models) > 0 {
			continue
		}
		models := cloneModelSlice(opt.Models)
		if kind == AgentClaude {
			filtered := make([]AgentModelOption, 0, len(models))
			for _, m := range models {
				if !isDisabledOrPlaceholderClaudeModel(m.ID, m.Label, false, nil) {
					filtered = append(filtered, m)
				}
			}
			models = filtered
			if len(models) == 0 {
				continue
			}
		}
		opt.Kind = kind
		opt.Installed = true
		opt.Degraded = false
		opt.Models = applyModelCapabilities(kind, models)
		if opt.DefaultModel == "" || !containsModelID(opt.Models, opt.DefaultModel) {
			opt.DefaultModel = opt.Models[0].ID
		}
		md.lastGood[kind] = opt
		loadedAny = true
	}
	if loadedAny {
		md.seededFromDisk = true
	}
}

func saveModelDiskCache(homeDir string, savedAt time.Time, agents map[AgentKind]AgentOption) {
	path := modelDiskCachePath(homeDir)
	if path == "" || len(agents) == 0 {
		return
	}
	clean := make(map[AgentKind]AgentOption, len(agents))
	for k, opt := range agents {
		if !isValidAgentKind(k) || len(opt.Models) == 0 {
			continue
		}
		c := cloneAgentOption(opt)
		c.Degraded = false
		clean[k] = c
	}
	if len(clean) == 0 {
		return
	}
	payload, err := json.Marshal(diskModelCache{
		Version: 1,
		SavedAt: savedAt.UTC(),
		Agents:  clean,
	})
	if err != nil || len(payload) > maxDiskModelCacheBytes {
		return
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return
	}
	tmp, err := os.CreateTemp(dir, "workspace-models-cache-*.tmp")
	if err != nil {
		return
	}
	tmpPath := tmp.Name()
	if _, err := tmp.Write(payload); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpPath)
		return
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return
	}
	if err := os.Chmod(tmpPath, 0o600); err != nil {
		_ = os.Remove(tmpPath)
		return
	}
	if err := os.Rename(tmpPath, path); err != nil {
		_ = os.Remove(tmpPath)
	}
}

var semverTripleRe = regexp.MustCompile(`(?:^|[^0-9])v?(\d+)\.(\d+)\.(\d+)(?:[^0-9]|$)`)

func extractSemver(s string) string {
	m := semverTripleRe.FindStringSubmatch(strings.TrimSpace(s))
	if len(m) != 4 {
		return ""
	}
	return m[1] + "." + m[2] + "." + m[3]
}

func parseSemverTriple(s string) ([3]int, bool) {
	var out [3]int
	clean := extractSemver(s)
	if clean == "" {
		return out, false
	}
	parts := strings.Split(clean, ".")
	if len(parts) != 3 {
		return out, false
	}
	for i := 0; i < 3; i++ {
		n, err := strconv.Atoi(parts[i])
		if err != nil || n < 0 {
			return [3]int{}, false
		}
		out[i] = n
	}
	return out, true
}

func compareSemver(a, b string) (int, bool) {
	va, okA := parseSemverTriple(a)
	vb, okB := parseSemverTriple(b)
	if !okA || !okB {
		return 0, false
	}
	for i := 0; i < 3; i++ {
		if va[i] < vb[i] {
			return -1, true
		}
		if va[i] > vb[i] {
			return 1, true
		}
	}
	return 0, true
}

func hasDisabledReason(raw json.RawMessage) bool {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) || bytes.Equal(trimmed, []byte(`""`)) || bytes.Equal(trimmed, []byte("{}")) {
		return false
	}
	return true
}

func isDisabledOrPlaceholderClaudeModel(id, label string, disabled bool, disabledReason json.RawMessage) bool {
	if disabled || hasDisabledReason(disabledReason) {
		return true
	}
	lowID := strings.ToLower(strings.TrimSpace(id))
	if strings.HasPrefix(lowID, "cc-update-required") {
		return true
	}
	if strings.Contains(strings.ToLower(strings.TrimSpace(label)), "(disabled)") {
		return true
	}
	return false
}

func containsModelID(models []AgentModelOption, id string) bool {
	for _, m := range models {
		if m.ID == id {
			return true
		}
	}
	return false
}

func (md *ModelDiscovery) installedCLIVersion(ctx context.Context, bin string) string {
	if md == nil {
		return ""
	}
	if md.cliVersionFn != nil {
		return strings.TrimSpace(md.cliVersionFn(ctx, bin))
	}
	found, err := md.lookPathFn(bin)
	if err != nil || strings.TrimSpace(found) == "" {
		return ""
	}
	execBin, statTarget := resolveVersionProbeBin(bin, found)
	realTarget, err := filepath.EvalSymlinks(statTarget)
	if err == nil && realTarget != "" {
		statTarget = realTarget
	}
	st, err := os.Stat(statTarget)
	if err != nil || st.IsDir() || !isNativeBinary(statTarget) {
		return ""
	}
	md.mu.Lock()
	if ent, ok := md.versionCache[bin]; ok && ent.target == statTarget && ent.modNano == st.ModTime().UnixNano() && ent.size == st.Size() {
		md.mu.Unlock()
		return ent.version
	}
	md.mu.Unlock()

	if ctx == nil {
		ctx = context.Background()
	}
	vCtx, cancel := context.WithTimeout(ctx, cliVersionProbeTimeout)
	defer cancel()
	out, err := runModelProbeCommand(vCtx, execBin, "--version")
	ver := ""
	if err == nil {
		ver = extractSemver(string(out))
	}
	md.mu.Lock()
	if md.versionCache == nil {
		md.versionCache = make(map[string]cliVersionCacheEntry)
	}
	md.versionCache[bin] = cliVersionCacheEntry{
		target:  statTarget,
		modNano: st.ModTime().UnixNano(),
		size:    st.Size(),
		version: ver,
	}
	md.mu.Unlock()
	return ver
}

func resolveVersionProbeBin(bin, found string) (execBin, statTarget string) {
	switch bin {
	case "claude":
		if found == claudeWrapperBin {
			if st, err := os.Stat(claudeDirectLibexecBin); err == nil && !st.IsDir() && st.Mode()&0o111 != 0 {
				if _, err := os.Stat("/var/lib/repose/services/.layer/agents/claude/current/claude"); err == nil {
					return claudeDirectLibexecBin, "/var/lib/repose/services/.layer/agents/claude/current/claude"
				}
				if _, err := os.Stat("/opt/repose/claude-code/claude"); err == nil {
					return claudeDirectLibexecBin, "/opt/repose/claude-code/claude"
				}
				return claudeDirectLibexecBin, claudeDirectLibexecBin
			}
		}
	case "codex":
		if found == codexWrapperBin {
			if st, err := os.Stat(codexDirectLibexecBin); err == nil && !st.IsDir() && st.Mode()&0o111 != 0 {
				if _, err := os.Stat("/var/lib/repose/services/.layer/agents/codex/current/bin/codex"); err == nil {
					return codexDirectLibexecBin, "/var/lib/repose/services/.layer/agents/codex/current/bin/codex"
				}
				if _, err := os.Stat("/opt/repose/codex/bin/codex"); err == nil {
					return codexDirectLibexecBin, "/opt/repose/codex/bin/codex"
				}
				return codexDirectLibexecBin, codexDirectLibexecBin
			}
			if _, err := os.Stat("/opt/repose/codex/bin/codex"); err == nil {
				return "/opt/repose/codex/bin/codex", "/opt/repose/codex/bin/codex"
			}
		}
	}
	return found, found
}

// isNativeBinary reports whether path starts with an ELF or Mach-O header,
// preventing --version probes from executing shell-script shims or test stubs.
func isNativeBinary(path string) bool {
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer func() { _ = f.Close() }()
	var hdr [4]byte
	if _, err := io.ReadFull(f, hdr[:]); err != nil {
		return false
	}
	// ELF (\x7fELF) or Mach-O (32/64/fat).
	return hdr == [4]byte{0x7f, 'E', 'L', 'F'} ||
		hdr == [4]byte{0xcf, 0xfa, 0xed, 0xfe} ||
		hdr == [4]byte{0xfe, 0xed, 0xfa, 0xcf} ||
		hdr == [4]byte{0xca, 0xfe, 0xba, 0xbe}
}

func claudeCatalogFingerprint(homeDir string) string {
	if homeDir == "" {
		return ""
	}
	var b strings.Builder
	addFile := func(tag, p string) {
		if p == "" {
			return
		}
		st, err := os.Stat(p)
		if err != nil || st.IsDir() {
			return
		}
		b.WriteString(tag)
		b.WriteByte('=')
		b.WriteString(p)
		b.WriteByte(':')
		b.WriteString(strconv.FormatInt(st.ModTime().UnixNano(), 10))
		b.WriteByte(':')
		b.WriteString(strconv.FormatInt(st.Size(), 10))
		b.WriteByte(';')
	}
	addFile("cat", newestMatchingFile(filepath.Join(homeDir, ".claude", "cache", "model-catalog", "*-cc.json")))
	addFile("cj", filepath.Join(homeDir, ".claude.json"))
	addFile("set", filepath.Join(homeDir, ".claude", "settings.json"))
	return b.String()
}

func (md *ModelDiscovery) computeConfigFingerprint() string {
	var b strings.Builder
	if md.homeDir != "" {
		b.WriteString(claudeCatalogFingerprint(md.homeDir))
		addFile := func(tag, p string) {
			st, err := os.Stat(p)
			if err != nil || st.IsDir() {
				return
			}
			b.WriteString(tag)
			b.WriteByte('=')
			b.WriteString(p)
			b.WriteByte(':')
			b.WriteString(strconv.FormatInt(st.ModTime().UnixNano(), 10))
			b.WriteByte(':')
			b.WriteString(strconv.FormatInt(st.Size(), 10))
			b.WriteByte(';')
		}
		addFile("codexcfg", filepath.Join(md.homeDir, ".codex", "config.toml"))
		addFile("occfg", filepath.Join(md.homeDir, ".config", "opencode", "opencode.json"))
		addFile("picfg", filepath.Join(md.homeDir, ".pi", "agent", "settings.json"))
	}
	if md.lookPathFn != nil {
		for _, bin := range []string{"claude", "codex"} {
			found, err := md.lookPathFn(bin)
			if err != nil || strings.TrimSpace(found) == "" {
				continue
			}
			_, statTarget := resolveVersionProbeBin(bin, found)
			if realTarget, err := filepath.EvalSymlinks(statTarget); err == nil && realTarget != "" {
				statTarget = realTarget
			}
			if st, err := os.Stat(statTarget); err == nil && !st.IsDir() {
				b.WriteString("bin:")
				b.WriteString(bin)
				b.WriteByte('=')
				b.WriteString(statTarget)
				b.WriteByte(':')
				b.WriteString(strconv.FormatInt(st.ModTime().UnixNano(), 10))
				b.WriteByte(':')
				b.WriteString(strconv.FormatInt(st.Size(), 10))
				b.WriteByte(';')
			}
		}
	}
	return b.String()
}

func agentCatalogEqual(a, b []AgentOption) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i].Kind != b[i].Kind || a[i].Installed != b[i].Installed || a[i].Degraded != b[i].Degraded || a[i].DefaultModel != b[i].DefaultModel || a[i].InstalledVersion != b[i].InstalledVersion || len(a[i].Models) != len(b[i].Models) || len(a[i].VersionGated) != len(b[i].VersionGated) {
			return false
		}
		for j := range a[i].VersionGated {
			if a[i].VersionGated[j] != b[i].VersionGated[j] {
				return false
			}
		}
		for j := range a[i].Models {
			ma, mb := a[i].Models[j], b[i].Models[j]
			if ma.ID != mb.ID || ma.Label != mb.Label || ma.Section != mb.Section || ma.DefaultEffort != mb.DefaultEffort || len(ma.EffortLevels) != len(mb.EffortLevels) {
				return false
			}
			for k := range ma.EffortLevels {
				if ma.EffortLevels[k] != mb.EffortLevels[k] {
					return false
				}
			}
		}
	}
	return true
}
