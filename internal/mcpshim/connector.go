package mcpshim

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/heracraft/repose/internal/connectors"
	"github.com/heracraft/repose/internal/mcpreg"
	"github.com/heracraft/repose/internal/mcpshim/localcache"
)

// The connector mode (DECISIONS I-1846): `repose-mcp connector NAME`, the
// stdio server every agent has for each connector the project may use.
// It answers initialize, tools/list and ping from a cache, so the server
// is healthy in every agent with or without a grant, and a tools/call
// without a live grant gets the plain text of proposal §8.3 as an isError
// result; nothing leaves the guest. With a live grant it connects: an MCP
// session over Streamable HTTP to guestd's http://127.0.0.1:9228/NAME/mcp
// for a relayed or direct connector, or the pinned server of the kind's
// definition for a local one, started when the grant's files appear. It
// reads /run/repose/connectors/mcp.json every second, so a grant that
// arrives mid-session lets the next call through with no restart, and a
// grant that ends closes the session. A server's own error about its
// credentials is replaced by the §8.3 text (F12).
//
// Nothing here logs what passes through: stderr lines name the connector
// and the outcome only.

var (
	// connPoll is how often the shim reads the connectors file.
	connPoll = newDur(time.Second)
	// localStart bounds a local server's start and first answers: uvx
	// downloads the server on its first run.
	localStart = newDur(3 * time.Minute)
)

// GuestBase is guestd's connector listener.
var GuestBase = fmt.Sprintf("http://127.0.0.1:%d", connectors.GuestPort)

// session is one live connection to the connector's server.
type session interface {
	send(line []byte) error
	close()
	closed() <-chan struct{}
}

type cshim struct {
	name   string
	paths  mcpreg.Paths
	file   string // the connectors file
	dir    string // the connectors directory
	base   string // guestd's listener
	stderr io.Writer

	outMu sync.Mutex
	out   io.Writer

	mu          sync.Mutex
	entry       connectors.GuestEntry
	have        bool // the connector is in the file
	everLive    bool // a grant was live while this shim ran
	initParams  json.RawMessage
	told        string
	initialized bool
	tools       []json.RawMessage
	cacheInit   json.RawMessage
	cacheVer    string
	sess         session
	sessLocal    bool   // sess is a local server, whose credential errors are rewritten
	sessGrantSig string // grantSig when sess was opened (DECISIONS I-2337)
	fileInfo     os.FileInfo
	starting     bool
	held         [][]byte
	pending      map[string]string
	pendingSess  map[string]session
	sentAt       map[string]time.Time // when each pending call left, for the last-failure match
	draining     map[session]struct{} // detached stale sessions finishing in-flight calls
	lastSig      string               // cacheSig when the cache was last loaded
	seq         int
	failText    string       // why the last start or session failed; "" lets the poll start the server
	title       atomic.Value // the upstream host or provider title, a string
	entrySnap   atomic.Value // snapshot of connectors.GuestEntry for lock-free error formatting
	quit        chan struct{}
	wake        chan struct{}
}

// ServeConnector runs the shim for connector name on stdin and stdout and
// returns the exit code.
func ServeConnector(name string, stdin io.Reader, stdout, stderr io.Writer) int {
	home, err := os.UserHomeDir()
	if err != nil {
		_, _ = fmt.Fprintln(stderr, "repose-mcp: no home directory")
		return 1
	}
	p := mcpreg.DefaultPaths(home)
	return serveConnector(p, p.Connectors, GuestBase, name, stdin, stdout, stderr)
}

func serveConnector(p mcpreg.Paths, file, base, name string, stdin io.Reader, stdout, stderr io.Writer) int {
	s := &cshim{name: name, paths: p, file: file, dir: filepath.Dir(file), base: base, stderr: stderr, out: stdout,
		pending: map[string]string{}, pendingSess: map[string]session{}, sentAt: map[string]time.Time{},
		draining: map[session]struct{}{}, quit: make(chan struct{}), wake: make(chan struct{}, 1)}
	s.reload()
	s.mu.Lock()
	s.loadCache()
	s.lastSig = s.cacheSig()
	s.mu.Unlock()
	watched := make(chan struct{})
	go func() {
		defer close(watched)
		s.watch()
	}()
	lr := newLineReader(stdin)
	for {
		line, err := lr.next()
		if err != nil {
			break
		}
		s.fromAgent(line)
	}
	close(s.quit)
	<-watched
	s.mu.Lock()
	var toClose []session
	if s.sess != nil {
		toClose = append(toClose, s.sess)
		s.sess = nil
		s.sessGrantSig = ""
	}
	for ds := range s.draining {
		toClose = append(toClose, ds)
		delete(s.draining, ds)
	}
	s.mu.Unlock()
	for _, sess := range toClose {
		sess.close()
	}
	return 0
}

// local is the kind's local server, or nil for a remote one.
func (s *cshim) local() *connectors.Local {
	if s.entry.Transport != connectors.TransportLocal {
		return nil
	}
	return localFor(s.entry.Kind)
}

// localFor is a kind's pinned local server; tests replace it.
var localFor = func(k connectors.Kind) *connectors.Local {
	if d := connectors.Lookup(k); d != nil {
		return d.Local
	}
	return nil
}

// loadCache sets what initialize and tools/list answer from: the
// delivery's cache for a remote server, the last answers seen for a
// local one. Called with mu held.
func (s *cshim) loadCache() {
	s.cacheInit, s.cacheVer, s.tools = nil, "", nil
	if l := s.local(); l != nil {
		// What the server answered when it last ran here, else the list
		// shipped for its pin (internal/mcpshim/localcache), so its tools
		// show before any grant.
		if f, ok, err := mcpreg.LoadForwardFile(s.paths.ConnectorCacheFile(s.name)); ok && err == nil {
			s.cacheInit, s.cacheVer, s.tools = f.Initialize, f.ProtocolVersion, f.Tools
		} else if c := localcache.For(s.entry.Kind, l); c != nil {
			s.cacheInit, s.cacheVer, s.tools = c.Initialize, c.ProtocolVersion, c.Tools
		}
	} else if s.entry.Cache != nil {
		s.cacheInit, s.cacheVer, s.tools = s.entry.Cache.Initialize, s.entry.Cache.ProtocolVersion, s.entry.Cache.Tools
	} else if c := localcache.ForKind(s.entry.Kind); c != nil {
		s.cacheInit, s.cacheVer, s.tools = c.Initialize, c.ProtocolVersion, c.Tools
	}
	if s.tools == nil {
		s.tools = []json.RawMessage{}
	}
}

// cacheSig names what loadCache reads from the entry: whether it exists,
// its kind and transport, and its cache. Called with mu held.
func (s *cshim) cacheSig() string {
	if !s.have {
		return ""
	}
	b, _ := json.Marshal(s.entry.Cache)
	return string(s.entry.Kind) + "|" + string(s.entry.Transport) + "|" + string(b)
}

// grantSigLocked identifies the live grant instance (state, scope, expiry)
// so a grant replacement, widening, or narrowing invalidates any cached MCP
// session bound to the previous credentials (DECISIONS I-2337). Called with
// mu held.
func (s *cshim) grantSigLocked() string {
	return s.entry.Grant + "|" + s.entry.Scope + "|" + s.entry.GrantExpires
}

// reload reads the connector's entry from the file. Opening the file once and
// calling f.Stat before io.ReadAll keeps fileInfo matched to the exact inode
// and bytes read (no Stat/ReadFile TOCTOU).
func (s *cshim) reload() {
	var fi os.FileInfo
	var gf connectors.GuestFile
	e, ok := connectors.GuestEntry{}, false
	if f, err := os.Open(s.file); err == nil {
		if st, serr := f.Stat(); serr == nil {
			fi = st
		}
		if b, rerr := io.ReadAll(f); rerr == nil && json.Unmarshal(b, &gf) == nil {
			e, ok = gf.Connectors[s.name]
		}
		_ = f.Close()
	}
	s.mu.Lock()
	s.fileInfo = fi
	s.entry, s.have = e, ok
	s.entrySnap.Store(e.Clone())
	if u, err := url.Parse(e.UpstreamMCP); err == nil && u.Hostname() != "" {
		s.title.Store(u.Hostname())
	} else if t := e.DisplayTitle(); t != "" {
		s.title.Store(t)
	}
	if s.usableLocked() == "" {
		s.everLive = true
	}
	s.mu.Unlock()
}

// reloadIfChanged calls reload when mcp.json's inode, mtime, or size changed
// (one cheap stat on tmpfs), so atomic renames replacing same-length scopes
// (like viewer -> editor within one clock tick) are detected immediately
// without waiting for connPoll (DECISIONS I-2337).
func (s *cshim) reloadIfChanged() {
	st, err := os.Stat(s.file)
	if err != nil {
		s.reload()
		return
	}
	s.mu.Lock()
	same := s.fileInfo != nil && os.SameFile(s.fileInfo, st) && st.ModTime().Equal(s.fileInfo.ModTime()) && st.Size() == s.fileInfo.Size()
	s.mu.Unlock()
	if !same {
		s.reload()
	}
}

// hasPendingForLocked reports whether any in-flight request belongs to sess.
// Called with mu held.
func (s *cshim) hasPendingForLocked(sess session) bool {
	for _, owner := range s.pendingSess {
		if owner == sess {
			return true
		}
	}
	return false
}

// detachStaleLocked clears s.sess when its grant signature changed. If sess
// has no pending requests, it is returned for immediate async close; else it
// moves into s.draining so it closes as soon as its last pending request
// finishes (or on shim shutdown). Called with mu held.
func (s *cshim) detachStaleLocked() session {
	sess := s.sess
	if sess == nil {
		return nil
	}
	s.sess = nil
	s.sessGrantSig = ""
	if !s.hasPendingForLocked(sess) {
		return sess
	}
	s.draining[sess] = struct{}{}
	return nil
}

// finishPendingLocked removes id from the pending tables and returns any
// draining session whose last pending call just finished. Called with mu held.
func (s *cshim) finishPendingLocked(id string) (method string, sent time.Time, ok bool, closeSess session) {
	method, ok = s.pending[id]
	if !ok {
		return "", time.Time{}, false, nil
	}
	sent = s.sentAt[id]
	owner := s.pendingSess[id]
	delete(s.pending, id)
	delete(s.pendingSess, id)
	delete(s.sentAt, id)
	if owner != nil {
		if _, d := s.draining[owner]; d && !s.hasPendingForLocked(owner) {
			delete(s.draining, owner)
			closeSess = owner
		}
	}
	return method, sent, true, closeSess
}

// usableLocked is "" when a call may go through now, else the §8.3 code
// it answers. Called with mu held.
func (s *cshim) usableLocked() string {
	e := s.entry
	switch {
	case !s.have:
		// Never asked about, or taken away: a grant cannot be asked for.
		return errUnavailable
	case e.State == connectors.StateNotOnThisHost && e.IsRelayed():
		return connectors.ErrNotOnThisHost
	case e.State == connectors.StateBroken:
		return connectors.ErrConnectorBroken
	case e.Grant == connectors.GrantPending:
		return connectors.ErrGrantPending
	case e.Grant != connectors.GrantLive && s.everLive:
		return connectors.ErrGrantEnded
	case e.Grant != connectors.GrantLive:
		return connectors.ErrNoGrant
	}
	if t, err := time.Parse(time.RFC3339, e.GrantExpires); err == nil && !time.Now().Before(t) {
		return connectors.ErrGrantEnded
	}
	if s.local() != nil && !e.IsRelayed() {
		// A federated local server reads its credential: a token file, or
		// for AWS the credentials the api assumed (DECISIONS I-1914); the
		// grant is usable once one is there.
		_, terr := os.Stat(filepath.Join(s.dir, s.name, connectors.TokenFile))
		_, cerr := os.Stat(filepath.Join(s.dir, s.name, connectors.AWSCredentialsFile))
		if terr != nil && cerr != nil {
			return connectors.ErrGrantPending
		}
	}
	return ""
}

func (s *cshim) text(code string) string {
	snap, _ := s.entrySnap.Load().(connectors.GuestEntry)
	switch code {
	case errForbidden:
		// Right after the owner replaces or removes the token, the proxy
		// may answer this for up to two minutes before it knows.
		return "The " + s.name + " connector refused this request: it is not allowed, or the connector's token was just replaced or removed."
	case errUpstreamError:
		return s.upstreamHost() + " answered with an error. Try again later."
	case errUnavailable:
		return "This project can no longer use the " + s.name + " connector."
	case errAWSTrust:
		role := "the grant's role"
		sc := snap.Scope
		if sc != "" {
			role = "the " + sc + " role"
		}
		what := "this connector's scope"
		if sc != "" {
			what = "this connector's " + sc + " scope"
		}
		return "AWS refused " + role + ". Check that its trust policy names https://id.repose.run and " + what + "."
	case connectors.ErrConnectorBroken:
		return connectors.BrokenMessageForEntry(snap, s.name, snap.Scope)
	case errAWSDenied:
		return "AWS refused this request: the grant's role does not allow it, or its credentials just expired. Try once more; if it fails again, it is not allowed."
	case connectors.ErrNoGrant, connectors.ErrGrantPending, connectors.ErrGrantEnded,
		connectors.ErrProxyUnreachable, connectors.ErrUpstreamUnreachable, connectors.ErrNotOnThisHost:
		return connectors.MessageForEntry(snap, code, s.name, s.upstreamHost())
	}
	return "The " + s.name + " connector could not do this. Try again in a minute."
}

// errForbidden is the proxy's answer to a path it refuses: the credential
// works, that request is not allowed.
const errForbidden = "forbidden"

// The shim's own codes: a provider that answered with a server error, a
// connector this project no longer has (disconnected, or narrowed to
// other projects), and AWS refusing the grant's role.
const (
	errUpstreamError = "upstream_error"
	errUnavailable   = "unavailable"
	errAWSDenied     = "aws_denied"
	// errAWSTrust: STS refused AssumeRoleWithWebIdentity, the role's
	// trust policy does not name this connector's issuer and scope.
	errAWSTrust = "aws_trust"
)

// plain is the text an agent reads for guestd's or the proxy's answer:
// ours for a code we know, the answer's own message only when it is one
// plain line, else a line of ours, never the raw body.
func (s *cshim) plain(ge *guestError) string {
	switch ge.code {
	case errForbidden, errUpstreamError, connectors.ErrNoGrant, connectors.ErrGrantPending, connectors.ErrConnectorBroken, connectors.ErrGrantEnded,
		connectors.ErrProxyUnreachable, connectors.ErrUpstreamUnreachable, connectors.ErrNotOnThisHost:
		return s.text(ge.code)
	}
	if t := strings.TrimSpace(ge.text); t != "" && len(t) <= 300 && !strings.ContainsAny(t, "\n{}<>") {
		return t
	}
	return s.text(ge.code)
}

// upstreamHost is the provider's name for upstream_unreachable, kept
// apart from entry so text needs no lock.
func (s *cshim) upstreamHost() string {
	t, _ := s.title.Load().(string)
	return t
}

func (s *cshim) toAgent(b []byte) {
	s.outMu.Lock()
	defer s.outMu.Unlock()
	_, _ = s.out.Write(b)
}

func (s *cshim) poke() {
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

func (s *cshim) privateID(kind string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.seq++
	return fmt.Sprintf("$repose-%s-%d", kind, s.seq)
}

func (s *cshim) fromAgent(line []byte) {
	m, ok := parse(line)
	if !ok {
		return
	}
	switch {
	case m.Method == "initialize" && m.hasID():
		s.answerInitialize(m)
		return
	case m.Method == "notifications/initialized":
		s.mu.Lock()
		s.initialized = true
		s.mu.Unlock()
		s.poke()
		return
	}
	s.reloadIfChanged()
	var staleClose session
	s.mu.Lock()
	if sess := s.sess; sess != nil {
		if code := s.usableLocked(); code != "" {
			s.mu.Unlock()
			s.down(sess, s.text(code))
			s.answerLocally(m, s.text(code))
			return
		}
		if s.grantSigLocked() != s.sessGrantSig {
			// The grant was replaced (widened, narrowed, or renewed with new
			// credentials): detach the stale session under the same lock so no
			// concurrent start/down interleaves before this call opens a fresh
			// MCP session under the new grant (DECISIONS I-2337).
			staleClose = s.detachStaleLocked()
		} else {
			if m.request() {
				id := string(m.ID)
				s.pending[id] = m.Method
				s.pendingSess[id] = sess
				s.sentAt[id] = time.Now()
			}
			s.mu.Unlock()
			if err := sess.send(line); err != nil {
				s.down(sess, s.text(connectors.ErrUpstreamUnreachable))
			}
			return
		}
	}
	if fromCache[m.Method] || !m.request() {
		s.mu.Unlock()
		if staleClose != nil {
			go staleClose.close()
		}
		s.answerLocally(m, "")
		return
	}
	if s.starting {
		s.held = append(s.held, append([]byte{}, line...))
		s.mu.Unlock()
		if staleClose != nil {
			go staleClose.close()
		}
		return
	}
	if s.usableLocked() != "" {
		// A grant pushed in the last second: read the file now rather than
		// at the next poll.
		s.mu.Unlock()
		if staleClose != nil {
			go staleClose.close()
			staleClose = nil
		}
		s.reload()
		s.mu.Lock()
		if s.sess != nil || s.starting {
			s.mu.Unlock()
			s.fromAgent(line)
			return
		}
	}
	if code := s.usableLocked(); code != "" {
		s.mu.Unlock()
		if staleClose != nil {
			go staleClose.close()
		}
		s.answerLocally(m, s.text(code))
		return
	}
	s.held = append(s.held, append([]byte{}, line...))
	s.starting = true
	s.mu.Unlock()
	if staleClose != nil {
		go staleClose.close()
	}
	go s.start()
}

// answerInitialize answers from the cache, never waiting on a server.
func (s *cshim) answerInitialize(m msg) {
	var params struct {
		ProtocolVersion string `json:"protocolVersion"`
	}
	_ = json.Unmarshal(m.Params, &params)
	s.mu.Lock()
	cachedInit, cached := s.cacheInit, s.cacheVer
	s.mu.Unlock()
	var res map[string]any
	if len(cachedInit) > 0 {
		_ = json.Unmarshal(cachedInit, &res)
	}
	if res == nil {
		res = map[string]any{}
	}
	if cached == "" {
		if v, _ := res["protocolVersion"].(string); v != "" {
			cached = v
		}
	}
	told := params.ProtocolVersion
	if told == "" || (cached != "" && cached < told) {
		told = cached
	}
	if told == "" {
		told = LatestProtocol
	}
	res["protocolVersion"] = told
	caps, _ := res["capabilities"].(map[string]any)
	if caps == nil {
		caps = map[string]any{}
	}
	tools, _ := caps["tools"].(map[string]any)
	if tools == nil {
		tools = map[string]any{}
	}
	tools["listChanged"] = true
	caps["tools"] = tools
	res["capabilities"] = caps
	if _, ok := res["serverInfo"]; !ok {
		res["serverInfo"] = map[string]any{"name": s.name, "version": "0"}
	}
	s.mu.Lock()
	s.initParams = m.Params
	s.told = told
	s.mu.Unlock()
	s.toAgent(result(m.ID, res))
}

// answerLocally answers a request without a session; text is the error a
// call reads.
func (s *cshim) answerLocally(m msg, text string) {
	if !m.request() {
		return
	}
	s.mu.Lock()
	tools := s.tools
	if text == "" {
		if code := s.usableLocked(); code != "" {
			text = s.text(code)
		} else {
			text = s.text(connectors.ErrUpstreamUnreachable)
		}
	}
	s.mu.Unlock()
	switch m.Method {
	case "tools/list":
		s.toAgent(result(m.ID, map[string]any{"tools": tools}))
	case "ping":
		s.toAgent(result(m.ID, map[string]any{}))
	case "resources/list":
		s.toAgent(result(m.ID, map[string]any{"resources": []any{}}))
	case "resources/templates/list":
		s.toAgent(result(m.ID, map[string]any{"resourceTemplates": []any{}}))
	case "prompts/list":
		s.toAgent(result(m.ID, map[string]any{"prompts": []any{}}))
	case "tools/call":
		s.toAgent(toolError(m.ID, text))
	default:
		s.toAgent(rpcError(m.ID, -32000, text))
	}
}

// watch reads the connectors file every connPoll: a grant that arrives
// starts a local server, one that ends closes the session.
func (s *cshim) watch() {
	t := time.NewTicker(connPoll.get())
	defer t.Stop()
	for {
		select {
		case <-s.quit:
			return
		case <-t.C:
		case <-s.wake:
		}
		s.reload()
		s.mu.Lock()
		// The entry appeared after this shim started, or a push carried a
		// new cache (the daily check found new tools): answer from it, and
		// tell an agent that already listed.
		changed := false
		if sig := s.cacheSig(); sig != s.lastSig && s.sess == nil {
			s.lastSig = sig
			before := s.tools
			s.loadCache()
			changed = s.initialized && !sameJSON(before, s.tools)
		}
		code := s.usableLocked()
		sess := s.sess
		var staleSess session
		if code == "" && sess != nil && s.grantSigLocked() != s.sessGrantSig {
			staleSess = s.detachStaleLocked()
			sess = nil
		}
		var drainDown []session
		if code != "" && len(s.draining) > 0 {
			for ds := range s.draining {
				drainDown = append(drainDown, ds)
			}
		}
		// After a failed start the next call starts it again, not the
		// poll: a refused role would otherwise call STS every second.
		startLocal := code == "" && sess == nil && !s.starting && s.initialized && s.local() != nil && s.failText == ""
		if startLocal {
			s.starting = true
		}
		s.mu.Unlock()
		if staleSess != nil {
			go staleSess.close()
		}
		if changed {
			s.toAgent(notification("notifications/tools/list_changed"))
		}
		switch {
		case code != "":
			if sess != nil {
				s.down(sess, s.text(code))
			}
			for _, ds := range drainDown {
				s.down(ds, s.text(code))
			}
		case startLocal:
			go s.start()
		}
	}
}

// start opens a session, then sends the held calls over it, or answers
// them with why it failed.
func (s *cshim) start() {
	s.mu.Lock()
	grantSig := s.grantSigLocked()
	s.mu.Unlock()
	var sess session
	var err error
	if l := s.localSpec(); l != nil {
		sess, err = s.startLocal(l)
	} else {
		sess, err = s.startRemote()
	}
	s.mu.Lock()
	select {
	case <-s.quit:
		s.mu.Unlock()
		if sess != nil {
			sess.close()
		}
		return
	default:
	}
	if err != nil {
		held := s.held
		s.held = nil
		s.starting = false
		text := err.Error()
		s.failText = text
		s.mu.Unlock()
		_, _ = fmt.Fprintf(s.stderr, "repose-mcp: %s: the connector's server did not start\n", s.name)
		for _, line := range held {
			if m, ok := parse(line); ok {
				s.answerLocally(m, text)
			}
		}
		return
	}
	s.sess = sess
	_, s.sessLocal = sess.(*localSession)
	s.sessGrantSig = grantSig
	held := s.held
	s.held = nil
	s.starting = false
	s.failText = ""
	for _, line := range held {
		if m, ok := parse(line); ok && m.request() {
			id := string(m.ID)
			s.pending[id] = m.Method
			s.pendingSess[id] = sess
			s.sentAt[id] = time.Now()
		}
	}
	s.mu.Unlock()
	go func() {
		<-sess.closed()
		s.down(sess, s.text(connectors.ErrUpstreamUnreachable))
	}()
	for _, line := range held {
		if err := sess.send(line); err != nil {
			s.down(sess, s.text(connectors.ErrUpstreamUnreachable))
			return
		}
	}
}

func (s *cshim) localSpec() *connectors.Local {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.local()
}

// down ends sess and answers every call still pending on it with text.
func (s *cshim) down(sess session, text string) {
	sess.close()
	s.mu.Lock()
	active := s.sess == sess
	_, draining := s.draining[sess]
	if !active && !draining {
		s.mu.Unlock()
		return
	}
	if active {
		s.sess = nil
		s.sessGrantSig = ""
	}
	delete(s.draining, sess)
	pending := map[string]string{}
	for id, owner := range s.pendingSess {
		if owner == sess {
			pending[id] = s.pending[id]
			delete(s.pending, id)
			delete(s.pendingSess, id)
			delete(s.sentAt, id)
		}
	}
	if code := s.usableLocked(); code != "" {
		text = s.text(code)
	}
	s.mu.Unlock()
	for id, method := range pending {
		if method == "tools/call" {
			s.toAgent(toolError(json.RawMessage(id), text))
		} else {
			s.toAgent(rpcError(json.RawMessage(id), -32000, text))
		}
	}
}

// fromServer passes a server's line to the agent: a response only to a
// request still pending, and a tools/call error about credentials
// replaced by the §8.3 text.
func (s *cshim) fromServer(line []byte) {
	m, ok := parse(line)
	if !ok {
		return
	}
	if m.response() {
		s.mu.Lock()
		method, sent, pending, closeSess := s.finishPendingLocked(string(m.ID))
		if pending && method == "tools/list" {
			var tl struct {
				Tools []json.RawMessage `json:"tools"`
			}
			if json.Unmarshal(m.Result, &tl) == nil && tl.Tools != nil {
				s.tools = tl.Tools
			}
		}
		s.mu.Unlock()
		if closeSess != nil {
			go closeSess.close()
		}
		if !pending {
			return
		}
		if method == "tools/call" {
			if text, replace := s.replacement(m, sent); replace {
				s.toAgent(toolError(m.ID, text))
				return
			}
		}
	}
	s.toAgent(append(append([]byte{}, line...), '\n'))
}

// credentialSigns are what a server says when its credential failed:
// mcp-grafana's status errors, botocore's (F12).
var credentialSigns = []string{
	"Unable to locate credentials", "NoCredentialsError", "InvalidIdentityToken", "ExpiredToken",
	"web identity token", "WebIdentityErr", "status 401", "401 Unauthorized", "Unauthorized",
	"invalid API key", "invalid token",
}

// localSigns are what the pinned local servers say for a failure that is
// the connector's, not the tool's, measured with mcp-proxy-for-aws 1.8.0
// against a fake STS and endpoint (2026-11-30), first match wins.
var localSigns = []struct{ sign, code string }{
	{"ExpiredTokenException", connectors.ErrGrantPending},
	{"AssumeRoleWithWebIdentity operation: Not authorized", errAWSTrust},
	{"AccessDenied) when calling the AssumeRoleWithWebIdentity", errAWSTrust},
	{"InvalidIdentityToken", connectors.ErrConnectorBroken},
	{"expired or invalid AWS credentials", errAWSDenied},
	{"Server error '5", errUpstreamError},
	{"Server disconnected without sending a response", connectors.ErrUpstreamUnreachable},
	{"All connection attempts failed", connectors.ErrUpstreamUnreachable},
	{"ConnectError", connectors.ErrUpstreamUnreachable},
	{"ConnectTimeout", connectors.ErrUpstreamUnreachable},
}

// lastFailure is the code guestd recorded for this connector at or after
// sent, or "".
func (s *cshim) lastFailure(sent time.Time) string {
	b, err := os.ReadFile(filepath.Join(s.dir, s.name, "last-failure"))
	if err != nil {
		return ""
	}
	var lf struct {
		Code string `json:"code"`
		At   int64  `json:"at"`
	}
	if json.Unmarshal(b, &lf) != nil || lf.Code == "" || sent.IsZero() || lf.At < sent.Add(-time.Second).UnixMilli() {
		return ""
	}
	return lf.Code
}

// replacement reads a tools/call answer from the server and returns the
// §8.3 text to answer instead, when the server's error is a connector's
// failure rather than the tool's own.
func (s *cshim) replacement(m msg, sent time.Time) (string, bool) {
	var body string
	if len(m.Error) > 0 {
		body = string(m.Error)
	} else {
		var r struct {
			IsError bool `json:"isError"`
		}
		if json.Unmarshal(m.Result, &r) != nil || !r.IsError {
			return "", false
		}
		body = string(m.Result)
	}
	// guestd's and the proxy's own answers, as a server quoted them.
	for _, code := range []string{connectors.ErrNoGrant, connectors.ErrGrantPending, connectors.ErrConnectorBroken,
		connectors.ErrGrantEnded, connectors.ErrProxyUnreachable, connectors.ErrUpstreamUnreachable, connectors.ErrNotOnThisHost, errForbidden} {
		if strings.Contains(body, `"error":"`+code+`"`) || strings.Contains(body, `\"error\":\"`+code+`\"`) {
			return s.text(code), true
		}
	}
	s.mu.Lock()
	local := s.sessLocal
	s.mu.Unlock()
	if !local {
		// A remote server's tool error is the tool's: guestd and the proxy
		// already turned a dead credential into a code.
		return "", false
	}
	// A local server that reached its provider through guestd (Grafana)
	// drops guestd's answer and prints its own; guestd recorded what went
	// wrong for this connector since the call left.
	if code := s.lastFailure(sent); code != "" {
		return s.text(code), true
	}
	for _, sg := range localSigns {
		if strings.Contains(body, sg.sign) {
			code := sg.code
			if code == connectors.ErrConnectorBroken || code == connectors.ErrGrantPending {
				s.mu.Lock()
				if c := s.usableLocked(); c != "" {
					code = c
				}
				s.mu.Unlock()
			}
			return s.text(code), true
		}
	}
	for _, sign := range credentialSigns {
		if strings.Contains(body, sign) {
			s.mu.Lock()
			code := s.usableLocked()
			s.mu.Unlock()
			if code == "" {
				code = connectors.ErrConnectorBroken
			}
			return s.text(code), true
		}
	}
	return "", false
}

// --- the local server ---

type localSession struct {
	cmd    *exec.Cmd
	stdin  io.WriteCloser
	wmu    sync.Mutex
	done   chan struct{}
	once   sync.Once
	waits  map[string]chan msg
	wmapMu sync.Mutex
	up     bool
	upMu   sync.Mutex
	early  [][]byte
	// refused is closed when the server's log shows STS refusing the role.
	refused     chan struct{}
	refusedOnce sync.Once
}

// stsSigns are the log lines mcp-proxy-for-aws 1.8.0 writes when STS
// refuses the grant's role, at start or at a credential refresh. After a
// refused refresh it answers no call again (measured 2026-12-01 against
// a fake STS, ENG-334), so the shim ends the server on the line itself.
var stsSigns = []string{
	"AccessDenied) when calling the AssumeRoleWithWebIdentity",
	"AssumeRoleWithWebIdentity operation: Not authorized",
}

// signWatch reads a local server's stderr for stsSigns and calls found
// once. It keeps at most one partial line.
type signWatch struct {
	mu    sync.Mutex
	part  []byte
	done  bool
	found func()
}

func (w *signWatch) Write(b []byte) (int, error) {
	w.mu.Lock()
	if w.done {
		w.mu.Unlock()
		return len(b), nil
	}
	w.part = append(w.part, b...)
	hit := false
	for {
		i := bytes.IndexByte(w.part, '\n')
		if i < 0 {
			break
		}
		hit = hit || hasSign(string(w.part[:i]))
		w.part = w.part[i+1:]
	}
	if len(w.part) > 8192 {
		hit = hit || hasSign(string(w.part))
		w.part = w.part[:0]
	}
	if hit {
		w.done = true
		w.part = nil
	}
	w.mu.Unlock()
	if hit {
		w.found()
	}
	return len(b), nil
}

func hasSign(line string) bool {
	for _, sg := range stsSigns {
		if strings.Contains(line, sg) {
			return true
		}
	}
	return false
}

func (l *localSession) send(line []byte) error {
	l.wmu.Lock()
	defer l.wmu.Unlock()
	if len(line) == 0 || line[len(line)-1] != '\n' {
		line = append(append([]byte{}, line...), '\n')
	}
	_, err := l.stdin.Write(line)
	return err
}

func (l *localSession) close() {
	l.once.Do(func() {
		_ = l.stdin.Close()
		if l.cmd.Process != nil {
			_ = l.cmd.Process.Signal(os.Interrupt)
			go func(p *os.Process) {
				time.Sleep(3 * time.Second)
				_ = p.Kill()
			}(l.cmd.Process)
		}
		close(l.done)
	})
}

func (l *localSession) closed() <-chan struct{} { return l.done }

// call sends a private request and waits for its answer.
func (l *localSession) call(id, method string, params any, wait time.Duration) (msg, error) {
	ch := make(chan msg, 1)
	l.wmapMu.Lock()
	l.waits[`"`+id+`"`] = ch
	l.wmapMu.Unlock()
	if err := l.send(request(id, method, params)); err != nil {
		return msg{}, err
	}
	t := time.NewTimer(wait)
	defer t.Stop()
	select {
	case m := <-ch:
		if len(m.Error) > 0 {
			return m, fmt.Errorf("%s failed", method)
		}
		return m, nil
	case <-l.done:
		return msg{}, io.EOF
	case <-t.C:
		return msg{}, fmt.Errorf("no answer to %s", method)
	}
}

// expandLocal fills a definition's template: {name}, {region}, {file},
// {input:NAME} and any env value of the delivery.
func expandLocal(v, name, dir string, env map[string]string) string {
	r := strings.NewReplacer(
		"{name}", name,
		"{file}", filepath.Join(dir, name, connectors.TokenFile),
		"{region}", firstNonEmpty(env["AWS_REGION"], "us-east-1"),
		"{role_arn}", env["AWS_ROLE_ARN"],
	)
	v = r.Replace(v)
	for k, val := range env {
		v = strings.ReplaceAll(v, "{env:"+k+"}", val)
	}
	return v
}

func firstNonEmpty(a ...string) string {
	for _, s := range a {
		if s != "" {
			return s
		}
	}
	return ""
}

// startLocal starts the kind's pinned server with the grant's env,
// replays the agent's initialize, and lists its tools; a list that
// differs from what the agent has is cached and announced with
// notifications/tools/list_changed.
func (s *cshim) startLocal(spec *connectors.Local) (session, error) {
	env := map[string]string{}
	if b, err := os.ReadFile(filepath.Join(s.dir, s.name, "env.json")); err == nil {
		_ = json.Unmarshal(b, &env)
	}
	args := make([]string, len(spec.Args))
	for i, a := range spec.Args {
		args[i] = expandLocal(a, s.name, s.dir, env)
	}
	cmd := exec.Command(spec.Command, args...)
	// The server's environment: the agent's own, the delivery's stable
	// values, then the definition's (DECISIONS I-1860).
	envList := os.Environ()
	s.mu.Lock()
	entry := s.entry
	s.mu.Unlock()
	if entry.EffectiveMethod() == connectors.MethodFederate {
		// The grant's role/identity, never the agent's own keys: botocore reads
		// AWS_ACCESS_KEY_ID and a profile before web identity, and Azure SDKs
		// check client secrets/certificates and proxy env before MSI.
		envList = withoutEnv(envList, "AWS_ACCESS_KEY_ID", "AWS_SECRET_ACCESS_KEY", "AWS_SESSION_TOKEN",
			"AWS_SECURITY_TOKEN", "AWS_PROFILE", "AWS_DEFAULT_PROFILE", "AWS_CONTAINER_CREDENTIALS_FULL_URI",
			"AWS_CONTAINER_CREDENTIALS_RELATIVE_URI", "AWS_CONTAINER_AUTHORIZATION_TOKEN")
		if entry.Kind == connectors.KindAzure {
			if entry.IsRelayed() {
				envList = withoutEnv(envList, "AZURE_CLIENT_SECRET", "AZURE_CLIENT_CERTIFICATE_PATH",
					"AZURE_FEDERATED_TOKEN_FILE", "HTTPS_PROXY", "https_proxy", "HTTP_PROXY", "http_proxy",
					"ALL_PROXY", "all_proxy", "NO_PROXY", "no_proxy",
					"npm_config_https_proxy", "npm_config_proxy", "SSL_CERT_FILE")
			} else {
				envList = withoutEnv(envList, "AZURE_CLIENT_SECRET", "AZURE_CLIENT_CERTIFICATE_PATH")
			}
		}
	}
	for k, v := range env {
		envList = append(envList, k+"="+v)
	}
	if entry.Kind == connectors.KindAzure && !entry.IsRelayed() {
		// Legacy federation token delivery while AzureRelayMinBase is off
		// (DECISIONS I-2338): keep WorkloadIdentityCredential without proxy env.
		envList = append(envList, "AZURE_TOKEN_CREDENTIALS=WorkloadIdentityCredential")
	} else {
		for _, e := range spec.Env {
			envList = append(envList, e.Name+"="+expandLocal(e.Value, s.name, s.dir, env))
		}
	}
	cmd.Env = envList
	// A server's log may quote a request: it is read for stsSigns only,
	// never kept or written anywhere.
	l := &localSession{done: make(chan struct{}), waits: map[string]chan msg{}, refused: make(chan struct{})}
	cmd.Stderr = &signWatch{found: func() {
		l.refusedOnce.Do(func() { close(l.refused) })
		text := s.text(errAWSTrust)
		s.down(l, text)
		s.mu.Lock()
		s.failText = text
		s.mu.Unlock()
	}}
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, errors.New(s.text(connectors.ErrUpstreamUnreachable))
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, errors.New(s.text(connectors.ErrUpstreamUnreachable))
	}
	if err := cmd.Start(); err != nil {
		return nil, &guestError{code: connectors.ErrUpstreamUnreachable, text: "The " + s.name + " connector's server (" + spec.Command + ") is not on this machine."}
	}
	l.cmd, l.stdin = cmd, stdin
	go func() {
		lr := newLineReader(stdout)
		for {
			line, err := lr.next()
			if err != nil {
				break
			}
			m, ok := parse(line)
			if !ok {
				continue
			}
			if m.response() {
				l.wmapMu.Lock()
				ch, private := l.waits[string(m.ID)]
				delete(l.waits, string(m.ID))
				l.wmapMu.Unlock()
				if private {
					ch <- m
					continue
				}
			}
			l.upMu.Lock()
			if l.up {
				l.upMu.Unlock()
				s.fromServer(line)
				continue
			}
			if len(l.early) < maxEarly {
				l.early = append(l.early, append([]byte{}, line...))
			}
			l.upMu.Unlock()
		}
		_ = cmd.Wait()
		l.close()
	}()
	fail := func() (session, error) {
		// The server's own answer to a refused role is a bare
		// initialize error; its log line may land a moment after.
		select {
		case <-l.refused:
		case <-l.done:
		case <-time.After(time.Second):
		}
		l.close()
		select {
		case <-l.refused:
			return nil, errors.New(s.text(errAWSTrust))
		default:
		}
		return nil, errors.New(s.text(connectors.ErrUpstreamUnreachable))
	}
	s.mu.Lock()
	params := s.initParams
	s.mu.Unlock()
	if len(params) == 0 {
		params = json.RawMessage(`{"protocolVersion":"` + LatestProtocol + `","capabilities":{},"clientInfo":{"name":"repose-mcp","version":"1"}}`)
	}
	ir, err := l.call(s.privateID("init"), "initialize", params, localStart.get())
	if err != nil {
		return fail()
	}
	if err := l.send(notification("notifications/initialized")); err != nil {
		return fail()
	}
	var tools []json.RawMessage
	cursor := ""
	for page := 0; page < 100; page++ {
		var p any
		if cursor != "" {
			p = map[string]any{"cursor": cursor}
		}
		res, err := l.call(s.privateID("tools"), "tools/list", p, localStart.get())
		if err != nil {
			return fail()
		}
		var tl struct {
			Tools      []json.RawMessage `json:"tools"`
			NextCursor string            `json:"nextCursor"`
		}
		_ = json.Unmarshal(res.Result, &tl)
		tools = append(tools, tl.Tools...)
		if tl.NextCursor == "" {
			break
		}
		cursor = tl.NextCursor
	}
	if tools == nil {
		tools = []json.RawMessage{}
	}
	var iv struct {
		ProtocolVersion string `json:"protocolVersion"`
	}
	_ = json.Unmarshal(ir.Result, &iv)
	s.mu.Lock()
	changed := !sameJSON(tools, s.tools)
	s.tools = tools
	s.cacheInit, s.cacheVer = ir.Result, iv.ProtocolVersion
	s.mu.Unlock()
	if changed {
		_ = mcpreg.WriteForwardFile(s.paths.ConnectorCacheFile(s.name), &mcpreg.Forward{
			Version: mcpreg.ForwardVersion, Name: s.name, ProtocolVersion: iv.ProtocolVersion,
			Initialize: ir.Result, Tools: tools, Updated: time.Now().UTC().Format(time.RFC3339),
		})
	}
	l.upMu.Lock()
	early := l.early
	l.early = nil
	l.up = true
	l.upMu.Unlock()
	for _, line := range early {
		s.fromServer(line)
	}
	if changed {
		s.toAgent(notification("notifications/tools/list_changed"))
	}
	return l, nil
}

// --- the remote server, through guestd ---

type httpSession struct {
	url    string
	client *http.Client
	s      *cshim
	mu     sync.Mutex
	id     string // Mcp-Session-Id
	ver    string
	done   chan struct{}
	once   sync.Once
	ctx    context.Context
	cancel context.CancelFunc
	// renewMu makes calls that found the session gone wait on one renewal.
	renewMu sync.Mutex
}

func (h *httpSession) closed() <-chan struct{} { return h.done }

func (h *httpSession) close() {
	h.once.Do(func() {
		h.mu.Lock()
		id := h.id
		h.mu.Unlock()
		if id != "" {
			req, err := http.NewRequest(http.MethodDelete, h.url, nil)
			if err == nil {
				req.Header.Set("Mcp-Session-Id", id)
				ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
				if resp, err := h.client.Do(req.WithContext(ctx)); err == nil {
					_ = resp.Body.Close()
				}
				cancel()
			}
		}
		h.cancel()
		close(h.done)
	})
}

// post sends one message and returns the messages that answer it.
func (h *httpSession) post(ctx context.Context, line []byte, deliver func([]byte)) (int, error) {
	status, _, err := h.postWith(ctx, line, deliver, false)
	return status, err
}

// postWith sends one message; when omitSession is true (during renew's
// initialize), it omits the old Mcp-Session-Id header and returns the new
// response session ID without mutating h.id until the caller swaps it in.
func (h *httpSession) postWith(ctx context.Context, line []byte, deliver func([]byte), omitSession bool) (int, string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, h.url, bytes.NewReader(line))
	if err != nil {
		return 0, "", err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	h.mu.Lock()
	if !omitSession && h.id != "" {
		req.Header.Set("Mcp-Session-Id", h.id)
	}
	if h.ver != "" {
		req.Header.Set("Mcp-Protocol-Version", h.ver)
	}
	h.mu.Unlock()
	resp, err := h.client.Do(req)
	if err != nil {
		return 0, "", err
	}
	defer resp.Body.Close() //nolint:errcheck // read to the end below
	respID := resp.Header.Get("Mcp-Session-Id")
	if !omitSession && respID != "" {
		h.mu.Lock()
		h.id = respID
		h.mu.Unlock()
	}
	if resp.StatusCode >= 300 {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
		var e struct {
			Error   string `json:"error"`
			Message string `json:"message"`
		}
		if json.Unmarshal(b, &e) == nil && e.Error != "" && e.Message != "" {
			return resp.StatusCode, respID, &guestError{code: e.Error, text: e.Message}
		}
		return resp.StatusCode, respID, &httpStatusError{status: resp.StatusCode, body: string(b)}
	}
	ct := resp.Header.Get("Content-Type")
	switch {
	case strings.HasPrefix(ct, "text/event-stream"):
		readSSE(resp.Body, deliver)
	case strings.HasPrefix(ct, "application/json"):
		b, err := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
		if err != nil {
			return resp.StatusCode, respID, err
		}
		b = bytes.TrimSpace(b)
		if len(b) > 0 && b[0] == '[' {
			var batch []json.RawMessage
			if json.Unmarshal(b, &batch) == nil {
				for _, one := range batch {
					deliver(one)
				}
			}
		} else if len(b) > 0 {
			deliver(b)
		}
	}
	return resp.StatusCode, respID, nil
}

// guestError is guestd's or the proxy's plain answer on the HTTP path.
type guestError struct{ code, text string }

func (e *guestError) Error() string { return e.text }

// httpStatusError is a non-guestError HTTP >= 300 response from upstream.
type httpStatusError struct {
	status int
	body   string
}

func (e *httpStatusError) Error() string { return fmt.Sprintf("status %d", e.status) }

// isSessionBadRequest reports whether an HTTP 400 error came from an upstream
// MCP server rejecting Mcp-Session-Id rather than a proxy/guestd guestError or
// an application-level parameter validation error (DECISIONS I-2337).
func isSessionBadRequest(status int, err error) bool {
	if status != http.StatusBadRequest {
		return false
	}
	var he *httpStatusError
	if !errors.As(err, &he) {
		return false
	}
	low := strings.ToLower(he.body)
	return strings.Contains(low, "session") || strings.Contains(low, "mcp-session-id")
}

// readSSE delivers each event's data.
func readSSE(r io.Reader, deliver func([]byte)) {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 64<<10), 16<<20)
	var data []byte
	flush := func() {
		if len(bytes.TrimSpace(data)) > 0 {
			deliver(bytes.TrimSpace(data))
		}
		data = nil
	}
	for sc.Scan() {
		line := sc.Bytes()
		switch {
		case len(line) == 0:
			flush()
		case bytes.HasPrefix(line, []byte("data:")):
			if len(data) > 0 {
				data = append(data, '\n')
			}
			data = append(data, bytes.TrimPrefix(bytes.TrimPrefix(line, []byte("data:")), []byte(" "))...)
		}
	}
	flush()
}

func (h *httpSession) sessionID() string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.id
}

// send posts one message from the agent; the answers come back through
// fromServer, a guestd refusal as the §8.3 text.
func (h *httpSession) send(line []byte) error {
	select {
	case <-h.done:
		return io.EOF
	default:
	}
	m, _ := parse(line)
	go func() {
		failedID := h.sessionID()
		status, err := h.post(h.ctx, line, h.s.fromServer)
		if err != nil && h.ctx.Err() == nil && (status == http.StatusNotFound || (failedID != "" && isSessionBadRequest(status, err))) {
			// The server forgot the session (a restart, an idle expiry, or a
			// credential/role change rejecting the old Mcp-Session-Id): open a
			// fresh session and send the call again once (DECISIONS I-2337).
			if h.renew(failedID) == nil {
				status, err = h.post(h.ctx, line, h.s.fromServer)
			}
		}
		if err == nil || !m.request() || h.ctx.Err() != nil {
			return
		}
		if status == http.StatusForbidden {
			var ge *guestError
			if !errors.As(err, &ge) {
				err = &guestError{code: errForbidden}
			}
		}
		text := h.s.text(connectors.ErrUpstreamUnreachable)
		var ge *guestError
		if errors.As(err, &ge) {
			text = h.s.plain(ge)
		}
		h.s.mu.Lock()
		method, _, pending, closeSess := h.s.finishPendingLocked(string(m.ID))
		h.s.mu.Unlock()
		if closeSess != nil {
			go closeSess.close()
		}
		if !pending {
			return
		}
		if method == "tools/call" {
			h.s.toAgent(toolError(m.ID, text))
		} else {
			h.s.toAgent(rpcError(m.ID, -32000, text))
		}
	}()
	return nil
}

// renew opens a new session in place of failedID if another caller has not
// already replaced it, keeping h.id intact until initialize succeeds.
func (h *httpSession) renew(failedID string) error {
	h.renewMu.Lock()
	defer h.renewMu.Unlock()
	if cur := h.sessionID(); cur != "" && cur != failedID {
		return nil
	}
	h.s.mu.Lock()
	params := h.s.initParams
	h.s.mu.Unlock()
	if len(params) == 0 {
		params = json.RawMessage(`{"protocolVersion":"` + LatestProtocol + `","capabilities":{},"clientInfo":{"name":"repose-mcp","version":"1"}}`)
	}
	id := h.s.privateID("init")
	ok := false
	ctx, cancel := context.WithTimeout(h.ctx, 60*time.Second)
	defer cancel()
	_, newID, err := h.postWith(ctx, request(id, "initialize", params), func(b []byte) {
		if m, good := parse(b); good && m.response() && string(m.ID) == `"`+id+`"` && len(m.Result) > 0 {
			ok = true
		}
	}, true)
	if err != nil || !ok {
		return errors.New("no new session")
	}
	h.mu.Lock()
	h.id = newID
	h.mu.Unlock()
	_, _ = h.post(ctx, notification("notifications/initialized"), func([]byte) {})
	return nil
}

// startRemote opens an MCP session to guestd's /NAME/mcp by replaying the
// agent's initialize.
func (s *cshim) startRemote() (session, error) {
	ctx, cancel := context.WithCancel(context.Background())
	h := &httpSession{url: s.base + "/" + s.name + "/mcp", client: &http.Client{}, s: s, done: make(chan struct{}), ctx: ctx, cancel: cancel}
	s.mu.Lock()
	params := s.initParams
	told := s.told
	s.mu.Unlock()
	if len(params) == 0 {
		params = json.RawMessage(`{"protocolVersion":"` + LatestProtocol + `","capabilities":{},"clientInfo":{"name":"repose-mcp","version":"1"}}`)
	}
	id := s.privateID("init")
	var got msg
	cctx, ccancel := context.WithTimeout(ctx, 60*time.Second)
	_, err := h.post(cctx, request(id, "initialize", params), func(b []byte) {
		if m, ok := parse(b); ok && m.response() && string(m.ID) == `"`+id+`"` {
			got = m
		}
	})
	ccancel()
	if err != nil || len(got.Result) == 0 {
		cancel()
		var ge *guestError
		if errors.As(err, &ge) {
			return nil, errors.New(s.plain(ge))
		}
		return nil, errors.New(s.text(connectors.ErrUpstreamUnreachable))
	}
	var iv struct {
		ProtocolVersion string `json:"protocolVersion"`
	}
	_ = json.Unmarshal(got.Result, &iv)
	h.ver = firstNonEmpty(iv.ProtocolVersion, told)
	nctx, ncancel := context.WithTimeout(ctx, 30*time.Second)
	_, _ = h.post(nctx, notification("notifications/initialized"), func([]byte) {})
	ncancel()
	return h, nil
}

// withoutEnv is env without the named variables.
func withoutEnv(env []string, names ...string) []string {
	drop := map[string]bool{}
	for _, n := range names {
		drop[n] = true
	}
	out := env[:0:0]
	for _, kv := range env {
		k, _, _ := strings.Cut(kv, "=")
		if !drop[k] {
			out = append(out, kv)
		}
	}
	return out
}
