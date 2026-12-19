// Package relaymcp is `repose-mcp relay`: the platform MCP server
// `repose-agents` (DECISIONS I-1786) that gives every agent on a repose
// machine three tools, agents_list, agent_send and agent_wait. It speaks
// MCP over stdio to the agent that started it and forwards each call to
// guestd's agent relay on the hook socket, which names the caller from
// the socket's peer credentials. It keeps nothing; the text it carries is
// never logged.
package relaymcp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
	"syscall"
	"time"
)

// ServerName is the server's key in /etc/repose/mcp.json.
const ServerName = "repose-agents"

// protocol is the MCP revision answered when the client asks for none.
const protocol = "2025-06-18"

// WaitCap is agent_wait's limit for a client, below that client's own
// tool-call timeout, so a wait ends as `timeout` rather than as the
// client's error: Codex's default tool timeout is 60 s (tool_timeout_sec),
// Gemini CLI's 600 s (MCP_DEFAULT_TIMEOUT_MSEC), Claude Code and Antigravity
// allow longer calls (capped conservatively at 120 s). A client not measured
// gets 50 s.
func WaitCap(client string) time.Duration {
	c := strings.ToLower(client)
	switch {
	case strings.Contains(c, "gemini"):
		return 540 * time.Second
	case strings.Contains(c, "claude"), strings.Contains(c, "antigravity"), strings.Contains(c, "agy"):
		return 120 * time.Second
	}
	return 50 * time.Second
}

type msg struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method,omitempty"`
	Params  json.RawMessage `json:"params,omitempty"`
}

// TokenEnvVar is the environment variable repose-workspace sets for a
// thread's stdio repose-mcp relay child process (DECISIONS I-2340).
// Read once at startup and cleared from the environment immediately.
const TokenEnvVar = "REPOSE_RELAY_TOKEN"

// TokenHeader is the HTTP header carrying the per-thread Workspace capability
// token to guestd's hook socket. Never logged.
const TokenHeader = "X-Repose-Relay-Token"

// Server is one stdio session.
type Server struct {
	// Socket is guestd's hook socket.
	Socket string
	// Version is reported in serverInfo.
	Version string
	// Token is an optional per-thread Workspace capability token (I-2340).
	Token string

	out    io.Writer
	outMu  sync.Mutex
	client string
	http   *http.Client

	// calls are the tools/call requests in flight by id, so a
	// notifications/cancelled ends the one it names (an agent_wait the
	// client gave up on must not take the next event, cr-relay P2-1).
	callsMu sync.Mutex
	calls   map[string]context.CancelFunc
}

// Serve runs the session until stdin ends.
func (s *Server) Serve(stdin io.Reader, stdout io.Writer) error {
	s.out = stdout
	s.http = &http.Client{Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		var d net.Dialer
		return d.DialContext(ctx, "unix", s.Socket)
	}}}
	sc := bufio.NewScanner(stdin)
	sc.Buffer(make([]byte, 64<<10), 1<<20)
	var wg sync.WaitGroup
	for sc.Scan() {
		line := bytes.TrimSpace(sc.Bytes())
		if len(line) == 0 {
			continue
		}
		var m msg
		if json.Unmarshal(line, &m) != nil {
			s.write(map[string]any{"jsonrpc": "2.0", "id": nil, "error": map[string]any{"code": -32700, "message": "parse error"}})
			continue
		}
		if len(m.ID) == 0 || string(m.ID) == "null" {
			if m.Method == "notifications/cancelled" {
				s.cancel(m.Params)
			}
			continue // a notification: initialized, cancelled
		}
		if m.Method == "tools/call" {
			// A wait blocks; the session keeps answering meanwhile.
			ctx, cancel := context.WithCancel(context.Background())
			id := string(m.ID)
			s.callsMu.Lock()
			if s.calls == nil {
				s.calls = map[string]context.CancelFunc{}
			}
			s.calls[id] = cancel
			s.callsMu.Unlock()
			wg.Add(1)
			go func() {
				defer wg.Done()
				res := s.call(ctx, m.Params)
				s.callsMu.Lock()
				delete(s.calls, id)
				s.callsMu.Unlock()
				cancelled := ctx.Err() != nil
				cancel()
				if !cancelled {
					s.reply(m.ID, res) // a cancelled request gets no answer (MCP)
				}
			}()
			continue
		}
		s.handle(m)
	}
	// The client is gone: nothing will read an answer, so every call in
	// flight ends now, and guestd keeps what reached a wait (pass 4).
	s.callsMu.Lock()
	for _, c := range s.calls {
		c()
	}
	s.callsMu.Unlock()
	wg.Wait()
	return sc.Err()
}

// cancel ends the call notifications/cancelled names; guestd's relay
// then keeps any event that reached the wait for the next one.
func (s *Server) cancel(params json.RawMessage) {
	var p struct {
		RequestID json.RawMessage `json:"requestId"`
	}
	if json.Unmarshal(params, &p) != nil {
		return
	}
	s.callsMu.Lock()
	c := s.calls[string(p.RequestID)]
	s.callsMu.Unlock()
	if c != nil {
		c()
	}
}

func (s *Server) write(v any) {
	b, err := json.Marshal(v)
	if err != nil {
		return
	}
	s.outMu.Lock()
	defer s.outMu.Unlock()
	_, _ = s.out.Write(append(b, '\n'))
}

func (s *Server) reply(id json.RawMessage, result any) {
	s.write(map[string]any{"jsonrpc": "2.0", "id": id, "result": result})
}

func (s *Server) handle(m msg) {
	switch m.Method {
	case "initialize":
		var p struct {
			ProtocolVersion string `json:"protocolVersion"`
			ClientInfo      struct {
				Name string `json:"name"`
			} `json:"clientInfo"`
		}
		_ = json.Unmarshal(m.Params, &p)
		s.client = p.ClientInfo.Name
		v := p.ProtocolVersion
		if v == "" {
			v = protocol
		}
		s.reply(m.ID, map[string]any{
			"protocolVersion": v,
			"capabilities":    map[string]any{"tools": map[string]any{}},
			"serverInfo":      map[string]any{"name": ServerName, "version": s.Version},
		})
	case "ping":
		s.reply(m.ID, map[string]any{})
	case "tools/list":
		s.reply(m.ID, map[string]any{"tools": Tools()})
	default:
		s.write(map[string]any{"jsonrpc": "2.0", "id": m.ID, "error": map[string]any{"code": -32601, "message": "method not found"}})
	}
}

// Tools are the four relay tools' definitions.
func Tools() []map[string]any {
	str := func(desc string) map[string]any { return map[string]any{"type": "string", "description": desc} }
	boolean := func(desc string) map[string]any { return map[string]any{"type": "boolean", "description": desc} }
	return []map[string]any{
		{
			"name":        "agents_list",
			"description": "List coding agents and Workspace threads on this machine with their id, agent type, readable name, thread title, working dir, git branch, terminal (workspace/tmux/none), reach (workspace/typed/inbox/none), state (working/idle/needs_input), queued outbound count, and unread count on self.",
			"inputSchema": map[string]any{"type": "object", "properties": map[string]any{}},
		},
		{
			"name": "agent_send",
			"description": "Send a message or reply to another agent on this machine, or broadcast to \"@all\" or a list of targets. Delivered immediately when idle (including parked Workspace threads) or inside agent_wait; queued in FIFO order when busy (up to 16 per peer). " +
				"Replies and turn ends arrive via agent_wait or wake you when you end your turn. Reply 1-to-1 to a broadcast instead of re-broadcasting. For handoffs over 4 KB, write a file in the checkout and send its path.",
			"inputSchema": map[string]any{"type": "object", "required": []string{"text"}, "properties": map[string]any{
				"to":       str("peer id, 6+ char short id, name, thread_id, tmux pane (%N), unique dir/branch from agents_list, or \"@all\" to broadcast to all reachable peers"),
				"targets":  map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "optional list of peer targets for a group send (alternative to to; at most 8)"},
				"text":     str("the message, at most 3.8 KB"),
				"reply_to": str("optional msg_id of the incoming message you are replying to"),
				"msg_id":   str("optional idempotency key; a resend with the same msg_id is one message"),
			}},
		},
		{
			"name": "agent_wait",
			"description": "Receive the next reply, incoming peer message, turn end, question, or delivery update. Pass block=false for an immediate non-blocking inbox check. " +
				"For long peer tasks, prefer ending your turn instead of looping on timeout: the relay wakes you when the peer replies or finishes.",
			"inputSchema": map[string]any{"type": "object", "properties": map[string]any{
				"from":      str("optional; filter by peer id, short id, name, thread_id, pane, dir, or branch"),
				"timeout_s": map[string]any{"type": "integer", "description": "seconds to wait when blocking; capped for this client"},
				"block":     boolean("default true; set false to check unread messages without waiting"),
			}},
		},
		{
			"name": "agent_spawn",
			"description": "Start a new top-level Workspace thread on this machine. Omit prompt to open an idle thread. " +
				"Pass new_worktree=true to create an isolated git worktree first. Pass notify=true to hear via agent_wait or a wake when the first turn ends (off by default). Cannot exceed your own access_mode.",
			"inputSchema": map[string]any{"type": "object", "properties": map[string]any{
				"agent":        str("optional; claude, codex, agy, gemini, opencode, or pi (defaults to caller agent)"),
				"prompt":       str("optional initial task prompt, up to 16 KB; omit for an idle thread"),
				"title":        str("optional thread title (derived from prompt if omitted)"),
				"model":        str("optional model id (inherits caller model when same agent, else Workspace default)"),
				"effort":       str("optional reasoning effort: low, medium, high, or max"),
				"dir":          str("optional existing worktree name, branch, or directory path under /home/dev (defaults to caller directory; cannot combine with new_worktree)"),
				"new_worktree": boolean("optional; create a new isolated sibling git worktree before starting the thread"),
				"branch":       str("optional branch name when new_worktree=true (auto-generated if omitted)"),
				"base_branch":  str("optional base branch when new_worktree=true (defaults to current HEAD)"),
				"access_mode":  str("optional; plan, supervised, or full (defaults to caller access_mode; cannot exceed caller)"),
				"notify":       boolean("optional; default false. Set true to subscribe once to the first turn ending (ignored without prompt)"),
				"request_id":   str("optional idempotency key; retrying with the same request_id returns the same thread"),
			}},
		},
	}
}

// call runs one tool and returns its MCP result.
func (s *Server) call(ctx context.Context, params json.RawMessage) map[string]any {
	var p struct {
		Name      string          `json:"name"`
		Arguments json.RawMessage `json:"arguments"`
	}
	if json.Unmarshal(params, &p) != nil {
		return toolText("the call's arguments are not JSON", true)
	}
	if len(p.Arguments) == 0 {
		p.Arguments = json.RawMessage("{}")
	}
	switch p.Name {
	case "agents_list":
		return s.forward(ctx, http.MethodGet, "/relay/agents", nil, 15*time.Second)
	case "agent_send":
		return s.forward(ctx, http.MethodPost, "/relay/send", p.Arguments, 30*time.Second)
	case "agent_wait":
		var w struct {
			From     string `json:"from,omitempty"`
			TimeoutS int    `json:"timeout_s,omitempty"`
			Block    *bool  `json:"block,omitempty"`
		}
		_ = json.Unmarshal(p.Arguments, &w)
		limit := WaitCap(s.client)
		if w.Block != nil && !*w.Block {
			w.TimeoutS = 0
		} else if d := time.Duration(w.TimeoutS) * time.Second; d <= 0 || d > limit {
			w.TimeoutS = int(limit / time.Second)
		}
		body, _ := json.Marshal(w)
		res := s.forward(ctx, http.MethodPost, "/relay/wait", body, time.Duration(w.TimeoutS)*time.Second+15*time.Second)
		if res["restarted"] == true {
			// The connection broke under a wait: guestd restarted, and its
			// mailboxes and waiting messages went with it.
			return toolText("relay_restarted: the machine's relay restarted, and what was waiting for this agent was dropped; call agents_list to check peers", true)
		}
		return res
	case "agent_spawn":
		return s.forward(ctx, http.MethodPost, "/relay/spawn", p.Arguments, 45*time.Second)
	}
	return toolText(fmt.Sprintf("no tool %s; the tools are agents_list, agent_send, agent_wait and agent_spawn", p.Name), true)
}

func (s *Server) forward(parent context.Context, method, path string, body []byte, limit time.Duration) map[string]any {
	ctx, cancel := context.WithTimeout(parent, limit)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, method, "http://guestd"+path, bytes.NewReader(body))
	if err != nil {
		return toolText("the agent relay could not be reached", true)
	}
	req.Header.Set("Content-Type", "application/json")
	if tok := strings.TrimSpace(s.Token); tok != "" {
		req.Header.Set(TokenHeader, tok)
	}
	resp, err := s.http.Do(req)
	if err != nil {
		if parent.Err() == nil && ctx.Err() == nil && path == "/relay/wait" && !errors.Is(err, syscall.ECONNREFUSED) && !errors.Is(err, syscall.ENOENT) {
			return map[string]any{"restarted": true}
		}
		return toolText("the agent relay on this machine is not answering", true)
	}
	defer func() { _ = resp.Body.Close() }()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	switch resp.StatusCode {
	case http.StatusOK:
		return toolText(string(bytes.TrimSpace(b)), false)
	case http.StatusConflict:
		var ref struct {
			Code    string `json:"code"`
			Message string `json:"message"`
			Hint    string `json:"hint"`
		}
		if json.Unmarshal(b, &ref) == nil && ref.Message != "" {
			msg := ref.Message
			if ref.Hint != "" {
				msg += " (" + ref.Hint + ")"
			}
			return toolText(msg, true)
		}
	case http.StatusBadRequest:
		if !bytes.HasPrefix(b, []byte("unknown_agent")) {
			break
		}
		// A guestd before the relay takes the POST as a hook.
		fallthrough
	case http.StatusNotFound, http.StatusMethodNotAllowed:
		if path == "/relay/spawn" {
			return toolText("this machine's base predates agent_spawn; it comes with the next base update", true)
		}
		return toolText("this machine's base is older than the agent relay; it comes with the next base update", true)
	}
	return toolText("the agent relay refused the call", true)
}

func toolText(text string, isError bool) map[string]any {
	return map[string]any{"content": []map[string]any{{"type": "text", "text": text}}, "isError": isError}
}
