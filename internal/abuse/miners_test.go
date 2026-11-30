package abuse

import (
	"fmt"
	"strings"
	"testing"
)

func TestMinerName(t *testing.T) {
	for comm, want := range map[string]string{
		"xmrig":        "xmrig",
		"XMRig":        "xmrig",
		"xmrig-notls":  "xmrig-notls",
		"xmr-stak-rx":  "xmr-stak-rx",
		"lolMiner":     "lolminer",
		"PhoenixMiner": "phoenixminer",
		"cpuminer-opt": "cpuminer-opt",
		"t-rex":        "t-rex",
		"minerd":       "minerd",
		"ccminer":      "ccminer",
		"ethminer":     "ethminer",
		"nbminer":      "nbminer",
		" xmrig ":      "xmrig",
	} {
		got, ok := MinerName(comm)
		if !ok {
			t.Errorf("MinerName(%q) not a miner; want %q", comm, want)
			continue
		}
		if got != want {
			t.Errorf("MinerName(%q) = %q, want %q", comm, got, want)
		}
	}
	// Developer tools and names that only look close.
	for _, comm := range []string{
		"", "node", "miner", "minikube", "minizinc", "xmllint", "xmr-wallet-rpc2", "trex", "tsserver",
		"cargo", "rustc", "go", "python3", "java", "claude", "code", "docker", "containerd", "postgres", "hashcat", "john",
		"masscan", "npm", "pnpm", "esbuild", "gopls", "rust-analyzer", "chromium", "playwright",
	} {
		if n, ok := MinerName(comm); ok {
			t.Errorf("MinerName(%q) = %q; not a miner", comm, n)
		}
	}
}

// The operator's list adds to the default without a release (I-1826).
func TestOperatorListExtendsDefault(t *testing.T) {
	op, bad := Parse("# rented-machine malware\nfoominer*\r\n  barbaz  \nwatch:scanthing\nkworker/0:0\n[kthreadd]\nweb content\n")
	if len(bad) != 0 {
		t.Fatalf("bad lines %v", bad)
	}
	l := Default.With(op)
	for comm, want := range map[string]bool{
		"FooMiner-X": true, "foominer": true, "barbaz": true, "barbaz2": false,
		"scanthing": false, "xmrig": true, "node": false,
		"kworker/0:0": true, "kworker/1:0": false, "[kthreadd]": true, "Web Content": true,
	} {
		if _, got := l.MinerName(comm); got != want {
			t.Errorf("MinerName(%q) = %v, want %v", comm, got, want)
		}
	}
	for comm, want := range map[string]bool{"scanthing": true, "SCANTHING": true, "barbaz": true, "xmrig-notls": true, "node": false} {
		if got := l.Watched(comm); got != want {
			t.Errorf("Watched(%q) = %v, want %v", comm, got, want)
		}
	}
	// The default alone knows none of the operator's names.
	if _, ok := Default.MinerName("foominer"); ok || Default.Watched("scanthing") {
		t.Fatal("the default list holds an operator name")
	}
	if n, p, w := op.Counts(); n != 4 || p != 1 || w != 1 {
		t.Fatalf("Counts = %d %d %d, want 4 1 1", n, p, w)
	}
	if Default.With(nil) != Default {
		t.Fatal("With(nil) is not the list itself")
	}
}

// cr-sec P1-1: a bad line is left out by number and the rest still holds;
// nothing about it is fatal, and the entry's text is not returned.
func TestParseKeepsTheGoodLinesAndNumbersTheBad(t *testing.T) {
	spec := "abc*\nkinsing\n*\nwatch:\nsixteen-bytes-xx\nsysrv\nnul\x00name\n"
	l, bad := Parse(spec)
	if want := []int{1, 3, 4, 5, 7}; fmt.Sprint(bad) != fmt.Sprint(want) {
		t.Fatalf("bad = %v, want %v", bad, want)
	}
	for _, c := range []string{"kinsing", "sysrv"} {
		if _, ok := l.MinerName(c); !ok {
			t.Errorf("%s, a good line beside bad ones, is not on the list", c)
		}
	}
	if l, bad := Parse(""); len(bad) != 0 || len(l.Entries()) != 0 {
		t.Fatalf("Parse(\"\") = %v, %v", l.Entries(), bad)
	}
	// The old space-separated form is one line too long, so it is
	// numbered rather than read as something else.
	if _, bad := Parse("kinsing sysrv xmrminer"); len(bad) != 1 {
		t.Fatalf("a space-separated line: bad = %v", bad)
	}
}

// The shipped list stays the well-known miners: no malware family, scanner
// or password cracker names in the source (I-1826).
func TestDefaultHoldsOnlyWellKnownMiners(t *testing.T) {
	n, p, w := Default.Counts()
	if n != 0 || w != 0 || p < 10 {
		t.Fatalf("Default counts = %d names, %d prefixes, %d watch", n, p, w)
	}
	for _, e := range Default.Entries() {
		if !strings.HasSuffix(e, "*") {
			t.Errorf("default entry %q is not a prefix", e)
		}
	}
}
