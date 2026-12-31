package cli

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// sshTarget is what runSSH needs to reach a guest: the args ssh needs
// after "ssh" and before the remote command. In production this is just
// the Host alias from ~/.ssh/repose/config ("todo-app.repose"), or that
// alias with `-F ~/.ssh/repose/config` when the Include line in
// ~/.ssh/config is not effective (I-151); tests point it at a fake guest
// with -o overrides instead of the real gateway.
type sshTarget struct {
	Args []string // e.g. []string{"todo-app.repose"}
	// Checkout is the machine's other checkout this command works in
	// (`repose run --on`, DECISIONS I-480), "" for the checkout itself.
	// Every guest script that finds the checkout takes it from here.
	Checkout string
}

func hostTarget(slug string) sshTarget { return sshTarget{Args: []string{slug + ".repose"}} }

// sshError is a failed `ssh <target> <cmd>`: exit 255 is ssh's own
// failure (connection, authentication), anything else is the remote
// command's exit status. Its message is a clause meant to follow "Could
// not <step>: " (DECISIONS I-153); it never carries the remote command,
// which can hold paths and names from the user's tree.
type sshError struct {
	ExitCode int // -1 when ssh did not run at all
	Stderr   string
	Err      error
}

func (e *sshError) Error() string {
	detail := sshStderrDetail(e.Stderr)
	switch {
	case e.ExitCode == -1:
		return fmt.Sprintf("could not run ssh (%v)", e.Err)
	case e.ExitCode == 255 && strings.Contains(detail, "Permission denied"):
		return withDetail("the gateway refused the SSH certificate", detail)
	case e.ExitCode == 255:
		return withDetail("the SSH connection to the machine failed", detail)
	default:
		return withDetail(fmt.Sprintf("the command on the machine exited with status %d", e.ExitCode), detail)
	}
}

func (e *sshError) Unwrap() error { return e.Err }

func withDetail(s, detail string) string {
	if detail == "" {
		return s
	}
	return s + " (" + detail + ")"
}

// sshStderrDetail keeps the last two meaningful stderr lines, dropping
// ssh's routine chatter, so a failure reads as one sentence. ssh's own
// "LOGIN@ssh.repose.run: Permission denied (publickey)." names the
// account's id and adds nothing once the gateway's banner has said why;
// it goes, and alone it keeps only its reason (I-2040).
func sshStderrDetail(stderr string) string {
	if early := extractEarlyGatewayBanner(stderr); early != "" {
		return early
	}
	var keep []string
	denied := ""
	for _, l := range strings.Split(stderr, "\n") {
		l = strings.TrimSpace(l)
		if l == "" || strings.HasPrefix(l, "Warning: Permanently added") || strings.HasPrefix(l, "hint:") ||
			strings.HasPrefix(l, "debug1:") || strings.HasPrefix(l, "debug2:") || strings.HasPrefix(l, "debug3:") {
			continue
		}
		if m := sshDenied.FindStringSubmatch(l); m != nil {
			denied = m[1]
			continue
		}
		keep = append(keep, strings.TrimPrefix(l, "ssh: "))
	}
	if len(keep) == 0 && denied != "" {
		keep = append(keep, denied)
	}
	if len(keep) > 2 {
		keep = keep[len(keep)-2:]
	}
	return strings.Join(keep, "; ")
}

// sshDenied is ssh's "LOGIN@HOST: Permission denied (publickey)." line;
// the group is the part without the login.
var sshDenied = regexp.MustCompile(`^\S+@\S+: (Permission denied.*?)\.?$`)

// stepFailed is the one shape every guest-side failure reaches the user
// in: "Could not <step>: <why>." plus, when given, the next thing to try.
func stepFailed(step string, err error, next string) error {
	// Errors that already have their own rendering (exit codes 3, 7, 8
	// and the api's code: message) pass through untouched.
	var ee *exitError
	var apiErr *APIError
	var nl *notLoggedInError
	var ur *unreachableError
	if errors.As(err, &ee) || errors.As(err, &apiErr) || errors.As(err, &nl) || errors.As(err, &ur) {
		return err
	}
	msg := fmt.Sprintf("Could not %s: %v.", step, err)
	if next != "" {
		msg += " " + next
	}
	return &exitError{code: ExitGeneric, msg: msg, cause: err}
}

// sshWaitDelay bounds how long runSSH waits for ssh's output pipes to
// close after ssh itself has exited. A ControlPersist master forked by
// the first connection must not hold them open (OpenSSH points its
// stdio at /dev/null when it detaches), but an old client that did would
// otherwise hang the CLI forever.
const sshWaitDelay = 3 * time.Second

// runSSH runs one remote command over the project's SSH connection
// (multiplexed through the ControlMaster when the config enables it,
// I-149), returning stdout. A non-zero exit is an *sshError.
func runSSH(ctx context.Context, t sshTarget, remoteCmd string, stdin io.Reader) ([]byte, error) {
	args := append(append([]string{}, t.Args...), remoteCmd)
	verboseSSH(t.Args, remoteCmd)
	cmd := exec.CommandContext(ctx, "ssh", args...)
	cmd.Stdin = stdin
	cmd.WaitDelay = sshWaitDelay
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	started := time.Now()
	err := cmd.Run()
	if timingEnabled() {
		timingf("ssh %s out=%dB exit=%d %dms", sshLabel(remoteCmd), stdout.Len(), cmd.ProcessState.ExitCode(), time.Since(started).Milliseconds())
	}
	if err != nil && errors.Is(err, exec.ErrWaitDelay) && cmd.ProcessState != nil && cmd.ProcessState.Success() {
		err = nil
	}
	if err != nil {
		code := -1
		var xe *exec.ExitError
		if errors.As(err, &xe) {
			code = xe.ExitCode()
		}
		return stdout.Bytes(), &sshError{ExitCode: code, Stderr: stderr.String(), Err: err}
	}
	return stdout.Bytes(), nil
}

// closeMaster ends the persisted multiplexed connection to slug (I-149's
// ControlPersist 10m), best effort. After a stop, destroy or restore that
// connection leads to a guest that is gone: the next command's sessions
// ride it and fail ("the SSH connection to the guest failed", 2026-09-23),
// and a restored project with the same slug has the same ControlPath
// (I-188). Tests (TargetFor set) and Windows have no master.
func closeMaster(ctx context.Context, e *Env, slug string) {
	if e.TargetFor != nil || goos() == "windows" {
		return
	}
	sd, err := sshDir()
	if err != nil {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "ssh", "-F", filepath.Join(sd, "config"), "-O", "exit", slug+".repose")
	cmd.WaitDelay = time.Second
	_ = cmd.Run() // no master is the common case, and ssh says so on stderr, which is discarded
}

// runSSHOK is runSSH for commands whose output is not needed, only
// success (07-cli.md §5.5 step 4: `ssh <slug>.repose true`).
func runSSHOK(ctx context.Context, t sshTarget, remoteCmd string) error {
	_, err := runSSH(ctx, t, remoteCmd, nil)
	return err
}

// execReplaceSSH is the foreground, process-replacing ssh of `repose run`
// step 8 and `repose attach`/`repose open`: the CLI process becomes ssh so
// signals and the terminal behave exactly like plain ssh (07-cli.md §5.5,
// checklist "the CLI process is replaced").
func execReplaceSSH(t sshTarget, extraArgs []string, remoteCmd string) error {
	args := append(append([]string{}, extraArgs...), t.Args...)
	if remoteCmd != "" {
		args = append(args, remoteCmd)
	}
	// The exec ends every goroutine, and with them any laptop herdr
	// `machine add` still running (herdrSyncFor): give those a moment.
	waitHerdrAdds(execAddsWait)
	verboseSSH(append(append([]string{}, extraArgs...), t.Args...), remoteCmd)
	noteNewerCLI()
	timingf("exec ssh (attach)")
	return execSSH("ssh", args)
}

// execAddsWait bounds execReplaceSSH's wait for sidebar adds in flight;
// an add to a running machine takes about a second.
const execAddsWait = 10 * time.Second

// execSSH is sysExec, a variable so a test can see when it would run.
var execSSH = sysExec

// masterProbeTimeout bounds masterAlive's round trip over a master. A
// healthy one answers in two round trips; one whose connection died while
// the laptop slept or changed networks hangs until ssh keepalives give up
// (~90 s, I-491). On 2026-12-09 a production user on a high-RTT link
// measured 892 ms and 1158 ms for this check (spread ~1.05 s above local
// ~100 ms); 5 s clears that distribution with headroom for mobile/WAN
// jitter while still failing fast on a dead master (DECISIONS I-2084).
const masterProbeTimeout = 5 * time.Second

// parseMasterPID extracts N from OpenSSH's "Master running (pid=N)" output.
func parseMasterPID(out []byte) int {
	_, rest, ok := strings.Cut(string(out), "(pid=")
	if !ok {
		return 0
	}
	pidStr, _, _ := strings.Cut(rest, ")")
	pid, err := strconv.Atoi(strings.TrimSpace(pidStr))
	if err != nil || pid <= 0 {
		return 0
	}
	return pid
}

// sshControl sends a control command (`ssh -O <op>`) to t's master,
// which answers locally, and reports whether it succeeded.
func sshControl(ctx context.Context, t sshTarget, op string) bool {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	args := append([]string{"-O", op}, t.Args...)
	cmd := exec.CommandContext(ctx, "ssh", args...)
	cmd.WaitDelay = time.Second
	return cmd.Run() == nil
}

// checkMasterAlive runs `ssh -O check`, parses the ControlMaster PID, and
// runs a bounded `ssh true` (default masterProbeTimeout) to prove the remote
// TCP connection is still responsive. If check passed but `true` fails or
// times out, it stops the stale master (`ssh -O stop`) and returns (0, false).
func checkMasterAlive(ctx context.Context, t sshTarget, timeout time.Duration) (int, bool) {
	if goos() == "windows" || len(t.Args) == 0 {
		return 0, false
	}
	cctx, ccancel := context.WithTimeout(ctx, 2*time.Second)
	defer ccancel()
	chk := exec.CommandContext(cctx, "ssh", append([]string{"-O", "check"}, t.Args...)...)
	chk.WaitDelay = time.Second
	out, err := chk.CombinedOutput()
	if err != nil {
		return 0, false
	}
	pid := parseMasterPID(out)

	if timeout <= 0 {
		timeout = masterProbeTimeout
	}
	pctx, pcancel := context.WithTimeout(ctx, timeout)
	defer pcancel()
	started := time.Now()
	cmd := exec.CommandContext(pctx, "ssh", append(append([]string{}, t.Args...), "true")...)
	cmd.WaitDelay = time.Second
	if err := cmd.Run(); err == nil {
		timingf("connect: ssh master answered in %dms", time.Since(started).Milliseconds())
		return pid, true
	}
	timingf("connect: ssh master did not answer in %dms; stopped it", time.Since(started).Milliseconds())
	sshControl(ctx, t, "stop")
	return 0, false
}

// masterAlive reports whether a ControlPersist master for t is up and
// still reaches its guest (I-491, I-2084).
func masterAlive(ctx context.Context, t sshTarget) bool {
	return masterAliveWithin(ctx, t, masterProbeTimeout)
}

func masterAliveWithin(ctx context.Context, t sshTarget, timeout time.Duration) bool {
	_, alive := checkMasterAlive(ctx, t, timeout)
	return alive
}

// sshFilesCover reports whether ~/.ssh/repose (sd) already lets the CLI
// reach p: a certificate for the CLI's key with p's id among its
// principals and certReuseMargin of validity left, the known_hosts file,
// ~/.ssh/repose/config as this binary writes it, and a Host block for p's
// slug in ~/.ssh/repose/hosts. handle is the account handle the block names.
func sshFilesCover(sd string, p *Project, now time.Time) (handle string, ok bool) {
	return sshFilesCoverWithEntryCheck(sd, p, now, sshEntryCurrent)
}

func sshFilesCoverWithEntryCheck(sd string, p *Project, now time.Time, entryCheck func(string) bool) (handle string, ok bool) {
	if p == nil || p.ID == "" || p.Slug == "" {
		return "", false
	}
	if _, err := os.Stat(filepath.Join(sd, "known_hosts")); err != nil {
		return "", false
	}
	pub, err := ensureReposeKey()
	if err != nil {
		return "", false
	}
	cert := parseCertFile(filepath.Join(sd, reposeKeyName+"-cert.pub"))
	if !certIsFor(cert, pub) || !certUsableFor(cert, []string{p.ID}, now, certReuseMargin) {
		return "", false
	}
	if entryCheck != nil && !entryCheck(sd) {
		return "", false
	}
	cfg, err := os.ReadFile(filepath.Join(sd, sshHostsName))
	if err != nil {
		return "", false
	}
	if strings.Contains(string(cfg), "ForwardAgent yes") {
		return "", false
	}
	return hostBlockHandle(string(cfg), p.Slug)
}

// hostBlockHandle finds `Host <slug>.repose` in a config renderSSHConfig
// wrote and returns the handle from its `User <slug>.<handle>` line.
func hostBlockHandle(cfg, slug string) (string, bool) {
	in := false
	for _, l := range strings.Split(cfg, "\n") {
		t := strings.TrimSpace(l)
		if k, v, ok := strings.Cut(t, " "); ok && strings.EqualFold(k, "Host") {
			in = v == slug+".repose"
			continue
		}
		if !in {
			continue
		}
		if k, v, ok := strings.Cut(t, " "); ok && strings.EqualFold(k, "User") {
			if h, ok := strings.CutPrefix(v, slug+"."); ok && h != "" {
				return h, true
			}
			return "", false
		}
	}
	return "", false
}
