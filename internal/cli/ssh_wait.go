package cli

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"golang.org/x/crypto/ssh"
)

// sshWaitTimeout bounds how long a command that started or created a machine
// waits for its first SSH answer; sshWaitShort bounds the wait for an
// already-running machine (DECISIONS I-634).
var (
	sshWaitTimeout = 60 * time.Second
	sshWaitShort   = 15 * time.Second
)

// sshRetryInterval is the initial pause between transient SSH retries in
// waitForSSH; retries step up exponentially to sshRetryMaxInterval so a
// stalled host or busy gateway is never hammered at a fixed sub-second rate
// (DECISIONS I-2775).
var (
	sshRetryInterval    = time.Second
	sshRetryMaxInterval = 3 * time.Second
)

// The gateway's banners the CLI acts on (internal/gateway/server.go).
const (
	gatewayResting = " is frozen and wakes once you "
	// gatewayRestingOld is the same banner from an api before I-1820,
	// accepted for one release.
	gatewayRestingOld = " is resting and wakes once you "
	gatewayOffline    = " is on a host the control plane cannot reach right now"
	gatewayNotReady   = " is not accepting connections yet"
)

// Sentinel SSH refusal causes shared between CLI and desktopd (DECISIONS I-2775).
var (
	// errHostOffline is an ssh the gateway refused because the machine's host
	// does not answer; the caller says which host (offlineError).
	errHostOffline = errors.New("host offline")
	// ErrGatewayRateLimited marks a gateway pre-auth ban or rate-limit refusal.
	ErrGatewayRateLimited = errors.New("gateway rate limited")
	// ErrSSHAuthMissing marks a missing, expired, or refused local SSH certificate.
	ErrSSHAuthMissing = errors.New("ssh authentication unavailable")
	// ErrSSHRefusedPermanent marks a gateway refusal that retrying cannot fix.
	ErrSSHRefusedPermanent = errors.New("ssh connection refused permanently")
)

// IsGatewayRateLimited reports whether err indicates the SSH gateway banned or
// rate-limited this source address.
func IsGatewayRateLimited(err error) bool {
	return errors.Is(err, ErrGatewayRateLimited)
}

// IsSSHAuthError reports whether err indicates a missing, expired, or refused
// SSH certificate.
func IsSSHAuthError(err error) bool {
	if errors.Is(err, ErrSSHAuthMissing) {
		return true
	}
	var se *sshError
	return errors.As(err, &se) && isCertRefusal(se)
}

// IsPermanentSSHRefusal reports whether err indicates a non-transient SSH
// refusal that background retry loops must not keep polling.
func IsPermanentSSHRefusal(err error) bool {
	if errors.Is(err, ErrSSHRefusedPermanent) || errors.Is(err, ErrGatewayRateLimited) || errors.Is(err, ErrSSHAuthMissing) || errors.Is(err, errHostOffline) {
		return true
	}
	var se *sshError
	if !errors.As(err, &se) {
		return false
	}
	if _, ok := laptopSSHFault(se); ok {
		return true
	}
	kind, _ := classifySSHRefusal(se)
	return kind == refusalRateLimited || kind == refusalFinal || kind == refusalOffline || kind == refusalCert
}

// sshWait is how long this command waits for the machine's first ssh
// answer: a minute after it started or created the machine, else
// sshWaitShort (I-634).
//
// A frozen machine counts as the first case. It is `running`, so a
// command that found it running would take the 15 s of sshWaitShort --
// and the gateway spends up to its own wake budget before the dial it
// then has to make, which can be most of that 15 s on one attempt. The
// machine is fine; the user would read "did not answer ssh" about a
// machine whose processes are all still there (DECISIONS I-822).
func (e *Env) sshWait() time.Duration {
	if e.longSSHWait {
		return sshWaitTimeout
	}
	return sshWaitShort
}

// The gateway's refusals that are about the certificate itself
// (docs/interfaces/ssh-gateway.md, internal/gateway/server.go): a fresh
// certificate can fix these. The others (busy, rate limited, the control
// plane, a guest not accepting yet, a stopped or unknown project) cannot,
// and must not spend the one re-issue.
var (
	certRefusals = []string{
		"certificate revoked", "certificate expired", "certificate not yet valid",
		"certificate not signed by the repose ca", "certificate required", "certificate not valid for this project",
	}
	otherRefusals = []string{
		"gateway busy", "too many open connections", "too many authentication attempts", "cannot reach control plane",
		"not accepting connections yet", "is stopped", "is being destroyed", "is in error", "no such project", "login name must be",
		"on a host your account does not own",
		// The two route refusals (I-721). Neither is about the
		// certificate, and before this both fell through to the bare
		// "permission denied" below and spent connect's one forced
		// re-issue on a machine whose address the api did not hold.
		"the control plane cannot reach", "repose has no address for it",
	}
	// permanentRefusals are gateway answers that retrying cannot fix
	// (DECISIONS I-2775). waitForSSH, reattach, and background SSH loops stop
	// at once instead of spinning until timeout or triggering a ban.
	permanentRefusals = []string{
		"too many open connections",
		"is stopped",
		"is being destroyed",
		"is in error",
		"no such project",
		"on a host your account does not own",
		"login name must be",
		"repose has no address for it",
		"using it. stop it, or upgrade",
	}
)

type sshRefusalKind int

const (
	refusalTransient sshRefusalKind = iota
	refusalCert
	refusalRateLimited
	refusalOffline
	refusalFinal
)

// extractEarlyGatewayBanner reads a gateway refuseEarly line ("repose gateway:
// <msg>") from ssh stderr — either directly or via OpenSSH's LogLevel=DEBUG1
// "banner line N: repose gateway: <msg>" trace (DECISIONS I-2775).
func extractEarlyGatewayBanner(stderr string) string {
	for _, raw := range strings.Split(stderr, "\n") {
		l := strings.TrimSpace(raw)
		low := strings.ToLower(l)
		if idx := strings.Index(low, "repose gateway:"); idx >= 0 {
			msg := strings.TrimSpace(l[idx+len("repose gateway:"):])
			if msg != "" {
				return msg
			}
		}
	}
	return ""
}

// isEarlySSHClose reports whether ssh exited 255 because the server closed the
// TCP connection before completing version exchange — the exact symptom of the
// gateway's pre-handshake refuseEarly (I-435, I-2775) when ssh runs without -v.
func isEarlySSHClose(se *sshError) bool {
	if se == nil || se.ExitCode != 255 {
		return false
	}
	if extractEarlyGatewayBanner(se.Stderr) != "" {
		return false
	}
	low := strings.ToLower(se.Stderr)
	if strings.Contains(low, "permission denied") {
		return false
	}
	return strings.Contains(low, "kex_exchange_identification:") ||
		strings.Contains(low, "banner exchange: connection to") ||
		strings.Contains(low, "connection closed by ")
}

// runSSHOKWithDebug runs `ssh -o LogLevel=DEBUG1 <target> <remoteCmd>` so
// OpenSSH reveals any pre-handshake `repose gateway: <msg>` line written by
// refuseEarly (DECISIONS I-2775).
func runSSHOKWithDebug(ctx context.Context, t sshTarget, remoteCmd string) error {
	dt := sshTarget{
		Args:     append([]string{"-o", "LogLevel=DEBUG1"}, t.Args...),
		Checkout: t.Checkout,
	}
	return runSSHOK(ctx, dt, remoteCmd)
}

// classifySSHRefusal classifies an SSH exit-255 stderr into transient,
// certificate, rate-limited, offline, or permanent refusal along with the
// user-facing line to show.
func classifySSHRefusal(se *sshError) (sshRefusalKind, string) {
	if se == nil || se.ExitCode != 255 {
		return refusalTransient, ""
	}
	if early := extractEarlyGatewayBanner(se.Stderr); early != "" {
		low := strings.ToLower(early)
		if strings.Contains(low, "too many authentication attempts") {
			return refusalRateLimited, early
		}
		if strings.Contains(low, "gateway busy") {
			return refusalTransient, early
		}
		for _, m := range permanentRefusals {
			if strings.Contains(low, m) {
				return refusalFinal, early
			}
		}
		return refusalTransient, early
	}
	if line := gatewayFinal(se.Stderr, gatewayResting); line != "" {
		return refusalFinal, line
	}
	if line := gatewayFinal(se.Stderr, gatewayRestingOld); line != "" {
		return refusalFinal, line
	}
	if gatewayFinal(se.Stderr, gatewayOffline) != "" {
		return refusalOffline, ""
	}
	low := strings.ToLower(se.Stderr)
	if strings.Contains(low, "too many authentication attempts") {
		line := gatewayFinalFold(se.Stderr, "too many authentication attempts")
		if line == "" {
			line = sshStderrDetail(se.Stderr)
		}
		return refusalRateLimited, line
	}
	for _, m := range permanentRefusals {
		if strings.Contains(low, m) {
			line := gatewayFinalFold(se.Stderr, m)
			if line == "" {
				line = sshStderrDetail(se.Stderr)
			}
			return refusalFinal, line
		}
	}
	if isCertRefusal(se) {
		return refusalCert, sshStderrDetail(se.Stderr)
	}
	return refusalTransient, ""
}

// isCertRefusal reports whether ssh's failure is the gateway refusing the
// certificate: one of its certificate banners, or a bare `Permission
// denied` with none of its other banners (a gateway too old to say).
func isCertRefusal(se *sshError) bool {
	if se == nil || se.ExitCode != 255 {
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

// certRefusalHandler is connect's answer to a refused connection
// (DECISIONS I-175): the first certificate refusal (revoked, expired, a
// CA rotation, a project the certificate predates) gets one forced
// re-issue and an immediate retry; a certificate refusal after that ends
// the wait at once with what the gateway said, instead of 60 s of retries
// ending in "SSH did not answer". Any other refusal keeps waiting.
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
		return false, exitCausef(ExitGeneric, ErrSSHAuthMissing, "The gateway refused a certificate issued just now (%s). `repose login` as the account that owns the project, and try again.", sshStderrDetail(se.Stderr))
	}
}

// gatewayFinal is the gateway's banner line in ssh's stderr that holds
// marker, "" when there is none.
func gatewayFinal(stderr, marker string) string {
	for _, l := range strings.Split(stderr, "\n") {
		if l = strings.TrimSpace(l); strings.Contains(l, marker) {
			return strings.TrimSuffix(l, ".")
		}
	}
	return ""
}

// gatewayFinalFold is gatewayFinal with case-insensitive matching, skipping
// OpenSSH debug lines unless they carry an early gateway banner.
func gatewayFinalFold(stderr, needle string) string {
	needle = strings.ToLower(needle)
	for _, l := range strings.Split(stderr, "\n") {
		l = strings.TrimSpace(l)
		if l == "" || strings.HasPrefix(l, "debug1:") || strings.HasPrefix(l, "debug2:") || strings.HasPrefix(l, "debug3:") {
			continue
		}
		if strings.Contains(strings.ToLower(l), needle) {
			return strings.TrimSuffix(l, ".")
		}
	}
	return ""
}

func rateLimitedError(detail string) error {
	msg := strings.TrimSuffix(strings.TrimSpace(detail), ".")
	if msg == "" {
		msg = "Too many authentication attempts from your address; try again later"
	} else if len(msg) > 0 && msg[0] >= 'a' && msg[0] <= 'z' {
		msg = strings.ToUpper(msg[:1]) + msg[1:]
	}
	return exitCausef(ExitGeneric, ErrGatewayRateLimited, "%s.", msg)
}

func permanentRefusalError(detail string) error {
	msg := strings.TrimSuffix(strings.TrimSpace(detail), ".")
	if msg == "" {
		msg = "The gateway refused the connection"
	}
	return exitCausef(ExitGeneric, ErrSSHRefusedPermanent, "%s.", msg)
}

// waitForSSH is step 4: `ssh <target> true` until it answers, for up to
// sshWaitTimeout. onRefused is offered each ssh failure and returns true
// when it changed something worth an immediate retry (a re-issued
// certificate). Laptop-side faults, gateway bans (revealed via a single
// LogLevel=DEBUG1 probe on pre-handshake close), and permanent gateway
// refusals end the wait at once (DECISIONS I-625, I-2775).
//
// slow, when set, is called once after the first failure, so the command
// can show that it is waiting (I-634).
func waitForSSH(ctx context.Context, t sshTarget, wait time.Duration, slow func(), onRefused func(*sshError) (bool, error)) error {
	deadline := time.Now().Add(wait)
	backoff := sshRetryInterval
	if backoff <= 0 {
		backoff = 10 * time.Millisecond
	}
	maxBackoff := sshRetryMaxInterval
	if maxBackoff < backoff {
		maxBackoff = backoff
	}
	probedEarly := false
	for first := true; ; first = false {
		err := runSSHOK(ctx, t, "true")
		if err == nil {
			return nil
		}
		if ctx.Err() != nil {
			// Ctrl-C killed this ssh: not a missing ssh client.
			return ctx.Err()
		}
		var se *sshError
		var ee *exec.ExitError
		if errors.As(err, &se) && se.ExitCode == -1 && !errors.As(se.Err, &ee) {
			return exitf(ExitGeneric, "Could not run ssh: %v. repose needs the OpenSSH client (`ssh`) on your PATH.", se.Err)
		}
		if se != nil {
			if fix, ok := laptopSSHFault(se); ok {
				return exitf(ExitGeneric, "%s", strings.TrimSpace(fmt.Sprintf("ssh on this laptop failed before it reached %s: %s. %s", targetName(t), sshStderrDetail(se.Stderr), fix)))
			}
			// Pre-handshake TCP close (gateway refuseEarly hides its reason
			// unless ssh runs at LogLevel=DEBUG1). Probe once immediately: if
			// the drop was transient this retry succeeds cleanly; if the
			// gateway banned or refused us we surface the exact reason at once.
			if isEarlySSHClose(se) && !probedEarly {
				probedEarly = true
				perr := runSSHOKWithDebug(ctx, t, "true")
				if perr == nil {
					return nil
				}
				if ctx.Err() != nil {
					return ctx.Err()
				}
				var pse *sshError
				if errors.As(perr, &pse) {
					se = pse
				}
			}
			kind, detail := classifySSHRefusal(se)
			switch kind {
			case refusalOffline:
				return errHostOffline
			case refusalRateLimited:
				return rateLimitedError(detail)
			case refusalFinal:
				return permanentRefusalError(detail)
			case refusalCert:
				if onRefused != nil {
					retry, rerr := onRefused(se)
					if rerr != nil {
						return rerr
					}
					if retry {
						continue
					}
				}
			default:
				if onRefused != nil {
					retry, rerr := onRefused(se)
					if rerr != nil {
						return rerr
					}
					if retry {
						continue
					}
				}
			}
		}
		if first && slow != nil {
			slow()
		}
		if time.Now().After(deadline) {
			msg := fmt.Sprintf("%s did not answer in %d s.", targetName(t), int(wait.Seconds()))
			if se != nil {
				// The gateway's "not accepting connections yet" names an
				// internal noun and adds nothing to the line above.
				if detail := sshStderrDetail(se.Stderr); detail != "" && !strings.Contains(detail, gatewayNotReady) {
					msg += " ssh said: " + detail
				}
			}
			return exitf(ExitGeneric, "%s", msg)
		}
		if sleepOrDone(ctx, backoff) != nil {
			return ctx.Err()
		}
		backoff *= 2
		if backoff > maxBackoff {
			backoff = maxBackoff
		}
	}
}

// targetName is the machine an ssh target reaches, for a message.
func targetName(t sshTarget) string {
	if n := len(t.Args); n > 0 && strings.HasSuffix(t.Args[n-1], ".repose") {
		return strings.TrimSuffix(t.Args[n-1], ".repose")
	}
	return "The machine"
}

// laptopSSHFaults are ssh failures of the laptop's own: its config, its
// name lookup, its known_hosts. Each is the same a minute later, and the
// sentence names what fixes it. The first that matches ssh's stderr,
// lowercased, wins.
var laptopSSHFaults = []struct {
	match []string // all of these
	fix   string
}{
	{[]string{"too long for unix domain socket"}, controlPathFix},
	{[]string{"controlpath too long"}, controlPathFix},
	{[]string{"bad configuration option"}, "Fix the line ssh names in that file."},
	{[]string{"garbage at end of line"}, "Fix the line ssh names in that file."},
	{[]string{"bad owner or permissions on"}, "ssh refuses a config file that others can write; `chmod 600` the file it names."},
	{[]string{"can't open user config file"}, "Run `repose login` to recreate ~/.ssh/repose/config."},
	// NAME.repose is a name only repose's ssh config gives; an ssh that
	// has not read it looks the name up in DNS.
	{[]string{"could not resolve hostname", ".repose:"}, "Your ~/.ssh/config does not include ~/.ssh/repose/config, which defines that name; add `Include ~/.ssh/repose/config` at its top."},
	// ssh's own line names the host that did not resolve (I-631).
	{[]string{"could not resolve hostname"}, ""},
	{[]string{"host key verification failed"}, "~/.ssh/repose/known_hosts does not match the gateway; delete it, and the next repose command writes it again."},
}

// controlPathFix: the socket path comes from repose's own ssh config
// (~/.ssh/repose/cm-%C, too long under a long home folder) or the user's.
const controlPathFix = "The ControlPath ssh uses is longer than a socket path may be; set a shorter one for Host *.repose in ~/.ssh/config, above its Include line."

// laptopSSHFault reports whether ssh failed on the laptop's side, and
// the fix.
func laptopSSHFault(se *sshError) (string, bool) {
	if se == nil || se.ExitCode != 255 {
		return "", false
	}
	s := strings.ToLower(se.Stderr)
	for _, f := range laptopSSHFaults {
		all := true
		for _, m := range f.match {
			all = all && strings.Contains(s, m)
		}
		if all {
			return f.fix, true
		}
	}
	return "", false
}

// reposeCertMissing reports whether t uses repose's generated ~/.ssh/repose
// config and the local user SSH certificate is missing or expired. Background
// SSH loops check this before dialling so a logout (which removes
// id_ed25519-cert.pub) never triggers a storm of plain-key no_cert attempts
// that bans the laptop's IP at the gateway (DECISIONS I-2775).
func reposeCertMissing(t sshTarget, now time.Time) bool {
	if len(t.Args) == 0 {
		return false
	}
	host := t.Args[len(t.Args)-1]
	if !strings.HasSuffix(host, ".repose") {
		return false
	}
	sd, err := sshDir()
	if err != nil {
		return false
	}
	cfgPath := filepath.Clean(filepath.Join(sd, "config"))
	usedReposeConfig := false
	for i := 0; i < len(t.Args)-1; i++ {
		arg := t.Args[i]
		switch arg {
		case "-i":
			return false
		case "-F":
			if i+1 < len(t.Args) {
				if filepath.Clean(t.Args[i+1]) != cfgPath {
					return false
				}
				usedReposeConfig = true
			}
			i++
		case "-o":
			if i+1 < len(t.Args) {
				low := strings.ToLower(t.Args[i+1])
				if strings.HasPrefix(low, "identityfile=") || strings.HasPrefix(low, "certificatefile=") {
					return false
				}
			}
			i++
		}
	}
	hostsBytes, err := os.ReadFile(filepath.Join(sd, sshHostsName))
	if err != nil {
		// `repose logout --purge` deletes ~/.ssh/repose entirely; if the
		// target explicitly passed `-F ~/.ssh/repose/config`, auth files are gone.
		return usedReposeConfig && os.IsNotExist(err)
	}
	slug := strings.TrimSuffix(host, ".repose")
	if _, ok := hostBlockHandle(string(hostsBytes), slug); !ok {
		return false
	}
	certPath := filepath.Join(sd, reposeKeyName+"-cert.pub")
	cert := parseCertFile(certPath)
	if cert == nil {
		return true
	}
	if cert.ValidBefore != uint64(ssh.CertTimeInfinity) && now.Unix() >= int64(cert.ValidBefore) {
		return true
	}
	return false
}

// backgroundSSHStopErr checks whether a background SSH loop failure (forwarder,
// reverse forward, open-urls, MCP forward) must stop immediately instead of
// retrying. On a pre-handshake close (refuseEarly), it runs one LogLevel=DEBUG1
// probe to detect gateway bans (DECISIONS I-2775).
func backgroundSSHStopErr(ctx context.Context, t sshTarget, err error) (stopErr error, shouldStop bool) {
	if err == nil {
		return nil, false
	}
	if errors.Is(err, ErrSSHAuthMissing) || errors.Is(err, ErrGatewayRateLimited) || errors.Is(err, ErrSSHRefusedPermanent) || errors.Is(err, errHostOffline) {
		return err, true
	}
	var se *sshError
	if !errors.As(err, &se) {
		return nil, false
	}
	var ee *exec.ExitError
	if se.ExitCode == -1 && !errors.As(se.Err, &ee) {
		return err, true
	}
	if _, ok := laptopSSHFault(se); ok {
		return err, true
	}
	if isEarlySSHClose(se) && len(t.Args) > 0 {
		pctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		perr := runSSHOKWithDebug(pctx, t, "true")
		cancel()
		if perr == nil {
			// Transient blip recovered during probe; keep loop running.
			return nil, false
		}
		var pse *sshError
		if errors.As(perr, &pse) {
			se = pse
		}
	}
	kind, detail := classifySSHRefusal(se)
	switch kind {
	case refusalRateLimited:
		return rateLimitedError(detail), true
	case refusalCert:
		return exitCausef(ExitGeneric, ErrSSHAuthMissing, "%s", detail), true
	case refusalOffline:
		return errHostOffline, true
	case refusalFinal:
		return permanentRefusalError(detail), true
	default:
		return nil, false
	}
}
