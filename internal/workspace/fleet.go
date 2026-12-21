package workspace

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

var (
	errInvalidMachineSlug = errors.New("machine name must be 2 to 32 lowercase letters, numbers, or hyphens")
	errMachineExists      = errors.New("a machine with that name already exists")
	errInvalidMachineSize = errors.New("size must be tiny, small, large, or xl")
)

// FleetManager tracks the local machine plus any optional demo or discovered fleet machines.
type FleetManager struct {
	localSlug  string
	localRepo  string
	demo       bool
	broker     *EventBroker
	wakeDelay  time.Duration
	startDelay time.Duration

	mu       sync.RWMutex
	machines map[string]*Machine
	order    []string
}

type projectMeta struct {
	Slug  string `json:"slug"`
	Name  string `json:"name"`
	Class string `json:"class"`
}

// DetectLocalRepo resolves the local repository path from flag, repose-checkout, or cwd.
func DetectLocalRepo(override string) string {
	if p := strings.TrimSpace(override); p != "" {
		if abs, err := filepath.Abs(p); err == nil {
			return abs
		}
		return p
	}
	if p := detectCheckout(context.Background()); p != "" {
		return p
	}
	if cwd, err := os.Getwd(); err == nil && cwd != "" {
		return cwd
	}
	home, _ := os.UserHomeDir()
	return home
}

// detectCheckout asks repose-checkout for the project checkout. It returns ""
// before the first sync or clone, when there is none.
func detectCheckout(ctx context.Context) string {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "repose-checkout").Output()
	if err != nil {
		return ""
	}
	p := strings.TrimSpace(string(out))
	if p == "" {
		return ""
	}
	if st, serr := os.Stat(p); serr != nil || !st.IsDir() {
		return ""
	}
	return p
}

// DetectLocalMachine reads ~/.repose/project.json or falls back to hostname.
func DetectLocalMachine(homeDir string) (slug, name, size string) {
	if homeDir == "" {
		homeDir, _ = os.UserHomeDir()
	}
	if raw, err := os.ReadFile(filepath.Join(homeDir, ".repose", "project.json")); err == nil {
		var meta projectMeta
		if json.Unmarshal(raw, &meta) == nil {
			slug = sanitizeSlug(meta.Slug)
			name = strings.TrimSpace(meta.Name)
			size = normalizeSize(meta.Class)
		}
	}
	if slug == "" {
		host, _ := os.Hostname()
		slug = sanitizeSlug(host)
	}
	if slug == "" {
		slug = "local"
	}
	if name == "" {
		name = slug
	}
	if size == "" {
		size = "large"
	}
	return slug, name, size
}

func NewFleetManager(homeDir, repoRoot string, demo bool, broker *EventBroker) *FleetManager {
	slug, name, size := DetectLocalMachine(homeDir)
	memTotal, memUsed := readLocalMemoryMB()
	diskTotal, diskUsed := readLocalDiskGB(repoRoot)
	hostName, _ := os.Hostname()

	local := &Machine{
		Slug:         slug,
		Name:         name,
		State:        StateRunning,
		Size:         size,
		HostName:     hostName,
		IsLocal:      true,
		MemoryMB:     memTotal,
		MemoryUsedMB: memUsed,
		DiskGB:       diskTotal,
		DiskUsedGB:   diskUsed,
		KeepAwake:    true,
		DefaultRepo:  repoRoot,
	}

	fm := &FleetManager{
		localSlug:  slug,
		localRepo:  repoRoot,
		demo:       demo,
		broker:     broker,
		wakeDelay:  1500 * time.Millisecond,
		startDelay: 1200 * time.Millisecond,
		machines:   map[string]*Machine{slug: local},
		order:      []string{slug},
	}

	if demo {
		now := time.Now().UTC()
		billing := &Machine{
			Slug:         "billing-api",
			Name:         "billing-api",
			State:        StateRunning,
			Resting:      &MachineResting{Since: now.Add(-42 * time.Minute).Format(time.RFC3339), Tier: RestFrozen},
			Size:         "small",
			HostName:     "repose-eu-1",
			IsLocal:      false,
			MemoryMB:     4096,
			MemoryUsedMB: 0,
			DiskGB:       40,
			DiskUsedGB:   11.4,
			KeepAwake:    false,
			DefaultRepo:  "/home/dev/billing-api",
		}
		monitor := &Machine{
			Slug:         "prod-monitor",
			Name:         "prod-monitor",
			State:        StateRunning,
			Resting:      &MachineResting{Since: now.Add(-14 * time.Minute).Format(time.RFC3339), Tier: RestPaused},
			Size:         "tiny",
			HostName:     "repose-eu-1",
			IsLocal:      false,
			MemoryMB:     2048,
			MemoryUsedMB: 148,
			DiskGB:       20,
			DiskUsedGB:   4.8,
			KeepAwake:    false,
			DefaultRepo:  "/home/dev/prod-monitor",
		}
		if slug != billing.Slug {
			fm.machines[billing.Slug] = billing
			fm.order = append(fm.order, billing.Slug)
		}
		if slug != monitor.Slug {
			fm.machines[monitor.Slug] = monitor
			fm.order = append(fm.order, monitor.Slug)
		}
	}

	return fm
}

func (f *FleetManager) LocalSlug() string {
	return f.localSlug
}

func (f *FleetManager) LocalRepo() string {
	f.mu.RLock()
	defer f.mu.RUnlock()
	return f.localRepo
}

// AdoptLocalRepo moves the local machine's project root from one path to
// another, if it is still at from. The server calls it once, when a checkout
// appears on a machine that started with none.
func (f *FleetManager) AdoptLocalRepo(from, to string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.localRepo != from || to == "" {
		return false
	}
	f.localRepo = to
	if m, ok := f.machines[f.localSlug]; ok {
		m.DefaultRepo = to
	}
	return true
}

func (f *FleetManager) IsLocal(slug string) bool {
	return slug == f.localSlug
}

func (f *FleetManager) Exists(slug string) bool {
	f.mu.RLock()
	defer f.mu.RUnlock()
	_, ok := f.machines[slug]
	return ok
}

func (f *FleetManager) Get(slug string) (Machine, bool) {
	f.mu.RLock()
	defer f.mu.RUnlock()
	m, ok := f.machines[slug]
	if !ok {
		return Machine{}, false
	}
	return cloneMachine(m), true
}

// List returns all machines enriched with live dynamic counts.
func (f *FleetManager) List(portCounts, approvalCounts, activeThreadCounts map[string]int) []Machine {
	// Refresh local machine memory/disk stats live.
	memTotal, memUsed := readLocalMemoryMB()
	diskTotal, diskUsed := readLocalDiskGB(f.LocalRepo())

	f.mu.Lock()
	if loc, ok := f.machines[f.localSlug]; ok && loc.State == StateRunning && loc.Resting == nil {
		loc.MemoryMB = memTotal
		loc.MemoryUsedMB = memUsed
		loc.DiskGB = diskTotal
		loc.DiskUsedGB = diskUsed
	}
	out := make([]Machine, 0, len(f.order))
	for _, slug := range f.order {
		m := f.machines[slug]
		if m == nil {
			continue
		}
		cp := cloneMachine(m)
		if portCounts != nil {
			cp.ActivePorts = portCounts[slug]
		}
		if approvalCounts != nil {
			cp.PendingApprovals = approvalCounts[slug]
		}
		if activeThreadCounts != nil {
			cp.ActiveThreads = activeThreadCounts[slug]
		}
		out = append(out, cp)
	}
	f.mu.Unlock()
	return out
}

// CreateMachine validates and creates a new machine starting in StateStarting,
// transitioning to StateRunning after startDelay and publishing fleet.updated.
func (f *FleetManager) CreateMachine(req CreateMachineRequest) (Machine, error) {
	slug := strings.TrimSpace(req.Name)
	if !isValidNewMachineSlug(slug) {
		return Machine{}, errInvalidMachineSlug
	}
	size := strings.ToLower(strings.TrimSpace(req.Size))
	if size == "" {
		size = "small"
	}
	if size != "tiny" && size != "small" && size != "large" && size != "xl" {
		return Machine{}, errInvalidMachineSize
	}
	repo := strings.TrimSpace(req.Repo)
	if repo == "" {
		repo = "/home/dev/" + slug
	}

	memTotal, diskTotal := defaultResourcesForSize(size)
	hostName := "repose-eu-1"
	if !f.demo {
		if h, err := os.Hostname(); err == nil && h != "" {
			hostName = h
		}
	}

	f.mu.Lock()
	if _, exists := f.machines[slug]; exists {
		f.mu.Unlock()
		return Machine{}, errMachineExists
	}
	m := &Machine{
		Slug:         slug,
		Name:         slug,
		State:        StateStarting,
		Size:         size,
		HostName:     hostName,
		IsLocal:      false,
		MemoryMB:     memTotal,
		MemoryUsedMB: 0,
		DiskGB:       diskTotal,
		DiskUsedGB:   1.2,
		KeepAwake:    false,
		DefaultRepo:  repo,
	}
	f.machines[slug] = m
	f.order = append(f.order, slug)
	cp := cloneMachine(m)
	delay := f.startDelay
	f.mu.Unlock()

	f.publishFleet()

	go func() {
		if delay > 0 {
			time.Sleep(delay)
		}
		f.mu.Lock()
		if cur, exists := f.machines[slug]; exists && cur.State == StateStarting {
			cur.State = StateRunning
			cur.Resting = nil
			if cur.MemoryUsedMB == 0 {
				cur.MemoryUsedMB = defaultRunningMem(cur.Size)
			}
		}
		f.mu.Unlock()
		f.publishFleet()
	}()

	return cp, nil
}

// RunLifecycle transitions machine state and broadcasts fleet.updated via SSE.
func (f *FleetManager) RunLifecycle(slug, action string, keepAwake *bool) (Machine, error) {
	f.mu.Lock()
	m, ok := f.machines[slug]
	if !ok {
		f.mu.Unlock()
		return Machine{}, fmt.Errorf("unknown machine %q", slug)
	}

	nowStr := time.Now().UTC().Format(time.RFC3339)
	needAsyncWake := false

	switch action {
	case "wake", "start":
		if m.State == StateRunning && m.Resting == nil {
			cp := cloneMachine(m)
			f.mu.Unlock()
			return cp, nil
		}
		wasFrozen := m.Resting != nil && m.Resting.Tier == RestFrozen
		wasStopped := m.State == StateStopped
		m.Resting = nil
		if wasFrozen || wasStopped || !m.IsLocal {
			m.State = StateStarting
			needAsyncWake = true
		} else {
			m.State = StateRunning
			if m.MemoryUsedMB == 0 {
				m.MemoryUsedMB = defaultRunningMem(m.Size)
			}
		}

	case "freeze":
		if m.IsLocal {
			f.mu.Unlock()
			return Machine{}, errors.New("cannot stop the machine currently serving this workspace")
		}
		m.State = StateRunning
		m.Resting = &MachineResting{Since: nowStr, Tier: RestFrozen}
		m.KeepAwake = false
		m.MemoryUsedMB = 0

	case "pause":
		if m.IsLocal {
			f.mu.Unlock()
			return Machine{}, errors.New("cannot stop the machine currently serving this workspace")
		}
		m.State = StateRunning
		m.Resting = &MachineResting{Since: nowStr, Tier: RestPaused}
		m.KeepAwake = false
		if m.MemoryUsedMB == 0 {
			m.MemoryUsedMB = 148
		}

	case "stop":
		if m.IsLocal {
			f.mu.Unlock()
			return Machine{}, errors.New("cannot stop the machine currently serving this workspace")
		}
		m.State = StateStopped
		m.Resting = nil
		m.KeepAwake = false
		m.MemoryUsedMB = 0

	case "keep_awake":
		if keepAwake != nil {
			m.KeepAwake = *keepAwake
		} else {
			m.KeepAwake = !m.KeepAwake
		}
		if m.KeepAwake && m.Resting != nil {
			m.Resting = nil
			m.State = StateStarting
			needAsyncWake = true
		}

	default:
		f.mu.Unlock()
		return Machine{}, fmt.Errorf("unsupported lifecycle action %q", action)
	}

	cp := cloneMachine(m)
	f.mu.Unlock()

	f.publishFleet()

	if needAsyncWake {
		delay := f.wakeDelay
		go func() {
			time.Sleep(delay)
			f.mu.Lock()
			if cur, exists := f.machines[slug]; exists && cur.State == StateStarting {
				cur.State = StateRunning
				cur.Resting = nil
				if cur.MemoryUsedMB == 0 {
					cur.MemoryUsedMB = defaultRunningMem(cur.Size)
				}
			}
			f.mu.Unlock()
			f.publishFleet()
		}()
	}

	return cp, nil
}

// WakeAndWait wakes a resting or stopped machine and waits until it reaches running.
func (f *FleetManager) WakeAndWait(ctx context.Context, slug string) (int64, error) {
	m, ok := f.Get(slug)
	if !ok {
		return 0, fmt.Errorf("unknown machine %q", slug)
	}
	if m.State == StateRunning && m.Resting == nil {
		return 0, nil
	}
	start := time.Now()
	wasFrozen := m.Resting != nil && m.Resting.Tier == RestFrozen
	if _, err := f.RunLifecycle(slug, "wake", nil); err != nil {
		return 0, err
	}
	if !wasFrozen && m.State == StateRunning {
		return time.Since(start).Milliseconds(), nil
	}
	ticker := time.NewTicker(40 * time.Millisecond)
	defer ticker.Stop()
	deadline := time.After(f.wakeDelay + 2*time.Second)
	for {
		select {
		case <-ctx.Done():
			return 0, ctx.Err()
		case <-deadline:
			return time.Since(start).Milliseconds(), nil
		case <-ticker.C:
			cur, exists := f.Get(slug)
			if !exists {
				return 0, errors.New("machine missing")
			}
			if cur.State == StateRunning && cur.Resting == nil {
				return time.Since(start).Milliseconds(), nil
			}
		}
	}
}

func (f *FleetManager) publishFleet() {
	if f.broker == nil {
		return
	}
	f.broker.Publish(WorkspaceEvent{
		Type: "fleet.updated",
	})
}

func cloneMachine(m *Machine) Machine {
	cp := *m
	if m.Resting != nil {
		r := *m.Resting
		cp.Resting = &r
	}
	return cp
}

func defaultRunningMem(size string) int {
	switch size {
	case "tiny":
		return 340
	case "small":
		return 680
	case "large":
		return 1640
	case "xl":
		return 3200
	default:
		return 640
	}
}

func defaultResourcesForSize(size string) (memMB int, diskGB float64) {
	switch size {
	case "tiny":
		return 2048, 20
	case "small":
		return 4096, 40
	case "large":
		return 8192, 80
	case "xl":
		return 16384, 160
	default:
		return 4096, 40
	}
}

func isValidNewMachineSlug(s string) bool {
	if len(s) < 2 || len(s) > 32 {
		return false
	}
	for i, r := range s {
		isAlnum := (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9')
		if !isAlnum && r != '-' {
			return false
		}
		if (i == 0 || i == len(s)-1) && !isAlnum {
			return false
		}
	}
	return true
}

func normalizeSize(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "tiny", "small", "large", "xl", "owned":
		return strings.ToLower(strings.TrimSpace(raw))
	default:
		return "large"
	}
}

func sanitizeSlug(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	var b strings.Builder
	for _, r := range s {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '-' || r == '_' {
			b.WriteRune(r)
		}
		if b.Len() >= 64 {
			break
		}
	}
	return strings.Trim(b.String(), "-_")
}

func isSafeSlug(s string) bool {
	if s == "" || len(s) > 64 {
		return false
	}
	for _, r := range s {
		if (r < 'a' || r > 'z') && (r < 'A' || r > 'Z') && (r < '0' || r > '9') && r != '-' && r != '_' {
			return false
		}
	}
	return true
}

func readLocalMemoryMB() (totalMB, usedMB int) {
	f, err := os.Open("/proc/meminfo")
	if err != nil {
		return 16384, 3200
	}
	defer func() { _ = f.Close() }()

	var totalKB, availKB int64
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := sc.Text()
		if strings.HasPrefix(line, "MemTotal:") {
			totalKB = parseMemInfoKB(line)
		} else if strings.HasPrefix(line, "MemAvailable:") {
			availKB = parseMemInfoKB(line)
		}
	}
	if totalKB <= 0 {
		return 16384, 3200
	}
	totalMB = int(totalKB / 1024)
	usedKB := totalKB - availKB
	if usedKB < 0 {
		usedKB = 0
	}
	usedMB = int(usedKB / 1024)
	return totalMB, usedMB
}

func parseMemInfoKB(line string) int64 {
	fields := strings.Fields(line)
	if len(fields) < 2 {
		return 0
	}
	v, _ := strconv.ParseInt(fields[1], 10, 64)
	return v
}

func readLocalDiskGB(path string) (totalGB, usedGB float64) {
	if path == "" {
		path = "/"
	}
	var st syscall.Statfs_t
	if err := syscall.Statfs(path, &st); err != nil {
		return 80, 24.5
	}
	bsize := float64(st.Bsize)
	total := float64(st.Blocks) * bsize / (1024 * 1024 * 1024)
	avail := float64(st.Bavail) * bsize / (1024 * 1024 * 1024)
	used := total - avail
	if used < 0 {
		used = 0
	}
	return round1(total), round1(used)
}

func round1(v float64) float64 {
	return math.Round(v*10) / 10
}
