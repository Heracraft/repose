package desktopd

import (
	"bytes"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

// generateSessionToken produces a 32-byte crypto-random hex bearer token (64 hex chars).
func generateSessionToken() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", fmt.Errorf("generate session token: %w", err)
	}
	return hex.EncodeToString(b), nil
}

// ValidateLoopbackAddr checks that addr resolves to a loopback TCP address
// (127.0.0.1, ::1, or localhost) and refuses any non-loopback bind address.
func ValidateLoopbackAddr(addr string) error {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return fmt.Errorf("invalid listen address %q: %w", addr, err)
	}
	if host == "" {
		return fmt.Errorf("listen address %q must bind explicitly to loopback (127.0.0.1 or [::1])", addr)
	}
	if strings.EqualFold(host, "localhost") {
		return nil
	}
	ip := net.ParseIP(host)
	if ip == nil || !ip.IsLoopback() {
		return fmt.Errorf("non-loopback bind address %q is refused", addr)
	}
	return nil
}

// TrustedDesktopOrigin is the Electron custom protocol origin of the Repose Desktop renderer.
const TrustedDesktopOrigin = "repose-app://desktop"

// normalizeAllowedOrigin validates and normalizes a configured CORS origin.
// Only TrustedDesktopOrigin or explicit loopback http(s) origins are accepted.
func normalizeAllowedOrigin(raw string) (string, bool) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", false
	}
	if trimmed == TrustedDesktopOrigin {
		return TrustedDesktopOrigin, true
	}
	u, err := url.Parse(trimmed)
	if err != nil || u.Host == "" {
		return "", false
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		return "", false
	}
	h := u.Hostname()
	if !strings.EqualFold(h, "localhost") {
		ip := net.ParseIP(h)
		if ip == nil || !ip.IsLoopback() {
			return "", false
		}
	}
	return scheme + "://" + u.Host, true
}

func buildAllowedOrigins(extra []string) map[string]struct{} {
	allowed := map[string]struct{}{
		TrustedDesktopOrigin: {},
	}
	for _, raw := range extra {
		if norm, ok := normalizeAllowedOrigin(raw); ok {
			allowed[norm] = struct{}{}
		}
	}
	return allowed
}

// isAllowedOrigin reports whether an HTTP Origin header is permitted to call
// desktopd. Empty Origin (non-browser / native IPC) is allowed; browser origins
// must match TrustedDesktopOrigin or an explicitly configured dev origin.
func isAllowedOrigin(origin string, allowed map[string]struct{}) bool {
	if origin == "" {
		return true
	}
	_, ok := allowed[origin]
	return ok
}

// isWebSocketUpgrade reports whether r is a WebSocket upgrade request.
func isWebSocketUpgrade(r *http.Request) bool {
	return strings.EqualFold(r.Header.Get("Upgrade"), "websocket")
}

// authMiddleware enforces strict Origin allowlist rejection (403) and constant-time
// bearer token verification (401) on all /desktop/v1/* routes.
func authMiddleware(token string, allowedOrigins []string, next http.Handler) http.Handler {
	tokenBytes := []byte(token)
	bearerUpper := []byte("Bearer " + token)
	bearerLower := []byte("bearer " + token)
	allowed := buildAllowedOrigins(allowedOrigins)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if origin := r.Header.Get("Origin"); origin != "" {
			if !isAllowedOrigin(origin, allowed) {
				writeError(w, http.StatusForbidden, "forbidden", "Origin is not allowed.", nil)
				return
			}
			w.Header().Set("Access-Control-Allow-Origin", origin)
			w.Header().Set("Access-Control-Expose-Headers", "ETag, Content-Disposition")
			w.Header().Set("Vary", "Origin")
		}

		if r.Method == http.MethodOptions {
			w.Header().Set("Access-Control-Allow-Methods", "GET, POST, PUT, PATCH, DELETE, OPTIONS")
			w.Header().Set("Access-Control-Allow-Headers", "Authorization, Content-Type, If-None-Match")
			w.Header().Set("Access-Control-Max-Age", "86400")
			w.WriteHeader(http.StatusNoContent)
			return
		}

		authorized := false
		if authz := r.Header.Get("Authorization"); authz != "" {
			if len(authz) == len(bearerUpper) {
				if subtle.ConstantTimeCompare([]byte(authz), bearerUpper) == 1 ||
					subtle.ConstantTimeCompare([]byte(authz), bearerLower) == 1 {
					authorized = true
				}
			}
		}
		// Allow ?token= fallback for WebSocket upgrades (and SSE EventSource if needed).
		if !authorized && (isWebSocketUpgrade(r) || r.URL.Path == "/desktop/v1/events") {
			if presented := r.URL.Query().Get("token"); len(presented) > 0 &&
				subtle.ConstantTimeCompare([]byte(presented), tokenBytes) == 1 {
				authorized = true
			}
		}

		if !authorized {
			writeError(w, http.StatusUnauthorized, "unauthenticated", "Missing or invalid bearer token.", nil)
			return
		}

		next.ServeHTTP(w, r)
	})
}

// sanitizeWorkspaceProxyResponse strips upstream Set-Cookie and Access-Control-*
// headers so authMiddleware remains the sole authority for desktopd CORS headers
// and never emits duplicate Access-Control-Allow-Origin values.
func sanitizeWorkspaceProxyResponse(resp *http.Response) error {
	if resp == nil || resp.Header == nil {
		return nil
	}
	sanitizeWorkspaceProxyHeaders(resp.Header)
	return nil
}

func sanitizeWorkspaceProxyHeaders(h http.Header) {
	for k := range h {
		lower := strings.ToLower(k)
		if lower == "set-cookie" || strings.HasPrefix(lower, "access-control-") {
			delete(h, k)
		}
	}
}

// DefaultSocketPath returns the default Unix domain socket path per
// docs/interfaces/desktop-daemon.md §1.
func DefaultSocketPath() string {
	if xdg := strings.TrimSpace(os.Getenv("XDG_RUNTIME_DIR")); xdg != "" {
		return filepath.Join(xdg, "repose", "desktopd.sock")
	}
	return fmt.Sprintf("/tmp/repose-desktopd-%d.sock", os.Getuid())
}

// ListenUnixSocket creates a mode-0600 Unix domain socket inside a mode-0700
// parent directory. Stale sockets returning ECONNREFUSED are unlinked and
// replaced; a live socket returns an error.
func ListenUnixSocket(socketPath string) (net.Listener, error) {
	if socketPath == "" {
		return nil, errors.New("socket path is empty")
	}
	if err := os.MkdirAll(filepath.Dir(socketPath), 0o700); err != nil {
		return nil, fmt.Errorf("create socket directory: %w", err)
	}
	if st, err := os.Lstat(socketPath); err == nil {
		if st.Mode()&os.ModeSocket == 0 {
			return nil, fmt.Errorf("socket path %s exists and is not a Unix socket", socketPath)
		}
		conn, dialErr := net.DialTimeout("unix", socketPath, 300*time.Millisecond)
		if dialErr == nil {
			_ = conn.Close()
			return nil, fmt.Errorf("socket %s is already active", socketPath)
		}
		if errors.Is(dialErr, syscall.ECONNREFUSED) || errors.Is(dialErr, os.ErrNotExist) {
			if rmErr := os.Remove(socketPath); rmErr != nil && !errors.Is(rmErr, os.ErrNotExist) {
				return nil, fmt.Errorf("remove stale socket %s: %w", socketPath, rmErr)
			}
		} else {
			return nil, fmt.Errorf("probe existing socket %s: %w", socketPath, dialErr)
		}
	}
	ln, err := net.Listen("unix", socketPath)
	if err != nil {
		return nil, fmt.Errorf("listen unix %s: %w", socketPath, err)
	}
	if err := os.Chmod(socketPath, 0o600); err != nil {
		_ = ln.Close()
		_ = os.Remove(socketPath)
		return nil, fmt.Errorf("chmod socket 0600: %w", err)
	}
	return ln, nil
}

// ---------- JSON Response Helpers ----------

var jsonBufPool = sync.Pool{
	New: func() any {
		return bytes.NewBuffer(make([]byte, 0, 2048))
	},
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	buf := jsonBufPool.Get().(*bytes.Buffer)
	buf.Reset()
	enc := json.NewEncoder(buf)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(v)

	h := w.Header()
	h.Set("Content-Type", "application/json; charset=utf-8")
	h.Set("Cache-Control", "no-store")
	h.Set("Content-Length", strconv.Itoa(buf.Len()))
	w.WriteHeader(status)
	_, _ = w.Write(buf.Bytes())

	// Cap pooled buffer size so one huge response never pins RAM indefinitely.
	if buf.Cap() <= 64<<10 {
		jsonBufPool.Put(buf)
	}
}

func writeError(w http.ResponseWriter, status int, code, msg string, detail map[string]any) {
	writeJSON(w, status, ErrorEnvelope{
		Error: ErrorBody{
			Code:    code,
			Message: msg,
			Detail:  detail,
		},
	})
}

// decodeJSONBody reads an optional or required JSON body up to 2 MiB.
func decodeJSONBody(r *http.Request, dst any, optional bool) error {
	if r.Body == nil {
		if optional {
			return nil
		}
		return errors.New("request body is required")
	}
	data, err := io.ReadAll(io.LimitReader(r.Body, 2<<20))
	if err != nil {
		return err
	}
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 {
		if optional {
			return nil
		}
		return errors.New("request body is empty")
	}
	return json.Unmarshal(trimmed, dst)
}
