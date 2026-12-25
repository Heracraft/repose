package hostdns

import (
	"net/netip"
	"os"
	"strings"
	"sync"
	"time"
)

// ResolvConf is a Linux host's configuration: the servers /etc/resolv.conf
// names. With systemd-resolved that is its stub, which does the split of a
// VPN's domains itself; a VPN on a host without it rewrites the file. The
// file is looked at for each question and read when it changed.
type ResolvConf struct {
	Path string

	mu      sync.Mutex
	mod     time.Time
	size    int64
	target  string
	servers []netip.AddrPort
}

// Servers implements Source.
func (r *ResolvConf) Servers(string) []netip.AddrPort {
	r.mu.Lock()
	defer r.mu.Unlock()
	st, err := os.Stat(r.Path)
	if err != nil {
		return r.servers // mid-rewrite; the last good list
	}
	target, _ := os.Readlink(r.Path) // "" for a plain file
	if r.servers != nil && st.ModTime().Equal(r.mod) && st.Size() == r.size && target == r.target {
		return r.servers
	}
	b, err := os.ReadFile(r.Path)
	if err != nil {
		return r.servers
	}
	r.mod, r.size, r.target, r.servers = st.ModTime(), st.Size(), target, parseResolvConf(string(b))
	return r.servers
}

func parseResolvConf(s string) []netip.AddrPort {
	var out []netip.AddrPort
	for _, l := range strings.Split(s, "\n") {
		f := strings.Fields(l)
		if len(f) < 2 || f[0] != "nameserver" {
			continue
		}
		if a, err := netip.ParseAddr(f[1]); err == nil {
			out = append(out, netip.AddrPortFrom(a, Port))
		}
	}
	if len(out) == 0 {
		// resolv.conf(5): with no server named, the local one is asked.
		out = append(out, netip.AddrPortFrom(netip.AddrFrom4([4]byte{127, 0, 0, 1}), Port))
	}
	return out
}
