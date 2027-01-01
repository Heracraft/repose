package desktopd

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/heracraft/repose/internal/cli"
)

// The control relay (DECISIONS I-2624). Workspace's New machine dialog is the
// dashboard's form, and that form reads the account and makes the machine
// through the control plane's own routes. In Repose Desktop the daemon holds
// the login, so the daemon sends those requests. controlRoutes is every
// route it sends; a request for anything else is refused in this process and
// never reaches the api.

const (
	controlRelayTimeout = 30 * time.Second
	controlRelayMaxBody = 16 << 10
	// Triggers carry up to 64 KiB inline prompts plus JSON metadata (I-2771).
	controlRelayTriggerMaxBody = 128 << 10
	// Voice transcribe carries a base64-encoded WAV up to 16 MiB raw (~22 MiB JSON; I-2819).
	controlRelayVoiceMaxBody = 24 << 20
	controlRelayVoiceTimeout = 70 * time.Second
	controlRelayWarmTimeout  = 90 * time.Second
	controlRelayMaxReply     = 4 << 20
	// How long a machine made through the relay can be taken back through it.
	controlTakeBackWindow = 10 * time.Minute
	controlTakeBackMax    = 64
)

type controlRoute struct {
	method string
	path   *regexp.Regexp
	// query forwards the request's query string; the other routes take none.
	query bool
	// body forwards a JSON body of at most maxBody (default controlRelayMaxBody) bytes.
	body    bool
	maxBody int64
	timeout time.Duration
}

const (
	controlProjectID   = `[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}`
	controlTriggerName = `[a-z0-9][a-z0-9-]{0,31}`
)

var (
	controlProjectsPath    = regexp.MustCompile(`^projects$`)
	controlProjectPath     = regexp.MustCompile(`^projects/(` + controlProjectID + `)$`)
	controlTrialPath       = regexp.MustCompile(`^billing/cloud-trial$`)
	controlTriggersPath    = regexp.MustCompile(`^projects/` + controlProjectID + `/triggers$`)
	controlTriggerPath     = regexp.MustCompile(`^projects/` + controlProjectID + `/triggers/` + controlTriggerName + `$`)
	controlTriggerFirePath = regexp.MustCompile(`^projects/` + controlProjectID + `/triggers/` + controlTriggerName + `/fire$`)
	controlTriggerRunsPath = regexp.MustCompile(`^projects/` + controlProjectID + `/trigger-runs$`)
	controlWebhooksPath    = regexp.MustCompile(`^projects/` + controlProjectID + `/webhooks$`)
	controlWebhookPath     = regexp.MustCompile(`^projects/` + controlProjectID + `/webhooks/` + controlTriggerName + `$`)
	controlWebhookRotPath  = regexp.MustCompile(`^projects/` + controlProjectID + `/webhooks/` + controlTriggerName + `/rotate$`)
	controlHostVoicePath   = regexp.MustCompile(`^hosts/` + controlProjectID + `/voice$`)
	controlVoiceStatusPath = regexp.MustCompile(`^voice/status$`)
	controlVoiceWarmPath   = regexp.MustCompile(`^voice/warm$`)
	controlVoiceTransPath  = regexp.MustCompile(`^voice/transcribe$`)

	controlRoutes = []controlRoute{
		{method: http.MethodGet, path: regexp.MustCompile(`^me$`)},
		{method: http.MethodGet, path: regexp.MustCompile(`^billing$`)},
		{method: http.MethodGet, path: controlProjectsPath},
		{method: http.MethodGet, path: regexp.MustCompile(`^hosts$`)},
		{method: http.MethodPut, path: controlHostVoicePath, body: true},
		{method: http.MethodGet, path: controlVoiceStatusPath},
		{method: http.MethodPost, path: controlVoiceWarmPath, body: true, timeout: controlRelayWarmTimeout},
		{method: http.MethodPost, path: controlVoiceTransPath, body: true, maxBody: controlRelayVoiceMaxBody, timeout: controlRelayVoiceTimeout},
		{method: http.MethodGet, path: regexp.MustCompile(`^connectors/github/repos$`), query: true},
		{method: http.MethodPost, path: controlProjectsPath, body: true},
		{method: http.MethodPost, path: controlTrialPath},
		// Only a machine this daemon made in the last controlTakeBackWindow
		// (controlLedger): the form takes back a machine that waits for an
		// offline host before it makes the same one on repose's servers.
		{method: http.MethodDelete, path: controlProjectPath},
		// Control-plane triggers and webhooks (I-2771): Desktop Workspace reads
		// and writes the same control-plane triggers as Web Workspace, CLI, and Dashboard.
		{method: http.MethodGet, path: controlTriggersPath},
		{method: http.MethodGet, path: controlTriggerPath},
		{method: http.MethodPost, path: controlTriggersPath, body: true, maxBody: controlRelayTriggerMaxBody},
		{method: http.MethodDelete, path: controlTriggerPath},
		{method: http.MethodPost, path: controlTriggerFirePath, body: true},
		{method: http.MethodGet, path: controlTriggerRunsPath, query: true},
		{method: http.MethodGet, path: controlWebhooksPath},
		{method: http.MethodPost, path: controlWebhooksPath, body: true},
		{method: http.MethodDelete, path: controlWebhookPath},
		{method: http.MethodPost, path: controlWebhookRotPath},
	}
)

// controlRouteFor returns the relayed route for a method and the path after
// /desktop/v1/control/, or false.
func controlRouteFor(method, rest string) (controlRoute, bool) {
	for _, rt := range controlRoutes {
		if rt.method == method && rt.path.MatchString(rest) {
			return rt, true
		}
	}
	return controlRoute{}, false
}

// controlLedger remembers the machines made through the relay, so the relay
// destroys those and no other.
type controlLedger struct {
	mu   sync.Mutex
	made map[string]time.Time
}

func (l *controlLedger) note(id string, now time.Time) {
	if id == "" {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.made == nil {
		l.made = make(map[string]time.Time)
	}
	for k, at := range l.made {
		if now.Sub(at) > controlTakeBackWindow {
			delete(l.made, k)
		}
	}
	if len(l.made) >= controlTakeBackMax {
		return
	}
	l.made[id] = now
}

func (l *controlLedger) has(id string, now time.Time) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	at, ok := l.made[id]
	return ok && now.Sub(at) <= controlTakeBackWindow
}

func (l *controlLedger) forget(id string) {
	l.mu.Lock()
	delete(l.made, id)
	l.mu.Unlock()
}

func (s *Server) handleControlRelay(w http.ResponseWriter, r *http.Request) {
	rest := r.PathValue("rest")
	rt, ok := controlRouteFor(r.Method, rest)
	if !ok {
		writeError(w, http.StatusNotFound, "not_found", "The desktop app does not relay this route.", nil)
		return
	}
	s.backend.RelayControl(w, r, rt, rest)
}

func (c *cloudBackend) RelayControl(w http.ResponseWriter, r *http.Request, rt controlRoute, rest string) {
	env, src := c.getEnv()
	if src == "none" || env == nil || env.Client == nil {
		writeError(w, http.StatusUnauthorized, "unauthenticated", "Not logged in.", nil)
		return
	}

	takeBack := ""
	if m := controlProjectPath.FindStringSubmatch(rest); m != nil && r.Method == http.MethodDelete {
		takeBack = m[1]
		if !c.controlMade.has(takeBack, time.Now()) {
			writeError(w, http.StatusForbidden, "forbidden", "The desktop app destroys only a machine it made in the last 10 minutes.", nil)
			return
		}
	}

	var body []byte
	if rt.body {
		maxBytes := rt.maxBody
		if maxBytes <= 0 {
			maxBytes = controlRelayMaxBody
		}
		raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxBytes))
		if err != nil {
			writeError(w, http.StatusBadRequest, "invalid_argument", "The request body is too large.", nil)
			return
		}
		body = raw
	}

	target := strings.TrimSuffix(env.Cfg.APIURL, "/") + "/" + rest
	if rt.query && r.URL.RawQuery != "" {
		target += "?" + r.URL.RawQuery
	}

	timeout := rt.timeout
	if timeout <= 0 {
		timeout = controlRelayTimeout
	}
	ctx, cancel := context.WithTimeout(r.Context(), timeout)
	defer cancel()
	client := &http.Client{Transport: c.wsWriteTransport}

	var (
		resp     *http.Response
		respBody []byte
	)
	// One retry with a fresh token when the api answers 401, as the CLI does.
	for attempt := 0; attempt < 2; attempt++ {
		tok, err := cli.ClientAccessToken(ctx, env.Client, attempt > 0)
		if err != nil {
			writeHTTPError(w, mapCLIError(err))
			return
		}
		var rd io.Reader
		if rt.body {
			rd = bytes.NewReader(body)
		}
		req, err := http.NewRequestWithContext(ctx, r.Method, target, rd)
		if err != nil {
			writeError(w, http.StatusInternalServerError, "internal", "Could not build the request.", nil)
			return
		}
		req.Header.Set("Authorization", "Bearer "+tok)
		req.Header.Set("Accept", "application/json")
		if rt.body {
			req.Header.Set("Content-Type", "application/json")
		}
		resp, err = client.Do(req)
		if err != nil {
			if r.Context().Err() != nil {
				return
			}
			var netErr net.Error
			if errors.Is(err, context.DeadlineExceeded) || (errors.As(err, &netErr) && netErr.Timeout()) {
				writeError(w, http.StatusGatewayTimeout, "timeout", "The Repose API took too long to answer.", nil)
				return
			}
			writeError(w, http.StatusBadGateway, "upstream_unreachable", "Could not reach Repose API.", nil)
			return
		}
		respBody, err = io.ReadAll(io.LimitReader(resp.Body, controlRelayMaxReply))
		_ = resp.Body.Close()
		if err != nil {
			writeError(w, http.StatusBadGateway, "upstream_unreachable", "Could not read the Repose API's answer.", nil)
			return
		}
		if resp.StatusCode != http.StatusUnauthorized {
			break
		}
	}

	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		c.afterControlWrite(r.Method, rest, takeBack, respBody)
	}

	for _, h := range []string{"Retry-After", "X-Request-Id"} {
		if v := resp.Header.Get(h); v != "" {
			w.Header().Set(h, v)
		}
	}
	w.Header().Set("Cache-Control", "no-store")
	if len(respBody) > 0 {
		w.Header().Set("Content-Type", "application/json")
	}
	w.WriteHeader(resp.StatusCode)
	_, _ = w.Write(respBody)
}

// afterControlWrite keeps the daemon's own view of the account in step with a
// write that went through the relay: a new or destroyed machine reaches the
// fleet at once, and a started trial reaches health's plan.
func (c *cloudBackend) afterControlWrite(method, rest, takeBack string, respBody []byte) {
	switch {
	case method == http.MethodPost && controlProjectsPath.MatchString(rest):
		var made struct {
			ID   string `json:"id"`
			Slug string `json:"slug"`
		}
		_ = json.Unmarshal(respBody, &made)
		c.controlMade.note(made.ID, time.Now())
		c.invalidateMetadataCache()
		c.publishFleetSoon(made.Slug)
	case method == http.MethodDelete && takeBack != "":
		c.controlMade.forget(takeBack)
		c.invalidateMetadataCache()
		c.publishFleetSoon("")
	case method == http.MethodPost && controlTrialPath.MatchString(rest):
		c.cacheMu.Lock()
		c.meFetchedAt = time.Time{}
		c.cacheMu.Unlock()
	}
}

func (c *cloudBackend) publishFleetSoon(slug string) {
	c.bgWG.Add(1)
	go func() {
		defer c.bgWG.Done()
		ctx, cancel := context.WithTimeout(c.ctx, cloudMetadataTimeout)
		defer cancel()
		if fleet, err := c.fleetWithForce(ctx, true); err == nil {
			c.hub.Publish("fleet_updated", slug, fleet)
		}
	}()
}

func (d *demoBackend) RelayControl(w http.ResponseWriter, _ *http.Request, _ controlRoute, _ string) {
	writeError(w, http.StatusNotImplemented, "not_supported", "The demo has no repose account.", nil)
}

func (l *localBackend) RelayControl(w http.ResponseWriter, r *http.Request, rt controlRoute, rest string) {
	if strings.HasPrefix(rest, "voice/") {
		l.relayLocalVoice(w, r, rt, rest)
		return
	}
	writeError(w, http.StatusNotImplemented, "not_supported", "Local mode has no repose account.", nil)
}
