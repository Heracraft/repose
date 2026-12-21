package hostdbundle

import (
	"os"
	"regexp"
	"strings"
	"testing"
)

// TestFlakeSourceKeepsEveryEmbed: nix/packages.nix keeps only the paths the
// Go build reads, so a file added to the //go:embed line of files.go and not
// to that list passes `go build` and fails `nix build ./nix#hostd` with "no
// matching files found". It did on 2026-12-11 and on 2026-12-21, and only a
// nix build shows it. This reads both lists and needs no nix.
func TestFlakeSourceKeepsEveryEmbed(t *testing.T) {
	src, err := os.ReadFile("files.go")
	if err != nil {
		t.Fatal(err)
	}
	m := regexp.MustCompile(`(?m)^//go:embed (.+)$`).FindSubmatch(src)
	if m == nil {
		t.Fatal("files.go has no //go:embed line")
	}
	flake, err := os.ReadFile("../../nix/packages.nix")
	if err != nil {
		t.Fatal(err)
	}
	embeds := strings.Fields(string(m[1]))
	if len(embeds) == 0 {
		t.Fatal("the //go:embed line names no file")
	}
	for _, p := range embeds {
		if _, err := HostFiles.Open(p); err != nil {
			t.Errorf("HostFiles lacks %s: %v", p, err)
		}
		if !strings.Contains(string(flake), `"images/hostd-bundle/`+p+`"`) {
			t.Errorf("nix/packages.nix does not keep images/hostd-bundle/%s, so nix build ./nix#hostd fails; add it to the source filter", p)
		}
	}
}
