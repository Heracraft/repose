package workspace

import (
	"bytes"
	"encoding/json"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// loginServer is a whole Server over a loginRig: the routes, the request log
// and the event stream as the daemon serves them, with the fake CLIs.
type loginServer struct {
	*loginRig
	srv        *Server
	ts         *httptest.Server
	base       string
	threadsDir string

	respMu    sync.Mutex
	responses []string
}

func newLoginServer(t *testing.T, extraEnv ...string) *loginServer {
	t.Helper()
	rig := newLoginRig(t, extraEnv...)
	threads := t.TempDir()
	srv := NewServer(Config{
		HomeDir:              rig.home,
		RepoRoot:             t.TempDir(),
		ThreadsDir:           threads,
		AttachmentDir:        t.TempDir(),
		Mode:                 "hosted",
		NoGuestdRelay:        true,
		AgentLoginTmuxSocket: rig.socket,
		Logger:               slog.New(slog.NewJSONHandler(rig.logs, &slog.HandlerOptions{Level: slog.LevelDebug})),
	})
	// The server's own manager would run the real CLIs of this machine. Put
	// the rig's in its place, on the server's event stream.
	srv.agentLogins.Close()
	rig.m.broker = srv.broker
	rig.m.machine = srv.fleet.LocalSlug()
	rig.m.onLoggedIn = srv.afterAgentLogin
	srv.agentLogins = rig.m
	ch, unsub := srv.broker.Subscribe()
	collected := make(chan struct{})
	go func() {
		defer close(collected)
		for ev := range ch {
			rig.evMu.Lock()
			rig.events = append(rig.events, ev)
			rig.evMu.Unlock()
		}
	}()
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(func() {
		ts.Close()
		srv.Close()
		unsub()
		<-collected
	})
	return &loginServer{
		loginRig:   rig,
		srv:        srv,
		ts:         ts,
		base:       ts.URL + "/api/v1/machines/" + srv.fleet.LocalSlug() + "/agent-logins",
		threadsDir: threads,
	}
}

type loginResponse struct {
	status int
	body   string
	Agent  AgentLoginEntry `json:"agent"`
	Joined bool            `json:"joined"`
	Code   string          `json:"code"`
	Error  string          `json:"error"`
}

func (s *loginServer) do(method, path, body string) loginResponse {
	s.t.Helper()
	req, err := http.NewRequest(method, s.base+path, strings.NewReader(body))
	if err != nil {
		s.t.Fatal(err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		s.t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		s.t.Fatal(err)
	}
	out := loginResponse{status: resp.StatusCode, body: string(raw)}
	_ = json.Unmarshal(raw, &out)
	s.respMu.Lock()
	s.responses = append(s.responses, method+" "+path+" "+string(raw))
	s.respMu.Unlock()
	return out
}

func (s *loginServer) postCode(agent AgentKind, attemptID, code string) loginResponse {
	body, err := json.Marshal(map[string]string{"attempt_id": attemptID, "code": code})
	if err != nil {
		s.t.Fatal(err)
	}
	return s.do(http.MethodPost, "/"+string(agent)+"/attempt/code", string(body))
}

func (s *loginServer) waitHTTP(agent AgentKind, within time.Duration, ok func(*AgentLoginAttempt) bool) loginResponse {
	s.t.Helper()
	deadline := time.Now().Add(within)
	for {
		r := s.do(http.MethodGet, "/"+string(agent), "")
		if r.Agent.Attempt != nil && ok(r.Agent.Attempt) {
			return r
		}
		if time.Now().After(deadline) {
			s.t.Fatalf("%s did not get there within %s: %s", agent, within, r.body)
		}
		time.Sleep(40 * time.Millisecond)
	}
}

func attemptIn(states ...string) func(*AgentLoginAttempt) bool {
	return func(a *AgentLoginAttempt) bool {
		for _, st := range states {
			if a.State == st {
				return true
			}
		}
		return false
	}
}

func TestAgentLoginRoutes(t *testing.T) {
	t.Parallel()
	s := newLoginServer(t, "FAKE_LOGIN_DEVICE_AFTER=never")

	list := s.do(http.MethodGet, "", "")
	var listed struct {
		Agents []AgentLoginEntry `json:"agents"`
	}
	if err := json.Unmarshal([]byte(list.body), &listed); err != nil || list.status != 200 || len(listed.Agents) != 6 {
		t.Fatalf("list: %d %s", list.status, list.body)
	}
	if listed.Agents[0].Agent != AgentClaude || listed.Agents[1].Agent != AgentCodex || listed.Agents[2].Agent != AgentAgy {
		t.Errorf("list order: %s", list.body)
	}

	// Another machine, and an agent that does not exist.
	other, err := http.Get(s.ts.URL + "/api/v1/machines/not-this-machine/agent-logins")
	if err != nil {
		t.Fatal(err)
	}
	_ = other.Body.Close()
	if other.StatusCode != 404 {
		t.Errorf("another machine: %d, want 404", other.StatusCode)
	}
	for _, r := range []loginResponse{
		s.do(http.MethodGet, "/nope", ""),
		s.do(http.MethodPost, "/nope/attempt", "{}"),
		s.do(http.MethodPost, "/nope/attempt/code", `{"attempt_id":"a","code":"b"}`),
		s.do(http.MethodDelete, "/nope/attempt", ""),
	} {
		if r.status != 404 || r.Code != "unknown_agent" {
			t.Errorf("unknown agent: %d %s", r.status, r.body)
		}
	}

	if s.srv.HasBusyWork() || s.srv.LiveAgentLogins() != 0 {
		t.Fatal("busy before any attempt")
	}
	started := s.do(http.MethodPost, "/codex/attempt", "")
	if started.status != 200 || started.Joined || started.Agent.Attempt == nil || started.Agent.Attempt.State != attemptAwaitingUser {
		t.Fatalf("start: %d %s", started.status, started.body)
	}
	if started.Agent.Attempt.URL != codexDeviceURL || started.Agent.Attempt.DeviceCode == "" {
		t.Errorf("start answer lacks the URL or the device code: %s", started.body)
	}
	// A live attempt holds off a hot-swap drain and an idle exit.
	if !s.srv.HasBusyWork() || !s.srv.HasActiveWork() || s.srv.LiveAgentLogins() != 1 {
		t.Error("a live attempt is not busy work")
	}
	// guestd decides from /health whether to swap the binary, and reads
	// pty_sessions for it; a guestd older than this feature knows no other
	// field. Without this it would swap, time out and stop the unit.
	health := func() HealthResponse {
		t.Helper()
		resp, err := http.Get(s.ts.URL + "/api/v1/health")
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = resp.Body.Close() }()
		var h HealthResponse
		if err := json.NewDecoder(resp.Body).Decode(&h); err != nil {
			t.Fatal(err)
		}
		return h
	}
	if h := health(); h.AgentLogins != 1 || h.PTYSessions != 1 {
		t.Errorf("health during an attempt: agent_logins %d pty_sessions %d, want 1 and 1", h.AgentLogins, h.PTYSessions)
	}
	joined := s.do(http.MethodPost, "/codex/attempt", `{"method":"device_code"}`)
	if joined.status != 200 || !joined.Joined || joined.Agent.Attempt.ID != started.Agent.Attempt.ID {
		t.Errorf("second start: %d %s", joined.status, joined.body)
	}
	// The list shows the attempt and never the URL or the device code.
	list = s.do(http.MethodGet, "", "")
	if !strings.Contains(list.body, started.Agent.Attempt.ID) || strings.Contains(list.body, codexDeviceURL) || strings.Contains(list.body, started.Agent.Attempt.DeviceCode) {
		t.Errorf("list during an attempt: %s", list.body)
	}
	if r := s.postCode(AgentCodex, started.Agent.Attempt.ID, "abc"); r.status != 409 || r.Code != "not_awaiting_code" {
		t.Errorf("code for a device flow: %d %s", r.status, r.body)
	}
	if r := s.postCode(AgentClaude, "nothing", "abc"); r.status != 409 || r.Code != "no_attempt" {
		t.Errorf("code with no attempt: %d %s", r.status, r.body)
	}
	if r := s.do(http.MethodPost, "/claude/attempt/code", `{"attempt_id":"a","code":"`+strings.Repeat("a", 5000)+`"}`); r.status != 413 {
		t.Errorf("a 5 KB body: %d %s", r.status, r.body)
	}
	if r := s.do(http.MethodPost, "/claude/attempt/code", `{"attempt_id":`); r.status != 400 {
		t.Errorf("broken JSON: %d %s", r.status, r.body)
	}
	cancelled := s.do(http.MethodDelete, "/codex/attempt", "")
	if cancelled.status != 200 || cancelled.Agent.Attempt.State != attemptCancelled {
		t.Errorf("cancel: %d %s", cancelled.status, cancelled.body)
	}
	if again := s.do(http.MethodDelete, "/codex/attempt", ""); again.status != 200 {
		t.Errorf("cancel with nothing live: %d %s", again.status, again.body)
	}
	if s.srv.HasBusyWork() {
		t.Error("still busy after the cancel")
	}
	if h := health(); h.AgentLogins != 0 || h.PTYSessions != 0 {
		t.Errorf("health after the cancel: agent_logins %d pty_sessions %d", h.AgentLogins, h.PTYSessions)
	}
	if got := list.status; got != 200 {
		t.Errorf("list status %d", got)
	}
	if cc := s.do(http.MethodGet, "", ""); !strings.Contains(cc.body, `"state":"cancelled"`) {
		t.Errorf("the kept attempt is not in the list: %s", cc.body)
	}
}

// Canary markers. Each is a value that must reach the person (the URL, the
// device code) or the CLI (the pasted code) and nothing else.
const (
	canaryURLToken   = "CANARYurl7f3a9c1e5b2d4f6a8c0e1b3d5f7a9c2e4b6"
	canaryDeviceCode = "CNRY-D3V1C"
	canaryCutOffCode = "canary-cut-off-code-41c7"
	canaryWrongCode  = "canary-wrong#code-9d2e"
	canaryGoodCode   = "GOOD-canary#code-5e8b"
	canaryAgyWrong   = "canary-agy-wrong-77aa"
	canaryAgyGood    = "GOOD-canary-agy-3c1d"
	canaryBadBody    = "canary-in-a-broken-body-c0de"
	// The fake `claude auth status` prints these two beside loggedIn.
	canaryStatusEmail = "status-canary-email@fake.invalid"
	canaryStatusOrg   = "status-canary-org"
)

var canaryCodeMarkers = []string{canaryCutOffCode, canaryWrongCode, canaryGoodCode, canaryAgyWrong, canaryAgyGood, canaryBadBody, canaryStatusEmail, canaryStatusOrg}
var canaryShownMarkers = []string{canaryURLToken, canaryDeviceCode}

// argvWatch reads the argv of every process the manager started, on a short
// timer, and remembers any marker it sees, so a code that passed through an
// argv for a moment is still caught. The manager's processes are the ones
// whose environment holds the rig's TMUX_TMPDIR: tmux, its server, the panes
// and the status commands all inherit it.
type argvWatch struct {
	stop chan struct{}
	done chan struct{}
	mu   sync.Mutex
	seen int
	hits []string
}

func watchArgv(envMark string, markers []string) *argvWatch {
	w := &argvWatch{stop: make(chan struct{}), done: make(chan struct{})}
	go func() {
		defer close(w.done)
		for {
			select {
			case <-w.stop:
				return
			default:
			}
			entries, _ := os.ReadDir("/proc")
			for _, ent := range entries {
				name := ent.Name()
				if name == "" || name[0] < '0' || name[0] > '9' {
					continue
				}
				environ, err := os.ReadFile("/proc/" + name + "/environ")
				if err != nil || !bytes.Contains(environ, []byte(envMark)) {
					continue
				}
				raw, err := os.ReadFile("/proc/" + name + "/cmdline")
				if err != nil {
					continue
				}
				w.mu.Lock()
				w.seen++
				for _, m := range markers {
					if bytes.Contains(raw, []byte(m)) {
						w.hits = append(w.hits, m+" in the argv of "+string(bytes.SplitN(raw, []byte{0}, 2)[0]))
					}
				}
				w.mu.Unlock()
			}
			time.Sleep(2 * time.Millisecond)
		}
	}()
	return w
}

func (w *argvWatch) finish() (seen int, hits []string) {
	close(w.stop)
	<-w.done
	return w.seen, w.hits
}

func filesHolding(t *testing.T, root string, markers []string) []string {
	t.Helper()
	var hits []string
	_ = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !d.Type().IsRegular() {
			return nil
		}
		raw, rerr := os.ReadFile(path)
		if rerr != nil {
			return nil
		}
		for _, m := range markers {
			if bytes.Contains(raw, []byte(m)) {
				hits = append(hits, m+" in "+path)
			}
		}
		return nil
	})
	return hits
}

// TestAgentLoginCanary runs every flow with marker values and then looks for
// them everywhere they must not be: the daemon's log, HTTP error bodies, the
// list route, SSE events, files, tmux buffers, tmux panes and process argv.
func TestAgentLoginCanary(t *testing.T) {
	requireTmux(t)
	all := append(append([]string{}, canaryCodeMarkers...), canaryShownMarkers...)
	s := newLoginServer(t,
		"FAKE_LOGIN_URL_TOKEN="+canaryURLToken,
		"FAKE_LOGIN_DEVICE_CODE="+canaryDeviceCode,
		"FAKE_LOGIN_DEVICE_AFTER=1",
	)
	var argv *argvWatch
	if _, err := os.Stat("/proc/self/environ"); err == nil {
		argv = watchArgv("TMUX_TMPDIR="+s.sockDir, all)
	}
	buffersLeft := func(when string) {
		t.Helper()
		if out := strings.TrimSpace(s.tmux("list-buffers")); out != "" && !strings.Contains(out, "no server") {
			t.Errorf("tmux buffers %s: %d bytes of listing", when, len(out))
		}
	}

	// The status command runs before any attempt, for the list.
	s.do(http.MethodGet, "", "")

	// Claude Code: a cut-off code the CLI refuses by itself, then a good one.
	start := s.do(http.MethodPost, "/claude/attempt", "{}")
	if start.Agent.Attempt == nil || !strings.Contains(start.Agent.Attempt.URL, canaryURLToken) {
		t.Fatalf("the marker URL did not reach the person: %s", start.body)
	}
	id := start.Agent.Attempt.ID
	if r := s.postCode(AgentClaude, id, canaryCutOffCode); r.status != 202 {
		t.Fatalf("cut-off code: %d %s", r.status, r.body)
	}
	buffersLeft("after the cut-off code")
	again := s.waitHTTP(AgentClaude, 6*time.Second, func(a *AgentLoginAttempt) bool {
		return a.State == attemptAwaitingUser && a.LastError == loginLastErrCodeIncomplete
	})
	if !strings.Contains(again.Agent.Attempt.URL, canaryURLToken) {
		t.Errorf("no URL after the re-prompt: %s", again.body)
	}
	// Refusals on the way: a wrong attempt id, a code that breaks the rule,
	// a body that is no JSON, and one that is too large.
	if r := s.postCode(AgentClaude, "000000000000", canaryGoodCode); r.status != 409 {
		t.Errorf("wrong attempt id: %d", r.status)
	}
	if r := s.postCode(AgentClaude, id, canaryBadBody+"\nsecond line"); r.status != 400 {
		t.Errorf("two-line code: %d", r.status)
	}
	if r := s.do(http.MethodPost, "/claude/attempt/code", `{"attempt_id":"`+id+`","code":"`+canaryBadBody); r.status != 400 {
		t.Errorf("broken body: %d", r.status)
	}
	if r := s.do(http.MethodPost, "/claude/attempt/code", `{"attempt_id":"`+id+`","code":"`+canaryBadBody+strings.Repeat("a", 5000)+`"}`); r.status != 413 {
		t.Errorf("large body: %d", r.status)
	}
	if r := s.postCode(AgentClaude, id, canaryGoodCode); r.status != 202 {
		t.Fatalf("good code: %d %s", r.status, r.body)
	}
	buffersLeft("after the good code")
	if r := s.waitHTTP(AgentClaude, 8*time.Second, attemptIn(attemptDone, attemptFailed)); r.Agent.Attempt.State != attemptDone {
		t.Fatalf("claude ended %s %q", r.Agent.Attempt.State, r.Agent.Attempt.ErrorCode)
	}

	// Claude Code again: a code its server refuses.
	start = s.do(http.MethodPost, "/claude/attempt", "{}")
	if r := s.postCode(AgentClaude, start.Agent.Attempt.ID, canaryWrongCode); r.status != 202 {
		t.Fatalf("wrong code: %d %s", r.status, r.body)
	}
	if r := s.waitHTTP(AgentClaude, 8*time.Second, attemptIn(attemptDone, attemptFailed)); r.Agent.Attempt.ErrorCode != loginErrCodeRejected {
		t.Fatalf("claude ended %s %q", r.Agent.Attempt.State, r.Agent.Attempt.ErrorCode)
	}

	// Codex: the device code is shown, nothing is pasted.
	start = s.do(http.MethodPost, "/codex/attempt", "{}")
	if start.Agent.Attempt == nil || start.Agent.Attempt.DeviceCode != canaryDeviceCode {
		t.Fatalf("the marker device code did not reach the person: %s", start.body)
	}
	if r := s.waitHTTP(AgentCodex, 8*time.Second, attemptIn(attemptDone, attemptFailed)); r.Agent.Attempt.State != attemptDone {
		t.Fatalf("codex ended %s %q", r.Agent.Attempt.State, r.Agent.Attempt.ErrorCode)
	}

	// Antigravity CLI: a refused code, a cancelled attempt, then a good code.
	start = s.do(http.MethodPost, "/agy/attempt", "{}")
	if start.Agent.Attempt == nil || !strings.Contains(start.Agent.Attempt.URL, canaryURLToken) {
		t.Fatalf("the marker URL did not reach the person: %s", start.body)
	}
	if r := s.postCode(AgentAgy, start.Agent.Attempt.ID, canaryAgyWrong); r.status != 202 {
		t.Fatalf("agy wrong code: %d %s", r.status, r.body)
	}
	if r := s.waitHTTP(AgentAgy, 8*time.Second, attemptIn(attemptDone, attemptFailed)); r.Agent.Attempt.ErrorCode != loginErrCodeRejected {
		t.Fatalf("agy ended %s %q", r.Agent.Attempt.State, r.Agent.Attempt.ErrorCode)
	}
	s.do(http.MethodPost, "/agy/attempt", "{}")
	s.do(http.MethodDelete, "/agy/attempt", "")
	start = s.do(http.MethodPost, "/agy/attempt", "{}")
	if r := s.postCode(AgentAgy, start.Agent.Attempt.ID, canaryAgyGood); r.status != 202 {
		t.Fatalf("agy good code: %d %s", r.status, r.body)
	}
	buffersLeft("after agy's code")
	if r := s.waitHTTP(AgentAgy, 8*time.Second, attemptIn(attemptDone, attemptFailed)); r.Agent.Attempt.State != attemptDone {
		t.Fatalf("agy ended %s %q", r.Agent.Attempt.State, r.Agent.Attempt.ErrorCode)
	}
	s.do(http.MethodGet, "", "")
	time.Sleep(150 * time.Millisecond)

	// 1. The daemon's log: the request log and the agent_login lines.
	logs := s.logs.String()
	if !strings.Contains(logs, `"msg":"agent_login"`) || !strings.Contains(logs, `"msg":"http"`) {
		t.Fatalf("the log lacks the lines this test reads: %d bytes", len(logs))
	}
	for _, m := range all {
		if strings.Contains(logs, m) {
			t.Errorf("LEAK: %s is in the daemon's log", m)
		}
	}
	// 2. SSE events.
	events := s.eventsJSON()
	if !strings.Contains(events, agentLoginEventType) {
		t.Fatal("no agent_login.updated event was published")
	}
	for _, m := range all {
		if strings.Contains(events, m) {
			t.Errorf("LEAK: %s is in an SSE event", m)
		}
	}
	// 3. HTTP answers. A pasted code is in none. The URL and the device code
	// are in the attempt of a single-agent answer and nowhere else: never in
	// the list, never in an error.
	s.respMu.Lock()
	for _, resp := range s.responses {
		for _, m := range canaryCodeMarkers {
			if strings.Contains(resp, m) {
				t.Errorf("LEAK: %s is in an HTTP answer: %.80s", m, resp)
			}
		}
		// Drop url and device_code from a waiting attempt of a single-agent
		// answer, then look at everything that is left.
		body := resp[strings.Index(resp, " {")+1:]
		stripped := body
		var parsed map[string]any
		if json.Unmarshal([]byte(body), &parsed) == nil {
			if agent, ok := parsed["agent"].(map[string]any); ok && parsed["error"] == nil && parsed["agents"] == nil {
				if attempt, ok := agent["attempt"].(map[string]any); ok && attempt["state"] == attemptAwaitingUser {
					delete(attempt, "url")
					delete(attempt, "device_code")
				}
			}
			rest, err := json.Marshal(parsed)
			if err != nil {
				t.Fatal(err)
			}
			stripped = string(rest)
		}
		for _, m := range canaryShownMarkers {
			if strings.Contains(stripped, m) {
				t.Errorf("LEAK: %s is in an HTTP answer outside a waiting attempt's url and device_code: %.80s", m, resp)
			}
		}
	}
	s.respMu.Unlock()
	// 4. Files: the thread store, HOME (the guest's URL helper would write
	// ~/.cache/repose/open-urls there), and tmux's socket directory.
	for _, root := range []string{s.threadsDir, s.home, s.sockDir} {
		for _, hit := range filesHolding(t, root, all) {
			t.Errorf("LEAK on disk: %s", hit)
		}
	}
	// 5. tmux: no buffer, and no pane that still shows an echoed code.
	buffersLeft("at the end")
	if out := s.tmux("list-sessions", "-F", "#{session_name}"); strings.Contains(out, "login-") {
		t.Errorf("a login pane outlived its attempt: %s", strings.TrimSpace(out))
	}
	// 6. argv of every process that ran meanwhile.
	if argv != nil {
		seen, hits := argv.finish()
		if seen < 20 {
			t.Errorf("the argv watch read %d processes of the manager, want it to have seen the flows", seen)
		}
		for _, hit := range hits {
			t.Errorf("LEAK: %s", hit)
		}
	}
}
