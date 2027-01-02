// Package localaddr validates, enumerates, and sorts private LAN and VPN
// host:port endpoints for owned-host direct SSH (DECISIONS I-3041).
//
// The same validator runs in hostd (when choosing interfaces to bind and
// report), in api (when sanitizing host-reported addresses from hostile
// owned hosts), and in cli/desktopd (before dialing a LAN probe).
package localaddr

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"sort"
	"strconv"
	"strings"
)

const (
	// DefaultPort is the TCP port hostd binds on private LAN and VPN
	// interfaces of owned hosts. Above 1024 so it never collides with host
	// sshd (:22) or reverse proxies (:443).
	DefaultPort = 22220

	// MinPort is the lowest port accepted for a local SSH listener.
	MinPort = 1024

	// MaxAddrs caps how many private addresses a single owned host may
	// advertise or a client may probe in parallel.
	MaxAddrs = 8

	// HostDomainSuffix is the SSH Host CA principal suffix signed for each
	// owned host's local SSH listener: <host-id>.host.repose.
	HostDomainSuffix = ".host.repose"
)

var (
	// Allowed private and VPN ranges: RFC1918, CGNAT/Tailscale (RFC6598), IPv6 ULA.
	allowedPrefixes = []netip.Prefix{
		netip.MustParsePrefix("10.0.0.0/8"),
		netip.MustParsePrefix("172.16.0.0/12"),
		netip.MustParsePrefix("192.168.0.0/16"),
		netip.MustParsePrefix("100.64.0.0/10"),
		netip.MustParsePrefix("fc00::/7"),
	}

	// Repose's own internal guest and WireGuard hub ranges: never advertised,
	// bound, or probed as LAN/VPN endpoints.
	reservedPrefixes = []netip.Prefix{
		netip.MustParsePrefix("10.64.0.0/12"),  // guest bridge CIDR pool
		netip.MustParsePrefix("10.255.0.0/16"), // WireGuard control/edge hub
	}

	// Excluded interface name prefixes when enumerating local addresses.
	excludedIfacePrefixes = []string{
		"lo",
		"br-guests",
		"wg0",
		"docker",
		"veth",
		"virbr",
		"cni",
		"flannel",
		"podman",
		"tap-",
		"br-",
		"bridge",
		"anpi",
		"awdl",
		"llw",
		"gif",
		"stf",
	}

	cgnatPrefix = netip.MustParsePrefix("100.64.0.0/10")
)

// IsAllowedIP reports whether ip is a private LAN or VPN address eligible for
// direct owned-host SSH, excluding loopback, link-local, public IPs, and
// repose's own guest/WireGuard ranges.
func IsAllowedIP(ip netip.Addr) bool {
	if !ip.IsValid() {
		return false
	}
	ip = ip.Unmap()
	if ip.Zone() != "" || ip.IsLoopback() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || ip.IsMulticast() || ip.IsUnspecified() {
		return false
	}
	for _, r := range reservedPrefixes {
		if r.Contains(ip) {
			return false
		}
	}
	for _, a := range allowedPrefixes {
		if a.Contains(ip) {
			return true
		}
	}
	return false
}

// ParseAndValidate parses a host:port string and verifies that the host is an
// allowed private/VPN IP literal and port is in [MinPort, 65535].
func ParseAndValidate(s string) (netip.AddrPort, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return netip.AddrPort{}, errors.New("empty address")
	}
	ap, err := netip.ParseAddrPort(s)
	if err != nil {
		return netip.AddrPort{}, fmt.Errorf("invalid addr:port %q: %w", s, err)
	}
	ip := ap.Addr().Unmap()
	if !IsAllowedIP(ip) {
		return netip.AddrPort{}, fmt.Errorf("ip %s is not an allowed private/VPN address", ip)
	}
	if ap.Port() < MinPort {
		return netip.AddrPort{}, fmt.Errorf("port %d below minimum %d", ap.Port(), MinPort)
	}
	return netip.AddrPortFrom(ip, ap.Port()), nil
}

// SanitizeList filters, deduplicates, deterministically sorts (RFC1918 IPv4,
// then CGNAT/Tailscale IPv4, then IPv6 ULA), and caps to MaxAddrs.
func SanitizeList(addrs []string) []string {
	if len(addrs) == 0 {
		return nil
	}
	seen := make(map[netip.AddrPort]struct{}, len(addrs))
	valid := make([]netip.AddrPort, 0, len(addrs))
	for _, raw := range addrs {
		ap, err := ParseAndValidate(raw)
		if err != nil {
			continue
		}
		if _, dup := seen[ap]; dup {
			continue
		}
		seen[ap] = struct{}{}
		valid = append(valid, ap)
	}
	if len(valid) == 0 {
		return nil
	}
	sort.Slice(valid, func(i, j int) bool {
		ri, rj := addrRank(valid[i].Addr()), addrRank(valid[j].Addr())
		if ri != rj {
			return ri < rj
		}
		if cmp := valid[i].Addr().Compare(valid[j].Addr()); cmp != 0 {
			return cmp < 0
		}
		return valid[i].Port() < valid[j].Port()
	})
	if len(valid) > MaxAddrs {
		valid = valid[:MaxAddrs]
	}
	out := make([]string, len(valid))
	for i, ap := range valid {
		out[i] = ap.String()
	}
	return out
}

func addrRank(ip netip.Addr) int {
	if ip.Is4() {
		if cgnatPrefix.Contains(ip) {
			return 1 // Tailscale / CGNAT VPN after direct LAN RFC1918
		}
		return 0 // RFC1918 LAN IPv4
	}
	return 2 // IPv6 ULA
}

// ExcludedInterface reports whether an interface name belongs to loopback,
// container bridges, repose's guest/WG interfaces, or Apple link-local tunnels.
func ExcludedInterface(name string) bool {
	low := strings.ToLower(strings.TrimSpace(name))
	if low == "" {
		return true
	}
	for _, p := range excludedIfacePrefixes {
		if strings.HasPrefix(low, p) {
			return true
		}
	}
	return false
}

// Enumerate returns the current host's eligible private/VPN IP:port endpoints
// for the given port, validated and capped to MaxAddrs.
func Enumerate(port int) []string {
	if port < MinPort || port > 65535 {
		return nil
	}
	ifaces, err := net.Interfaces()
	if err != nil {
		return nil
	}
	var raw []string
	portStr := strconv.Itoa(port)
	for _, iface := range ifaces {
		if iface.Flags&net.FlagUp == 0 || iface.Flags&net.FlagLoopback != 0 {
			continue
		}
		if ExcludedInterface(iface.Name) {
			continue
		}
		addrs, err := iface.Addrs()
		if err != nil {
			continue
		}
		for _, a := range addrs {
			var ip net.IP
			switch v := a.(type) {
			case *net.IPNet:
				ip = v.IP
			case *net.IPAddr:
				ip = v.IP
			}
			if ip == nil {
				continue
			}
			nip, ok := netip.AddrFromSlice(ip)
			if !ok {
				continue
			}
			nip = nip.Unmap()
			if !IsAllowedIP(nip) {
				continue
			}
			raw = append(raw, net.JoinHostPort(nip.String(), portStr))
		}
	}
	return SanitizeList(raw)
}

// HostPrincipal returns the SSH Host CA principal for an owned host's local
// SSH listener, or "" if hostID contains unsafe characters.
func HostPrincipal(hostID string) string {
	hostID = strings.ToLower(strings.TrimSpace(hostID))
	if hostID == "" || len(hostID) > 64 {
		return ""
	}
	for _, r := range hostID {
		if (r < 'a' || r > 'z') && (r < '0' || r > '9') && r != '-' {
			return ""
		}
	}
	return hostID + HostDomainSuffix
}

// LocalInterfaceFingerprint returns a short hash of the current machine's
// active non-loopback interface addresses so CLI probe caches invalidate
// immediately when a laptop switches Wi-Fi, cellular, or VPN networks.
func LocalInterfaceFingerprint() string {
	ifaces, err := net.Interfaces()
	if err != nil {
		return ""
	}
	var parts []string
	for _, iface := range ifaces {
		if iface.Flags&net.FlagUp == 0 || iface.Flags&net.FlagLoopback != 0 {
			continue
		}
		addrs, err := iface.Addrs()
		if err != nil {
			continue
		}
		for _, a := range addrs {
			var ip net.IP
			switch v := a.(type) {
			case *net.IPNet:
				ip = v.IP
			case *net.IPAddr:
				ip = v.IP
			}
			if ip == nil {
				continue
			}
			nip, ok := netip.AddrFromSlice(ip)
			if !ok {
				continue
			}
			nip = nip.Unmap()
			if nip.IsLoopback() || nip.IsLinkLocalUnicast() || nip.IsMulticast() || nip.IsUnspecified() {
				continue
			}
			parts = append(parts, iface.Name+"="+nip.String())
		}
	}
	sort.Strings(parts)
	sum := sha256.Sum256([]byte(strings.Join(parts, ",")))
	return hex.EncodeToString(sum[:8])
}
