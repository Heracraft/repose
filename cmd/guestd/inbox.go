package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"

	"github.com/heracraft/repose/internal/claudeinbox"
	"github.com/heracraft/repose/internal/guestd/sample"
)

// runClaudeInbox is `guestd claude-inbox` (DECISIONS I-1766): guestd runs
// it as dev to post one `repose say` message into a Claude Code
// session's inbox socket, since Claude Code refuses a sender of another
// uid. The request is JSON on stdin (sample.InboxRequest). It prints
// nothing on success; the text and the session's token never reach
// stdout, stderr or a log. Exit 0: the socket took it; 3: the session is
// gone; 1: anything else.
func runClaudeInbox(stdin io.Reader) int {
	var req sample.InboxRequest
	if err := json.NewDecoder(io.LimitReader(stdin, 64<<10)).Decode(&req); err != nil {
		fmt.Fprintln(os.Stderr, "guestd claude-inbox: a request that is not JSON")
		return 1
	}
	err := claudeinbox.Send(context.Background(), claudeinbox.Message{
		Socket: req.Socket, PID: req.PID, SessionsDir: sessionsDir("/proc", req.PID),
		MsgID: req.MsgID, From: req.From, Text: req.Text,
	})
	switch {
	case err == nil:
		return 0
	case errors.Is(err, claudeinbox.ErrNoSession), errors.Is(err, claudeinbox.ErrNoInbox):
		fmt.Fprintln(os.Stderr, "guestd claude-inbox: the session is gone")
		return sample.InboxExitGone
	}
	fmt.Fprintln(os.Stderr, "guestd claude-inbox: the session's socket did not take the message")
	return 1
}

// sessionsDir is the session's own: $CLAUDE_CONFIG_DIR/sessions as the
// session's process has it, else ~/.claude/sessions. The session may run
// with a CLAUDE_CONFIG_DIR of its own, which this process does not have
// (cr-say second pass P3-f). It reads that one variable from the
// session's environ, which this process may read since it runs as the
// session's user, keeps nothing else, and logs none of it.
func sessionsDir(procRoot string, pid int) string {
	if pid > 0 {
		if b, err := os.ReadFile(filepath.Join(procRoot, strconv.Itoa(pid), "environ")); err == nil {
			for _, kv := range bytes.Split(b, []byte{0}) {
				if v, ok := bytes.CutPrefix(kv, []byte("CLAUDE_CONFIG_DIR=")); ok && filepath.IsAbs(string(v)) {
					return filepath.Join(string(v), "sessions")
				}
			}
		}
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".claude", "sessions")
}
