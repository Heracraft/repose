package supplychain

import (
	"os"
	"path"
	"path/filepath"
	"regexp"
	"testing"

	"gopkg.in/yaml.v3"
)

var tagGuard = regexp.MustCompile(`startsWith\(github\.ref, *'refs/tags/([^']*)'\)`)

// TestTagGuardsMatchTheirTriggers: a job or step gated on a tag prefix
// runs for some tag the workflow is triggered by. On 2026-12-07 the
// appliance-to-hostd rename left the publish job on refs/tags/appliance-
// while the trigger said hostd-*: the run went green, published nothing,
// and the protected tag spent a version (I-2056).
func TestTagGuardsMatchTheirTriggers(t *testing.T) {
	files, err := filepath.Glob(filepath.Join(repoRoot(t), ".github/workflows/*.y*ml"))
	if err != nil || len(files) == 0 {
		t.Fatalf("no workflows found: %v", err)
	}
	checked := 0
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		var w struct {
			On struct {
				Push struct {
					Tags []string `yaml:"tags"`
				} `yaml:"push"`
			} `yaml:"on"`
			Jobs map[string]job `yaml:"jobs"`
		}
		if err := yaml.Unmarshal(b, &w); err != nil {
			t.Fatalf("%s: %v", f, err)
		}
		for jn, j := range w.Jobs {
			conds := []string{j.If}
			for _, s := range j.Steps {
				conds = append(conds, s.If)
			}
			for _, c := range conds {
				for _, m := range tagGuard.FindAllStringSubmatch(c, -1) {
					checked++
					sample := m[1] + "1.2.3"
					ok := false
					for _, p := range w.On.Push.Tags {
						if hit, _ := path.Match(p, sample); hit {
							ok = true
						}
					}
					if !ok {
						t.Errorf("%s job %s is gated on refs/tags/%s, which no tag in on.push.tags %v starts", filepath.Base(f), jn, m[1], w.On.Push.Tags)
					}
				}
			}
		}
	}
	if checked == 0 {
		t.Fatal("no tag-gated job found; the pattern is wrong, and an empty scan is not a pass")
	}
}
