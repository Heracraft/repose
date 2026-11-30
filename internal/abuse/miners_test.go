package abuse

import (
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
	op, err := Parse("# rented-machine malware\nfoominer*, barbaz\n watch:scanthing  # only kept in samples\n")
	if err != nil {
		t.Fatal(err)
	}
	l := Default.With(op)
	for comm, want := range map[string]bool{
		"FooMiner-X": true, "foominer": true, "barbaz": true, "barbaz2": false,
		"scanthing": false, "xmrig": true, "node": false,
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
	if n, p, w := op.Counts(); n != 1 || p != 1 || w != 1 {
		t.Fatalf("Counts = %d %d %d, want 1 1 1", n, p, w)
	}
	if Default.With(nil) != Default {
		t.Fatal("With(nil) is not the list itself")
	}
}

func TestParseRefusesWhatCannotBeAProcessName(t *testing.T) {
	for _, spec := range []string{
		"abc*",              // a prefix this short takes half a guest
		"*",                 // empty
		"watch:",            // empty
		"sixteen-letters-x", // longer than a process name
		"bad/name",
		"spaced\x00name",
		"UPPER$",
	} {
		if _, err := Parse(spec); err == nil {
			t.Errorf("Parse(%q) accepted", spec)
		}
	}
	if l, err := Parse(""); err != nil || len(l.Entries()) != 0 {
		t.Fatalf("Parse(\"\") = %v, %v", l, err)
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
