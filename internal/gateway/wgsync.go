package gateway

import (
	"bufio"
	"context"
	"fmt"
	"log/slog"
	"net"
	"os/exec"
	"sort"
	"strings"
	"time"

	"github.com/heracraft/repose/internal/obs"
)

// How the edge follows the api's host list (docs/workstreams/
// 06-gateway-edge.md §5.6, DECISIONS I-2734).
const (
	// WGSyncInterval is the time between two asks of an api that cannot
	// hold one, and the longest wait after a failed ask.
	WGSyncInterval = 30 * time.Second
	// wgHold is how long the api may hold an ask while the list is
	// unchanged. Each answer, changed or not, is followed by the next ask,
	// at most one per wgAskGap.
	wgHold   = 25 * time.Second
	wgAskGap = 100 * time.Millisecond
	// wgSwapMax is how long a host's old key stays good beside its new
	// one, and wgSwapLook how often the edge looks whether the host has
	// used the new one.
	wgSwapMax  = 30 * time.Second
	wgSwapLook = 100 * time.Millisecond
)

// WG is the slice of WireGuard and routing operations wgsync needs. The
// real implementation shells out to `wg` and `ip`; tests supply a fake.
type WG interface {
	// Peers lists the public keys currently configured on the interface.
	Peers(ctx context.Context) ([]string, error)
	// SetPeer adds or updates a peer with its allowed IPs and keepalive.
	SetPeer(ctx context.Context, pubkey string, allowedIPs []string, keepalive time.Duration) error
	// Handshakes lists the peers that have completed a handshake.
	Handshakes(ctx context.Context) (map[string]bool, error)
	// RemovePeer removes a peer by public key.
	RemovePeer(ctx context.Context, pubkey string) error
	// ReplaceRoute makes cidr reachable over the interface.
	ReplaceRoute(ctx context.Context, cidr string) error
	// DeleteRoute removes a route added for a peer that is gone.
	DeleteRoute(ctx context.Context, cidr string) error
}

// WGSync reconciles the interface's peers with the api's host list. One
// goroutine owns it: Run's, or a test's that calls Sync.
type WGSync struct {
	api    *Client
	wg     WG
	iface  string
	log    *slog.Logger
	clock  func() time.Time
	peers  map[string]Host   // pubkey -> the host it was applied for
	swaps  map[string]wgSwap // host id -> a key change under way
	static map[string]bool   // peers declared by the edge configuration, never removed
}

// wgSwap is a host whose key changed. Registration gives a host a new key
// in an answer that travels through the tunnel of the old one, so the old
// key keeps the host's addresses until the host has used the new one:
// taking them away earlier loses the answer when a packet of it has to be
// sent again, and the join token in it is spent (DECISIONS I-2734).
type wgSwap struct {
	old   string
	host  Host // with the new key
	until time.Time
}

// hostList is one answer of the api. full is an answer that brought no
// change: every peer and route is then set again, whatever this process
// remembers of them, as every pass did before I-2734.
type hostList struct {
	hosts []Host
	full  bool
}

// NewWGSync builds a syncer for the interface (usually wg0). It exports
// no metrics: its process serves no /metrics, and the two families it
// once set were read from the gateway's registry, where they stayed 0
// (ENG-392, DECISIONS I-2028). Its failures are the `route_fail` log
// lines, `reason="wgsync"`.
func NewWGSync(api *Client, wg WG, iface string, log *slog.Logger) *WGSync {
	if log == nil {
		log = obs.Nop(obs.ComponentGateway)
	}
	return &WGSync{api: api, wg: wg, iface: iface, log: log, clock: time.Now, peers: map[string]Host{}, swaps: map[string]wgSwap{}, static: map[string]bool{}}
}

// KeepStatic names peers the edge configuration declares on the interface
// (the control plane's WireGuard peer, DECISIONS I-92) so a sync never
// removes them: they are not hosts, so /internal/hosts never lists them, and
// without this the reconciler would tear down the tunnel it reaches the api
// through. Empty entries are ignored.
func (s *WGSync) KeepStatic(pubkeys []string) {
	for _, p := range pubkeys {
		if p = strings.TrimSpace(p); p != "" {
			s.static[p] = true
		}
	}
}

// Run follows the api's host list until ctx ends.
func (s *WGSync) Run(ctx context.Context) {
	lists := make(chan hostList)
	followDone := make(chan struct{})
	go func() {
		defer close(followDone)
		s.follow(ctx, lists)
	}()
	defer func() { <-followDone }()
	var lookTicker *time.Ticker
	var look <-chan time.Time
	defer func() {
		if lookTicker != nil {
			lookTicker.Stop()
		}
	}()
	for {
		if len(s.swaps) > 0 && lookTicker == nil {
			lookTicker = time.NewTicker(wgSwapLook)
			look = lookTicker.C
		} else if len(s.swaps) == 0 && lookTicker != nil {
			lookTicker.Stop()
			lookTicker = nil
			look = nil
		}
		var err error
		select {
		case <-ctx.Done():
			return
		case l := <-lists:
			err = s.apply(ctx, l.hosts, l.full)
		case <-look:
			err = s.finishSwaps(ctx)
		}
		if err != nil && ctx.Err() == nil {
			s.log.Warn("wgsync failed", "event", "route_fail", "reason", "wgsync", "err", err.Error())
		}
	}
}

// follow asks for the host list again and again and hands each answer
// on. The api holds an ask until the list changes, so a host added,
// registered or removed is known here at once. An older api answers at
// once and names no version; it is asked every WGSyncInterval. An early
// unchanged answer (the api is draining or over its waiter cap) backs off
// instead of running full reconciles at 10 Hz.
func (s *WGSync) follow(ctx context.Context, lists chan<- hostList) {
	since, failed, early := "", 0, 0
	lastFull := s.clock()
	for {
		start := s.clock()
		hosts, version, err := s.api.HostsWait(ctx, since, wgHold)
		elapsed := s.clock().Sub(start)
		wait := wgAskGap
		switch {
		case err != nil:
			if ctx.Err() != nil {
				return
			}
			s.log.Warn("wgsync failed", "event", "route_fail", "reason", "wgsync", "err", "host list: "+err.Error())
			wait = min(time.Second<<min(failed, 5), WGSyncInterval)
			failed++
		case version != "" && version == since && elapsed < wgHold/2:
			failed = 0
			wait = min(time.Second<<min(early, 5), WGSyncInterval)
			early++
			if s.clock().Sub(lastFull) >= WGSyncInterval {
				lastFull = s.clock()
				select {
				case lists <- hostList{hosts, true}:
				case <-ctx.Done():
					return
				}
			}
		default:
			full := version == since // an older api names none, or full hold elapsed
			failed, early, since = 0, 0, version
			if full {
				lastFull = s.clock()
			}
			if version == "" {
				wait = WGSyncInterval
			}
			select {
			case lists <- hostList{hosts, full}:
			case <-ctx.Done():
				return
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
	}
}

// Sync performs one reconciliation with a fresh host list.
func (s *WGSync) Sync(ctx context.Context) error {
	hosts, err := s.api.Hosts(ctx)
	if err != nil {
		return fmt.Errorf("host list: %w", err)
	}
	return s.apply(ctx, hosts, true)
}

// apply makes every non-retired host a peer with its wg address and guest
// CIDR, and removes peers no longer in the list. It is idempotent and logs
// the diff. Unless full, a host that is a peer already as listed costs
// nothing, so a change costs what changed and not two commands per host.
func (s *WGSync) apply(ctx context.Context, hosts []Host, full bool) error {
	want := map[string]Host{}
	for _, h := range hosts {
		if h.State == "retired" || h.WGPubkey == "" || h.WGIP == "" || h.GuestCIDR == "" {
			continue
		}
		want[h.WGPubkey] = h
	}
	current, err := s.wg.Peers(ctx)
	if err != nil {
		return fmt.Errorf("wg peers: %w", err)
	}
	have := map[string]bool{}
	for _, p := range current {
		have[p] = true
	}
	keys := map[string]string{} // host id -> the key that has its addresses
	for p, h := range s.peers {
		if have[p] {
			keys[h.HostID] = p
		} else {
			delete(s.peers, p) // the interface was made again
		}
	}
	prevUntil := map[string]time.Time{}
	for id, sw := range s.swaps {
		if h, ok := want[sw.host.WGPubkey]; !ok || h.HostID != id || h.WGIP != sw.host.WGIP || h.GuestCIDR != sw.host.GuestCIDR || !have[sw.old] || !have[sw.host.WGPubkey] {
			if sw.old == keys[id] {
				prevUntil[id] = sw.until
			}
			delete(s.swaps, id)
		}
	}

	var added, removed, failed int
	for pubkey, h := range want {
		if _, ok := s.swaps[h.HostID]; ok {
			continue
		}
		was, known := s.peers[pubkey]
		if !full && known && was.WGIP == h.WGIP && was.GuestCIDR == h.GuestCIDR {
			continue
		}
		if old := keys[h.HostID]; old != "" && old != pubkey {
			oldPeer := s.peers[old]
			until := s.clock().Add(wgSwapMax)
			if prev, ok := prevUntil[h.HostID]; ok && prev.Before(until) {
				until = prev
			}
			if oldPeer.WGIP == h.WGIP && oldPeer.GuestCIDR == h.GuestCIDR && s.clock().Before(until) {
				if err := s.wg.SetPeer(ctx, pubkey, nil, 25*time.Second); err != nil {
					s.log.Warn("wgsync set peer failed", "event", "route_fail", "reason", "wg_set", "host_id", h.HostID, "err", err.Error())
					failed++
					continue
				}
				s.swaps[h.HostID] = wgSwap{old: old, host: h, until: until}
				s.log.Info("wgsync new key for a host", "event", "wgsync", "host_id", h.HostID)
				continue
			}
		}
		if !s.setHost(ctx, h) {
			failed++
			continue
		}
		if !have[pubkey] {
			added++
			s.log.Info("wgsync added peer", "event", "wgsync", "host_id", h.HostID)
		}
	}
	keep := map[string]bool{}
	for _, sw := range s.swaps {
		keep[sw.old] = true
	}
	// Remove peers that are no longer wanted; a static peer is never removed.
	for _, pubkey := range current {
		if _, ok := want[pubkey]; ok || s.static[pubkey] || keep[pubkey] {
			continue
		}
		if !s.removePeer(ctx, pubkey) {
			failed++
			continue
		}
		removed++
		s.log.Info("wgsync removed peer", "event", "wgsync")
	}
	if added > 0 || removed > 0 {
		s.log.Info("wgsync reconciled", "event", "wgsync", "peers", len(want), "added", added, "removed", removed)
	}
	if failed > 0 {
		return fmt.Errorf("wgsync: %d operations failed", failed)
	}
	return nil
}

// setHost gives a host's addresses to its key, and says whether it could.
func (s *WGSync) setHost(ctx context.Context, h Host) bool {
	if err := s.wg.SetPeer(ctx, h.WGPubkey, []string{h.WGIP + "/32", h.GuestCIDR}, 25*time.Second); err != nil {
		s.log.Warn("wgsync set peer failed", "event", "route_fail", "reason", "wg_set", "host_id", h.HostID, "err", err.Error())
		return false
	}
	if err := s.wg.ReplaceRoute(ctx, h.GuestCIDR); err != nil {
		s.log.Warn("wgsync route failed", "event", "route_fail", "reason", "ip_route", "host_id", h.HostID, "err", err.Error())
		return false
	}
	s.peers[h.WGPubkey] = h
	return true
}

// removePeer takes a key off the interface, with its route unless another
// key has the range by now.
func (s *WGSync) removePeer(ctx context.Context, pubkey string) bool {
	if err := s.wg.RemovePeer(ctx, pubkey); err != nil {
		s.log.Warn("wgsync remove peer failed", "event", "route_fail", "reason", "wg_remove", "err", err.Error())
		return false
	}
	cidr := s.peers[pubkey].GuestCIDR
	delete(s.peers, pubkey)
	for _, h := range s.peers {
		if h.GuestCIDR == cidr {
			cidr = ""
		}
	}
	if cidr != "" {
		if err := s.wg.DeleteRoute(ctx, cidr); err != nil {
			s.log.Warn("wgsync delete route failed", "event", "route_fail", "reason", "ip_route_del", "err", err.Error())
		}
	}
	return true
}

// finishSwaps moves the addresses to each new key that its host has used,
// or whose time is up, and removes the old one.
func (s *WGSync) finishSwaps(ctx context.Context) error {
	used, err := s.wg.Handshakes(ctx)
	if err != nil {
		return fmt.Errorf("wg handshakes: %w", err)
	}
	failed := 0
	for id, sw := range s.swaps {
		if !used[sw.host.WGPubkey] && s.clock().Before(sw.until) {
			continue
		}
		if !s.setHost(ctx, sw.host) || !s.removePeer(ctx, sw.old) {
			failed++
			continue
		}
		delete(s.swaps, id)
		s.log.Info("wgsync swapped key", "event", "wgsync", "host_id", id, "used", used[sw.host.WGPubkey])
	}
	if failed > 0 {
		return fmt.Errorf("wgsync: %d operations failed", failed)
	}
	return nil
}

// execWG is the production WG that shells out to `wg` and `ip`.
type execWG struct {
	iface string
	run   func(ctx context.Context, name string, args ...string) ([]byte, error)
}

// NewExecWG returns a WG driving the interface with the wg and ip binaries.
func NewExecWG(iface string) WG {
	return &execWG{iface: iface, run: func(ctx context.Context, name string, args ...string) ([]byte, error) {
		return exec.CommandContext(ctx, name, args...).CombinedOutput()
	}}
}

func (e *execWG) Peers(ctx context.Context) ([]string, error) {
	out, err := e.run(ctx, "wg", "show", e.iface, "peers")
	if err != nil {
		return nil, fmt.Errorf("wg show %s peers: %v: %s", e.iface, err, strings.TrimSpace(string(out)))
	}
	return parsePeers(string(out)), nil
}

// parsePeers reads the base64 public keys from `wg show <iface> peers`, one
// per line.
func parsePeers(out string) []string {
	var peers []string
	sc := bufio.NewScanner(strings.NewReader(out))
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line != "" {
			peers = append(peers, line)
		}
	}
	sort.Strings(peers)
	return peers
}

func (e *execWG) SetPeer(ctx context.Context, pubkey string, allowedIPs []string, keepalive time.Duration) error {
	args := []string{"set", e.iface, "peer", pubkey,
		"allowed-ips", strings.Join(allowedIPs, ","),
		"persistent-keepalive", fmt.Sprintf("%d", int(keepalive.Seconds()))}
	if out, err := e.run(ctx, "wg", args...); err != nil {
		return fmt.Errorf("wg set peer: %v: %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}

// Handshakes reads `wg show <iface> latest-handshakes`: a key, a tab and a
// unix time, 0 for a peer that has none.
func (e *execWG) Handshakes(ctx context.Context) (map[string]bool, error) {
	out, err := e.run(ctx, "wg", "show", e.iface, "latest-handshakes")
	if err != nil {
		return nil, fmt.Errorf("wg show %s latest-handshakes: %v: %s", e.iface, err, strings.TrimSpace(string(out)))
	}
	used := map[string]bool{}
	for _, line := range strings.Split(string(out), "\n") {
		if f := strings.Fields(line); len(f) == 2 && f[1] != "0" {
			used[f[0]] = true
		}
	}
	return used, nil
}

func (e *execWG) RemovePeer(ctx context.Context, pubkey string) error {
	if out, err := e.run(ctx, "wg", "set", e.iface, "peer", pubkey, "remove"); err != nil {
		return fmt.Errorf("wg remove peer: %v: %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}

func (e *execWG) ReplaceRoute(ctx context.Context, cidr string) error {
	if _, _, err := net.ParseCIDR(cidr); err != nil {
		return fmt.Errorf("route %q: %w", cidr, err)
	}
	if out, err := e.run(ctx, "ip", "route", "replace", cidr, "dev", e.iface); err != nil {
		return fmt.Errorf("ip route replace: %v: %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}

func (e *execWG) DeleteRoute(ctx context.Context, cidr string) error {
	if out, err := e.run(ctx, "ip", "route", "del", cidr, "dev", e.iface); err != nil {
		return fmt.Errorf("ip route del: %v: %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}
