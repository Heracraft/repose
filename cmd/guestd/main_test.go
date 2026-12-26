package main

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// TestHelperProcessGuestdMain is not a test: it runs run() in a child process
// with the arguments in GUESTD_TEST_ARGS.
func TestHelperProcessGuestdMain(t *testing.T) {
	if os.Getenv("GUESTD_TEST_MAIN") != "1" {
		return
	}
	args := strings.Split(os.Getenv("GUESTD_TEST_ARGS"), "\x1f")
	os.Args = append([]string{"guestd"}, args...)
	if err := run(); err != nil {
		_, _ = os.Stderr.WriteString("guestd: " + err.Error() + "\n")
		os.Exit(1)
	}
	os.Exit(0)
}

// TestGuestdRefusesUnknownCommandWithoutTouchingHookSocket verifies DECISIONS
// I-2736: an unknown positional word such as `guestd status` must fail fast and
// never start a second daemon or unlink the running guestd's hook socket.
func TestGuestdRefusesUnknownCommandWithoutTouchingHookSocket(t *testing.T) {
	tmp := t.TempDir()
	hookSock := filepath.Join(tmp, "hooks.sock")
	if err := os.WriteFile(hookSock, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(os.Args[0], "-test.run=^TestHelperProcessGuestdMain$")
	cmd.Env = append(os.Environ(),
		"GUESTD_TEST_MAIN=1",
		"GUESTD_TEST_ARGS="+strings.Join([]string{"--hook-socket", hookSock, "status"}, "\x1f"),
	)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	err := cmd.Run()
	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) || exitErr.ExitCode() != 1 {
		t.Fatalf("guestd status exited err=%v stderr=%q, want exit 1", err, stderr.String())
	}
	if !strings.Contains(stderr.String(), `unknown command "status"`) {
		t.Fatalf("stderr = %q, want it to name unknown command %q", stderr.String(), "status")
	}
	got, err := os.ReadFile(hookSock)
	if err != nil || string(got) != "keep" {
		t.Fatalf("hook socket sentinel changed: data=%q err=%v", string(got), err)
	}
}
