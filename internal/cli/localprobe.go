package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/heracraft/repose/internal/localaddr"
)

const (
	// localProbeTimeout bounds one parallel cryptographic SSH-KEX LAN/VPN probe.
	// On a local LAN, TCP + SSH KEX + Ed25519 Host CA verification completes in
	// 5-15 ms; over WireGuard/Tailscale VPN it completes in 40-150 ms; when away,
	// unreachable RFC1918 packets drop after this cap and fall back to central edge.
	localProbeTimeout = 250 * time.Millisecond

	// probeHitTTL and probeMissTTL bound the interface-fingerprinted probe cache.
	// Switching Wi-Fi, cellular, or VPN changes LocalInterfaceFingerprint and
	// invalidates the cache immediately regardless of TTL; reattacher also forces
	// a fresh probe after a connection drop, and ConnectTimeout 5 bounds dead LAN
	// routes so longer TTLs avoid repeated probes without hurting UX.
	probeHitTTL  = 5 * time.Minute
	probeMissTTL = 2 * time.Minute

	localHostsFileName = "local-hosts.json"
	probeCacheFileName = ".probe-cache.json"
)

// localRoute is the resolved SSH endpoint for one project when reachable locally.
type localRoute struct {
	HostID       string
	HostName     string // validated private/VPN IP literal
	Port         int
	HostKeyAlias string // <host-id>.host.repose
}

type localHostsMeta struct {
	Hosts    map[string][]string `json:"hosts"`    // host_id -> validated local ip:port addrs
	Projects map[string]string   `json:"projects"` // slug -> host_id
}

type probeCacheEntry struct {
	Addr      string    `json:"addr"` // winning ip:port, or "" on miss
	CheckedAt time.Time `json:"checked_at"`
}

type probeCacheFile struct {
	Fingerprint string                     `json:"fingerprint"`
	Entries     map[string]probeCacheEntry `json:"entries"` // host_id -> verdict
}

// localDirectDisabled reports whether the user disabled direct LAN/VPN SSH.
func localDirectDisabled() bool {
	v := strings.ToLower(strings.TrimSpace(os.Getenv(envSSHDirect)))
	return v == "0" || v == "off" || v == "false" || v == "no"
}

// probeHostFn allows unit tests to stub network probing while keeping full
// cryptographic KEX verification in production.
var probeHostFn = probeLocalHostKEX

var errProbeHostVerified = errors.New("repose local probe host verified")

// probeLocalHostKEX dials candidate private/VPN addrs in parallel and performs
// an SSH key exchange up to HostKeyCallback, cryptographically verifying the
// server's Host CA certificate for principal <host-id>.host.repose before
// aborting cleanly ahead of userauth (DECISIONS I-3042).
//
// An unrelated or malicious machine sharing the same RFC1918 IP on coffee-shop
// Wi-Fi cannot forge a Host CA certificate for <host-id>.host.repose and is
// skipped without touching OpenSSH or risking a DoS of the fallback path.
func probeLocalHostKEX(ctx context.Context, hostID string, addrs []string, hostCAPub string) (string, bool) {
	principal := localaddr.HostPrincipal(hostID)
	if principal == "" || strings.TrimSpace(hostCAPub) == "" {
		return "", false
	}
	caKey, _, _, _, err := ssh.ParseAuthorizedKey([]byte(strings.TrimSpace(hostCAPub)))
	if err != nil {
		return "", false
	}
	clean := localaddr.SanitizeList(addrs)
	if len(clean) == 0 {
		return "", false
	}

	pctx, cancel := context.WithTimeout(ctx, localProbeTimeout)
	defer cancel()

	type result struct {
		addr string
		ok   bool
	}
	ch := make(chan result, len(clean))
	var wg sync.WaitGroup
	for _, addr := range clean {
		wg.Add(1)
		go func(a string) {
			defer wg.Done()
			ok := verifyHostKEX(pctx, a, principal, caKey)
			ch <- result{addr: a, ok: ok}
		}(addr)
	}
	go func() {
		wg.Wait()
		close(ch)
	}()

	for res := range ch {
		if res.ok {
			cancel()
			return res.addr, true
		}
	}
	return "", false
}

func verifyHostKEX(ctx context.Context, addr, principal string, hostCA ssh.PublicKey) bool {
	d := &net.Dialer{}
	conn, err := d.DialContext(ctx, "tcp", addr)
	if err != nil {
		return false
	}
	defer func() { _ = conn.Close() }()
	if deadline, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(deadline)
	}
	done := make(chan struct{})
	defer close(done)
	go func() {
		select {
		case <-ctx.Done():
			_ = conn.Close()
		case <-done:
		}
	}()

	checker := &ssh.CertChecker{
		IsHostAuthority: func(auth ssh.PublicKey, _ string) bool {
			return string(auth.Marshal()) == string(hostCA.Marshal())
		},
	}
	verified := false
	ccfg := &ssh.ClientConfig{
		User:          "probe",
		ClientVersion: "SSH-2.0-repose-probe",
		HostKeyCallback: func(_ string, remote net.Addr, key ssh.PublicKey) error {
			if err := checker.CheckHostKey(principal+":22220", remote, key); err != nil {
				return err
			}
			verified = true
			return errProbeHostVerified
		},
	}
	c, _, _, err := ssh.NewClientConn(conn, principal+":22", ccfg)
	if c != nil {
		_ = c.Close()
	}
	if verified || errors.Is(err, errProbeHostVerified) {
		return true
	}
	return false
}

// hostCAPubFromKnownHosts extracts the SSH Host CA public key line from
// ~/.ssh/repose/known_hosts so zero-API probes can cryptographically verify
// <host-id>.host.repose certificates.
func hostCAPubFromKnownHosts(sd string) string {
	b, err := os.ReadFile(filepath.Join(sd, "known_hosts"))
	if err != nil {
		return ""
	}
	for _, line := range strings.Split(string(b), "\n") {
		f := strings.Fields(line)
		if len(f) < 4 || f[0] != "@cert-authority" {
			continue
		}
		return strings.Join(f[2:], " ")
	}
	return ""
}

func saveLocalHostsMeta(sd string, projects []Project, extraHosts map[string][]string) {
	meta := localHostsMeta{
		Hosts:    make(map[string][]string),
		Projects: make(map[string]string),
	}
	for hid, addrs := range extraHosts {
		if clean := localaddr.SanitizeList(addrs); len(clean) > 0 && localaddr.HostPrincipal(hid) != "" {
			meta.Hosts[hid] = clean
		}
	}
	for _, p := range projects {
		if p.HostID == "" || localaddr.HostPrincipal(p.HostID) == "" {
			continue
		}
		if clean := localaddr.SanitizeList(p.LocalAddrs); len(clean) > 0 {
			meta.Hosts[p.HostID] = clean
			meta.Projects[p.Slug] = p.HostID
		} else if _, ok := meta.Hosts[p.HostID]; ok {
			meta.Projects[p.Slug] = p.HostID
		}
	}
	path := filepath.Join(sd, localHostsFileName)
	if len(meta.Hosts) == 0 {
		_ = os.Remove(path)
		return
	}
	b, err := json.Marshal(meta)
	if err != nil {
		return
	}
	_ = writeFileAtomic(path, b, 0o600)
}

func loadLocalHostsMeta(sd string) *localHostsMeta {
	b, err := os.ReadFile(filepath.Join(sd, localHostsFileName))
	if err != nil {
		return nil
	}
	var meta localHostsMeta
	if err := json.Unmarshal(b, &meta); err != nil {
		return nil
	}
	return &meta
}

func loadProbeCache(sd, fp string) *probeCacheFile {
	b, err := os.ReadFile(filepath.Join(sd, probeCacheFileName))
	if err != nil {
		return &probeCacheFile{Fingerprint: fp, Entries: map[string]probeCacheEntry{}}
	}
	var pc probeCacheFile
	if err := json.Unmarshal(b, &pc); err != nil || pc.Fingerprint != fp {
		return &probeCacheFile{Fingerprint: fp, Entries: map[string]probeCacheEntry{}}
	}
	if pc.Entries == nil {
		pc.Entries = map[string]probeCacheEntry{}
	}
	return &pc
}

func saveProbeCache(sd string, pc *probeCacheFile) {
	if pc == nil {
		return
	}
	b, err := json.Marshal(pc)
	if err != nil {
		return
	}
	_ = writeFileAtomic(filepath.Join(sd, probeCacheFileName), b, 0o600)
}

// resolveLocalRoutes probes each unique owned host in projects (parallel,
// interface-fingerprinted cached) and returns slug -> localRoute for reachable
// hosts. Projects on unreachable owned hosts or fleet hosts are omitted (edge).
func resolveLocalRoutes(ctx context.Context, sd string, projects []Project, extraHosts map[string][]string, hostCAPub string, forceProbe bool) map[string]localRoute {
	if localDirectDisabled() {
		return nil
	}
	if hostCAPub == "" {
		hostCAPub = hostCAPubFromKnownHosts(sd)
	}
	if hostCAPub == "" {
		return nil
	}
	hostAddrs := make(map[string][]string)
	for hid, addrs := range extraHosts {
		if clean := localaddr.SanitizeList(addrs); len(clean) > 0 {
			hostAddrs[hid] = clean
		}
	}
	for _, p := range projects {
		if p.HostID != "" && len(p.LocalAddrs) > 0 {
			if clean := localaddr.SanitizeList(p.LocalAddrs); len(clean) > 0 {
				hostAddrs[p.HostID] = clean
			}
		}
	}
	if len(hostAddrs) == 0 {
		return nil
	}

	now := time.Now()
	fp := localaddr.LocalInterfaceFingerprint()
	cache := loadProbeCache(sd, fp)
	cacheDirty := false

	type probeRes struct {
		hostID string
		addr   string
	}
	var toProbe []string
	winners := make(map[string]string, len(hostAddrs))
	for hid := range hostAddrs {
		if !forceProbe {
			if ent, ok := cache.Entries[hid]; ok {
				ttl := probeMissTTL
				if ent.Addr != "" {
					ttl = probeHitTTL
				}
				if now.Sub(ent.CheckedAt) < ttl {
					if ent.Addr != "" {
						winners[hid] = ent.Addr
					}
					continue
				}
			}
		}
		toProbe = append(toProbe, hid)
	}

	if len(toProbe) > 0 {
		resCh := make(chan probeRes, len(toProbe))
		var wg sync.WaitGroup
		for _, hid := range toProbe {
			wg.Add(1)
			go func(id string, addrs []string) {
				defer wg.Done()
				addr, ok := probeHostFn(ctx, id, addrs, hostCAPub)
				if !ok {
					addr = ""
				}
				resCh <- probeRes{hostID: id, addr: addr}
			}(hid, hostAddrs[hid])
		}
		wg.Wait()
		close(resCh)
		for r := range resCh {
			cache.Entries[r.hostID] = probeCacheEntry{Addr: r.addr, CheckedAt: now}
			cacheDirty = true
			if r.addr != "" {
				winners[r.hostID] = r.addr
			}
		}
	}
	if cacheDirty {
		saveProbeCache(sd, cache)
	}

	out := make(map[string]localRoute)
	for _, p := range projects {
		addr := winners[p.HostID]
		if addr == "" {
			continue
		}
		if lr, ok := makeLocalRoute(p.HostID, addr); ok {
			out[p.Slug] = lr
		}
	}
	return out
}

func makeLocalRoute(hostID, addr string) (localRoute, bool) {
	ap, err := localaddr.ParseAndValidate(addr)
	if err != nil {
		return localRoute{}, false
	}
	principal := localaddr.HostPrincipal(hostID)
	if principal == "" {
		return localRoute{}, false
	}
	return localRoute{
		HostID:       hostID,
		HostName:     ap.Addr().String(),
		Port:         int(ap.Port()),
		HostKeyAlias: principal,
	}, true
}

// refreshProjectLocalRoute re-probes the owned host for slug (if any) and
// updates that project's Host block in ~/.ssh/repose/hosts when the winning
// route (LAN/VPN ip:port vs central edge) changed. Called from ssh-prepare,
// connectFast, desktopd connect, and reattacher so network switches (home Wi-Fi
// <-> cellular <-> VPN) flip cleanly without waiting for certificate renewal
// (DECISIONS I-3042).
func refreshProjectLocalRoute(ctx context.Context, sd, slug string, forceProbe bool) (expectedHost string, changed bool) {
	gw := gatewayFromKnownHosts(sd)
	var hid string
	var addrs []string
	if meta := loadLocalHostsMeta(sd); meta != nil {
		hid = meta.Projects[slug]
		if hid != "" {
			addrs = meta.Hosts[hid]
		}
	}

	var wantRoute *localRoute
	if !localDirectDisabled() && hid != "" && len(addrs) > 0 {
		routes := resolveLocalRoutes(ctx, sd, []Project{{Slug: slug, HostID: hid, LocalAddrs: addrs}}, nil, "", forceProbe)
		if lr, ok := routes[slug]; ok {
			wantRoute = &lr
		}
	}

	wantHost := gw.Host
	wantPort := gw.Port
	wantAlias := ""
	if wantRoute != nil {
		wantHost = wantRoute.HostName
		wantPort = wantRoute.Port
		wantAlias = wantRoute.HostKeyAlias
	}

	hostsPath := filepath.Join(sd, sshHostsName)
	raw, err := os.ReadFile(hostsPath)
	if err != nil {
		return wantHost, false
	}
	updated, didChange := rewriteHostBlockEndpoint(string(raw), slug, wantHost, wantPort, wantAlias)
	if didChange {
		if err := writeFileAtomic(hostsPath, []byte(updated), 0o600); err == nil {
			// Close any old ControlMaster bound to the previous route so the
			// next ssh does not ride a dead or wrong-path socket.
			muxExit(ctx, sd, slug+".repose")
			return wantHost, true
		}
	}
	return wantHost, false
}

// hostBlockHostName returns the current HostName directive of slug.repose in
// ~/.ssh/repose/hosts, or fallback when absent.
func hostBlockHostName(sd, slug, fallback string) string {
	raw, err := os.ReadFile(filepath.Join(sd, sshHostsName))
	if err != nil {
		return fallback
	}
	in := false
	for _, line := range strings.Split(string(raw), "\n") {
		t := strings.TrimSpace(line)
		if k, v, ok := strings.Cut(t, " "); ok && strings.EqualFold(k, "Host") {
			in = strings.TrimSpace(v) == slug+".repose"
			continue
		}
		if in {
			if k, v, ok := strings.Cut(t, " "); ok && strings.EqualFold(k, "HostName") {
				if h := strings.TrimSpace(v); h != "" {
					return h
				}
			}
		}
	}
	return fallback
}

// rewriteHostBlockEndpoint updates HostName, Port, and HostKeyAlias inside
// slug.repose's block in ~/.ssh/repose/hosts while keeping every other line intact.
func rewriteHostBlockEndpoint(cfg, slug, hostName string, port int, hostKeyAlias string) (string, bool) {
	lines := strings.Split(cfg, "\n")
	var out []string
	in := false
	found := false
	emitted := false
	emitEndpoint := func() {
		if emitted {
			return
		}
		emitted = true
		out = append(out, fmt.Sprintf("  HostName %s", hostName))
		if port != defaultGatewayPort && port > 0 {
			out = append(out, fmt.Sprintf("  Port %d", port))
		}
		if hostKeyAlias != "" {
			out = append(out, fmt.Sprintf("  HostKeyAlias %s", hostKeyAlias))
			out = append(out, "  ConnectTimeout 5")
		}
	}
	for _, line := range lines {
		t := strings.TrimSpace(line)
		if k, v, ok := strings.Cut(t, " "); ok && strings.EqualFold(k, "Host") {
			if in {
				emitEndpoint()
			}
			in = strings.TrimSpace(v) == slug+".repose"
			if in {
				found = true
				emitted = false
			}
			out = append(out, line)
			continue
		}
		if in {
			if k, _, ok := strings.Cut(t, " "); ok {
				switch strings.ToLower(k) {
				case "hostname":
					emitEndpoint()
					continue
				case "port", "hostkeyalias", "connecttimeout":
					continue
				}
			}
			// Keep `# project ...` comments above HostName.
			if strings.HasPrefix(t, "#") {
				out = append(out, line)
				continue
			}
			emitEndpoint()
		}
		out = append(out, line)
	}
	if in {
		emitEndpoint()
	}
	if !found {
		return cfg, false
	}
	next := strings.Join(out, "\n")
	return next, next != cfg
}

var _ = strconv.Itoa // keep strconv available if needed
