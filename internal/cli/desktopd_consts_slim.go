//go:build desktopd

package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"time"
)

const (
	connectorsGuestPort = 9228
	githubConnectURL    = "https://repose.run/connectors/connect/github"
	triggerReceiverPort = 9227
	desktopPort         = 6080
	macLockedLine       = "locked: resting machines keep their memory until you unlock it."
	machineNixFile      = "machine.nix"
	sshWaitTimeout      = 60 * time.Second
	sshWaitShort        = 15 * time.Second
	sshRetryInterval    = 500 * time.Millisecond
	gatewayNotReady     = "not accepting connections yet"
	gatewayResting      = "resting: unlock your mac"
	gatewayRestingOld   = "locked: resting machines"
	gatewayOffline      = "host is offline"
	muxProbeScript      = "systemctl --user is-active --quiet repose-herdr.service 2>/dev/null"
)

var (
	goos              = func() string { return runtime.GOOS }
	onMac             = func() bool { return runtime.GOOS == "darwin" }
	macNobodyLoggedIn = func(context.Context) bool { return false }
	multiplexerNames  = []string{"tmux", "herdr"}
	agentNames        = []string{"claude", "codex", "opencode", "gemini", "agy", "pi"}
	cliVersion        string
	errHostOffline    = errors.New("host is offline")
	ssUsers           = regexp.MustCompile(`users:\(\("((?:[^"\\]|\\.)*)",pid=(\d+)`)
	classSpecs        = map[string]struct{}{
		"tiny":  {},
		"small": {},
		"large": {},
		"xl":    {},
	}
)

// Stub types for CLI-only fields on Env / Client when building slim repose-desktopd.
type (
	laptopSession struct{}
	earlyProbe    struct{}
	guestStatus   struct{}
	stopProbe     struct{}
	NotRestored   struct{}
	HostUpdate    struct {
		Name *string `json:"name,omitempty"`
	}
	ProjectWaitingForHost struct {
		Name     string `json:"name,omitempty"`
		Provider string `json:"provider,omitempty"`
	}
	resolveResult struct {
		Project  *Project
		Checkout string
	}
)

func validMultiplexer(s string) bool { return s == "tmux" || s == "herdr" }
func classList() string              { return "tiny, small, large or xl" }
func isAgent(s string) bool {
	switch s {
	case "claude", "codex", "opencode", "gemini", "agy", "pi":
		return true
	}
	return false
}
func whenText(t time.Time) string                                      { return t.Local().Format("Jan 2 15:04 MST") }
func noteCLIVersions(_ http.Header)                                    {}
func noteNewerCLI()                                                    {}
func syncHerdrMachines(_ context.Context, _ []Project, _ bool, _ any)  {}
func waitHerdrAdds(_ time.Duration)                                    {}
func noRuntimeHost(_ *APIError) bool                                   { return false }
func capacityRefusal(_ *APIError) string                               { return "" }
func restoreHint(_ string) string                                      { return "" }
func (e *Env) rememberAccount(_ *Me)    {}
func dirProjectName(base string) string { return base }

func loginOptsFromEnv(browser, noBrowser bool) loginOptions {
	return loginOptions{
		Browser:   browser,
		NoBrowser: noBrowser || os.Getenv(envNoBrowser) == "1" || os.Getenv(envInGuest) == "1",
		Display:   displayEnv(),
	}
}

func transientAPIError(err error) bool {
	var ue *unreachableError
	if errors.As(err, &ue) {
		return true
	}
	var ae *APIError
	if errors.As(err, &ae) && ae.Code == "internal" {
		switch ae.Status {
		case 502, 503, 504:
			return true
		}
	}
	return false
}

func firstLine(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		return strings.TrimSpace(s[:i])
	}
	return s
}

func plural(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}

func oneLine(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

func humanDuration(d time.Duration) string {
	if d < time.Minute {
		return fmt.Sprintf("%ds", int(d.Seconds()))
	}
	if d < time.Hour {
		return fmt.Sprintf("%dm", int(d.Minutes()))
	}
	return fmt.Sprintf("%dh", int(d.Hours()))
}

func validGitHubRepo(s string) bool {
	owner, name, ok := strings.Cut(s, "/")
	if !ok || owner == "" || len(owner) > 39 || name == "" || len(name) > 100 || name == "." || name == ".." {
		return false
	}
	isAlnum := func(r rune) bool {
		return (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9')
	}
	for _, r := range owner {
		if !isAlnum(r) && r != '-' {
			return false
		}
	}
	for _, r := range name {
		if !isAlnum(r) && r != '-' && r != '_' && r != '.' {
			return false
		}
	}
	return true
}

func sleepOrDone(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

func shQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

func ownConnection() []string {
	if goos() == "windows" {
		return nil
	}
	return []string{"-o", "ControlPath=none"}
}

func openForwardSpec(localPort int, l guestListener) string {
	host := l.Host
	if host == "" {
		host = "127.0.0.1"
	}
	if strings.Contains(host, ":") {
		return fmt.Sprintf("127.0.0.1:%d:[%s]:%d", localPort, host, l.Port)
	}
	return fmt.Sprintf("127.0.0.1:%d:%s:%d", localPort, host, l.Port)
}

func pickLocalPort(_ *Env, want int, _ func(int) bool, pickFree func() (int, error)) (int, error) {
	if want > 0 {
		return want, nil
	}
	return pickFree()
}

func freePort() (int, error) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return 0, err
	}
	defer func() { _ = l.Close() }()
	_, portStr, err := net.SplitHostPort(l.Addr().String())
	if err != nil {
		return 0, err
	}
	return strconv.Atoi(portStr)
}

func desktopPassword(out []byte) string {
	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	return strings.TrimSpace(lines[len(lines)-1])
}

func isWSL() bool {
	b, err := os.ReadFile("/proc/sys/kernel/osrelease")
	return err == nil && strings.Contains(strings.ToLower(string(b)), "microsoft")
}

func forgetAccount(dir string) {
	if dir != "" {
		_ = os.Remove(filepath.Join(dir, "account.json"))
	}
}

type herdrMux struct{}

func (herdrMux) MessageScript(slug, msg string) string {
	return fmt.Sprintf("herdr notify %s 2>/dev/null || true", shQuote(msg))
}

type tmuxMux struct{}

func (tmuxMux) MessageScript(slug, msg string) string {
	return fmt.Sprintf("tmux display-message -t %s %s 2>/dev/null || true", shQuote(slug), shQuote(msg))
}

func (e *Env) warn(format string, args ...any) {
	if e.ErrOut != nil {
		_, _ = fmt.Fprintf(e.ErrOut, format+"\n", args...)
	}
}

func (e *Env) sshWait() time.Duration {
	if e.longSSHWait {
		return sshWaitTimeout
	}
	return sshWaitShort
}

var (
	certRefusals = []string{
		"certificate revoked", "certificate expired", "certificate not yet valid",
		"certificate not signed by the repose ca", "certificate required", "certificate not valid for this project",
	}
	otherRefusals = []string{
		"gateway busy", "too many open connections", "too many authentication attempts", "cannot reach control plane",
		"not accepting connections yet", "is stopped", "no such project", "login name must be",
		"the control plane cannot reach", "repose has no address for it",
	}
)

func isCertRefusal(se *sshError) bool {
	if se.ExitCode != 255 {
		return false
	}
	s := strings.ToLower(se.Stderr)
	for _, m := range certRefusals {
		if strings.Contains(s, m) {
			return true
		}
	}
	for _, m := range otherRefusals {
		if strings.Contains(s, m) {
			return false
		}
	}
	return strings.Contains(s, "permission denied")
}

func certRefusalHandler(reissue func() error) func(*sshError) (bool, error) {
	reissued := false
	return func(se *sshError) (bool, error) {
		if !isCertRefusal(se) {
			return false, nil
		}
		if !reissued {
			reissued = true
			if err := reissue(); err != nil {
				return false, err
			}
			return true, nil
		}
		return false, exitf(ExitGeneric, "The gateway refused a certificate issued just now (%s). `repose login` as the account that owns the project, and try again.", sshStderrDetail(se.Stderr))
	}
}

func targetName(t sshTarget) string {
	if n := len(t.Args); n > 0 && strings.HasSuffix(t.Args[n-1], ".repose") {
		return strings.TrimSuffix(t.Args[n-1], ".repose")
	}
	return "the machine"
}

func gatewayFinal(stderr, needle string) string {
	for _, line := range strings.Split(stderr, "\n") {
		t := strings.TrimSpace(line)
		if strings.Contains(strings.ToLower(t), needle) {
			return t
		}
	}
	return ""
}

func waitForSSH(ctx context.Context, t sshTarget, wait time.Duration, slow func(), onRefused func(*sshError) (bool, error)) error {
	deadline := time.Now().Add(wait)
	for first := true; ; first = false {
		err := runSSHOK(ctx, t, "true")
		if err == nil {
			return nil
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if first && slow != nil {
			slow()
		}
		var se *sshError
		if errors.As(err, &se) && se.ExitCode == -1 {
			return exitf(ExitGeneric, "Could not run ssh: %v. repose needs the OpenSSH client (`ssh`) on your PATH.", se.Err)
		}
		if se != nil {
			if line := gatewayFinal(se.Stderr, gatewayResting); line != "" {
				return exitf(ExitGeneric, "%s.", line)
			}
			if line := gatewayFinal(se.Stderr, gatewayRestingOld); line != "" {
				return exitf(ExitGeneric, "%s.", line)
			}
			if gatewayFinal(se.Stderr, gatewayOffline) != "" {
				return errHostOffline
			}
		}
		if se != nil && onRefused != nil {
			retry, err := onRefused(se)
			if err != nil {
				return err
			}
			if retry {
				continue
			}
		}
		if time.Now().After(deadline) {
			msg := fmt.Sprintf("%s did not answer in %d s.", targetName(t), int(wait.Seconds()))
			if se != nil {
				if detail := sshStderrDetail(se.Stderr); detail != "" && !strings.Contains(detail, gatewayNotReady) {
					msg += " ssh said: " + detail
				}
			}
			return exitf(ExitGeneric, "%s", msg)
		}
		if err := sleepOrDone(ctx, sshRetryInterval); err != nil {
			return err
		}
	}
}

func waitOp(ctx context.Context, c *Client, projectID, opID string, _ io.Writer) (*Op, error) {
	var prev *Op
	for {
		var (
			op  *Op
			err error
		)
		if prev != nil && prev.Version != "" {
			op, _, err = c.GetOpWait(ctx, projectID, opID, 20*time.Second, prev.Version)
		} else {
			op, err = c.GetOp(ctx, projectID, opID)
		}
		if err != nil {
			return nil, err
		}
		prev = op
		switch op.State {
		case "succeeded", "done", "completed":
			return op, nil
		case "failed", "canceled", "cancelled":
			msg := op.Error.Message
			if msg == "" {
				msg = "operation " + op.State
			}
			return op, exitf(ExitGeneric, "%s", msg)
		}
		if err := sleepOrDone(ctx, 400*time.Millisecond); err != nil {
			return nil, err
		}
	}
}

// sshEntryIncludesHosts reports whether ~/.ssh/repose/config exists and
// includes ~/.ssh/repose/hosts (accepting configs written by either repose
// CLI or repose-desktopd).
func sshEntryIncludesHosts(sd string) bool {
	have, err := os.ReadFile(filepath.Join(sd, "config"))
	if err != nil {
		return false
	}
	s := string(have)
	return strings.Contains(s, "Include ") && strings.Contains(s, sshHostsName)
}

// connect ensures SSH cert + ~/.ssh/repose config and waits for SSH readiness.
// It checks local ~/.ssh/repose files and any warm ControlMaster first to skip
// redundant GetMe + ListProjects + ensureCert API round trips.
func connect(ctx context.Context, e *Env, project *Project) (sshTarget, error) {
	if e.TargetFor == nil && os.Getenv(envNoFastPath) != "1" {
		if sd, err := sshDir(); err == nil {
			if handle, covered := sshFilesCoverWithEntryCheck(sd, project, time.Now(), func(dir string) bool {
				return sshEntryCurrent(dir) || sshEntryIncludesHosts(dir)
			}); covered {
				target := e.target(project.Slug)
				if resolves, _ := aliasResolves(project.Slug, handle, gatewayFromKnownHosts(sd).Host); !resolves {
					target = sshTarget{Args: []string{"-F", filepath.Join(sd, "config"), project.Slug + ".repose"}}
				}
				if masterAlive(ctx, target) {
					return target, nil
				}
				if resting(project) {
					e.longSSHWait = true
				}
				err = waitForSSH(ctx, target, e.sshWait(), nil, certRefusalHandler(func() error {
					me, err := e.Client.GetMe(ctx)
					if err != nil {
						return err
					}
					projects, err := e.Client.ListProjects(ctx)
					if err != nil {
						return err
					}
					_, err = ensureCert(ctx, e.Client, certParams{Handle: me.Handle, Projects: projects, Force: true, CheckAlias: true}, nil)
					return err
				}))
				if err == nil {
					return target, nil
				}
				return sshTarget{}, err
			}
		}
	}

	var me *Me
	var meErr error
	meDone := make(chan struct{})
	go func() {
		defer close(meDone)
		me, meErr = e.Client.GetMe(ctx)
	}()
	allProjects, err := e.Client.ListProjects(ctx)
	<-meDone
	if meErr != nil {
		return sshTarget{}, meErr
	}
	if err != nil {
		return sshTarget{}, err
	}
	e.listed = allProjects
	e.rememberAccount(me)

	params := certParams{Handle: me.Handle, Projects: allProjects, CheckAlias: e.TargetFor == nil}
	cr, err := ensureCert(ctx, e.Client, params, nil)
	if err != nil {
		return sshTarget{}, err
	}
	target := e.target(project.Slug)
	if cr.AliasProblem != "" && e.TargetFor == nil {
		if sd, err := sshDir(); err == nil {
			target = sshTarget{Args: []string{"-F", filepath.Join(sd, "config"), project.Slug + ".repose"}}
		}
	}
	if resting(project) {
		e.longSSHWait = true
	}
	err = waitForSSH(ctx, target, e.sshWait(), nil, certRefusalHandler(func() error {
		params.Force = true
		_, err := ensureCert(ctx, e.Client, params, nil)
		return err
	}))
	if err != nil {
		return sshTarget{}, err
	}
	return target, nil
}

// Stubs for CLI-only entrypoints in code.go / questions.go / browsercmd.go / login.go (unused by desktopd).
func requireProject(_ context.Context, _ *Env, _ string) (*Project, error) {
	return nil, errors.New("not supported in desktopd")
}
func requireRunningProject(_ context.Context, _ *Env, _ string) (*Project, error) {
	return nil, errors.New("not supported in desktopd")
}
func requireProjectRes(_ context.Context, _ *Env, _ string) (resolveResult, error) {
	return resolveResult{}, errors.New("not supported in desktopd")
}
func startToWork(_ context.Context, _ *Env, p *Project, _ *progress) error {
	return errors.New("not supported in desktopd")
}
func confirmOr(_ func(string) (bool, error), _, _ string) error {
	return errors.New("not supported in desktopd")
}
func readHiddenLine() ([]byte, error) {
	return nil, errors.New("not supported in desktopd")
}
func readPipedSecret(_ io.Reader, _ string) ([]byte, error) {
	return nil, errors.New("not supported in desktopd")
}

type desktopdMacRecord struct{ Host string }

func macRecord() *desktopdMacRecord { return nil }
func macHostPresent() bool          { return false }
func macHostCanInstall() error      { return errors.New("not supported in desktopd") }
type macBase struct{}

func macHostInstall(_ context.Context, _ *Env, _ string, _ *Host, _ string) error {
	return errors.New("not supported in desktopd")
}
func macHostRemove(_ *Env) error { return errors.New("not supported in desktopd") }
func HostRestartCmd(_ context.Context, _ *Env, _ bool) error {
	return errors.New("not supported in desktopd")
}
