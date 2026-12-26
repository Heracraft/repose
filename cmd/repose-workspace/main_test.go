package main

import (
	"errors"
	"flag"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/heracraft/repose/internal/workspace"
)

func TestResolveRelayBridgeSocketFromSocketFD(t *testing.T) {
	tmp := t.TempDir()
	sockPath := filepath.Join(tmp, "workspace.sock")
	ln, err := net.Listen("unix", sockPath)
	if err != nil {
		t.Fatalf("listen unix: %v", err)
	}
	defer func() { _ = ln.Close() }()

	if got, want := resolveRelayBridgeSocket("", ln), filepath.Join(tmp, "relay.sock"); got != want {
		t.Fatalf("resolveRelayBridgeSocket(\"\", unixLn) = %q, want %q", got, want)
	}
	explicit := filepath.Join(tmp, "custom.sock")
	if got := resolveRelayBridgeSocket(explicit, ln); got != explicit {
		t.Fatalf("resolveRelayBridgeSocket(explicit, unixLn) = %q, want %q", got, explicit)
	}
	if got := resolveRelayBridgeSocket("", nil); got != "" {
		t.Fatalf("resolveRelayBridgeSocket(\"\", nil) = %q, want empty", got)
	}
}

// TestHelperProcessMain is not a test: it is main(), run in a child process
// by the tests below with the flags in REPOSE_WORKSPACE_TEST_ARGS.
func TestHelperProcessMain(t *testing.T) {
	if os.Getenv("REPOSE_WORKSPACE_TEST_MAIN") != "1" {
		return
	}
	args := strings.Split(os.Getenv("REPOSE_WORKSPACE_TEST_ARGS"), "\x1f")
	os.Args = append([]string{"repose-workspace"}, args...)
	flag.CommandLine = flag.NewFlagSet(os.Args[0], flag.ExitOnError)
	main()
	os.Exit(0)
}

func runMain(t *testing.T, args ...string) int {
	t.Helper()
	cmd := exec.Command(os.Args[0], "-test.run=^TestHelperProcessMain$")
	cmd.Env = append(os.Environ(), "REPOSE_WORKSPACE_TEST_MAIN=1", "REPOSE_WORKSPACE_TEST_ARGS="+strings.Join(args, "\x1f"))
	err := cmd.Run()
	var exitErr *exec.ExitError
	switch {
	case err == nil:
		return 0
	case errors.As(err, &exitErr):
		return exitErr.ExitCode()
	}
	t.Fatalf("run main %v: %v", args, err)
	return -1
}

// TestDaemonRefusesAnUnsafeAgentLoginSocket: the daemon runs kill-server on
// its agent-login tmux socket at start and at stop, so it must not start
// with the default server's name, an empty name, a path, or, beside the
// machine's own daemon, that daemon's name. --selfcheck ends main() before
// any listener, any tmux command and any write.
func TestDaemonRefusesAnUnsafeAgentLoginSocket(t *testing.T) {
	isolate := filepath.Join(t.TempDir(), "state")
	for _, tc := range []struct {
		name string
		args []string
		want int
	}{
		{"no flag", []string{"--selfcheck"}, 0},
		{"a name of its own", []string{"--selfcheck", "--agent-login-tmux-socket=repose-agent-login-dev-5740"}, 0},
		{"isolated, no flag", []string{"--selfcheck", "--isolate-dir=" + isolate}, 0},
		{"isolated, a name of its own", []string{"--selfcheck", "--isolate-dir=" + isolate, "--agent-login-tmux-socket=repose-agent-login-dev-5740"}, 0},
		{"the default server", []string{"--selfcheck", "--agent-login-tmux-socket=default"}, 1},
		{"an empty name", []string{"--selfcheck", "--agent-login-tmux-socket="}, 1},
		{"a path", []string{"--selfcheck", "--agent-login-tmux-socket=/tmp/tmux-1000/default"}, 1},
		{"isolated, the production name", []string{"--selfcheck", "--isolate-dir=" + isolate, "--agent-login-tmux-socket=repose-agent-login"}, 1},
	} {
		if got := runMain(t, tc.args...); got != tc.want {
			t.Errorf("%s: main exited %d, want %d", tc.name, got, tc.want)
		}
	}
	if _, err := os.Stat(isolate); err == nil {
		t.Error("--selfcheck created the isolate directory")
	}
}

// stubListener stands for the listener systemd hands the daemon: only its
// address is read. A test cannot bind the machine's own socket path.
type stubListener struct{ addr net.Addr }

func (l stubListener) Accept() (net.Conn, error) { return nil, errors.New("stub") }
func (l stubListener) Close() error              { return nil }
func (l stubListener) Addr() net.Addr            { return l.addr }

// TestAgentLoginSocketNameFollowsTheListener: the name of the daemon's
// agent-login tmux server, on which it runs kill-server at start, as main
// derives it from its flags and its adopted listener. Only the daemon on the
// machine's own socket takes "repose-agent-login"; a daemon with default
// flags on a TCP port gets a name of its own.
func TestAgentLoginSocketNameFollowsTheListener(t *testing.T) {
	const production = "repose-agent-login"
	name := func(flagValue string, flagSet bool, isolateDir string, socketFD bool, ln net.Listener, socketPath, addr, previewAddr string) string {
		t.Helper()
		got, err := workspace.ResolveAgentLoginTmuxSocket(agentLoginSocketSource(flagValue, flagSet, isolateDir, socketFD, ln, socketPath, addr, previewAddr))
		if err != nil {
			t.Fatalf("resolve: %v", err)
		}
		return got
	}
	machine := stubListener{addr: &net.UnixAddr{Name: workspace.MachineWorkspaceSocketPath, Net: "unix"}}
	custom := stubListener{addr: &net.UnixAddr{Name: "/tmp/e2e-xyz/alpha.sock", Net: "unix"}}
	unnamed := stubListener{addr: &net.UnixAddr{Name: "", Net: "unix"}}

	// The production daemon: --socket-fd on the machine's own socket.
	if got := name("", false, "", true, machine, "", "", ""); got != production {
		t.Errorf("the socket-activated daemon on the machine's socket: %q, want %q", got, production)
	}
	// systemd activates no other socket, so a listener with no path is it too.
	if got := name("", false, "", true, unnamed, "", "", ""); got != production {
		t.Errorf("a socket-activated daemon whose listener has no path: %q, want %q", got, production)
	}
	// `repose-workspace` with default flags: a TCP port, no socket.
	tcp := name("", false, "", false, nil, "", "127.0.0.1:4173", "127.0.0.1:4174")
	tcpAgain := name("", false, "", false, nil, "", "127.0.0.1:4173", "127.0.0.1:4174")
	otherPort := name("", false, "", false, nil, "", "127.0.0.1:5173", "127.0.0.1:4174")
	// Every other shape of second daemon.
	second := map[string]string{
		"tcp, default flags":                    tcp,
		"tcp, another port":                     otherPort,
		"--socket, a path of its own":           name("", false, "", false, nil, "/tmp/e2e-xyz/alpha.sock", "", ""),
		"socket-activated, another path":        name("", false, "", true, custom, "", "", ""),
		"preview listener alone":                name("", false, "", false, nil, "", "", "127.0.0.1:4174"),
		"--isolate-dir":                         name("", false, "/x/state", false, nil, "", "127.0.0.1:5741", ""),
		"--isolate-dir on the machine's socket": name("", false, "/x/state", true, machine, "", "", ""),
	}
	for what, got := range second {
		if got == production || !strings.HasPrefix(got, production+"-") {
			t.Errorf("%s: %q, want a derived name and never %q", what, got, production)
		}
	}
	if tcp != tcpAgain {
		t.Errorf("the same daemon got two names, %q and %q: its start would not clear its own leftover panes", tcp, tcpAgain)
	}
	if tcp == otherPort {
		t.Errorf("two daemons on two ports share the name %q", tcp)
	}
	// The harness path and a socket-activated instance on the same path are
	// the same daemon.
	if second["--socket, a path of its own"] != second["socket-activated, another path"] {
		t.Error("one socket path gave two names")
	}
	// A name given by flag still wins.
	if got := name("my-own-name", true, "", false, nil, "", "127.0.0.1:4173", ""); got != "my-own-name" {
		t.Errorf("an explicit name: %q", got)
	}
}

func runMainWithOutput(t *testing.T, extraEnv []string, args ...string) (int, string) {
	t.Helper()
	cmd := exec.Command(os.Args[0], "-test.run=^TestHelperProcessMain$")
	cmd.Env = append(os.Environ(), "REPOSE_WORKSPACE_TEST_MAIN=1", "REPOSE_WORKSPACE_TEST_ARGS="+strings.Join(args, "\x1f"))
	cmd.Env = append(cmd.Env, extraEnv...)
	out, err := cmd.CombinedOutput()
	var exitErr *exec.ExitError
	switch {
	case err == nil:
		return 0, string(out)
	case errors.As(err, &exitErr):
		return exitErr.ExitCode(), string(out)
	}
	t.Fatalf("run main %v: %v", args, err)
	return -1, ""
}

// TestDaemonRefusesUnknownCommand verifies DECISIONS I-2736: an unknown
// positional word (such as `repose-workspace ls`) exits 2 naming what it got
// instead of starting a second daemon.
func TestDaemonRefusesUnknownCommand(t *testing.T) {
	code, out := runMainWithOutput(t, nil, "ls")
	if code != 2 {
		t.Fatalf("repose-workspace ls exited %d, want 2 (output: %q)", code, out)
	}
	if !strings.Contains(out, `unknown command "ls"`) || !strings.Contains(out, "repose-workspace goal --help") {
		t.Fatalf("unexpected stderr: %q", out)
	}
}

// TestHomeIsAccountsMatchesOnlyPasswdHome verifies that homeIsAccounts distinguishes
// the account's real home directory from a test HOME or empty HOME.
func TestHomeIsAccountsMatchesOnlyPasswdHome(t *testing.T) {
	passwd := filepath.Join(t.TempDir(), "passwd")
	content := "root:x:0:0:root:/root:/bin/bash\ndev:x:1000:1000::/home/dev:/bin/bash\n"
	if err := os.WriteFile(passwd, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	if !homeIsAccounts("/home/dev", passwd, 1000) {
		t.Fatal("expected exact account home to match")
	}
	if !homeIsAccounts("/home/dev/", passwd, 1000) {
		t.Fatal("expected trailing-slash account home to match")
	}
	if homeIsAccounts("/tmp/test-home", passwd, 1000) {
		t.Fatal("custom test HOME must not match account home")
	}
	if homeIsAccounts("", passwd, 1000) {
		t.Fatal("empty HOME must not match account home")
	}
	if homeIsAccounts("/home/dev", passwd, 2000) {
		t.Fatal("missing uid must not match")
	}
	if homeIsAccounts("/home/dev", filepath.Join(t.TempDir(), "missing"), 1000) {
		t.Fatal("missing passwd file must return false")
	}
}
