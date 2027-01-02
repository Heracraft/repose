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
	"maps"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strconv"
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

// Tools are the five relay tools' definitions (DECISIONS I-1786, I-2645, I-3050).
func Tools() []map[string]any {
	str := func(desc string) map[string]any { return map[string]any{"type": "string", "description": desc} }
	boolean := func(desc string) map[string]any { return map[string]any{"type": "boolean", "description": desc} }
	return []map[string]any{
		{
			"name": ToolList,
			"description": "List coding agents, Workspace threads, and delegated subagents on this machine ordered by live state and recency (self, working/needs_input, unread/queued, threads you spawned, then recent idle threads). " +
				"Returns id, agent, model, name, title, thread_id, parent_thread_id, is_subagent, role, dir, branch, state, reach, updated_at, spawned_by, queued, unread, plus total and omitted counts. " +
				"Pass scope=\"all\" or query=\"...\" to search older parked threads, or include_models=true to inspect installed harnesses, their Workspace default model, and available model IDs for delegate_task; agent_send can message any open thread directly without listing it first.",
			"inputSchema": map[string]any{"type": "object", "properties": map[string]any{
				"scope":          str("optional; active (default: self, working, unread/queued, spawned by self, and peers active in the last 24h), working, spawned, or all"),
				"query":          str("optional case-insensitive substring filter across name, title, branch, dir, agent, thread_id, and id (searches all open threads)"),
				"limit":          map[string]any{"type": "integer", "description": "optional maximum peers to return (default 16 for active, 50 for all/query, max 128)"},
				"include_models": boolean("optional; when true, include installed agent harnesses, their current Workspace default model, available model IDs, and any version-gated models"),
			}},
		},
		{
			"name": ToolSend,
			"description": "Message another agent/subagent on this machine, or broadcast via \"@all\" (skips other threads' private subagents) or targets[]. " +
				"Delivers immediately when idle, queues FIFO when busy. Reply 1-to-1 to broadcasts. For handoffs >4 KB, write a file and send its path.",
			"inputSchema": map[string]any{"type": "object", "required": []string{"text"}, "properties": map[string]any{
				"to":       str("peer id, short id, name, thread_id, pane (%N), unique dir/branch, or \"@all\""),
				"targets":  map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "optional list of peer targets (at most 8)"},
				"text":     str("message text, at most 3.8 KB"),
				"reply_to": str("optional msg_id being replied to"),
				"msg_id":   str("optional idempotency key"),
			}},
		},
		{
			"name": ToolWait,
			"description": "Receive the next reply, peer message, subagent completion, question, or delivery update. Pass block=false for a non-blocking inbox check. " +
				"For long delegated tasks, end your turn instead of polling: the relay wakes you automatically.",
			"inputSchema": map[string]any{"type": "object", "properties": map[string]any{
				"from":      str("optional filter by peer id, short id, name, thread_id, pane, dir, or branch"),
				"timeout_s": map[string]any{"type": "integer", "description": "blocking timeout in seconds (capped per client)"},
				"block":     boolean("default true; false checks unread without blocking"),
			}},
		},
		{
			"name": ToolDelegate,
			"description": "Delegate a task to an isolated Workspace subagent (default) or start a top-level sidebar thread (top_level=true). " +
				"Subagents stay tucked under your thread, keep running if your turn is steered or interrupted, and wake you once on completion by default (notify=true). " +
				"Omit access_mode (inherits your mode) for subagents that need to run commands or edit files; use access_mode='plan' for read-only exploration/review (read-only; mutating calls auto-deny without prompting). " +
				"Only use access_mode='supervised' if you intend to approve or deny each tool call yourself via manage_subagent (in full mode, subagent tool approvals route to you instead of the user). " +
				"Use effort='low' for exploration/review to save tokens. End your turn after delegating instead of polling agent_wait. Cannot exceed your access_mode.",
			"inputSchema": map[string]any{"type": "object", "properties": map[string]any{
				"prompt":       str("task brief, up to 16 KB (required for subagents; optional when top_level=true for an idle thread)"),
				"agent":        str("claude, codex, agy, gemini, opencode, or pi (defaults to caller)"),
				"title":        str("short task title (derived from prompt if omitted)"),
				"role":         str("short subagent role tag, e.g. researcher, reviewer, builder"),
				"model":        str("model id (inherits caller model when same agent, else Workspace default; call agents_list with include_models=true to see installed harnesses, defaults, and available model IDs)"),
				"effort":       str("low, medium, high, xhigh, or max (prefer low for reads/reviews)"),
				"dir":          str("existing worktree name, branch, or dir under /home/dev (cannot combine with new_worktree)"),
				"new_worktree": boolean("create an isolated sibling git worktree first"),
				"branch":       str("branch name when new_worktree=true"),
				"base_branch":  str("base branch when new_worktree=true (defaults to HEAD)"),
				"access_mode":  str("plan, supervised, or full (omit to inherit caller for workers; plan for read-only; supervised only when you intend to gate tool calls yourself; cannot exceed caller)"),
				"top_level":    boolean("default false (child subagent hidden from top-level sidebar); set true for a standalone sidebar thread"),
				"notify":       boolean("default true for subagents with a prompt, false for top_level threads; wakes caller once when first turn ends"),
				"request_id":   str("idempotency key; retrying with same key returns same thread"),
			}},
		},
		{
			"name": ToolManageSubagent,
			"description": "Control a delegated subagent you spawned: switch its access_mode mid-turn (cannot exceed your live access_mode), stop it mid-turn, approve or deny a pending tool_exec prompt (requires you to be in full mode; user questions, connector grants, and secrets always go to the user), or clear a finished idle subagent.",
			"inputSchema": map[string]any{"type": "object", "required": []string{"target", "action"}, "properties": map[string]any{
				"target":      str("subagent thread_id, peer id, short id, or name"),
				"action":      str("set_mode, stop, approve, deny, or clear"),
				"access_mode": str("plan, supervised, or full (required when action=set_mode; cannot exceed your live access_mode)"),
				"approval_id": str("optional pending tool_exec approval id for approve/deny (auto-selected when the subagent has exactly one pending tool approval)"),
				"scope":       str("optional for approve: once (default) or session"),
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
	case ToolList:
		var l struct {
			Scope         string `json:"scope,omitempty"`
			Query         string `json:"query,omitempty"`
			Limit         int    `json:"limit,omitempty"`
			IncludeModels bool   `json:"include_models,omitempty"`
		}
		_ = json.Unmarshal(p.Arguments, &l)
		path := "/relay/agents"
		vals := url.Values{}
		if s := strings.TrimSpace(l.Scope); s != "" {
			vals.Set("scope", s)
		}
		if q := strings.TrimSpace(l.Query); q != "" {
			vals.Set("query", q)
		}
		if l.Limit > 0 {
			vals.Set("limit", strconv.Itoa(l.Limit))
		}
		if l.IncludeModels {
			vals.Set("include_models", "1")
		}
		if enc := vals.Encode(); enc != "" {
			path += "?" + enc
		}
		return s.forward(ctx, http.MethodGet, path, nil, 15*time.Second)
	case ToolSend:
		return nameUnknown(p.Name, p.Arguments, s.forward(ctx, http.MethodPost, "/relay/send", p.Arguments, 30*time.Second))
	case ToolWait:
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
	case ToolDelegate:
		return nameUnknown(p.Name, p.Arguments, s.forward(ctx, http.MethodPost, "/relay/delegate", p.Arguments, 45*time.Second))
	case ToolManageSubagent:
		return nameUnknown(p.Name, p.Arguments, s.forward(ctx, http.MethodPost, "/relay/subagent/manage", p.Arguments, 20*time.Second))
	}
	return toolText(fmt.Sprintf("no tool %s; the tools are %s, %s, %s, %s and %s", p.Name, ToolList, ToolSend, ToolWait, ToolDelegate, ToolManageSubagent), true)
}

// nameUnknown adds to a refusal the arguments the tool does not take: "a
// message with nothing in it" says little to an agent that wrote its message
// under another name. A call that went through is left alone, since some
// clients send fields of their own.
func nameUnknown(tool string, args json.RawMessage, res map[string]any) map[string]any {
	if res["isError"] != true {
		return res
	}
	var got map[string]json.RawMessage
	if json.Unmarshal(args, &got) != nil {
		return res
	}
	var takes []string
	for _, t := range Tools() {
		if t["name"] == tool {
			for f := range t["inputSchema"].(map[string]any)["properties"].(map[string]any) {
				takes = append(takes, f)
				delete(got, f)
			}
		}
	}
	if len(got) == 0 {
		return res
	}
	unknown := slices.Sorted(maps.Keys(got))
	slices.Sort(takes)
	content, ok := res["content"].([]map[string]any)
	if !ok || len(content) == 0 {
		return res
	}
	text, ok := content[0]["text"].(string)
	if !ok {
		return res
	}
	return toolText(fmt.Sprintf("%s (%s does not take %s; it takes %s)", text, tool, strings.Join(unknown, ", "), strings.Join(takes, ", ")), true)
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
		if path == "/relay/delegate" {
			return toolText("this machine's base predates "+ToolDelegate+"; it comes with the next base update", true)
		}
		if path == "/relay/subagent/manage" {
			return toolText("this machine's base predates "+ToolManageSubagent+"; it comes with the next base update", true)
		}
		return toolText("this machine's base is older than the agent relay; it comes with the next base update", true)
	}
	return toolText("the agent relay refused the call", true)
}

func toolText(text string, isError bool) map[string]any {
	return map[string]any{"content": []map[string]any{{"type": "text", "text": text}}, "isError": isError}
}
