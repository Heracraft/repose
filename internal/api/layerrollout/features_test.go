package layerrollout_test

import (
	"encoding/json"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"testing"

	"github.com/heracraft/repose/internal/layer"
)

// TestEveryWordTheApiAsksForIsInTheLayer: a gate that asks for a word no
// layer names would refuse every machine that has one.
func TestEveryWordTheApiAsksForIsInTheLayer(t *testing.T) {
	b, err := os.ReadFile("../../../images/guest/layer.json")
	if err != nil {
		t.Fatal(err)
	}
	var s layer.Spec
	if err := json.Unmarshal(b, &s); err != nil {
		t.Fatal(err)
	}
	out, err := exec.Command("grep", "-rhoE", "--include=*.go", "--exclude=*_test.go", `[lL]ayerHas\([^"]*"[a-z_]+"`, "../..").Output()
	if err != nil {
		t.Fatal(err)
	}
	words := regexp.MustCompile(`"([a-z_]+)"`).FindAllStringSubmatch(string(out), -1)
	if len(words) < 3 {
		t.Fatalf("found %d gates", len(words))
	}
	for _, w := range words {
		if !slices.Contains(s.Features, w[1]) {
			t.Errorf("no layer names %q", w[1])
		}
	}
}
