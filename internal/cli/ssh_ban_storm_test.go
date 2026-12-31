//go:build !desktopd

package cli

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	fakeapi "github.com/heracraft/repose/internal/fakes/api"
	"github.com/heracraft/repose/internal/gateway"
)

// fakeSSHCounting puts an ssh script on PATH that logs invocations and returns
// a counter of remote SSH dials (excluding local ControlMaster `-O` commands).
func fakeSSHCounting(t *testing.T, stderrLine string, exitCode int) (countFn func() int, argsFile string) {
	t.Helper()
	dir := t.TempDir()
	logPath := filepath.Join(dir, "ssh.log")
	script := fmt.Sprintf("#!/bin/sh\nprintf '%%s\\n' \"$*\" >> %s\nprintf '%%s\\n' %s >&2\nexit %d\n",
		shQuote(logPath), shQuote(stderrLine), exitCode)
	if err := os.WriteFile(filepath.Join(dir, "ssh"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	return func() int {
		b, err := os.ReadFile(logPath)
		if err != nil {
			return 0
		}
		n := 0
		for _, line := range strings.Split(strings.TrimSpace(string(b)), "\n") {
			if line == "" {
				continue
			}
			// Local ControlMaster `-O check` / `-O exit` / `-O cancel` never dial the gateway.
			if strings.HasPrefix(line, "-O ") || strings.Contains(line, " -O ") {
				continue
			}
			n++
		}
		return n
	}, logPath
}

// startEarlyRefusalTCP starts a local TCP server that mimics gateway.refuseEarly
// by writing banner (when non-empty) before any SSH-2.0 version line and closing
// the socket immediately.
func startEarlyRefusalTCP(t *testing.T, handler func(attempt int, c net.Conn)) (port int, attempts *atomic.Int32) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	var n atomic.Int32
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			k := int(n.Add(1))
			go func(conn net.Conn, attempt int) {
				defer func() { _ = conn.Close() }()
				handler(attempt, conn)
			}(c, k)
		}
	}()
	return ln.Addr().(*net.TCPAddr).Port, &n
}

// TestWaitForSSHDetectsEarlyRateLimitBannerWithRealOpenSSH reproduces the
// production Smurf-1 incident (I-2775): gateway.refuseEarly writes a pre-banner
// line and closes TCP before SSH-2.0; OpenSSH hides that line unless probed
// with LogLevel=DEBUG1. waitForSSH must fail fast with IsGatewayRateLimited(err)
// and clean text (no debug1: noise), without waiting 60s or hammering the gateway.
func TestWaitForSSHDetectsEarlyRateLimitBannerWithRealOpenSSH(t *testing.T) {
	if _, err := exec.LookPath("ssh"); err != nil {
		t.Skip("ssh not on PATH")
	}
	port, attempts := startEarlyRefusalTCP(t, func(_ int, c net.Conn) {
		_, _ = fmt.Fprintf(c, "repose gateway: %s\r\n", gateway.MsgRateLimited)
	})
	target := sshTarget{Args: []string{
		"-F", "/dev/null",
		"-o", "StrictHostKeyChecking=no",
		"-o", "UserKnownHostsFile=/dev/null",
		"-o", "BatchMode=yes",
		"-o", "ControlMaster=no",
		"-o", "ControlPath=none",
		"-p", strconv.Itoa(port),
		"smurf.repose@127.0.0.1",
	}}

	t0 := time.Now()
	err := waitForSSH(context.Background(), target, 20*time.Second, nil, nil)
	took := time.Since(t0)

	if err == nil {
		t.Fatal("waitForSSH succeeded against refuseEarly server")
	}
	if !IsGatewayRateLimited(err) {
		t.Fatalf("IsGatewayRateLimited(err) = false; err = %v", err)
	}
	if took > 4*time.Second {
		t.Fatalf("waitForSSH waited %s on early rate limit, want < 4s", took)
	}
	if got := attempts.Load(); got > 2 {
		t.Fatalf("gateway saw %d TCP attempts, want <= 2 (initial + 1 DEBUG1 probe)", got)
	}
	msg := err.Error()
	if !strings.Contains(strings.ToLower(msg), "too many authentication attempts") {
		t.Errorf("error %q does not explain rate limit", msg)
	}
	if strings.Contains(msg, "debug1:") {
		t.Errorf("OpenSSH debug noise leaked into user error: %q", msg)
	}
}

// TestWaitForSSHTransientEarlyCloseStillRetries proves the LogLevel=DEBUG1 probe
// does not false-positive fail on a transient pre-handshake drop or gateway busy.
func TestWaitForSSHTransientEarlyCloseStillRetries(t *testing.T) {
	if _, err := exec.LookPath("ssh"); err != nil {
		t.Skip("ssh not on PATH")
	}
	prevInterval := sshRetryInterval
	prevMax := sshRetryMaxInterval
	sshRetryInterval = 25 * time.Millisecond
	sshRetryMaxInterval = 50 * time.Millisecond
	t.Cleanup(func() {
		sshRetryInterval = prevInterval
		sshRetryMaxInterval = prevMax
	})

	port, attempts := startEarlyRefusalTCP(t, func(attempt int, c net.Conn) {
		if attempt == 1 {
			// Abrupt drop with no banner.
			return
		}
		_, _ = fmt.Fprintf(c, "repose gateway: %s\r\n", gateway.MsgBusy)
	})
	target := sshTarget{Args: []string{
		"-F", "/dev/null",
		"-o", "StrictHostKeyChecking=no",
		"-o", "UserKnownHostsFile=/dev/null",
		"-o", "BatchMode=yes",
		"-o", "ControlMaster=no",
		"-o", "ControlPath=none",
		"-p", strconv.Itoa(port),
		"smurf.repose@127.0.0.1",
	}}

	err := waitForSSH(context.Background(), target, 350*time.Millisecond, nil, nil)
	if err == nil {
		t.Fatal("waitForSSH succeeded against busy server")
	}
	if IsGatewayRateLimited(err) {
		t.Fatalf("gateway busy was misclassified as rate limited: %v", err)
	}
	if IsPermanentSSHRefusal(err) {
		t.Fatalf("gateway busy was misclassified as permanent refusal: %v", err)
	}
	if attempts.Load() < 3 {
		t.Fatalf("attempts = %d, want >= 3 (transient busy should keep retrying until deadline)", attempts.Load())
	}
	if strings.Contains(err.Error(), "debug1:") {
		t.Errorf("debug1 leaked into deadline error: %q", err.Error())
	}
}

// TestWaitForSSHFailsFastOnPermanentGatewayRefusals verifies every non-transient
// gateway refusal ends waitForSSH immediately instead of burning the 60s timeout.
func TestWaitForSSHFailsFastOnPermanentGatewayRefusals(t *testing.T) {
	cases := []struct {
		name         string
		banner       string
		wantRateLim  bool
		wantPerm     bool
		wantContains string
	}{
		{"rate_limited", gateway.MsgRateLimited, true, true, "too many authentication attempts"},
		{"user_busy", gateway.MsgUserBusy, false, true, "too many open connections"},
		{"stopped", fmt.Sprintf(gateway.MsgStoppedFmt, "demo", "demo"), false, true, "demo is stopped"},
		{"destroying", fmt.Sprintf(gateway.MsgDestroyingFmt, "demo", "demo"), false, true, "being destroyed"},
		{"error_state", fmt.Sprintf(gateway.MsgErrorFmt, "demo", "demo"), false, true, "demo is in error"},
		{"not_found", fmt.Sprintf(gateway.MsgNotFoundFmt, "demo.me"), false, true, "no such project"},
		{"foreign_host", fmt.Sprintf(gateway.MsgForeignHostFmt, "demo"), false, true, "does not own"},
		{"no_address", fmt.Sprintf(gateway.MsgNoAddressFmt, "demo", "demo", "demo"), false, true, "no address for it"},
		{"bad_login", gateway.BadLoginMessage, false, true, "login name must be"},
		{"plan_limit", "demo2 is using it. Stop it, or upgrade your plan", false, true, "stop it, or upgrade"},
		{"purged_config", "Can't open user config file /tmp/missing/config: No such file or directory", false, false, "repose login"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			calls, _ := fakeSSHCounting(t, tc.banner, 255)
			t0 := time.Now()
			err := waitForSSH(context.Background(), sshTarget{Args: []string{"demo.repose"}}, 20*time.Second, nil, nil)
			if took := time.Since(t0); took > 3*time.Second {
				t.Fatalf("waited %s for %s refusal, want < 3s", took, tc.name)
			}
			if err == nil {
				t.Fatal("expected error, got nil")
			}
			if got := calls(); got != 1 {
				t.Errorf("ssh called %d times, want 1", got)
			}
			if IsGatewayRateLimited(err) != tc.wantRateLim {
				t.Errorf("IsGatewayRateLimited = %v, want %v (err=%v)", IsGatewayRateLimited(err), tc.wantRateLim, err)
			}
			if tc.wantPerm && !IsPermanentSSHRefusal(err) {
				t.Errorf("IsPermanentSSHRefusal = false, want true (err=%v)", err)
			}
			if !strings.Contains(strings.ToLower(err.Error()), tc.wantContains) {
				t.Errorf("err = %q, want substring %q", err.Error(), tc.wantContains)
			}
		})
	}
}

func writeSignedTestCert(t *testing.T, certPath string, validBefore time.Time) {
	t.Helper()
	pub, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	_, caPriv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	sshPub, err := ssh.NewPublicKey(pub)
	if err != nil {
		t.Fatal(err)
	}
	caSigner, err := ssh.NewSignerFromKey(caPriv)
	if err != nil {
		t.Fatal(err)
	}
	cert := &ssh.Certificate{
		Key:             sshPub,
		CertType:        ssh.UserCert,
		KeyId:           "user-1:me",
		ValidPrincipals: []string{"proj-1"},
		ValidAfter:      uint64(time.Now().Add(-time.Hour).Unix()),
		ValidBefore:     uint64(validBefore.Unix()),
	}
	if err := cert.SignCert(rand.Reader, caSigner); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(certPath, ssh.MarshalAuthorizedKey(cert), 0o600); err != nil {
		t.Fatal(err)
	}
}

// TestReposeCertMissingGuardsMissingExpiredAndPurged verifies background loops
// detect missing, expired, or purged local certs before dialing SSH, while
// ignoring custom -i / -F test targets.
func TestReposeCertMissingGuardsMissingExpiredAndPurged(t *testing.T) {
	withHome(t)
	sd, err := sshDir()
	if err != nil {
		t.Fatal(err)
	}
	hostsPath := filepath.Join(sd, sshHostsName)
	cfgPath := filepath.Join(sd, "config")
	certPath := filepath.Join(sd, reposeKeyName+"-cert.pub")
	if err := os.WriteFile(cfgPath, []byte("Include hosts\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(hostsPath, []byte("Host demo.repose\n  User demo.me\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	target := sshTarget{Args: []string{"-F", cfgPath, "demo.repose"}}
	now := time.Now()

	// Missing cert (after `repose logout`).
	if !reposeCertMissing(target, now) {
		t.Fatal("missing cert not detected")
	}

	// Custom identity / custom config / non-.repose host are never blocked.
	if reposeCertMissing(sshTarget{Args: []string{"-i", "/tmp/k", "demo.repose"}}, now) {
		t.Fatal("explicit -i override should not be blocked")
	}
	if reposeCertMissing(sshTarget{Args: []string{"-F", "/tmp/other-cfg", "demo.repose"}}, now) {
		t.Fatal("custom -F config should not be blocked")
	}
	if reposeCertMissing(sshTarget{Args: []string{"127.0.0.1"}}, now) {
		t.Fatal("non-.repose host should not be blocked")
	}

	// Valid cert -> ready.
	writeSignedTestCert(t, certPath, now.Add(time.Hour))
	if reposeCertMissing(target, now) {
		t.Fatal("valid cert flagged as missing")
	}

	// Expired cert -> missing.
	writeSignedTestCert(t, certPath, now.Add(-time.Minute))
	if !reposeCertMissing(target, now) {
		t.Fatal("expired cert not detected")
	}

	// `repose logout --purge` deletes hosts and cert -> detected via -F cfgPath.
	_ = os.Remove(hostsPath)
	_ = os.Remove(certPath)
	if !reposeCertMissing(target, now) {
		t.Fatal("purged ~/.ssh/repose not detected")
	}
}

// TestDesktopForwarderStopsOnAuthAndRateLimitWithoutCleanupStorm reproduces the
// DesktopForwarder 1-second polling storm after logout or IP ban (I-2775).
func TestDesktopForwarderStopsOnAuthAndRateLimitWithoutCleanupStorm(t *testing.T) {
	prevPoll := forwardPoll
	prevMax := forwardBackoffMax
	forwardPoll = 20 * time.Millisecond
	forwardBackoffMax = 100 * time.Millisecond
	t.Cleanup(func() {
		forwardPoll = prevPoll
		forwardBackoffMax = prevMax
	})

	cases := []struct {
		name        string
		banner      string
		wantAuth    bool
		wantRateLim bool
	}{
		{"no_cert", gateway.MsgCertRequired, true, false},
		{"revoked", gateway.MsgRevoked, true, false},
		{"rate_limited", gateway.MsgRateLimited, false, true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			calls, _ := fakeSSHCounting(t, tc.banner, 255)
			df := NewDesktopForwarder(SSHTarget{raw: sshTarget{Args: []string{"demo.repose"}}}, "demo", nil)
			fatalCh := make(chan error, 1)
			df.SetOnFatal(func(err error) { fatalCh <- err })
			df.Start(context.Background())
			defer df.Stop()

			select {
			case err := <-fatalCh:
				if tc.wantAuth && !IsSSHAuthError(err) {
					t.Errorf("IsSSHAuthError = false, err = %v", err)
				}
				if tc.wantRateLim && !IsGatewayRateLimited(err) {
					t.Errorf("IsGatewayRateLimited = false, err = %v", err)
				}
			case <-time.After(3 * time.Second):
				t.Fatal("DesktopForwarder did not stop on fatal SSH refusal")
			}
			// Wait a few poll intervals to confirm it does not keep dialing or
			// invoke publish(cleanup) over broken SSH.
			time.Sleep(100 * time.Millisecond)
			if got := calls(); got != 1 {
				t.Errorf("ssh invoked %d times, want 1 (zero retries and zero cleanup publish)", got)
			}
		})
	}

	t.Run("missing_local_cert_zero_dials", func(t *testing.T) {
		withHome(t)
		sd, err := sshDir()
		if err != nil {
			t.Fatal(err)
		}
		cfgPath := filepath.Join(sd, "config")
		if err := os.WriteFile(cfgPath, []byte("Include hosts\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(sd, sshHostsName), []byte("Host demo.repose\n  User demo.me\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		// No cert file on disk -> simulates post-logout.
		calls, _ := fakeSSHCounting(t, "should not run", 255)
		df := NewDesktopForwarder(SSHTarget{raw: sshTarget{Args: []string{"-F", cfgPath, "demo.repose"}}}, "demo", nil)
		fatalCh := make(chan error, 1)
		df.SetOnFatal(func(err error) { fatalCh <- err })
		df.Start(context.Background())
		defer df.Stop()

		select {
		case err := <-fatalCh:
			if !IsSSHAuthError(err) {
				t.Errorf("IsSSHAuthError = false, err = %v", err)
			}
		case <-time.After(3 * time.Second):
			t.Fatal("DesktopForwarder did not stop when local cert is missing")
		}
		if got := calls(); got != 0 {
			t.Errorf("ssh invoked %d times when local cert missing, want 0", got)
		}
	})

	t.Run("transient_error_backs_off", func(t *testing.T) {
		forwardPoll = 40 * time.Millisecond
		forwardBackoffMax = 400 * time.Millisecond
		calls, _ := fakeSSHCounting(t, "ssh: connect to host ssh.repose.run port 22: Connection refused", 255)
		df := NewDesktopForwarder(SSHTarget{raw: sshTarget{Args: []string{"demo.repose"}}}, "demo", nil)
		df.Start(context.Background())
		time.Sleep(350 * time.Millisecond)
		df.Stop()
		// Without backoff at 40ms poll, 350ms would be ~8-9 calls (+1 cleanup).
		// With exponential backoff (40ms, 80ms, 160ms, 320ms), it makes <= 4 calls.
		if got := calls(); got > 5 {
			t.Errorf("transient backoff made %d ssh calls in 350ms, want <= 5", got)
		}
	})
}

// TestRunForwardsStopsOnFatalSSHRefusal ensures CLI attach forwarding stops on
// cert/ban refusals and skips cleanup publish over broken SSH.
func TestRunForwardsStopsOnFatalSSHRefusal(t *testing.T) {
	prevPoll := forwardPoll
	forwardPoll = 20 * time.Millisecond
	t.Cleanup(func() { forwardPoll = prevPoll })

	calls, _ := fakeSSHCounting(t, gateway.MsgRateLimited, 255)
	f := newForwarder(sshTarget{Args: []string{"demo.repose"}}, "demo", nil)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	done := make(chan struct{})
	go func() {
		defer close(done)
		runForwards(ctx, f, func() bool { return true })
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("runForwards did not exit on gateway rate limit")
	}
	if got := calls(); got != 1 {
		t.Errorf("ssh called %d times, want 1", got)
	}
}

// TestReattachStopsOnLogoutBanAndPermanentRefusals verifies reattacher.again
// stops immediately on logout, rate-limit, permanent refusals, and refuseEarly,
// while still retrying transient API failures during cert renewal.
func TestReattachStopsOnLogoutBanAndPermanentRefusals(t *testing.T) {
	t.Run("logout_during_cert_renewal", func(t *testing.T) {
		p := &fakeProbe{errs: []error{
			dropped(gateway.MsgRevoked),
			dropped(gateway.MsgRevoked),
		}}
		renewCalls := 0
		r := testReattacher(p, func(context.Context) error {
			renewCalls++
			return &notLoggedInError{cause: errors.New("not logged in")}
		})
		out := &syncBuffer{}
		if r.again(context.Background(), out, nil, time.Hour, false) {
			t.Fatal("reattached after logout")
		}
		if renewCalls != 1 || p.calls != 1 {
			t.Errorf("renewCalls=%d probes=%d, want 1 and 1", renewCalls, p.calls)
		}
		if !strings.Contains(out.String(), "not logged in") {
			t.Errorf("said %q, want logout explanation", out.String())
		}
	})

	t.Run("cert_refusal_without_renew", func(t *testing.T) {
		p := &fakeProbe{errs: []error{dropped(gateway.MsgCertRequired)}}
		out := &syncBuffer{}
		if testReattacher(p, nil).again(context.Background(), out, nil, time.Hour, false) {
			t.Fatal("reattached without cert")
		}
		if p.calls != 1 {
			t.Errorf("probes = %d, want 1", p.calls)
		}
	})

	for _, tc := range []struct {
		name   string
		banner string
	}{
		{"rate_limited", gateway.MsgRateLimited},
		{"user_busy", gateway.MsgUserBusy},
		{"foreign_host", fmt.Sprintf(gateway.MsgForeignHostFmt, "todo-app")},
		{"no_address", fmt.Sprintf(gateway.MsgNoAddressFmt, "todo-app", "todo-app", "todo-app")},
		{"resting", "todo-app is frozen and wakes once you unlock mac-1; its memory is kept"},
		{"offline", fmt.Sprintf(gateway.MsgUnreachableHostFmt, "todo-app")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := &fakeProbe{errs: []error{dropped(tc.banner), dropped(tc.banner)}}
			out := &syncBuffer{}
			if testReattacher(p, nil).again(context.Background(), out, nil, time.Hour, false) {
				t.Fatalf("reattached on %s", tc.name)
			}
			if p.calls != 1 {
				t.Errorf("probes = %d, want 1", p.calls)
			}
		})
	}

	t.Run("early_refuse_real_openssh", func(t *testing.T) {
		if _, err := exec.LookPath("ssh"); err != nil {
			t.Skip("ssh not on PATH")
		}
		port, attempts := startEarlyRefusalTCP(t, func(_ int, c net.Conn) {
			_, _ = fmt.Fprintf(c, "repose gateway: %s\r\n", gateway.MsgRateLimited)
		})
		target := sshTarget{Args: []string{
			"-F", "/dev/null",
			"-o", "StrictHostKeyChecking=no",
			"-o", "UserKnownHostsFile=/dev/null",
			"-o", "BatchMode=yes",
			"-o", "ControlMaster=no",
			"-o", "ControlPath=none",
			"-p", strconv.Itoa(port),
			"todo-app.me@127.0.0.1",
		}}
		r := &reattacher{
			slug:     "todo-app",
			target:   target,
			probe:    func(ctx context.Context) error { return runSSHOK(ctx, target, "true") },
			wait:     10 * time.Second,
			interval: 20 * time.Millisecond,
		}
		out := &syncBuffer{}
		t0 := time.Now()
		if r.again(context.Background(), out, nil, time.Hour, false) {
			t.Fatal("reattached while rate-limited")
		}
		if took := time.Since(t0); took > 4*time.Second {
			t.Fatalf("reattach waited %s on early rate limit", took)
		}
		if got := attempts.Load(); got > 2 {
			t.Errorf("gateway saw %d attempts, want <= 2", got)
		}
		if !strings.Contains(strings.ToLower(out.String()), "too many authentication attempts") {
			t.Errorf("output %q missing rate limit reason", out.String())
		}
	})
}

// TestSiblingBackgroundLoopsStopOnFatalSSHRefusal covers runReverse,
// DesktopReverseManager, runOpenURLs, forwardTunnel, and tmuxMessage.
func TestSiblingBackgroundLoopsStopOnFatalSSHRefusal(t *testing.T) {
	t.Run("runReverse", func(t *testing.T) {
		prevRec := reverseReconnect
		prevRet := reverseRetry
		reverseReconnect = 20 * time.Millisecond
		reverseRetry = 100 * time.Millisecond
		t.Cleanup(func() {
			reverseReconnect = prevRec
			reverseRetry = prevRet
		})
		calls, _ := fakeSSHCounting(t, gateway.MsgRateLimited, 255)
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		done := make(chan struct{})
		go func() {
			defer close(done)
			runSessionReverse(ctx, sshTarget{Args: []string{"demo.repose"}}, []reverseForward{{Machine: 11434, Laptop: 11434}}, nil, nil, func() bool { return true })
		}()
		select {
		case <-done:
		case <-time.After(2 * time.Second):
			t.Fatal("runReverse did not stop on rate limit")
		}
		if got := calls(); got != 1 {
			t.Errorf("ssh called %d times, want 1", got)
		}
	})

	t.Run("DesktopReverseManager", func(t *testing.T) {
		prevRec := reverseReconnect
		prevRet := reverseRetry
		reverseReconnect = 20 * time.Millisecond
		reverseRetry = 100 * time.Millisecond
		t.Cleanup(func() {
			reverseReconnect = prevRec
			reverseRetry = prevRet
		})
		calls, _ := fakeSSHCounting(t, gateway.MsgRevoked, 255)
		var mu sync.Mutex
		failedCh := make(chan struct{}, 1)
		rm := NewDesktopReverseManager(SSHTarget{raw: sshTarget{Args: []string{"demo.repose"}}}, nil, func(entries []DesktopReverseHeld) {
			mu.Lock()
			defer mu.Unlock()
			for _, e := range entries {
				if e.Status == "failed" {
					select {
					case failedCh <- struct{}{}:
					default:
					}
				}
			}
		})
		defer rm.Close()
		if _, _, err := rm.Add(context.Background(), 11434, 11434); err != nil {
			t.Fatalf("Add: %v", err)
		}
		select {
		case <-failedCh:
		case <-time.After(3 * time.Second):
			t.Fatal("DesktopReverseManager did not mark entry failed on revoked cert")
		}
		time.Sleep(100 * time.Millisecond)
		if got := calls(); got > 2 {
			t.Errorf("ssh called %d times, want <= 2 (busy probe + single failed hold, zero retries)", got)
		}
	})

	t.Run("runOpenURLs", func(t *testing.T) {
		prevPoll := forwardPoll
		forwardPoll = 20 * time.Millisecond
		t.Cleanup(func() { forwardPoll = prevPoll })
		calls, _ := fakeSSHCounting(t, gateway.MsgRevoked, 255)
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		done := make(chan struct{})
		go func() {
			defer close(done)
			runOpenURLs(ctx, sshTarget{Args: []string{"demo.repose"}}, func(string) error { return nil }, nil, func() bool { return true })
		}()
		select {
		case <-done:
		case <-time.After(2 * time.Second):
			t.Fatal("runOpenURLs did not stop on revoked cert")
		}
		if got := calls(); got != 1 {
			t.Errorf("ssh called %d times, want 1", got)
		}
	})

	t.Run("browserForwardTunnel", func(t *testing.T) {
		calls, _ := fakeSSHCounting(t, gateway.MsgRateLimited, 255)
		ft := &forwardTunnel{
			target:    sshTarget{Args: []string{"demo.repose"}},
			guestPort: 5900,
		}
		ft.mu.Lock()
		err := ft.startLocked(context.Background())
		ft.mu.Unlock()
		if err == nil {
			t.Fatal("expected error from forwardTunnel.startLocked")
		}
		if !IsGatewayRateLimited(err) {
			t.Errorf("IsGatewayRateLimited = false, err = %v", err)
		}
		if got := calls(); got != 1 {
			t.Errorf("ssh called %d times, want 1 (must not retry 3x on rate limit)", got)
		}
	})

	t.Run("tmuxMessage", func(t *testing.T) {
		calls, _ := fakeSSHCounting(t, gateway.MsgRevoked, 255)
		t0 := time.Now()
		tmuxMessage(context.Background(), sshTarget{Args: []string{"demo.repose"}}, "demo", "hi", func() bool { return true })
		if took := time.Since(t0); took > 2*time.Second {
			t.Fatalf("tmuxMessage waited %s on revoked cert, want < 2s", took)
		}
		if got := calls(); got != 1 {
			t.Errorf("tmuxMessage called ssh %d times, want 1", got)
		}
	})
}

// TestRunLogoutExitsActiveControlMastersBeforeRemovingCert verifies logout
// sends `ssh -O exit` to active ControlMasters before removing the cert file
// so multiplexed connections close cleanly instead of hanging until revocation.
func TestRunLogoutExitsActiveControlMastersBeforeRemovingCert(t *testing.T) {
	withHome(t)
	oidc := newFakeOIDC()
	defer oidc.Close()
	fake := fakeapi.New(fakeapi.Options{})
	defer fake.Close()

	sd, err := sshDir()
	if err != nil {
		t.Fatal(err)
	}
	cfgPath := filepath.Join(sd, "config")
	hostsPath := filepath.Join(sd, sshHostsName)
	certPath := filepath.Join(sd, reposeKeyName+"-cert.pub")
	if err := os.WriteFile(cfgPath, []byte("Include hosts\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(hostsPath, []byte("Host alpha.repose\n  User alpha.me\nHost beta.repose\n  User beta.me\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sd, "cm-fake-socket"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	writeSignedTestCert(t, certPath, time.Now().Add(time.Hour))

	// Script verifies the cert still exists when `ssh -O exit` runs and logs args.
	binDir := t.TempDir()
	logPath := filepath.Join(binDir, "mux.log")
	script := fmt.Sprintf("#!/bin/sh\ncert_present=0\nif [ -f %s ]; then cert_present=1; fi\nprintf 'cert=%%s %%s\\n' \"$cert_present\" \"$*\" >> %s\nexit 0\n",
		shQuote(certPath), shQuote(logPath))
	if err := os.WriteFile(filepath.Join(binDir, "ssh"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))

	dir := t.TempDir()
	cfg := defaultConfig()
	cfg.APIURL = fake.URL() + "/v1"
	cfg.LogtoIssuer = oidc.Issuer()

	if err := runLogin(context.Background(), dir, cfg, http.DefaultClient, loginOptions{NoBrowser: true, GOOS: "linux", Stdout: devNull(t)}); err != nil {
		t.Fatalf("runLogin: %v", err)
	}
	if err := runLogout(context.Background(), dir, cfg, http.DefaultClient, logoutOptions{}, io.Discard); err != nil {
		t.Fatalf("runLogout: %v", err)
	}

	if _, err := os.Stat(certPath); !os.IsNotExist(err) {
		t.Fatalf("cert still exists after logout: err=%v", err)
	}
	raw, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatalf("expected ssh -O exit calls, got read err: %v", err)
	}
	got := string(raw)
	if !strings.Contains(got, "cert=1 -F "+cfgPath+" -O exit alpha.repose") {
		t.Errorf("missing alpha.repose exit before cert removal; log:\n%s", got)
	}
	if !strings.Contains(got, "cert=1 -F "+cfgPath+" -O exit beta.repose") {
		t.Errorf("missing beta.repose exit before cert removal; log:\n%s", got)
	}
}
