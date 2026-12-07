package connectors

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestGhWrapperAskAndProxy(t *testing.T) {
	wrapper, err := filepath.Abs(filepath.Join("..", "..", "..", "images", "guest", "rootfs", "usr", "local", "bin", "gh"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(wrapper); err != nil {
		t.Fatalf("wrapper not found at %s: %v", wrapper, err)
	}

	// Fake real gh binary records that it ran, its args, and proxy env vars.
	binDir := t.TempDir()
	fakeGh := filepath.Join(binDir, "gh")
	fakeScript := "#!/bin/sh\n" +
		"printf 'REAL_GH args=%s HTTPS_PROXY=%s SSL_CERT_FILE=%s\\n' \"$*\" \"${HTTPS_PROXY:-}\" \"${SSL_CERT_FILE:-}\"\n"
	if err := os.WriteFile(fakeGh, []byte(fakeScript), 0o755); err != nil {
		t.Fatal(err)
	}

	run := func(home, connDir string, extraEnv []string, args ...string) (stdout, stderr string, code int) {
		cmd := exec.Command(wrapper, args...)
		env := []string{
			"PATH=" + os.Getenv("PATH"),
			"HOME=" + home,
			"REPOSE_CONNECTORS_DIR=" + connDir,
			"REPOSE_GH_BIN=" + fakeGh,
		}
		cmd.Env = append(env, extraEnv...)
		var outBuf, errBuf bytes.Buffer
		cmd.Stdout = &outBuf
		cmd.Stderr = &errBuf
		err := cmd.Run()
		if err != nil {
			var ee *exec.ExitError
			if errors.As(err, &ee) {
				code = ee.ExitCode()
			} else {
				t.Fatalf("exec %s: %v", wrapper, err)
			}
		}
		return outBuf.String(), errBuf.String(), code
	}

	const askMsg = "No grant for github; ask the owner with `repose-ask --grant github`.\n"

	t.Run("ask file with no hosts.yml intercepts and exits 4", func(t *testing.T) {
		home := t.TempDir()
		connDir := t.TempDir()
		if err := os.MkdirAll(filepath.Join(connDir, "github"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(connDir, "github", "ask"), []byte(askMsg), 0o400); err != nil {
			t.Fatal(err)
		}
		for _, args := range [][]string{{"pr", "list"}, {"auth", "status"}, {"issue", "view", "1"}} {
			stdout, stderr, code := run(home, connDir, nil, args...)
			if code != 4 || stdout != "" || stderr != askMsg {
				t.Errorf("gh %v: code=%d stdout=%q stderr=%q, want code=4 stdout='' stderr=%q", args, code, stdout, stderr, askMsg)
			}
		}
	})

	t.Run("non-default github connector ask file intercepts", func(t *testing.T) {
		home := t.TempDir()
		connDir := t.TempDir()
		customMsg := "No grant for gh-owner; ask the owner with `repose-ask --grant gh-owner`.\n"
		if err := os.MkdirAll(filepath.Join(connDir, "gh-owner"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(connDir, "gh-owner", "ask"), []byte(customMsg), 0o400); err != nil {
			t.Fatal(err)
		}
		stdout, stderr, code := run(home, connDir, nil, "pr", "list")
		if code != 4 || stdout != "" || stderr != customMsg {
			t.Fatalf("code=%d stdout=%q stderr=%q, want code=4 stderr=%q", code, stdout, stderr, customMsg)
		}
	})

	t.Run("help version completion and git-credential pass through", func(t *testing.T) {
		home := t.TempDir()
		connDir := t.TempDir()
		if err := os.MkdirAll(filepath.Join(connDir, "github"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(connDir, "github", "ask"), []byte(askMsg), 0o400); err != nil {
			t.Fatal(err)
		}
		for _, args := range [][]string{
			{},
			{"--help"},
			{"-h"},
			{"--version"},
			{"help"},
			{"version"},
			{"completion", "-s", "bash"},
			{"pr", "list", "--help"},
			{"pr", "list", "-h"},
			{"auth", "git-credential", "get"},
		} {
			stdout, stderr, code := run(home, connDir, nil, args...)
			if code != 0 || stderr != "" || !strings.HasPrefix(stdout, "REAL_GH ") {
				t.Errorf("gh %v: code=%d stdout=%q stderr=%q, want passthrough", args, code, stdout, stderr)
			}
		}
	})

	t.Run("GH_TOKEN or GITHUB_TOKEN passes through", func(t *testing.T) {
		home := t.TempDir()
		connDir := t.TempDir()
		if err := os.MkdirAll(filepath.Join(connDir, "github"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(connDir, "github", "ask"), []byte(askMsg), 0o400); err != nil {
			t.Fatal(err)
		}
		for _, env := range []string{"GH_TOKEN=gho_test", "GITHUB_TOKEN=gho_test"} {
			stdout, stderr, code := run(home, connDir, []string{env}, "pr", "list")
			if code != 0 || stderr != "" || !strings.HasPrefix(stdout, "REAL_GH args=pr list ") {
				t.Errorf("%s: code=%d stdout=%q stderr=%q", env, code, stdout, stderr)
			}
		}
	})

	t.Run("hosts.yml present passes through and sets proxy env when CA exists", func(t *testing.T) {
		home := t.TempDir()
		connDir := t.TempDir()
		if err := os.MkdirAll(filepath.Join(home, ".config", "gh"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(home, ".config", "gh", "hosts.yml"), []byte("github.com:\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		// Even if another connector has an ask file, hosts.yml means gh has a live login.
		if err := os.MkdirAll(filepath.Join(connDir, "github-other"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(connDir, "github-other", "ask"), []byte(askMsg), 0o400); err != nil {
			t.Fatal(err)
		}
		caPath := filepath.Join(connDir, ghProxyCAFile)
		if err := os.WriteFile(caPath, []byte("-----BEGIN CERTIFICATE-----\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		stdout, stderr, code := run(home, connDir, nil, "pr", "list")
		want := "REAL_GH args=pr list HTTPS_PROXY=http://127.0.0.1:9228 SSL_CERT_FILE=" + caPath + "\n"
		if code != 0 || stderr != "" || stdout != want {
			t.Fatalf("code=%d stdout=%q stderr=%q, want %q", code, stdout, stderr, want)
		}
	})
}
