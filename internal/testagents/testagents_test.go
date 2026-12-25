package testagents_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/heracraft/repose/internal/testagents"
)

func TestMain(m *testing.M) {
	_ = os.Setenv("ANTHROPIC_API_KEY", "a-real-key")
	os.Exit(testagents.Run(m))
}

func TestNoAgentAndNoLoginIsInReach(t *testing.T) {
	for _, name := range testagents.Names {
		out, err := exec.Command(name, "--version").CombinedOutput()
		if err == nil || !strings.Contains(string(out), "stand-in") {
			t.Errorf("%s ran: %v %s", name, err, out)
		}
	}
	if os.Getenv("ANTHROPIC_API_KEY") != "" {
		t.Error("a key of the developer's is in the tests' environment")
	}
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	if entries, err := os.ReadDir(home); err != nil || len(entries) > 0 {
		t.Errorf("the home is not empty: %v %v", entries, err)
	}
}

// The Workspace daemon starts agents, so a package whose tests run it, in the
// test or as a program, has to shadow them.
func TestEveryPackageThatRunsWorkspaceShadowsTheAgents(t *testing.T) {
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	checked := 0
	err = filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err != nil || !d.IsDir() {
			return nil
		}
		switch d.Name() {
		case ".git", "node_modules", "result", ".direnv":
			return filepath.SkipDir
		}
		files, _ := filepath.Glob(filepath.Join(path, "*_test.go"))
		runs, shadows := false, false
		for _, file := range files {
			b, err := os.ReadFile(file)
			if err != nil {
				return err
			}
			src := string(b)
			runs = runs || strings.Contains(src, "NewServer(Config{") && strings.HasSuffix(path, "internal/workspace") ||
				strings.Contains(src, "workspace.NewServer(") || strings.Contains(src, `/cmd/repose-workspace"`)
			shadows = shadows || strings.Contains(src, "testagents.Run(") || strings.Contains(src, "testagents.Shadow(")
		}
		if runs {
			checked++
			if !shadows {
				rel, _ := filepath.Rel(root, path)
				t.Errorf("%s runs the Workspace daemon with this machine's agents; add `func TestMain(m *testing.M) { os.Exit(testagents.Run(m)) }`", rel)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if checked == 0 {
		t.Fatal("no package was found to run the daemon at all; the walk is wrong")
	}
}
