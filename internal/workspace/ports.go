package workspace

import (
	"bytes"
	"context"
	"crypto/tls"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Platform ports excluded from workspace port discovery and preview proxying.
var excludedPlatformPorts = map[int]bool{
	5353: true,
	5355: true,
	5900: true,
	6080: true,
	6081: true,
	9224: true,
	9225: true,
	9226: true,
	9227: true,
	9228: true,
}

var internalAgentProcs = []string{
	"agy",
	".claude-wrapped",
	"claude",
	"codex",
	".codex-wrapped",
	"opencode",
	"gemini",
	"pi",
	"repose-workspace",
	"repose-cockpit",
	"cloudflared",
	"systemd-resolve",
	"sshd",
	"gopls",
	"rust-analyzer",
	"tsserver",
	"pyright",
	"eslint_d",
	"biome",
}

var (
	ssPIDRe     = regexp.MustCompile(`users:\(\("([^"]+)",pid=(\d+)`)
	htmlTitleRe = regexp.MustCompile(`(?is)<title[^>]*>(.*?)</title>`)
)

// ListPorts discovers live user-facing listening ports on the machine.
func (s *Server) ListPorts(ctx context.Context, machine string) []ListeningPort {
	return s.listPorts(ctx, machine, false)
}

// ListPortsFresh bypasses the short-lived ports cache while still coalescing
// concurrent scans.
func (s *Server) ListPortsFresh(ctx context.Context, machine string) []ListeningPort {
	return s.listPorts(ctx, machine, true)
}

func (s *Server) listPorts(ctx context.Context, machine string, force bool) []ListeningPort {
	if !s.fleet.IsLocal(machine) {
		return []ListeningPort{}
	}

	val := s.portsCache.Do(machine, force, func() any {
		ports := s.scanLocalPorts(ctx)
		s.publishIfPortsChanged(ports)
		return ports
	})
	return val.([]ListeningPort)
}

func (s *Server) scanLocalPorts(ctx context.Context) []ListeningPort {
	ctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()

	out, err := exec.CommandContext(ctx, "ss", "-Hltpn").Output()
	if err != nil {
		return []ListeningPort{}
	}

	// Map tmux pane PIDs -> window name + agent for 12-hop ancestor attribution.
	paneByPID := listTmuxPaneOwners(ctx)

	type candidateKey struct {
		port int
		pid  int
	}
	byKey := make(map[candidateKey]*portCandidate)

	for _, line := range strings.Split(string(out), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 4 {
			continue
		}
		host, port, ok := parseHostPort(fields[3])
		if !ok || port < 1024 || port > 65535 {
			continue
		}
		if !isLoopbackOrWildcardHost(host) {
			continue
		}
		if s.isExcludedPort(port) {
			continue
		}

		procName := ""
		pid := 0
		if m := ssPIDRe.FindStringSubmatch(line); m != nil {
			procName = m[1]
			pid, _ = strconv.Atoi(m[2])
		}
		v4, v6 := listenFamilies(host)

		key := candidateKey{port: port, pid: pid}
		if existing, exists := byKey[key]; exists {
			existing.hasV4 = existing.hasV4 || v4
			existing.hasV6 = existing.hasV6 || v6
			existing.port.Host = mergeListenHost(existing.port.Host, host)
			continue
		}

		c := &portCandidate{
			port: ListeningPort{
				Port:    port,
				Host:    normalizeListenHost(host),
				PID:     pid,
				Process: procName,
			},
			hasV4:        v4,
			hasV6:        v6,
			rootHighPort: pid == 0 && port >= 40000,
		}
		if pid > 0 {
			enrichCandidatePID(c, paneByPID)
		}
		if isInternalOrNoisePort(c.port.Port, c.port.PID, c.port.Process, c.cmd) {
			continue
		}
		if c.isWorkspaceEnv || isWorkspaceSelfPort(c.port.Port, c.port.Process, c.cmd, c.cwd, "") {
			continue
		}
		c.port.Framework = detectFramework(c.port.Process, c.cmd)
		byKey[key] = c
	}

	var wg sync.WaitGroup
	for _, c := range byKey {
		wg.Add(1)
		go func(cand *portCandidate) {
			defer wg.Done()
			probeCandidateHTTP(ctx, cand)
		}(c)
	}
	wg.Wait()

	candidates := make([]*portCandidate, 0, len(byKey))
	for _, c := range byKey {
		// Unowned high ephemeral listeners (>=40000 with pid=0) are kept only when
		// they actually answer HTTP (e.g., Docker published web containers via docker-proxy).
		if c.rootHighPort && !c.port.HTTPOK {
			continue
		}
		if isWorkspaceSelfPort(c.port.Port, c.port.Process, c.cmd, c.cwd, c.port.Title) {
			continue
		}
		candidates = append(candidates, c)
	}

	winners := selectBestPortCandidates(candidates)
	result := make([]ListeningPort, 0, len(winners))
	needsEvac := false
	for _, c := range winners {
		if c.port.PID > 1 {
			if s.runner != nil && s.runner.servers != nil {
				tid, scope := s.runner.servers.LookupPortOwner(c.port.PID)
				if tid != "" {
					c.port.ThreadID = tid
					c.port.ThreadTitle = s.runner.threadTitleByID(tid)
				}
				if scope != "" {
					c.port.Scope = scope
				} else if unit := readProcCgroupUnit(c.port.PID); unit != "" && unit != readProcCgroupUnit(os.Getpid()) &&
					strings.HasPrefix(unit, "repose-agent-") && strings.HasSuffix(unit, ".scope") {
					needsEvac = true
				}
			}
			if !isProtectedStopProcess(c.port.PID, c.port.Process) && pidOwnedByCurrentUser(c.port.PID) {
				c.port.CanStop = true
			}
		}
		if c.port.Title == "" {
			switch {
			case c.port.Framework != "" && c.cwd != "":
				c.port.Title = fmt.Sprintf("%s (%s)", c.port.Framework, filepath.Base(c.cwd))
			case c.port.Framework != "":
				c.port.Title = c.port.Framework
			case c.port.Process != "":
				c.port.Title = c.port.Process
			default:
				c.port.Title = fmt.Sprintf("Port %d", c.port.Port)
			}
		}
		result = append(result, c.port)
	}
	if needsEvac && s.runner != nil && s.runner.servers != nil {
		go func() {
			if s.runner.servers.EvacuateAll(context.Background()) > 0 {
				s.portsCache.Forget(s.fleet.LocalSlug())
				s.TriggerPortsScan()
			}
		}()
	}

	sort.Slice(result, func(i, j int) bool {
		if result[i].HTTPOK != result[j].HTTPOK {
			return result[i].HTTPOK
		}
		return result[i].Port < result[j].Port
	})
	return normalizePorts(result)
}

// selectBestPortCandidates deduplicates same-port listeners across IPv4/IPv6
// when distinct processes bind the same port, preferring listeners that answer
// HTTP, then IPv4 over IPv6-only, then owned PIDs over unowned (pid=0).
func selectBestPortCandidates(candidates []*portCandidate) []*portCandidate {
	bestByPort := make(map[int]*portCandidate, len(candidates))
	for _, c := range candidates {
		prev, exists := bestByPort[c.port.Port]
		if !exists || isBetterPortCandidate(c, prev) {
			bestByPort[c.port.Port] = c
		}
	}
	out := make([]*portCandidate, 0, len(bestByPort))
	for _, c := range bestByPort {
		out = append(out, c)
	}
	return out
}

func isBetterPortCandidate(a, b *portCandidate) bool {
	if a.port.HTTPOK != b.port.HTTPOK {
		return a.port.HTTPOK
	}
	if a.hasV4 != b.hasV4 {
		return a.hasV4
	}
	aHasPID := a.port.PID > 0
	bHasPID := b.port.PID > 0
	if aHasPID != bHasPID {
		return aHasPID
	}
	if a.port.PID != b.port.PID {
		return a.port.PID < b.port.PID
	}
	return a.port.Host < b.port.Host
}

func (s *Server) isExcludedPort(port int) bool {
	if port < 1024 || port > 65535 {
		return true
	}
	if excludedPlatformPorts[port] {
		return true
	}
	if s.httpPort > 0 && port == s.httpPort {
		return true
	}
	if s.previewPort > 0 && port == s.previewPort {
		return true
	}
	return false
}

func isInternalOrNoisePort(port, pid int, proc, cmd string) bool {
	lowerProc := strings.ToLower(proc)
	lowerCmd := strings.ToLower(cmd)
	for _, internal := range internalAgentProcs {
		if lowerProc == internal || strings.HasPrefix(lowerProc, internal+"-") || strings.HasPrefix(lowerProc, internal+".") {
			return true
		}
	}
	if strings.HasSuffix(lowerProc, ".test") || strings.Contains(lowerCmd, "/go-build") || strings.Contains(lowerCmd, ".test ") {
		return true
	}
	return false
}

type tmuxPaneOwner struct {
	window string
	agent  AgentKind
}

func listTmuxPaneOwners(ctx context.Context) map[int]tmuxPaneOwner {
	out, err := exec.CommandContext(ctx, "tmux", "list-windows", "-a", "-F", "#{session_name}\t#{window_name}\t#{pane_pid}\t#{pane_current_command}").Output()
	if err != nil {
		return nil
	}
	res := make(map[int]tmuxPaneOwner)
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		parts := strings.Split(line, "\t")
		if len(parts) < 4 || strings.HasPrefix(parts[0], wsViewSessionPrefix) {
			continue
		}
		pid, _ := strconv.Atoi(parts[2])
		if pid <= 0 {
			continue
		}
		res[pid] = tmuxPaneOwner{
			window: parts[1],
			agent:  matchAgentKind(parts[3]),
		}
	}
	return res
}

type portCandidate struct {
	port           ListeningPort
	cmd            string
	cwd            string
	isWorkspaceEnv bool
	hasV4          bool
	hasV6          bool
	rootHighPort   bool
}

// isWorkspaceSelfPort filters out Repose's own web dev server (e.g., apps/web
// Vite/SvelteKit server on :5173) so users never see a recursive mirror of the
// workspace UI in Preview alongside their real application ports.
func isWorkspaceSelfPort(port int, proc, cmd, cwd, title string) bool {
	lowerProc := strings.ToLower(proc)
	lowerCmd := strings.ToLower(cmd)
	cwdSlash := filepath.ToSlash(strings.TrimRight(cwd, "/"))
	lowerCWD := strings.ToLower(cwdSlash)

	isVite := strings.Contains(lowerCmd, "vite") || strings.Contains(lowerCmd, "svelte-kit") || strings.Contains(lowerProc, "vite")
	if isVite {
		if cwd != "" {
			if st, err := os.Stat(filepath.Join(cwd, "src", "routes", "workspace")); err == nil && st.IsDir() {
				return true
			}
		}
		inAppsWeb := strings.HasSuffix(lowerCWD, "/apps/web") || (cwd == "" && strings.Contains(lowerCmd, "/apps/web/"))
		if inAppsWeb && (port == 5173 || strings.Contains(lowerCWD, "repose") || strings.Contains(lowerCWD, "kanali") || strings.Contains(lowerCmd, "repose") || strings.Contains(lowerCmd, "kanali")) {
			return true
		}
	}

	if port == 5173 {
		lowerTitle := strings.ToLower(strings.TrimSpace(title))
		if lowerTitle == "repose" ||
			strings.HasPrefix(lowerTitle, "repose:") ||
			strings.HasPrefix(lowerTitle, "repose -") ||
			strings.HasPrefix(lowerTitle, "repose —") ||
			strings.Contains(lowerTitle, "repose workspace") {
			return true
		}
	}
	return false
}

func enrichCandidatePID(c *portCandidate, paneByPID map[int]tmuxPaneOwner) {
	var firstArg string
	if raw, err := os.ReadFile(fmt.Sprintf("/proc/%d/cmdline", c.port.PID)); err == nil && len(raw) > 0 {
		parts := bytes.Split(bytes.TrimRight(raw, "\x00"), []byte{0})
		args := make([]string, 0, len(parts))
		for _, part := range parts {
			if len(part) > 0 {
				args = append(args, string(part))
			}
		}
		if len(args) > 0 {
			firstArg = filepath.Base(args[0])
		}
		c.cmd = strings.Join(args, " ")
	}
	if cwd, err := os.Readlink(fmt.Sprintf("/proc/%d/cwd", c.port.PID)); err == nil {
		c.cwd = cwd
	}
	// Check only for the PUBLIC_WORKSPACE_MODE key presence without ever storing or logging env values.
	if envRaw, err := os.ReadFile(fmt.Sprintf("/proc/%d/environ", c.port.PID)); err == nil {
		if bytes.Contains(envRaw, []byte("PUBLIC_WORKSPACE_MODE=")) {
			c.isWorkspaceEnv = true
		}
	}
	if c.port.Process == "" || c.port.Process == "MainThread" {
		if firstArg != "" {
			c.port.Process = firstArg
		} else if c.port.Process == "" {
			if comm, err := os.ReadFile(fmt.Sprintf("/proc/%d/comm", c.port.PID)); err == nil {
				c.port.Process = strings.TrimSpace(string(comm))
			}
		}
	}

	// Walk parent PIDs up to 12 hops to attribute to a tmux window/agent.
	cur := c.port.PID
	for hops := 0; hops < 12 && cur > 1; hops++ {
		if owner, ok := paneByPID[cur]; ok {
			c.port.TmuxWindow = owner.window
			c.port.Agent = owner.agent
			break
		}
		ppid := readProcPPID(cur)
		if ppid <= 1 || ppid == cur {
			break
		}
		cur = ppid
	}
}

func readProcPPID(pid int) int {
	raw, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return 0
	}
	s := string(raw)
	closeParen := strings.LastIndex(s, ")")
	if closeParen < 0 || closeParen+2 >= len(s) {
		return 0
	}
	fields := strings.Fields(s[closeParen+2:])
	if len(fields) < 2 {
		return 0
	}
	ppid, _ := strconv.Atoi(fields[1])
	return ppid
}

func probeCandidateHTTP(ctx context.Context, c *portCandidate) {
	hosts := probeHostsForCandidate(c)
	tr := &http.Transport{
		Proxy: nil,
		DialContext: (&net.Dialer{
			Timeout: 250 * time.Millisecond,
		}).DialContext,
		ResponseHeaderTimeout: 1500 * time.Millisecond,
		DisableKeepAlives:     true,
		TLSClientConfig: &tls.Config{
			// Loopback-only probe for local self-signed HTTPS dev servers (DECISIONS I-2750).
			InsecureSkipVerify: true, //nolint:gosec
		},
	}
	defer tr.CloseIdleConnections()

	client := &http.Client{
		Transport: tr,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}

	for _, host := range hosts {
		for _, scheme := range []string{"http", "https"} {
			probeCtx, cancel := context.WithTimeout(ctx, 1800*time.Millisecond)
			target := scheme + "://" + net.JoinHostPort(host, strconv.Itoa(c.port.Port)) + "/"
			req, err := http.NewRequestWithContext(probeCtx, http.MethodGet, target, nil)
			if err != nil {
				cancel()
				continue
			}
			resp, err := client.Do(req)
			if err != nil {
				cancel()
				continue
			}

			var body []byte
			ct := strings.ToLower(resp.Header.Get("Content-Type"))
			shouldReadTitle := !strings.Contains(ct, "text/event-stream") &&
				(ct == "" || strings.Contains(ct, "text/html") || strings.Contains(ct, "application/xhtml") || resp.StatusCode == http.StatusBadRequest)
			if shouldReadTitle {
				readTimer := time.AfterFunc(250*time.Millisecond, func() {
					_ = resp.Body.Close()
				})
				body, _ = io.ReadAll(io.LimitReader(resp.Body, 16<<10))
				readTimer.Stop()
			}
			_ = resp.Body.Close()
			cancel()

			if scheme == "http" && resp.StatusCode == http.StatusBadRequest && isPlainHTTPToHTTPSHint(body) {
				continue
			}

			c.port.HTTPOK = true
			if xpb := resp.Header.Get("X-Powered-By"); xpb != "" && c.port.Framework == "" {
				c.port.Framework = xpb
			}
			if srv := resp.Header.Get("Server"); srv != "" && c.port.Framework == "" {
				if len(srv) > 28 {
					srv = srv[:28]
				}
				c.port.Framework = srv
			}
			if !strings.Contains(ct, "text/event-stream") &&
				(ct == "" || strings.Contains(ct, "text/html") || strings.Contains(ct, "application/xhtml")) {
				if m := htmlTitleRe.FindSubmatch(body); m != nil {
					title := strings.Join(strings.Fields(strings.TrimSpace(string(m[1]))), " ")
					if len(title) > 60 {
						title = title[:57] + "..."
					}
					c.port.Title = title
				}
			}
			return
		}
	}
}

func isPlainHTTPToHTTPSHint(body []byte) bool {
	lower := strings.ToLower(string(body))
	return strings.Contains(lower, "http request to an https") ||
		strings.Contains(lower, "http request was sent to https") ||
		strings.Contains(lower, "plain http request was sent to https") ||
		strings.Contains(lower, "speaking plain http to an ssl-enabled")
}

func probeHostsForCandidate(c *portCandidate) []string {
	switch {
	case c.hasV4 && !c.hasV6:
		return []string{"127.0.0.1"}
	case c.hasV6 && !c.hasV4:
		return []string{"::1"}
	default:
		return []string{"127.0.0.1", "::1"}
	}
}

func parseHostPort(addr string) (string, int, bool) {
	idx := strings.LastIndex(addr, ":")
	if idx < 0 {
		return "", 0, false
	}
	host := strings.Trim(addr[:idx], "[]")
	if zoneIdx := strings.IndexByte(host, '%'); zoneIdx >= 0 {
		host = host[:zoneIdx]
	}
	port, err := strconv.Atoi(addr[idx+1:])
	if err != nil {
		return "", 0, false
	}
	return host, port, true
}

func isLoopbackOrWildcardHost(host string) bool {
	if strings.HasPrefix(host, "127.0.0.5") {
		return false
	}
	switch host {
	case "", "*", "0.0.0.0", "::", "::1", "127.0.0.1":
		return true
	}
	return strings.HasPrefix(host, "127.")
}

func listenFamilies(host string) (v4, v6 bool) {
	switch host {
	case "", "*", "::":
		return true, true
	case "::1":
		return false, true
	default:
		return true, false
	}
}

func mergeListenHost(existing, incoming string) string {
	norm := normalizeListenHost(incoming)
	if existing == "0.0.0.0" || norm == "0.0.0.0" {
		return "0.0.0.0"
	}
	if existing == "127.0.0.1" || norm == "127.0.0.1" {
		return "127.0.0.1"
	}
	if existing != "" {
		return existing
	}
	return norm
}

func normalizeListenHost(h string) string {
	switch h {
	case "", "*", "0.0.0.0", "::":
		return "0.0.0.0"
	case "::1":
		return "::1"
	default:
		return h
	}
}

func detectFramework(proc, cmd string) string {
	l := strings.ToLower(proc + " " + cmd)
	switch {
	case strings.Contains(l, "vite"):
		if strings.Contains(l, "svelte") || strings.Contains(l, "apps/web") {
			return "SvelteKit / Vite"
		}
		return "Vite"
	case strings.Contains(l, "next-server") || strings.Contains(l, "next dev") || strings.Contains(l, "next start"):
		return "Next.js"
	case strings.Contains(l, "astro"):
		return "Astro"
	case strings.Contains(l, "uvicorn") || strings.Contains(l, "fastapi"):
		return "FastAPI"
	case strings.Contains(l, "flask"):
		return "Flask"
	case strings.Contains(l, "http.server"):
		return "Python HTTP"
	case strings.Contains(l, "python"):
		return "Python"
	case strings.Contains(l, "postgres"):
		return "PostgreSQL"
	case strings.Contains(l, "redis"):
		return "Redis"
	case strings.Contains(l, "go run") || strings.Contains(l, "cmd/api"):
		return "Go HTTP"
	case strings.Contains(l, "bun"):
		return "Bun"
	case strings.Contains(l, "node"):
		return "Node.js"
	case strings.Contains(l, "puma") || strings.Contains(l, "ruby"):
		return "Rails"
	case strings.Contains(l, "cargo"):
		return "Rust"
	default:
		return ""
	}
}

func matchAgentKind(name string) AgentKind {
	l := strings.ToLower(strings.TrimSpace(name))
	switch {
	case l == "claude" || strings.Contains(l, "claude-wrapped"):
		return AgentClaude
	case l == "codex" || strings.Contains(l, "codex-wrapped"):
		return AgentCodex
	case l == "agy" || strings.HasPrefix(l, "agy-"):
		return AgentAgy
	case l == "opencode":
		return AgentOpenCode
	case l == "gemini":
		return AgentGemini
	case l == "pi":
		return AgentPi
	default:
		return ""
	}
}
