package workspace

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/heracraft/repose/internal/wsframe"
)

const (
	defaultCDPBaseURL        = "http://127.0.0.1:9224"
	cdpCaptureTimeout        = 15 * time.Second
	previewCaptureTimeout    = 12 * time.Second
	maxCDPJSONBytes          = 512 << 10 // 512 KiB
	maxCDPScreenshotMsgBytes = 32 << 20  // 32 MiB JSON+base64 frame cap
	defaultCaptureWidth      = 1280
	defaultCaptureHeight     = 800
)

var (
	// ErrChromiumUnavailable is returned when no local Chromium binary can be found.
	ErrChromiumUnavailable = errors.New("headless browser unavailable")
	// ErrCapturePortRefused is returned when a preview port is reserved or out of range.
	ErrCapturePortRefused = errors.New("preview port refused")
)

type cdpPageTarget struct {
	ID                   string `json:"id"`
	Type                 string `json:"type"`
	Title                string `json:"title"`
	URL                  string `json:"url"`
	WebSocketDebuggerURL string `json:"webSocketDebuggerUrl"`
}

// ScreenshotCapturer captures PNG screenshots from the local shared browser
// via CDP (127.0.0.1:9224) or from a local preview port via headless Chromium.
// It never logs page titles, URLs, or tenant content.
type ScreenshotCapturer struct {
	httpClient       *http.Client
	isExcludedPortFn func(port int) bool
	chromiumPath     string
	cdpTimeout       time.Duration
	previewTimeout   time.Duration
}

// NewScreenshotCapturer constructs a ScreenshotCapturer with safe defaults.
func NewScreenshotCapturer() *ScreenshotCapturer {
	return &ScreenshotCapturer{
		httpClient:     newLoopbackNoRedirectClient(5 * time.Second),
		cdpTimeout:     cdpCaptureTimeout,
		previewTimeout: previewCaptureTimeout,
	}
}

func newLoopbackNoRedirectClient(timeout time.Duration) *http.Client {
	return &http.Client{
		Timeout: timeout,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

// CaptureBrowserScreenshot captures a PNG screenshot of the active browser page
// tab via CDP over loopback RFC 6455 WebSocket (internal/wsframe).
func (c *ScreenshotCapturer) CaptureBrowserScreenshot(ctx context.Context, cdpBaseURL string) (png []byte, title string, pageURL string, err error) {
	return c.CaptureBrowserTabScreenshot(ctx, cdpBaseURL, "")
}

// CaptureBrowserTabScreenshot captures a PNG screenshot of preferredTabID (or the
// active page tab when preferredTabID is empty) from cdpBaseURL.
func (c *ScreenshotCapturer) CaptureBrowserTabScreenshot(ctx context.Context, cdpBaseURL, preferredTabID string) (png []byte, title string, pageURL string, err error) {
	baseURL := strings.TrimSpace(cdpBaseURL)
	if baseURL == "" {
		baseURL = defaultCDPBaseURL
	}
	parsedBase, err := parseLoopbackURL(baseURL, "http")
	if err != nil {
		return nil, "", "", fmt.Errorf("invalid CDP URL: %w", err)
	}

	timeout := c.cdpTimeout
	if timeout <= 0 {
		timeout = cdpCaptureTimeout
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	targets, err := c.fetchCDPPageTargets(ctx, parsedBase)
	if err != nil {
		return nil, "", "", err
	}
	target, ok := pickCaptureTarget(targets, preferredTabID)
	if !ok {
		return nil, "", "", errors.New("no capturable browser page tab found")
	}

	wsURL, err := parseLoopbackURL(target.WebSocketDebuggerURL, "ws")
	if err != nil {
		return nil, "", "", fmt.Errorf("invalid CDP debugger websocket URL: %w", err)
	}

	pngBytes, err := captureOverCDPWebSocket(ctx, wsURL)
	if err != nil {
		return nil, "", "", err
	}
	return pngBytes, fallbackStr(strings.TrimSpace(target.Title), target.URL), target.URL, nil
}

// CapturePreviewScreenshot renders http://127.0.0.1:<port>/ at 1280x800 via a
// bounded headless Chromium invocation and returns the PNG bytes.
func (c *ScreenshotCapturer) CapturePreviewScreenshot(ctx context.Context, port int) (png []byte, title string, pageURL string, err error) {
	return c.CapturePreviewScreenshotSized(ctx, port, defaultCaptureWidth, defaultCaptureHeight)
}

// CapturePreviewScreenshotSized renders http://127.0.0.1:<port>/ at the given
// viewport dimensions via a bounded headless Chromium invocation.
func (c *ScreenshotCapturer) CapturePreviewScreenshotSized(ctx context.Context, port, width, height int) (png []byte, title string, pageURL string, err error) {
	if err := c.validatePreviewPort(port); err != nil {
		return nil, "", "", err
	}
	width, height = clampViewport(width, height)

	binPath := c.findChromiumBinary()
	if binPath == "" {
		return nil, "", "", ErrChromiumUnavailable
	}

	timeout := c.previewTimeout
	if timeout <= 0 {
		timeout = previewCaptureTimeout
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	targetURL := resolveLoopbackPreviewURL(ctx, port)

	tmpDir, err := os.MkdirTemp("", "repose-capture-*")
	if err != nil {
		return nil, "", "", fmt.Errorf("create capture temp dir: %w", err)
	}
	defer func() { _ = os.RemoveAll(tmpDir) }()

	shotPath := filepath.Join(tmpDir, "shot.png")
	profileDir := filepath.Join(tmpDir, "profile")

	args := []string{
		"--headless",
		"--no-sandbox",
		"--disable-gpu",
		"--disable-dev-shm-usage",
		"--hide-scrollbars",
		"--mute-audio",
		"--no-first-run",
		"--no-default-browser-check",
		"--disable-background-networking",
		"--disable-extensions",
		fmt.Sprintf("--user-data-dir=%s", profileDir),
		fmt.Sprintf("--window-size=%d,%d", width, height),
		fmt.Sprintf("--screenshot=%s", shotPath),
		targetURL,
	}

	cmd := exec.Command(binPath, args...)
	cmd.Stdout = io.Discard
	cmd.Stderr = io.Discard
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}

	if err := startAgent(cmd); err != nil {
		return nil, "", "", fmt.Errorf("start headless browser: %w", err)
	}

	pid := 0
	if cmd.Process != nil {
		pid = cmd.Process.Pid
	}
	done := make(chan error, 1)
	go func() {
		done <- cmd.Wait()
	}()

	var waitErr error
	select {
	case waitErr = <-done:
		// Process already exited and was reaped by cmd.Wait(); do not signal -pid after reaping.
	case <-ctx.Done():
		if pid > 0 {
			_ = syscall.Kill(-pid, syscall.SIGKILL)
		}
		<-done
		return nil, "", "", fmt.Errorf("preview capture timed out: %w", ctx.Err())
	}

	raw, readErr := os.ReadFile(shotPath)
	if readErr != nil || len(raw) == 0 {
		if waitErr != nil {
			return nil, "", "", fmt.Errorf("headless capture failed: %w", waitErr)
		}
		return nil, "", "", errors.New("headless browser produced no screenshot")
	}
	if int64(len(raw)) > maxAttachmentBytes {
		return nil, "", "", ErrAttachmentTooLarge
	}
	if !isPNGBytes(raw) {
		return nil, "", "", errors.New("captured file is not a valid PNG")
	}

	pageTitle := c.probeLocalPageTitle(ctx, targetURL)
	if pageTitle == "" {
		pageTitle = fmt.Sprintf("Port %d", port)
	}
	return raw, pageTitle, targetURL, nil
}

func resolveLoopbackPreviewURL(ctx context.Context, port int) string {
	d := &net.Dialer{Timeout: 200 * time.Millisecond}
	v4Addr := fmt.Sprintf("127.0.0.1:%d", port)
	if conn, err := d.DialContext(ctx, "tcp", v4Addr); err == nil {
		_ = conn.Close()
		return fmt.Sprintf("http://127.0.0.1:%d/", port)
	}
	v6Addr := fmt.Sprintf("[::1]:%d", port)
	if conn, err := d.DialContext(ctx, "tcp", v6Addr); err == nil {
		_ = conn.Close()
		return fmt.Sprintf("http://[::1]:%d/", port)
	}
	return fmt.Sprintf("http://127.0.0.1:%d/", port)
}

func (c *ScreenshotCapturer) validatePreviewPort(port int) error {
	if port < 1024 || port > 65535 {
		return fmt.Errorf("%w: port must be between 1024 and 65535", ErrCapturePortRefused)
	}
	if excludedPlatformPorts[port] {
		return fmt.Errorf("%w: port %d is reserved by the platform", ErrCapturePortRefused, port)
	}
	if c.isExcludedPortFn != nil {
		if c.isExcludedPortFn(port) {
			return fmt.Errorf("%w: port %d is reserved", ErrCapturePortRefused, port)
		}
		return nil
	}
	if port == 4173 || port == 4174 {
		return fmt.Errorf("%w: port %d is reserved by the platform", ErrCapturePortRefused, port)
	}
	return nil
}

func (c *ScreenshotCapturer) fetchCDPPageTargets(ctx context.Context, base *url.URL) ([]cdpPageTarget, error) {
	endpoint := strings.TrimRight(base.String(), "/") + "/json"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}
	client := c.httpClient
	if client == nil {
		client = newLoopbackNoRedirectClient(5 * time.Second)
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("connect to CDP: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("CDP /json returned status %d", resp.StatusCode)
	}
	var targets []cdpPageTarget
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxCDPJSONBytes)).Decode(&targets); err != nil {
		return nil, fmt.Errorf("decode CDP targets: %w", err)
	}
	return targets, nil
}

func pickCaptureTarget(targets []cdpPageTarget, preferredTabID string) (cdpPageTarget, bool) {
	pages := make([]cdpPageTarget, 0, len(targets))
	for _, t := range targets {
		if t.Type == "page" && strings.TrimSpace(t.WebSocketDebuggerURL) != "" {
			pages = append(pages, t)
		}
	}
	if len(pages) == 0 {
		return cdpPageTarget{}, false
	}
	if preferredTabID != "" {
		for _, t := range pages {
			if t.ID == preferredTabID {
				return t, true
			}
		}
	}
	for _, t := range pages {
		l := strings.ToLower(t.URL)
		if !strings.HasPrefix(l, "devtools://") && !strings.HasPrefix(l, "chrome-extension://") {
			return t, true
		}
	}
	return pages[0], true
}

func captureOverCDPWebSocket(ctx context.Context, wsURL *url.URL) ([]byte, error) {
	dialer := &net.Dialer{Timeout: 5 * time.Second}
	conn, err := dialer.DialContext(ctx, "tcp", wsURL.Host)
	if err != nil {
		return nil, fmt.Errorf("dial CDP websocket: %w", err)
	}
	defer func() { _ = conn.Close() }()

	if deadline, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(deadline)
	} else {
		_ = conn.SetDeadline(time.Now().Add(cdpCaptureTimeout))
	}

	// Perform RFC 6455 client upgrade handshake with no extensions.
	var keyBytes [16]byte
	if _, err := rand.Read(keyBytes[:]); err != nil {
		return nil, err
	}
	wsKey := base64.StdEncoding.EncodeToString(keyBytes[:])

	reqURI := wsURL.RequestURI()
	if reqURI == "" {
		reqURI = "/"
	}
	upgradeReq := fmt.Sprintf(
		"GET %s HTTP/1.1\r\nHost: %s\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Key: %s\r\nSec-WebSocket-Version: 13\r\n\r\n",
		reqURI, wsURL.Host, wsKey,
	)
	if _, err := io.WriteString(conn, upgradeReq); err != nil {
		return nil, fmt.Errorf("write websocket upgrade: %w", err)
	}

	br := bufio.NewReaderSize(conn, 64<<10)
	resp, err := http.ReadResponse(br, &http.Request{Method: http.MethodGet})
	if err != nil {
		return nil, fmt.Errorf("read websocket upgrade response: %w", err)
	}
	if resp.Body != nil {
		_ = resp.Body.Close()
	}
	if resp.StatusCode != http.StatusSwitchingProtocols {
		return nil, fmt.Errorf("CDP websocket rejected upgrade (status %d)", resp.StatusCode)
	}
	if resp.Header.Get("Sec-WebSocket-Accept") != wsframe.AcceptKey(wsKey) {
		return nil, errors.New("CDP websocket handshake verification failed")
	}

	const reqID = 1
	cmdPayload := []byte(`{"id":1,"method":"Page.captureScreenshot","params":{"format":"png"}}`)
	if _, err := conn.Write(wsframe.Encode(wsframe.OpText, cmdPayload, true)); err != nil {
		return nil, fmt.Errorf("send Page.captureScreenshot: %w", err)
	}

	type cdpResponse struct {
		ID     int `json:"id"`
		Result *struct {
			Data string `json:"data"`
		} `json:"result"`
		Error *struct {
			Code    int    `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}

	for {
		op, payload, _, err := wsframe.ReadMessage(br, maxCDPScreenshotMsgBytes, func(f wsframe.Frame) error {
			switch f.Op {
			case wsframe.OpPing:
				_, werr := conn.Write(wsframe.Encode(wsframe.OpPong, f.Payload, true))
				return werr
			case wsframe.OpClose:
				return io.EOF
			default:
				return nil
			}
		})
		if err != nil {
			return nil, fmt.Errorf("read CDP screenshot response: %w", err)
		}
		if op != wsframe.OpText && op != wsframe.OpBinary {
			continue
		}

		var msg cdpResponse
		if json.Unmarshal(payload, &msg) != nil || msg.ID != reqID {
			// Skip unrelated CDP events until we receive our response id.
			continue
		}

		// Politely close websocket before returning.
		var closeBody [2]byte
		binary.BigEndian.PutUint16(closeBody[:], 1000)
		_, _ = conn.Write(wsframe.Encode(wsframe.OpClose, closeBody[:], true))

		if msg.Error != nil {
			return nil, fmt.Errorf("CDP Page.captureScreenshot error (code %d)", msg.Error.Code)
		}
		if msg.Result == nil || msg.Result.Data == "" {
			return nil, errors.New("CDP Page.captureScreenshot returned empty image")
		}
		pngBytes, err := base64.StdEncoding.DecodeString(msg.Result.Data)
		if err != nil {
			return nil, fmt.Errorf("decode CDP screenshot base64: %w", err)
		}
		if int64(len(pngBytes)) > maxAttachmentBytes {
			return nil, ErrAttachmentTooLarge
		}
		if !isPNGBytes(pngBytes) {
			return nil, errors.New("CDP screenshot payload is not a valid PNG")
		}
		return pngBytes, nil
	}
}

func (c *ScreenshotCapturer) findChromiumBinary() string {
	if c.chromiumPath != "" {
		if st, err := os.Stat(c.chromiumPath); err == nil && !st.IsDir() {
			return c.chromiumPath
		}
		return ""
	}
	for _, name := range []string{"chromium", "google-chrome", "chromium-browser"} {
		if p, err := exec.LookPath(name); err == nil && p != "" {
			return p
		}
	}

	var patterns []string
	patterns = append(patterns,
		"/opt/ms-playwright/chromium-*/chrome-linux*/chrome",
		"/opt/ms-playwright/chromium_headless_shell-*/chrome-linux*/headless_shell",
	)
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		patterns = append(patterns,
			filepath.Join(home, ".cache/ms-playwright/chromium-*/chrome-linux*/chrome"),
			filepath.Join(home, ".cache/ms-playwright/chromium_headless_shell-*/chrome-linux*/headless_shell"),
		)
	}
	for _, pat := range patterns {
		matches, _ := filepath.Glob(pat)
		for i := len(matches) - 1; i >= 0; i-- {
			if st, err := os.Stat(matches[i]); err == nil && !st.IsDir() {
				return matches[i]
			}
		}
	}
	return ""
}

func (c *ScreenshotCapturer) probeLocalPageTitle(ctx context.Context, targetURL string) string {
	pctx, cancel := context.WithTimeout(ctx, 1500*time.Millisecond)
	defer cancel()

	req, err := http.NewRequestWithContext(pctx, http.MethodGet, targetURL, nil)
	if err != nil {
		return ""
	}
	client := &http.Client{
		Timeout: 1500 * time.Millisecond,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	resp, err := client.Do(req)
	if err != nil {
		return ""
	}
	defer func() { _ = resp.Body.Close() }()

	body, _ := io.ReadAll(io.LimitReader(resp.Body, 16<<10))
	if m := htmlTitleRe.FindSubmatch(body); m != nil {
		title := strings.Join(strings.Fields(strings.TrimSpace(string(m[1]))), " ")
		if len(title) > 60 {
			title = title[:57] + "..."
		}
		return title
	}
	return ""
}

func parseLoopbackURL(raw, expectedScheme string) (*url.URL, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return nil, err
	}
	if u.Scheme != expectedScheme {
		return nil, fmt.Errorf("scheme must be %s", expectedScheme)
	}
	host := u.Hostname()
	if !isLoopbackHost(host) {
		return nil, fmt.Errorf("host %q is not loopback", host)
	}
	if u.Port() == "" {
		return nil, errors.New("port is required")
	}
	return u, nil
}

func isLoopbackHost(host string) bool {
	if host == "" {
		return false
	}
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func clampViewport(width, height int) (int, int) {
	if width <= 0 {
		width = defaultCaptureWidth
	}
	if height <= 0 {
		height = defaultCaptureHeight
	}
	if width < 320 {
		width = 320
	} else if width > 2560 {
		width = 2560
	}
	if height < 320 {
		height = 320
	} else if height > 2560 {
		height = 2560
	}
	return width, height
}
