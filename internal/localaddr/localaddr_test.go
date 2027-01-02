package localaddr

import (
	"net/netip"
	"reflect"
	"testing"
)

func TestParseAndValidateRejectsPublicReservedAndLowPorts(t *testing.T) {
	good := []string{
		"192.168.1.42:22220",
		"10.0.0.5:22220",
		"172.31.17.195:22220",
		"100.64.12.34:22220",
		"[fd7a:115c:a1e0::1]:22220",
		"192.168.0.1:1024",
	}
	for _, a := range good {
		if _, err := ParseAndValidate(a); err != nil {
			t.Errorf("ParseAndValidate(%q) unexpected error: %v", a, err)
		}
	}

	bad := []string{
		"",
		"8.8.8.8:22220",              // public IPv4
		"1.1.1.1:443",                // public + low port
		"[2606:4700:4700::1111]:22220", // public IPv6
		"127.0.0.1:22220",            // loopback
		"[::1]:22220",                // IPv6 loopback
		"0.0.0.0:22220",              // unspecified
		"[::]:22220",                 // IPv6 unspecified
		"169.254.169.254:22220",      // IMDS / link-local
		"[fe80::1]:22220",            // IPv6 link-local
		"10.64.0.2:22220",            // repose guest CIDR
		"10.79.255.254:22220",        // repose guest CIDR upper bound
		"10.255.0.1:22220",           // repose WireGuard edge
		"10.255.255.1:22220",         // repose WireGuard control plane
		"192.168.1.42:22",            // privileged port
		"192.168.1.42:443",           // privileged port
		"192.168.1.42:0",             // port 0
		"host.example.com:22220",     // hostname, not IP
		"192.168.1.42\nProxyCommand x:22220", // SSH config injection attempt
	}
	for _, a := range bad {
		if ap, err := ParseAndValidate(a); err == nil {
			t.Errorf("ParseAndValidate(%q) accepted %v, want rejection", a, ap)
		}
	}
}

func TestSanitizeListOrdersDedupsAndCaps(t *testing.T) {
	in := []string{
		"8.8.8.8:22220",
		"[fd00::2]:22220",
		"100.100.1.2:22220",
		"192.168.1.50:22220",
		"192.168.1.50:22220",
		"10.255.0.1:22220",
		"10.0.0.2:22220",
		"172.16.0.9:22220",
	}
	want := []string{
		"10.0.0.2:22220",
		"172.16.0.9:22220",
		"192.168.1.50:22220",
		"100.100.1.2:22220",
		"[fd00::2]:22220",
	}
	got := SanitizeList(in)
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("SanitizeList = %v, want %v", got, want)
	}

	var many []string
	for i := 1; i <= 20; i++ {
		many = append(many, netip.AddrPortFrom(netip.AddrFrom4([4]byte{192, 168, 1, byte(i)}), 22220).String())
	}
	capped := SanitizeList(many)
	if len(capped) != MaxAddrs {
		t.Fatalf("SanitizeList cap len = %d, want %d", len(capped), MaxAddrs)
	}
}

func TestHostPrincipalRejectsUnsafeHostIDs(t *testing.T) {
	if got := HostPrincipal("0193f1a2-7b4c-7000-8000-000000000001"); got != "0193f1a2-7b4c-7000-8000-000000000001.host.repose" {
		t.Fatalf("HostPrincipal valid = %q", got)
	}
	for _, bad := range []string{"", "ssh.repose.run", "*.host", "a/b", "a b", "a\nb"} {
		if got := HostPrincipal(bad); got != "" {
			t.Errorf("HostPrincipal(%q) = %q, want empty", bad, got)
		}
	}
}
