// Package claudeinbox posts a message into a running Claude Code
// session through its own inbox: the per-session Unix socket Claude Code
// listens on for cross-session messages (DECISIONS I-1766; ENG-293's
// research, docs/research/2026-11-29-cross-agent-messaging.md §2, read
// against Claude Code 2.1.330 and 2.1.332).
//
// It is how `repose say` reaches a Claude Code with no terminal repose
// can type into, Claude Desktop's above all. One message is one
// connection: an auth line with the session's peer token, then one user
// line, then the write side closes. The session checks the sender's uid
// on the socket, so the sender runs as the session's own user; guestd
// runs this package from `guestd claude-inbox` as dev.
//
// The token is read from the session's key file at the moment of the
// send and is never kept, logged or returned. The text is tenant content
// and is never logged.
package claudeinbox

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
)

// Errors the caller tells apart. ErrNoSession: the session's key file is
// not there (the session ended, or never wrote one); ErrNoInbox: nothing
// listens on the socket. Either way the message did not go in.
var (
	ErrNoSession = errors.New("claudeinbox: the session has no key file")
	ErrNoInbox   = errors.New("claudeinbox: nothing listens on the session's socket")
)

// DialTimeout bounds the connect and the two writes.
var DialTimeout = 5 * time.Second

// Message is one message for one session.
type Message struct {
	// Socket is the session's messaging socket, as its hooks see it in
	// CLAUDE_CODE_MESSAGING_SOCKET.
	Socket string
	// PID is the session's process, which names its key file.
	PID int
	// SessionsDir is the directory of the session's records and key
	// files, ~/.claude/sessions (or $CLAUDE_CONFIG_DIR/sessions).
	SessionsDir string
	// MsgID is the message's id, which Claude Code uses to drop a
	// repeat; repose passes the say id, so a resent command is one
	// message.
	MsgID string
	// From is the sender's address, "uds:<path>". Claude Code shows it
	// to the model in the message's envelope.
	From string
	// Text is the message.
	Text string
}

// From is the sender address for one message, named after its id:
// "uds:/run/repose/say-<id>.sock". Claude Code drops a message
// "identical to the previous message from this sender", by sender and
// text, not by msg_id, so a fixed sender would swallow an owner's second
// "continue" and repose would call it delivered (cr-say second pass P1,
// measured on 2.1.332). One sender per message keeps two messages two,
// and a resend of the same id keeps its sender, so Claude Code still
// drops the repeat. Nothing listens on the address: Claude Code shows it
// in a held message's dialog, and it names repose. The id is cut to the
// characters a path takes plainly, at most 64.
func From(id string) string {
	var b strings.Builder
	for _, r := range id {
		if b.Len() >= 64 {
			break
		}
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' {
			b.WriteRune(r)
		}
	}
	return "uds:/run/repose/say-" + b.String() + ".sock"
}

// keyFile is the JSON of <pid>.<hash>.key; only the token is read.
type keyFile struct {
	PeerToken string `json:"peerToken"`
}

// token reads the peer token of pid's session: from the newest
// <pid>.*.key in dir, when there are several.
func token(dir string, pid int) (string, error) {
	matches, err := filepath.Glob(filepath.Join(dir, strconv.Itoa(pid)+".*.key"))
	if err != nil || len(matches) == 0 {
		return "", ErrNoSession
	}
	sort.Slice(matches, func(i, j int) bool {
		a, _ := os.Stat(matches[i])
		b, _ := os.Stat(matches[j])
		return a != nil && b != nil && a.ModTime().After(b.ModTime())
	})
	b, err := os.ReadFile(matches[0])
	if err != nil {
		return "", ErrNoSession
	}
	var k keyFile
	if json.Unmarshal(b, &k) != nil || k.PeerToken == "" {
		return "", ErrNoSession
	}
	return k.PeerToken, nil
}

// Lines is the two lines Send writes, for a token; exported for the test
// that pins the wire shape.
func Lines(tok string, m Message) ([]byte, error) {
	auth, err := json.Marshal(map[string]string{"type": "auth", "token": tok})
	if err != nil {
		return nil, err
	}
	user, err := json.Marshal(map[string]any{
		"type":     "user",
		"from":     m.From,
		"msg_id":   m.MsgID,
		"message":  map[string]string{"role": "user", "content": m.Text},
		"priority": "next",
	})
	if err != nil {
		return nil, err
	}
	out := append(auth, '\n')
	out = append(out, user...)
	return append(out, '\n'), nil
}

// Send posts m. A nil error means the session's socket took both lines;
// whether the session delivers it at once or holds it for its user is
// the session's crossSessionInbound setting's (repose sets "accept" on a
// machine, I-1766).
func Send(ctx context.Context, m Message) error {
	if m.Socket == "" || m.PID <= 0 || m.Text == "" {
		return fmt.Errorf("claudeinbox: socket, pid and text required")
	}
	tok, err := token(m.SessionsDir, m.PID)
	if err != nil {
		return err
	}
	b, err := Lines(tok, m)
	if err != nil {
		return err
	}
	d := net.Dialer{Timeout: DialTimeout}
	c, err := d.DialContext(ctx, "unix", m.Socket)
	if err != nil {
		return ErrNoInbox
	}
	defer func() { _ = c.Close() }()
	_ = c.SetDeadline(time.Now().Add(DialTimeout))
	if _, err := c.Write(b); err != nil {
		return fmt.Errorf("claudeinbox: the session closed the socket: %w", err)
	}
	if uc, ok := c.(*net.UnixConn); ok {
		_ = uc.CloseWrite()
	}
	return nil
}
