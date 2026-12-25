package hostdns

import (
	"net/netip"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// MacConfig is a Mac's configuration as configd holds it: the default
// resolver, and one per domain a VPN or a file in /etc/resolver claims.
// /etc/resolv.conf has only the default, so it is not read.
type MacConfig struct {
	// Read returns `scutil --dns`'s output.
	Read func() ([]byte, error)
	// Keep is how long one reading serves: how late a change of network
	// is seen.
	Keep time.Duration

	mu   sync.Mutex
	at   time.Time
	list []macResolver
}

type macResolver struct {
	domain  string // "" is the default
	servers []netip.AddrPort
	order   int
}

// Servers implements Source: the resolver with the longest domain that
// name ends in, as macOS picks it, and the lowest order among equals.
func (m *MacConfig) Servers(name string) []netip.AddrPort {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.at.IsZero() || time.Since(m.at) > m.Keep {
		if b, err := m.Read(); err == nil {
			m.list = parseScutil(string(b))
		}
		m.at = time.Now() // a failed read keeps the last list and is tried again as late
	}
	best := -1
	for i, r := range m.list {
		if r.domain != "" && name != r.domain && !strings.HasSuffix(name, "."+r.domain) {
			continue
		}
		if best < 0 || len(r.domain) > len(m.list[best].domain) {
			best = i
		}
	}
	if best < 0 {
		return nil
	}
	return m.list[best].servers
}

// parseScutil reads the resolvers every process uses; the second half of
// the output, "for scoped queries", is for programs that name an
// interface. Multicast resolvers are left out: a machine does not look
// around the owner's network.
func parseScutil(s string) []macResolver {
	s, _, _ = strings.Cut(s, "DNS configuration (for scoped queries)")
	var out []macResolver
	for _, block := range strings.Split(s, "resolver #")[1:] {
		r := macResolver{}
		port, mdns := uint16(Port), false
		var addrs []netip.Addr
		for _, l := range strings.Split(block, "\n") {
			k, v, ok := strings.Cut(l, ":")
			if !ok {
				continue
			}
			k, v = strings.TrimSpace(k), strings.TrimSpace(v)
			switch {
			case k == "domain":
				r.domain = strings.ToLower(strings.TrimSuffix(v, "."))
			case strings.HasPrefix(k, "nameserver["):
				if a, err := netip.ParseAddr(v); err == nil {
					addrs = append(addrs, a)
				}
			case k == "port":
				if n, err := strconv.ParseUint(v, 10, 16); err == nil && n > 0 {
					port = uint16(n)
				}
			case k == "order":
				r.order, _ = strconv.Atoi(v) // 0 when it is no number
			case k == "options":
				mdns = strings.Contains(v, "mdns")
			}
		}
		if mdns || len(addrs) == 0 {
			continue
		}
		for _, a := range addrs {
			r.servers = append(r.servers, netip.AddrPortFrom(a, port))
		}
		out = append(out, r)
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].order < out[j].order })
	return out
}
