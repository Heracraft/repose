package cli

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// ---------- Environment, Config & Auth Facade ----------

// LoadDesktopEnv loads the CLI config, credentials, and HTTP client without
// writing to stdout/stderr or drawing spinners.
func LoadDesktopEnv(apiURLOverride string) (*Env, string, error) {
	markSSHPrepared()
	e, err := newEnv(apiURLOverride, true, false)
	if err != nil {
		return nil, "none", err
	}
	e.Out = io.Discard
	e.ErrOut = io.Discard
	e.TTY = false
	tr := &http.Transport{
		Proxy:                 http.ProxyFromEnvironment,
		DialContext:           (&net.Dialer{Timeout: 5 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
		TLSHandshakeTimeout:   5 * time.Second,
		ResponseHeaderTimeout: 25 * time.Second,
		IdleConnTimeout:       90 * time.Second,
		MaxIdleConns:          32,
		MaxIdleConnsPerHost:   16,
		ForceAttemptHTTP2:     true,
	}
	// Configure e.httpClient in place so both e.Client.HTTP and any
	// oidcTokenSource initialized by newEnv share the bounded keep-alive transport.
	e.httpClient.Transport = tr
	e.httpClient.Timeout = 25 * time.Second
	e.Client.HTTP = e.httpClient
	e.Client.Warn = nil
	return e, AuthSourceOf(e), nil
}

func cloneEnvWithTokens(e *Env, tokens TokenSource) *Env {
	if e == nil {
		return nil
	}
	cp := *e
	if e.Client != nil {
		clientCopy := *e.Client
		clientCopy.Tokens = tokens
		cp.Client = &clientCopy
	}
	return &cp
}

// AuthSourceOf reports where e's credentials came from: "env_token", "oidc", or "none".
func AuthSourceOf(e *Env) string {
	if e == nil || e.Client == nil || e.Client.Tokens == nil {
		return "none"
	}
	switch e.Client.Tokens.(type) {
	case apiTokenSource:
		return "env_token"
	case *oidcTokenSource:
		return "oidc"
	case notLoggedInSource:
		return "none"
	default:
		return "oidc"
	}
}

// ReloadDesktopAuth re-reads credentials from Keychain / credentials.json and
// returns an updated *Env (without mutating e in place) plus its auth source so
// concurrent requests using the previous *Env never data-race.
func ReloadDesktopAuth(e *Env) (*Env, string) {
	if e == nil || e.Client == nil {
		return e, "none"
	}
	if _, ok := e.Client.Tokens.(apiTokenSource); ok {
		return e, "env_token"
	}
	if creds, ok, err := loadCredentials(e.Dir); err == nil && ok && (creds.RefreshToken != "" || creds.AccessToken != "") {
		next := cloneEnvWithTokens(e, newOIDCTokenSource(e.Dir, e.httpClient, creds))
		return next, "oidc"
	}
	if _, alreadyNone := e.Client.Tokens.(notLoggedInSource); alreadyNone {
		return e, "none"
	}
	return cloneEnvWithTokens(e, notLoggedInSource{}), "none"
}

// KeepTokenFresh runs background OIDC refresh when e uses OIDC credentials.
func KeepTokenFresh(ctx context.Context, e *Env) {
	if e == nil || e.Client == nil {
		return
	}
	if src, ok := e.Client.Tokens.(*oidcTokenSource); ok {
		src.KeepFresh(ctx)
	}
}

// ClientAccessToken fetches a valid bearer token from the client's TokenSource.
func ClientAccessToken(ctx context.Context, c *Client, forceRefresh bool) (string, error) {
	if c == nil || c.Tokens == nil {
		return "", &notLoggedInError{cause: errors.New("not logged in")}
	}
	tok, err := c.Tokens.AccessToken(ctx, forceRefresh)
	if err != nil {
		return "", tokenError(err)
	}
	return tok, nil
}

// LoadDesktopOIDCTokenSource loads an OIDC TokenSource directly from Keychain /
// credentials.json, bypassing ambient REPOSE_TOKEN so OIDC-only endpoints such
// as /v1/me/workspace-state succeed when a user has REPOSE_TOKEN exported.
func LoadDesktopOIDCTokenSource(e *Env) TokenSource {
	if e == nil {
		return nil
	}
	if e.Client != nil {
		if src, ok := e.Client.Tokens.(*oidcTokenSource); ok {
			return src
		}
	}
	if creds, ok, err := loadCredentials(e.Dir); err == nil && ok && (creds.RefreshToken != "" || creds.AccessToken != "") {
		return newOIDCTokenSource(e.Dir, e.httpClient, creds)
	}
	return nil
}

// TokenSourceAccessToken fetches a valid bearer token from an arbitrary TokenSource.
func TokenSourceAccessToken(ctx context.Context, ts TokenSource, forceRefresh bool) (string, error) {
	if ts == nil {
		return "", &notLoggedInError{cause: errors.New("not logged in")}
	}
	tok, err := ts.AccessToken(ctx, forceRefresh)
	if err != nil {
		return "", tokenError(err)
	}
	return tok, nil
}

// DesktopLoginPKCE runs the OIDC PKCE loopback browser login flow, persists
// credentials in Keychain / ~/.config/repose/credentials.json, returns an
// updated *Env with the new token source, the user's Me profile, and the auth URL.
func DesktopLoginPKCE(ctx context.Context, e *Env, openInBrowser bool) (*Env, *Me, string, error) {
	doc, err := discover(ctx, e.httpClient, e.Dir, e.Cfg.LogtoIssuer)
	if err != nil {
		return nil, nil, "", err
	}
	var capturedURL string
	openFn := func(u string) error {
		capturedURL = u
		if !openInBrowser {
			return nil
		}
		return openBrowser(u)
	}
	tr, err := loginPKCE(ctx, e.httpClient, doc, e.Cfg.LogtoClientID, openFn)
	if err != nil {
		return nil, nil, capturedURL, err
	}
	creds := Credentials{
		RefreshToken:  tr.RefreshToken,
		AccessToken:   tr.AccessToken,
		ExpiresAt:     time.Now().Add(time.Duration(tr.ExpiresIn) * time.Second),
		LogtoIssuer:   e.Cfg.LogtoIssuer,
		LogtoClientID: e.Cfg.LogtoClientID,
	}
	if err := saveCredentials(e.Dir, creds); err != nil {
		return nil, nil, capturedURL, err
	}
	forgetAccount(e.Dir)
	nextEnv := cloneEnvWithTokens(e, newOIDCTokenSource(e.Dir, e.httpClient, creds))
	me, err := nextEnv.Client.GetMe(ctx)
	if err != nil {
		return nil, nil, capturedURL, err
	}
	setUpPlainSSH()
	return nextEnv, me, capturedURL, nil
}

// DeviceAuthInfo describes an in-progress RFC 8628 device code login.
type DeviceAuthInfo struct {
	UserCode                string `json:"user_code"`
	VerificationURI         string `json:"verification_uri"`
	VerificationURIComplete string `json:"verification_uri_complete"`
	ExpiresIn               int    `json:"expires_in"`
}

// DeviceLoginResult is sent when a background device-code login finishes.
type DeviceLoginResult struct {
	Env *Env
	Me  *Me
	Err error
}

// DesktopLoginDeviceStart starts an RFC 8628 device authorization flow,
// returning the user code immediately while polling in the background.
func DesktopLoginDeviceStart(ctx context.Context, e *Env, openInBrowser bool) (*DeviceAuthInfo, <-chan DeviceLoginResult, error) {
	doc, err := discover(ctx, e.httpClient, e.Dir, e.Cfg.LogtoIssuer)
	if err != nil {
		return nil, nil, err
	}
	infoCh := make(chan DeviceAuthInfo, 1)
	resCh := make(chan DeviceLoginResult, 1)

	go func() {
		tr, err := loginDeviceCode(ctx, e.httpClient, doc, e.Cfg.LogtoClientID, func(da deviceAuthResponse) {
			info := DeviceAuthInfo{
				UserCode:                da.UserCode,
				VerificationURI:         da.VerificationURI,
				VerificationURIComplete: da.VerificationURIComplete,
				ExpiresIn:               da.ExpiresIn,
			}
			if openInBrowser {
				u := da.VerificationURIComplete
				if u == "" {
					u = da.VerificationURI
				}
				if u != "" {
					_ = openBrowser(u)
				}
			}
			select {
			case infoCh <- info:
			default:
			}
		})
		if err != nil {
			resCh <- DeviceLoginResult{Err: err}
			return
		}
		creds := Credentials{
			RefreshToken:  tr.RefreshToken,
			AccessToken:   tr.AccessToken,
			ExpiresAt:     time.Now().Add(time.Duration(tr.ExpiresIn) * time.Second),
			LogtoIssuer:   e.Cfg.LogtoIssuer,
			LogtoClientID: e.Cfg.LogtoClientID,
		}
		if err := saveCredentials(e.Dir, creds); err != nil {
			resCh <- DeviceLoginResult{Err: err}
			return
		}
		forgetAccount(e.Dir)
		nextEnv := cloneEnvWithTokens(e, newOIDCTokenSource(e.Dir, e.httpClient, creds))
		me, err := nextEnv.Client.GetMe(ctx)
		if err == nil {
			setUpPlainSSH()
		}
		resCh <- DeviceLoginResult{Env: nextEnv, Me: me, Err: err}
	}()

	select {
	case info := <-infoCh:
		return &info, resCh, nil
	case res := <-resCh:
		return nil, nil, res.Err
	case <-ctx.Done():
		return nil, nil, ctx.Err()
	}
}

// DesktopLogout revokes this device's SSH certificate (best effort), deletes
// stored credentials via internal/cli's runLogout, and returns a logged-out *Env.
func DesktopLogout(ctx context.Context, e *Env) (*Env, error) {
	if e == nil {
		return nil, nil
	}
	err := runLogout(ctx, e.Dir, e.Cfg, e.httpClient, logoutOptions{}, io.Discard)
	return cloneEnvWithTokens(e, notLoggedInSource{}), err
}

// ---------- Control-Plane API Facade Helpers ----------

// WaitOp waits until a control-plane operation reaches a terminal state. One
// that ended in `error` comes back with an error saying why, so a stop or a
// start that failed is not taken for one that worked.
func WaitOp(ctx context.Context, c *Client, projectID, opID string) (*Op, error) {
	op, err := waitOp(ctx, c, projectID, opID, io.Discard)
	if err != nil || op.State != "error" {
		return op, err
	}
	msg := op.Error.Message
	if msg == "" {
		msg = "The operation failed."
	}
	return op, exitf(ExitGeneric, "%s", msg)
}

// AnswerSecretQuestionB64 decodes a base64 secret value, submits it directly to
// the control plane, and zeroes the decoded buffer immediately.
func AnswerSecretQuestionB64(ctx context.Context, c *Client, projectID, questionID, valueB64 string) (*Question, error) {
	raw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(valueB64))
	if err != nil {
		return nil, fmt.Errorf("invalid base64 secret value")
	}
	defer func() {
		for i := range raw {
			raw[i] = 0
		}
	}()
	return c.AnswerSecretQuestion(ctx, projectID, questionID, raw)
}

// QuestionsDashboardURL returns the web confirmation URL for first-time grants.
func QuestionsDashboardURL() string {
	return questionsURL
}

// BrowserViewTicket holds the minted cookie and stream path for gateway RFB streaming.
type BrowserViewTicket struct {
	StreamPath string
	ExpiresAt  time.Time
	Cookies    []*http.Cookie
	Resting    bool
}

// MintBrowserView calls POST /v1/projects/{id}/browser/view and returns the
// minted cookie and stream path.
func MintBrowserView(ctx context.Context, c *Client, projectID string) (*BrowserViewTicket, error) {
	tok, err := ClientAccessToken(ctx, c, false)
	if err != nil {
		return nil, err
	}
	u := strings.TrimSuffix(c.BaseURL, "/") + "/projects/" + url.PathEscape(projectID) + "/browser/view"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+tok)
	req.Header.Set("User-Agent", userAgent())
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return nil, &unreachableError{host: req.URL.Host, cause: err}
	}
	cookies := resp.Cookies()
	var body struct {
		StreamPath string    `json:"stream_path"`
		ExpiresAt  time.Time `json:"expires_at"`
		Resting    bool      `json:"resting"`
	}
	apiErr, decodeErr := readResponse(resp, &body)
	if decodeErr != nil {
		return nil, decodeErr
	}
	if apiErr != nil {
		return nil, apiErr
	}
	return &BrowserViewTicket{
		StreamPath: body.StreamPath,
		ExpiresAt:  body.ExpiresAt,
		Cookies:    cookies,
		Resting:    body.Resting,
	}, nil
}

// WorkspaceStreamTicket holds the minted cookies and stream paths for hosted
// workspace SSE and PTY WebSocket streaming.
type WorkspaceStreamTicket struct {
	EventsPath string
	PTYPath    string
	ExpiresAt  time.Time
	Cookies    []*http.Cookie
}

// MintWorkspaceStreamTicket calls POST /v1/projects/{id}/workspace/stream-ticket.
func MintWorkspaceStreamTicket(ctx context.Context, c *Client, projectID string) (*WorkspaceStreamTicket, error) {
	tok, err := ClientAccessToken(ctx, c, false)
	if err != nil {
		return nil, err
	}
	u := strings.TrimSuffix(c.BaseURL, "/") + "/projects/" + url.PathEscape(projectID) + "/workspace/stream-ticket"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+tok)
	req.Header.Set("User-Agent", userAgent())
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return nil, &unreachableError{host: req.URL.Host, cause: err}
	}
	cookies := resp.Cookies()
	var body struct {
		OK         bool      `json:"ok"`
		EventsPath string    `json:"events_path"`
		PTYPath    string    `json:"pty_path"`
		ExpiresAt  time.Time `json:"expires_at"`
	}
	apiErr, decodeErr := readResponse(resp, &body)
	if decodeErr != nil {
		return nil, decodeErr
	}
	if apiErr != nil {
		return nil, apiErr
	}
	return &WorkspaceStreamTicket{
		EventsPath: body.EventsPath,
		PTYPath:    body.PTYPath,
		ExpiresAt:  body.ExpiresAt,
		Cookies:    cookies,
	}, nil
}

// ---------- Error Classification Helpers ----------

// IsAPIError extracts *APIError if present in err's chain.
func IsAPIError(err error) (*APIError, bool) {
	var ae *APIError
	if errors.As(err, &ae) {
		return ae, true
	}
	return nil, false
}

// IsNotLoggedIn reports whether err indicates missing/expired authentication.
func IsNotLoggedIn(err error) bool {
	var nl *notLoggedInError
	var tr *tokenRefusedError
	var ae *APIError
	return errors.As(err, &nl) || errors.As(err, &tr) || (errors.As(err, &ae) && ae.Code == "unauthenticated")
}

// IsUnreachable reports whether err indicates a network/upstream connectivity error.
func IsUnreachable(err error) bool {
	var ur *unreachableError
	var lu *loginUnreachableError
	return errors.As(err, &ur) || errors.As(err, &lu)
}

// IsBridgeHeldError reports whether err is errBridgeHeld.
func IsBridgeHeldError(err error) bool {
	return errors.Is(err, errBridgeHeld)
}

// ---------- SSH Cert & ControlMaster Facade ----------

// SSHTarget is an opaque handle wrapping internal/cli's sshTarget.
type SSHTarget struct {
	raw sshTarget
}

// Valid reports whether the target has SSH args populated.
func (t SSHTarget) Valid() bool { return len(t.raw.Args) > 0 }

// HostSSHTarget returns an SSHTarget addressing `<slug>.repose`.
func HostSSHTarget(slug string) SSHTarget {
	if slug == "" {
		return SSHTarget{}
	}
	return SSHTarget{raw: hostTarget(slug)}
}

// EnsureSSH ensures the user's SSH certificate and ~/.ssh/repose config are
// valid and returns a proved SSHTarget for project.
func EnsureSSH(ctx context.Context, e *Env, project *Project) (SSHTarget, error) {
	if e == nil {
		return SSHTarget{}, errors.New("cli env is nil")
	}
	// Shallow-copy *Env so concurrent EnsureSSH callers (e.g. desktopd's
	// bgSSHGate) never data-race mutating per-call fields (listed, longSSHWait).
	cp := *e
	t, err := connect(ctx, &cp, project)
	if err != nil {
		return SSHTarget{}, err
	}
	return SSHTarget{raw: t}, nil
}

// CloseSSHMaster closes any persisted SSH ControlMaster for slug.
func CloseSSHMaster(ctx context.Context, e *Env, slug string) {
	closeMaster(ctx, e, slug)
}

// SSHMasterPID returns the active ControlMaster PID for target, or 0 if none.
func SSHMasterPID(ctx context.Context, t SSHTarget) int {
	if !t.Valid() {
		return 0
	}
	s := masterPID(ctx, t.raw)
	pid, _ := strconv.Atoi(s)
	return pid
}

// CheckSSHMasterAlive verifies that t's ControlMaster is running and answers
// a bounded `ssh true` probe (default 5s). If `-O check` succeeded but `true`
// failed or timed out, it stops the stale master and returns (0, false).
func CheckSSHMasterAlive(ctx context.Context, t SSHTarget, timeout time.Duration) (int, bool) {
	if !t.Valid() {
		return 0, false
	}
	return checkMasterAlive(ctx, t.raw, timeout)
}

// PrivateSockDir creates and verifies a 0700 per-process socket directory owned
// by the current user with headroom for Unix socket paths within sunPathMax().
func PrivateSockDir(prefix string) (string, error) {
	return privateSockDir(prefix)
}

// SweepStaleSockDirs removes dead `<prefix>-<oldpid>` socket directories left
// behind by processes that have exited (ESRCH).
func SweepStaleSockDirs(prefix string) {
	sweepStaleSockDirs(prefix)
}

func validateLocalUnixSocket(localSock string) error {
	if !strings.HasPrefix(localSock, "/") {
		return fmt.Errorf("local socket path must be absolute: %q", localSock)
	}
	if strings.ContainsAny(localSock, ": \t\r\n") {
		return fmt.Errorf("local socket path must not contain ':' or whitespace: %q", localSock)
	}
	if len(localSock) > sunPathMax() {
		return fmt.Errorf("local socket path length %d exceeds limit %d", len(localSock), sunPathMax())
	}
	return nil
}

// ForwardLocalUnixSocket adds a local Unix domain socket forward over t's
// running ControlMaster (`ssh -O forward -L <localSock>:<remoteSock>`).
func ForwardLocalUnixSocket(ctx context.Context, t SSHTarget, localSock, remoteSock string) error {
	if !t.Valid() {
		return errors.New("ssh target is empty")
	}
	if goos() == "windows" {
		return errors.New("unix socket forwarding is unsupported on Windows")
	}
	if err := validateLocalUnixSocket(localSock); err != nil {
		return err
	}
	if remoteSock == "" || strings.ContainsAny(remoteSock, " \t\r\n") {
		return fmt.Errorf("invalid remote forward target: %q", remoteSock)
	}
	if fi, err := os.Lstat(localSock); err == nil {
		if fi.Mode()&os.ModeSocket == 0 {
			return fmt.Errorf("local socket path exists and is not a socket: %s", localSock)
		}
		if err := os.Remove(localSock); err != nil && !os.IsNotExist(err) {
			return fmt.Errorf("remove stale socket %s: %w", localSock, err)
		}
	}

	fctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	spec := localSock + ":" + remoteSock
	args := append([]string{"-O", "forward", "-L", spec}, t.raw.Args...)
	cmd := exec.CommandContext(fctx, "ssh", args...)
	cmd.WaitDelay = time.Second
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("ssh -O forward unix: %w (%s)", err, strings.TrimSpace(string(out)))
	}
	return nil
}

// CancelLocalUnixSocket cancels a local Unix domain socket forward on t's
// ControlMaster (`ssh -O cancel -L <localSock>:<remoteSock>`) and unlinks localSock.
func CancelLocalUnixSocket(ctx context.Context, t SSHTarget, localSock, remoteSock string) error {
	var cancelErr error
	if t.Valid() && goos() != "windows" && localSock != "" && remoteSock != "" {
		cctx, cancel := context.WithTimeout(ctx, 2*time.Second)
		defer cancel()
		spec := localSock + ":" + remoteSock
		args := append([]string{"-O", "cancel", "-L", spec}, t.raw.Args...)
		cmd := exec.CommandContext(cctx, "ssh", args...)
		cmd.WaitDelay = time.Second
		if out, err := cmd.CombinedOutput(); err != nil {
			cancelErr = fmt.Errorf("ssh -O cancel unix: %w (%s)", err, strings.TrimSpace(string(out)))
		}
	}
	if localSock != "" {
		if fi, err := os.Lstat(localSock); err == nil && fi.Mode()&os.ModeSocket != 0 {
			_ = os.Remove(localSock)
		}
	}
	return cancelErr
}

// RunSSHCommand executes a remote command over target's SSH mux.
func RunSSHCommand(ctx context.Context, t SSHTarget, remoteCmd string) ([]byte, error) {
	return runSSH(ctx, t.raw, remoteCmd, nil)
}

// ---------- Auto-Port-Forwarder Facade ----------

// DesktopForwardEntry describes one active or retrying guest->laptop forward.
type DesktopForwardEntry struct {
	GuestPort int    `json:"guest_port"`
	GuestHost string `json:"guest_host"`
	LocalPort int    `json:"local_port"`
	Remapped  bool   `json:"remapped"`
	Process   string `json:"process"`
	URL       string `json:"url"`
	Status    string `json:"status"` // "active" | "retrying" | "failed"
	Error     string `json:"error"`
}

// ErrSSHMasterGone indicates that an established ControlMaster exited (for
// example, because the machine paused/rested or was idle-released) so
// DesktopForwarder stopped instead of spawning a new SSH connection that would
// wake a resting VM (DECISIONS I-3045).
var ErrSSHMasterGone = errors.New("ssh control master exited")

// DesktopForwarder wraps internal/cli's forwarder with structured callbacks and
// zero tmux display-message side effects.
type DesktopForwarder struct {
	slug     string
	fwd      *forwarder
	onChange func(entries []DesktopForwardEntry, masterPID int)
	onFatal  func(err error)

	mu        sync.Mutex
	cancel    context.CancelFunc
	done      chan struct{}
	running   bool
	entries   []DesktopForwardEntry
	lastPID   int
	quietStop atomic.Bool
}

// NewDesktopForwarder creates a managed auto-forwarder for slug over target.
func NewDesktopForwarder(target SSHTarget, slug string, onChange func([]DesktopForwardEntry, int)) *DesktopForwarder {
	// Pass a no-op say function so no tmux display-message side effects occur.
	f := newForwarder(target.raw, slug, func(string) {})
	return &DesktopForwarder{
		slug:     slug,
		fwd:      f,
		onChange: onChange,
	}
}

// SetOnFatal registers a callback invoked if the forwarder stops because SSH
// failed with a certificate, rate-limit, or permanent gateway refusal
// (DECISIONS I-2775).
func (df *DesktopForwarder) SetOnFatal(fn func(error)) {
	df.mu.Lock()
	df.onFatal = fn
	df.mu.Unlock()
}

// Start begins polling guest listeners and managing forwards until Stop or ctx cancel.
func (df *DesktopForwarder) Start(ctx context.Context) {
	df.mu.Lock()
	if df.running {
		df.mu.Unlock()
		return
	}
	runCtx, cancel := context.WithCancel(ctx)
	df.cancel = cancel
	df.done = make(chan struct{})
	df.running = true
	df.mu.Unlock()

	go df.loop(runCtx)
}

func (df *DesktopForwarder) loop(ctx context.Context) {
	defer close(df.done)
	lastPublish := time.Time{}
	published := false
	backoff := forwardPoll
	sawMaster := false
	var fatalErr error

	for ctx.Err() == nil {
		pidStr := df.fwd.masterPID(ctx)
		if pidStr != "" {
			sawMaster = true
		} else if sawMaster {
			// ControlMaster disappeared (e.g. machine paused or idle-released).
			// Never run sync() without a live master, as OpenSSH would open a
			// new gateway connection and auto-wake a resting machine (I-3045).
			df.quietStop.Store(true)
			fatalErr = ErrSSHMasterGone
			break
		} else if reposeCertMissing(df.fwd.t, time.Now()) {
			fatalErr = ErrSSHAuthMissing
			break
		}
		changed, err := df.fwd.sync(ctx)
		if err != nil {
			if stopErr, stop := backgroundSSHStopErr(ctx, df.fwd.t, err); stop {
				fatalErr = stopErr
				break
			}
			if sleepOrDone(ctx, backoff) != nil {
				break
			}
			backoff = min(backoff*2, forwardBackoffMax)
			continue
		}
		backoff = forwardPoll
		held, dirty := df.fwd.reverseHeldPorts()
		live := len(df.fwd.fwd) > 0 || len(held) > 0
		if changed || dirty || (live && time.Since(lastPublish) > forwardHeartbeat) {
			if df.fwd.publish(ctx) == nil {
				lastPublish = time.Now()
				published = published || live
			}
		}
		snap, pid := df.captureSnapshot()
		if changed || pid != df.lastPID {
			df.mu.Lock()
			df.entries = snap
			df.lastPID = pid
			df.mu.Unlock()
			if df.onChange != nil {
				df.onChange(snap, pid)
			}
		}
		if sleepOrDone(ctx, forwardPoll) != nil {
			break
		}
	}

	if !df.quietStop.Load() {
		cleanup, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		df.fwd.closeAll(cleanup)
		df.fwd.setReverse(nil)
		if published && fatalErr == nil {
			_ = df.fwd.publish(cleanup)
		}
	} else {
		df.fwd.setReverse(nil)
	}
	df.mu.Lock()
	df.entries = nil
	df.running = false
	onFatal := df.onFatal
	df.mu.Unlock()
	if df.onChange != nil {
		df.onChange(nil, 0)
	}
	if fatalErr != nil && ctx.Err() == nil && onFatal != nil {
		onFatal(fatalErr)
	}
}

func (df *DesktopForwarder) captureSnapshot() ([]DesktopForwardEntry, int) {
	ports := df.fwd.guestPorts()
	out := make([]DesktopForwardEntry, 0, len(ports)+len(df.fwd.failed))
	for _, gp := range ports {
		fe := df.fwd.fwd[gp]
		out = append(out, DesktopForwardEntry{
			GuestPort: gp,
			GuestHost: fe.Host,
			LocalPort: fe.Local,
			Remapped:  fe.Local != gp,
			Process:   fe.Process,
			URL:       fmt.Sprintf("http://localhost:%d", fe.Local),
			Status:    "active",
		})
	}
	for gp := range df.fwd.failed {
		if _, ok := df.fwd.fwd[gp]; ok {
			continue
		}
		out = append(out, DesktopForwardEntry{
			GuestPort: gp,
			GuestHost: "127.0.0.1",
			LocalPort: gp,
			Status:    "retrying",
			Error:     "laptop port unavailable",
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].GuestPort < out[j].GuestPort })
	pid, _ := strconv.Atoi(df.fwd.masterID)
	return out, pid
}

// Snapshot returns the current active/retrying forward list and master PID.
func (df *DesktopForwarder) Snapshot() ([]DesktopForwardEntry, int, bool) {
	df.mu.Lock()
	defer df.mu.Unlock()
	cp := append([]DesktopForwardEntry(nil), df.entries...)
	return cp, df.lastPID, df.running
}

// SetReverse updates the forwarder's knowledge of reverse-lent ports so they
// are registered on the guest and never bounced back.
func (df *DesktopForwarder) SetReverse(held []DesktopReverseHeld) {
	if df == nil || df.fwd == nil {
		return
	}
	rh := make([]reverseHeld, 0, len(held))
	for _, h := range held {
		if h.Status == "active" {
			rh = append(rh, reverseHeld{
				reverseForward: reverseForward{Machine: h.MachinePort, Laptop: h.LaptopPort},
				Process:        h.Process,
			})
		}
	}
	df.fwd.setReverse(rh)
}

// Stop cancels all forwards and waits for cleanup to finish.
func (df *DesktopForwarder) Stop() {
	df.mu.Lock()
	cancel := df.cancel
	done := df.done
	df.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	if done != nil {
		<-done
	}
}

// StopQuiet stops the forwarder without issuing SSH cancel/publish commands to
// the guest, preventing resting or idle-released machines from being woken
// during teardown (DECISIONS I-3045).
func (df *DesktopForwarder) StopQuiet() {
	df.quietStop.Store(true)
	df.Stop()
}

// ---------- Reverse Port Lender Facade ----------

// ReverseMaxPorts returns internal/cli's reverseMax (16).
func ReverseMaxPorts() int { return reverseMax }

// IsPlatformPort reports whether port is reserved by the guest platform.
func IsPlatformPort(port int) bool { return forwardPlatformPorts[port] }

// ValidateReversePort enforces internal/cli's exact reverse-port rules
// (ports 1024..65535, forwardPlatformPorts, reverseDeniedLaptopPorts).
// Returns ("", "") if valid, or (errorCode, message).
func ValidateReversePort(machinePort, laptopPort int) (code string, msg string) {
	for _, p := range []int{machinePort, laptopPort} {
		if p < 1024 {
			return "invalid_argument", fmt.Sprintf("%d is below 1024. Ports below 1024 can't be lent to the machine.", p)
		}
		if p > 65535 {
			return "invalid_argument", fmt.Sprintf("%d is above 65535, which is not a port.", p)
		}
	}
	if forwardPlatformPorts[machinePort] {
		return "port_denied", fmt.Sprintf("%d is a port the machine keeps for itself.", machinePort)
	}
	if why, denied := reverseDeniedLaptopPorts[laptopPort]; denied {
		return "port_denied", fmt.Sprintf("%d is %s.", laptopPort, why)
	}
	return "", ""
}

// LaptopProcessName detects the local process listening on laptopPort, if any.
func LaptopProcessName(ctx context.Context, laptopPort int) string {
	return laptopProcess(ctx, laptopPort)
}

// DesktopReverseHeld describes one reverse-lent port managed by the daemon.
type DesktopReverseHeld struct {
	MachinePort int    `json:"machine_port"`
	LaptopPort  int    `json:"laptop_port"`
	Process     string `json:"process"`
	Status      string `json:"status"` // "active" | "retrying" | "failed"
	Error       string `json:"error"`
}

// DesktopReverseManager manages dynamic laptop->guest reverse port tunnels for
// one machine using internal/cli's exact reverse SSH hold mechanics.
type DesktopReverseManager struct {
	target   SSHTarget
	fwd      *DesktopForwarder
	onChange func([]DesktopReverseHeld)

	mu         sync.Mutex
	specs      map[int]reverseForward // machinePort -> spec
	held       []DesktopReverseHeld
	connCancel context.CancelFunc
	connDone   chan struct{}
	closed     bool
}

// NewDesktopReverseManager constructs a reverse port manager for target.
func NewDesktopReverseManager(target SSHTarget, fwd *DesktopForwarder, onChange func([]DesktopReverseHeld)) *DesktopReverseManager {
	return &DesktopReverseManager{
		target:   target,
		fwd:      fwd,
		onChange: onChange,
		specs:    make(map[int]reverseForward),
	}
}

// Add validates and starts lending laptopPort as machinePort on the guest.
func (rm *DesktopReverseManager) Add(ctx context.Context, laptopPort, machinePort int) (DesktopReverseHeld, string, error) {
	if machinePort == 0 {
		machinePort = laptopPort
	}
	if code, msg := ValidateReversePort(machinePort, laptopPort); code != "" {
		return DesktopReverseHeld{}, code, errors.New(msg)
	}
	rm.mu.Lock()
	if rm.closed {
		rm.mu.Unlock()
		return DesktopReverseHeld{}, "conflict", errors.New("reverse manager closed")
	}
	if _, exists := rm.specs[machinePort]; exists {
		rm.mu.Unlock()
		return DesktopReverseHeld{}, "port_busy", fmt.Errorf("machine port %d is already lent", machinePort)
	}
	if len(rm.specs) >= reverseMax {
		rm.mu.Unlock()
		return DesktopReverseHeld{}, "invalid_argument", fmt.Errorf("at most %d reverse ports per machine", reverseMax)
	}
	rm.mu.Unlock()

	// Check if the guest port is already busy before taking it.
	if out, err := runSSH(ctx, rm.target.raw, reverseBusyScript(), nil); err == nil {
		busy, lent := reverseBusy(string(out))
		if who, taken := busy[machinePort]; taken {
			return DesktopReverseHeld{}, "port_busy", errors.New(reverseBusyLine(reverseForward{Machine: machinePort, Laptop: laptopPort}, who, lent[machinePort]))
		}
	}

	proc := laptopProcess(ctx, laptopPort)
	rm.mu.Lock()
	rm.specs[machinePort] = reverseForward{Machine: machinePort, Laptop: laptopPort}
	rm.restartLocked(proc, machinePort)
	var entry DesktopReverseHeld
	for _, h := range rm.held {
		if h.MachinePort == machinePort {
			entry = h
			break
		}
	}
	rm.mu.Unlock()
	return entry, "", nil
}

// Remove stops lending machinePort.
func (rm *DesktopReverseManager) Remove(machinePort int) bool {
	rm.mu.Lock()
	defer rm.mu.Unlock()
	if _, ok := rm.specs[machinePort]; !ok {
		return false
	}
	delete(rm.specs, machinePort)
	rm.restartLocked("", 0)
	return true
}

// List returns the current reverse forwards.
func (rm *DesktopReverseManager) List() []DesktopReverseHeld {
	rm.mu.Lock()
	defer rm.mu.Unlock()
	return append([]DesktopReverseHeld(nil), rm.held...)
}

// Close tears down all reverse forwards for this machine.
func (rm *DesktopReverseManager) Close() {
	rm.mu.Lock()
	rm.closed = true
	rm.specs = make(map[int]reverseForward)
	cancel := rm.connCancel
	done := rm.connDone
	rm.connCancel = nil
	rm.connDone = nil
	rm.held = nil
	rm.mu.Unlock()

	if cancel != nil {
		cancel()
	}
	if done != nil {
		<-done
	}
	if rm.fwd != nil {
		rm.fwd.SetReverse(nil)
	}
}

func (rm *DesktopReverseManager) restartLocked(hintProc string, hintMachine int) {
	if rm.connCancel != nil {
		rm.connCancel()
	}
	prevDone := rm.connDone

	prevProcs := make(map[int]string, len(rm.held))
	for _, h := range rm.held {
		prevProcs[h.LaptopPort] = h.Process
	}

	rs := make([]reverseForward, 0, len(rm.specs))
	for _, r := range rm.specs {
		rs = append(rs, r)
	}
	sort.Slice(rs, func(i, j int) bool { return rs[i].Machine < rs[j].Machine })

	held := make([]DesktopReverseHeld, 0, len(rs))
	for _, r := range rs {
		proc := prevProcs[r.Laptop]
		if r.Machine == hintMachine && hintProc != "" {
			proc = hintProc
		}
		held = append(held, DesktopReverseHeld{
			MachinePort: r.Machine,
			LaptopPort:  r.Laptop,
			Process:     proc,
			Status:      "active",
		})
	}
	rm.held = held

	if rm.fwd != nil {
		rm.fwd.SetReverse(held)
	}
	if rm.onChange != nil {
		cp := append([]DesktopReverseHeld(nil), held...)
		go rm.onChange(cp)
	}

	if len(rs) == 0 {
		rm.connCancel = nil
		rm.connDone = nil
		return
	}

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	rm.connCancel = cancel
	rm.connDone = done

	go func() {
		defer close(done)
		if prevDone != nil {
			<-prevDone
		}
		backoff := reverseReconnect
		for ctx.Err() == nil {
			if reposeCertMissing(rm.target.raw, time.Now()) {
				rm.markAllFailed(ErrSSHAuthMissing.Error())
				return
			}
			started := time.Now()
			stderr := holdReverse(ctx, rm.target.raw, rs, func() bool { return ctx.Err() == nil })
			if ctx.Err() != nil {
				return
			}
			if stopErr, stop := backgroundSSHStopErr(ctx, rm.target.raw, &sshError{ExitCode: 255, Stderr: stderr}); stop {
				rm.markAllFailed(stopErr.Error())
				return
			}
			failed := reverseFailedPorts(stderr)
			if len(failed) > 0 {
				failSet := make(map[int]bool, len(failed))
				for _, p := range failed {
					failSet[p] = true
				}
				rm.mu.Lock()
				for i := range rm.held {
					if failSet[rm.held[i].MachinePort] {
						rm.held[i].Status = "failed"
						rm.held[i].Error = "remote port forwarding failed"
					}
				}
				cp := append([]DesktopReverseHeld(nil), rm.held...)
				rm.mu.Unlock()
				if rm.onChange != nil {
					rm.onChange(cp)
				}
			}
			if time.Since(started) > 10*time.Second {
				backoff = reverseReconnect
			}
			if sleepOrDone(ctx, backoff) != nil {
				return
			}
			backoff = min(backoff*2, reverseRetry)
		}
	}()
}

func (rm *DesktopReverseManager) markAllFailed(reason string) {
	rm.mu.Lock()
	for i := range rm.held {
		rm.held[i].Status = "failed"
		rm.held[i].Error = reason
	}
	cp := append([]DesktopReverseHeld(nil), rm.held...)
	rm.mu.Unlock()
	if rm.onChange != nil {
		rm.onChange(cp)
	}
}

// ---------- Laptop Chrome Bridge Facade ----------

// DesktopBridgeNav is a sanitized navigation log entry (host and path only).
type DesktopBridgeNav struct {
	Timestamp time.Time `json:"timestamp"`
	Place     string    `json:"place"`
	Blocked   bool      `json:"blocked"`
}

// DesktopBridgeStatus is the live state of a Chrome bridge for one machine.
type DesktopBridgeStatus struct {
	Machine       string             `json:"machine"`
	Active        bool               `json:"active"`
	State         string             `json:"state"`
	Browser       string             `json:"browser"`
	SwitchMode    bool               `json:"switch_mode"`
	Allow         []string           `json:"allow"`
	AgentAttached bool               `json:"agent_attached"`
	StartedAt     *time.Time         `json:"started_at"`
	Error         string             `json:"error"`
	RecentNavs    []DesktopBridgeNav `json:"recent_navs"`
}

// ValidateBridgeAllow validates and normalizes host allowlist entries using
// internal/cli's parseBridgeAllow.
func ValidateBridgeAllow(vals []string) ([]string, error) {
	if len(vals) == 0 {
		return nil, nil
	}
	allow, err := parseBridgeAllow(vals)
	if err != nil {
		return nil, err
	}
	return []string(allow), nil
}

// ValidateBridgeCDPURL checks that raw is a syntactically valid http/ws URL.
func ValidateBridgeCDPURL(raw string) error {
	if raw == "" {
		return nil
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "ws") {
		return fmt.Errorf("cdp must be an http:// or ws:// URL, got %q", raw)
	}
	return nil
}

const maxDesktopBridgeNavs = 200

// DesktopBridgeSession manages a live Chrome bridge for one machine using
// internal/cli's bridge.go, bridgecdp.go, and bridgewarden.go.
type DesktopBridgeSession struct {
	slug     string
	target   SSHTarget
	onUpdate func(DesktopBridgeStatus, *DesktopBridgeNav)

	mu     sync.Mutex
	status DesktopBridgeStatus
	ctrl   *bridgeLiveControl
	cancel context.CancelFunc
	done   chan struct{}
}

// StartDesktopBridge validates options, discovers Chrome, and launches the
// Chrome bridge in the background.
func StartDesktopBridge(ctx context.Context, e *Env, slug string, target SSHTarget, opts BridgeOptions, onUpdate func(DesktopBridgeStatus, *DesktopBridgeNav)) (*DesktopBridgeSession, error) {
	allow, err := parseBridgeAllow(opts.Allow)
	if err != nil {
		return nil, err
	}
	if err := ValidateBridgeCDPURL(opts.CDP); err != nil {
		return nil, err
	}
	allowCopy := []string{}
	if len(allow) > 0 {
		allowCopy = append([]string(nil), allow...)
	}

	runCtx, cancel := context.WithCancel(context.Background())
	s := &DesktopBridgeSession{
		slug:     slug,
		target:   target,
		onUpdate: onUpdate,
		ctrl:     &bridgeLiveControl{},
		cancel:   cancel,
		done:     make(chan struct{}),
		status: DesktopBridgeStatus{
			Machine:    slug,
			Active:     false,
			State:      "starting",
			Allow:      allowCopy,
			RecentNavs: []DesktopBridgeNav{},
		},
	}

	// Quick initial check for Chrome so synchronous errors (bad --cdp or missing
	// Chrome profile dir) return immediately to the caller.
	if opts.CDP != "" {
		chrome, err := bridgeFromCDP(ctx, opts.CDP)
		if err != nil {
			cancel()
			close(s.done)
			return nil, err
		}
		go s.runWithChrome(runCtx, chrome, allow)
		return s, nil
	}

	go func() {
		defer close(s.done)
		chrome, err := findLaptopChrome(runCtx, e, opts, func(string) {
			s.setState("waiting_chrome_approval", "", false, "", false)
		})
		if err != nil {
			if runCtx.Err() == nil {
				s.setState("error", err.Error(), false, "", false)
			} else {
				s.setState("inactive", "", false, "", false)
			}
			return
		}
		s.serveBridge(runCtx, chrome, allow)
	}()

	return s, nil
}

func (s *DesktopBridgeSession) runWithChrome(ctx context.Context, chrome laptopChrome, allow bridgeAllow) {
	defer close(s.done)
	s.serveBridge(ctx, chrome, allow)
}

func (s *DesktopBridgeSession) serveBridge(ctx context.Context, chrome laptopChrome, allow bridgeAllow) {
	policy := newBridgePolicy(allow, func(n bridgeNav) {
		entry := DesktopBridgeNav{
			Timestamp: n.At.UTC(),
			Place:     n.Place,
			Blocked:   n.Blocked,
		}
		s.mu.Lock()
		s.status.RecentNavs = append(s.status.RecentNavs, entry)
		if len(s.status.RecentNavs) > maxDesktopBridgeNavs {
			s.status.RecentNavs = s.status.RecentNavs[len(s.status.RecentNavs)-maxDesktopBridgeNavs:]
		}
		snap := s.snapshotLocked()
		s.mu.Unlock()
		if s.onUpdate != nil {
			s.onUpdate(snap, &entry)
		}
	})

	var attached atomic.Bool
	cleanExit, err := runBridgeManaged(ctx, s.target.raw, chrome, policy,
		func(string) {
			s.setState("waiting_chrome_approval", "", false, chrome.Name(), chrome.Switch)
		},
		func() {
			if attached.CompareAndSwap(false, true) {
				s.mu.Lock()
				s.status.AgentAttached = true
				snap := s.snapshotLocked()
				s.mu.Unlock()
				if s.onUpdate != nil {
					s.onUpdate(snap, nil)
				}
			}
		},
		func() {
			now := time.Now().UTC()
			s.mu.Lock()
			s.status.Active = true
			s.status.State = "active"
			s.status.Browser = chrome.Name()
			s.status.SwitchMode = chrome.Switch
			s.status.StartedAt = &now
			s.status.Error = ""
			snap := s.snapshotLocked()
			s.mu.Unlock()
			if s.onUpdate != nil {
				s.onUpdate(snap, nil)
			}
		},
		s.ctrl,
	)

	// When holdBridge exited cleanly (exit 0 after stdin close), the guest's
	// EXIT trap already ran `repose-browser-bridge off`; skip the redundant SSH
	// round-trip so stop completes in milliseconds instead of seconds.
	if !cleanExit {
		bridgeStop(s.target.raw, s.slug, "")
	}

	if ctx.Err() != nil {
		s.setState("inactive", "", false, chrome.Name(), chrome.Switch)
		return
	}
	if err != nil {
		s.setState("error", err.Error(), false, chrome.Name(), chrome.Switch)
		return
	}
	s.setState("inactive", "", false, chrome.Name(), chrome.Switch)
}

// UpdateAllow updates the allowlist on an active bridge session in place
// without restarting the SSH tunnel or forcing Chrome re-approval.
func (s *DesktopBridgeSession) UpdateAllow(ctx context.Context, vals []string) (DesktopBridgeStatus, error) {
	allow, err := parseBridgeAllow(vals)
	if err != nil {
		return DesktopBridgeStatus{}, err
	}
	if err := s.ctrl.updateAllow(ctx, allow, func(string) {
		s.mu.Lock()
		browser := s.status.Browser
		sw := s.status.SwitchMode
		s.mu.Unlock()
		s.setState("waiting_chrome_approval", "", false, browser, sw)
	}); err != nil {
		return DesktopBridgeStatus{}, err
	}
	allowCopy := []string{}
	if len(allow) > 0 {
		allowCopy = append([]string(nil), allow...)
	}
	s.mu.Lock()
	s.status.Allow = allowCopy
	if s.status.State == "waiting_chrome_approval" {
		s.status.State = "active"
		s.status.Active = true
		s.status.Error = ""
	}
	snap := s.snapshotLocked()
	s.mu.Unlock()
	if s.onUpdate != nil {
		s.onUpdate(snap, nil)
	}
	return snap, nil
}

// Cancel initiates non-blocking teardown of the bridge session (immediately
// closing the local listener and hold stdin) without waiting for remote SSH
// teardown to finish.
func (s *DesktopBridgeSession) Cancel() {
	s.cancel()
}

// Done returns a channel closed once the session's teardown goroutine exits.
func (s *DesktopBridgeSession) Done() <-chan struct{} {
	return s.done
}

func (s *DesktopBridgeSession) setState(state, errMsg string, active bool, browser string, switchMode bool) {
	s.mu.Lock()
	s.status.State = state
	s.status.Active = active
	s.status.Error = errMsg
	if browser != "" {
		s.status.Browser = browser
	}
	s.status.SwitchMode = switchMode
	if !active {
		s.status.AgentAttached = false
		s.status.StartedAt = nil
	}
	snap := s.snapshotLocked()
	s.mu.Unlock()
	if s.onUpdate != nil {
		s.onUpdate(snap, nil)
	}
}

func (s *DesktopBridgeSession) snapshotLocked() DesktopBridgeStatus {
	cp := s.status
	cp.Allow = append([]string{}, s.status.Allow...)
	cp.RecentNavs = append([]DesktopBridgeNav{}, s.status.RecentNavs...)
	return cp
}

// Status returns a copy of the bridge's current status.
func (s *DesktopBridgeSession) Status() DesktopBridgeStatus {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.snapshotLocked()
}

// Stop tears down the bridge and waits for bridgeStop to complete.
func (s *DesktopBridgeSession) Stop() DesktopBridgeStatus {
	s.cancel()
	<-s.done
	return s.Status()
}

// ---------- Guest Browser VNC / Desktop Helper ----------

// StartGuestDesktop runs `repose-guest-profile desktop start` over SSH and
// returns the boot VNC password (caller must never log it).
func StartGuestDesktop(ctx context.Context, target SSHTarget) (string, error) {
	out, err := runSSH(ctx, target.raw, "repose-guest-profile desktop start", nil)
	if err != nil {
		return "", err
	}
	pw := desktopPassword(out)
	if pw == "" {
		return "", errors.New("repose-guest-profile desktop start returned no password")
	}
	return pw, nil
}

// StopGuestDesktop runs `repose-guest-profile desktop stop` over SSH.
func StopGuestDesktop(ctx context.Context, target SSHTarget) error {
	_, err := runSSH(ctx, target.raw, "repose-guest-profile desktop stop", nil)
	return err
}

var vncMuxSeq atomic.Uint64

// DialGuestVNCMux dials guest port 5900 (Xvnc) over t's shared ControlMaster
// using a per-connection local Unix socket inside sockDir when available, and
// falls back cleanly to DialGuestVNC (dedicated ssh -N -L) if mux forwarding
// is unavailable or fails.
func DialGuestVNCMux(ctx context.Context, target SSHTarget, sockDir string) (net.Conn, func(), error) {
	if goos() != "windows" && target.Valid() && sockDir != "" && sshControl(ctx, target.raw, "check") {
		var rnd [4]byte
		_, _ = rand.Read(rnd[:])
		seq := vncMuxSeq.Add(1)
		sockPath := filepath.Join(sockDir, fmt.Sprintf("v-%s-%d.sock", hex.EncodeToString(rnd[:]), seq))
		const remoteVNC = "127.0.0.1:5900"
		if err := ForwardLocalUnixSocket(ctx, target, sockPath, remoteVNC); err == nil {
			var once sync.Once
			cleanup := func() {
				once.Do(func() {
					cctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
					defer cancel()
					_ = CancelLocalUnixSocket(cctx, target, sockPath, remoteVNC)
				})
			}
			conn, derr := (&net.Dialer{Timeout: 3 * time.Second}).DialContext(ctx, "unix", sockPath)
			if derr == nil {
				return conn, cleanup, nil
			}
			cleanup()
		}
	}
	return DialGuestVNC(ctx, target)
}

// DialGuestVNC opens a dedicated SSH local forward to guest port 5900 (Xvnc)
// and returns a connected TCP socket plus a cleanup function that ends the SSH
// forward process.
func DialGuestVNC(ctx context.Context, target SSHTarget) (net.Conn, func(), error) {
	t := &forwardTunnel{
		target:     target.raw,
		guestPort:  5900,
		probeAfter: browserForwardProbeAfter,
	}
	if err := t.ensure(ctx); err != nil {
		t.stop()
		return nil, nil, err
	}
	t.mu.Lock()
	localPort := t.port
	t.mu.Unlock()
	conn, err := net.DialTimeout("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(localPort)), 5*time.Second)
	if err != nil {
		t.stop()
		return nil, nil, err
	}
	return conn, t.stop, nil
}

// ---------- Open Editor Facade ----------

// DesktopOpenEditorResult matches POST /desktop/v1/machines/{id}/open-editor.
type DesktopOpenEditorResult struct {
	OK       bool   `json:"ok"`
	Machine  string `json:"machine"`
	Editor   string `json:"editor"`
	Label    string `json:"label"`
	Host     string `json:"host"`
	Dir      string `json:"dir"`
	Launched bool   `json:"launched"`
	Link     string `json:"link"`
}

// ErrUnknownEditor indicates an unrecognized editor name (400 invalid_argument).
var ErrUnknownEditor = errors.New("unknown editor")

// ErrEditorNotFound indicates the editor binary is not installed (404 editor_not_found).
var ErrEditorNotFound = errors.New("editor not found")

// DesktopOpenEditor prepares SSH for projectArg and launches the requested
// local editor (code, cursor, zed, claude) using internal/cli's code.go logic.
func DesktopOpenEditor(ctx context.Context, e *Env, projectArg, editorName, checkout string) (*DesktopOpenEditorResult, error) {
	ed, bin, err := pickEditor(editorName, e.Cfg.Editor, e.HomeDir)
	if err != nil {
		var xe *exitError
		if errors.As(err, &xe) && xe.code == ExitUsage {
			return nil, fmt.Errorf("%w: %s", ErrUnknownEditor, xe.msg)
		}
		return nil, fmt.Errorf("%w: %s", ErrEditorNotFound, err.Error())
	}
	if ed.Link && isWSL() {
		return nil, fmt.Errorf("%w: %s on Windows cannot connect via WSL ssh", ErrEditorNotFound, ed.Label)
	}
	if windowsEditor(bin) {
		return nil, fmt.Errorf("%w: %s is the Windows app and cannot use WSL ssh", ErrEditorNotFound, ed.Label)
	}

	project, target, err := connectToWork(ctx, e, projectArg)
	if err != nil {
		return nil, err
	}
	host := project.Slug + ".repose"
	name := strings.TrimSpace(checkout)
	if name == "" {
		name, err = guestCheckoutName(ctx, target, project.Slug)
		if err != nil {
			return nil, err
		}
	}
	dir := guestHomePath(name)

	res := &DesktopOpenEditorResult{
		OK:      true,
		Machine: project.Slug,
		Editor:  ed.Name,
		Label:   ed.Label,
		Host:    host,
		Dir:     dir,
	}

	if ed.Link {
		link := claudeDesktopLink(project.Slug, name)
		res.Link = link
		if browserAvailable(false, false, displayEnv(), goos()) {
			if err := openLink(link); err == nil {
				res.Launched = true
			}
		}
		return res, nil
	}

	cmd := exec.Command(bin, editorArgs(ed, host, dir)...)
	cmd.Env = envWithoutSSHPrepared()
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("could not start %s: %w", ed.Label, err)
	}
	go func() { _ = cmd.Wait() }()
	res.Launched = true
	return res, nil
}

// ResolveEditorMeta returns editor metadata without launching, for demo/local modes.
func ResolveEditorMeta(editorName string) (name, label string, isLink bool, err error) {
	if editorName == "" {
		return "code", "VS Code", false, nil
	}
	for _, ed := range editors {
		if ed.Name == editorName {
			return ed.Name, ed.Label, ed.Link, nil
		}
	}
	return "", "", false, fmt.Errorf("%w: editor must be one of %s, got %q", ErrUnknownEditor, strings.Join(editorNames(), ", "), editorName)
}

// ClaudeDesktopLink exports claudeDesktopLink for demo/local open-editor responses.
func ClaudeDesktopLink(slug, checkout string) string {
	return claudeDesktopLink(slug, checkout)
}
