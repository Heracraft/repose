package claudeinbox

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"net"
	"os"
	"path/filepath"
	"testing"
)

// listen is a stand-in for a Claude Code session's inbox: it accepts one
// connection and returns the lines it read up to the sender's close.
func listen(t *testing.T) (string, <-chan []string) {
	t.Helper()
	sock := filepath.Join(t.TempDir(), "501.sock")
	l, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })
	got := make(chan []string, 1)
	go func() {
		c, err := l.Accept()
		if err != nil {
			got <- nil
			return
		}
		defer func() { _ = c.Close() }()
		var lines []string
		sc := bufio.NewScanner(c)
		for sc.Scan() {
			lines = append(lines, sc.Text())
		}
		got <- lines
	}()
	return sock, got
}

func keyDir(t *testing.T, pid string, token string) string {
	t.Helper()
	d := t.TempDir()
	b, _ := json.Marshal(map[string]any{"peerToken": token, "procStart": "4100", "pidDomain": "x"})
	if err := os.WriteFile(filepath.Join(d, pid+".6835ebbbc2b3.key"), b, 0o600); err != nil {
		t.Fatal(err)
	}
	return d
}

// The wire shape of ENG-293's research §2.2, which Claude Code 2.1.332
// delivered on this box (I-1766): an auth line with the session's peer
// token, then one user line, then the write side closes.
func TestSendWritesTheAuthThenTheMessage(t *testing.T) {
	sock, got := listen(t)
	dir := keyDir(t, "501", "tok-0123456789abcdef0123456789ab")
	err := Send(context.Background(), Message{Socket: sock, PID: 501, SessionsDir: dir, MsgID: "m1", From: "uds:/run/repose/say.sock", Text: "run the tests"})
	if err != nil {
		t.Fatal(err)
	}
	lines := <-got
	if len(lines) != 2 {
		t.Fatalf("lines = %q, want 2", lines)
	}
	var auth map[string]string
	if json.Unmarshal([]byte(lines[0]), &auth) != nil || auth["type"] != "auth" || auth["token"] != "tok-0123456789abcdef0123456789ab" {
		t.Fatalf("auth line = %q", lines[0])
	}
	var user struct {
		Type     string `json:"type"`
		From     string `json:"from"`
		MsgID    string `json:"msg_id"`
		Priority string `json:"priority"`
		Message  struct {
			Role    string `json:"role"`
			Content string `json:"content"`
		} `json:"message"`
	}
	if err := json.Unmarshal([]byte(lines[1]), &user); err != nil {
		t.Fatal(err)
	}
	if user.Type != "user" || user.From != "uds:/run/repose/say.sock" || user.MsgID != "m1" || user.Priority != "next" || user.Message.Role != "user" || user.Message.Content != "run the tests" {
		t.Fatalf("user line = %q", lines[1])
	}
}

func TestSendWithoutASession(t *testing.T) {
	sock, _ := listen(t)
	if err := Send(context.Background(), Message{Socket: sock, PID: 501, SessionsDir: t.TempDir(), Text: "x"}); !errors.Is(err, ErrNoSession) {
		t.Fatalf("no key file: %v, want ErrNoSession", err)
	}
	dir := keyDir(t, "501", "tok")
	if err := Send(context.Background(), Message{Socket: filepath.Join(t.TempDir(), "gone.sock"), PID: 501, SessionsDir: dir, Text: "x"}); !errors.Is(err, ErrNoInbox) {
		t.Fatalf("nothing listening: %v, want ErrNoInbox", err)
	}
	if err := Send(context.Background(), Message{Socket: sock, PID: 0, SessionsDir: dir, Text: "x"}); err == nil {
		t.Fatal("pid 0 accepted")
	}
}

// cr-say second pass P1: Claude Code drops a repeat by sender and text,
// so each say id is its own sender, and a resend of one id is the same
// sender, which Claude Code still drops.
func TestFromIsOneSenderPerMessage(t *testing.T) {
	a, b := From("0199aaaa-0000-7000-8000-000000000001"), From("0199aaaa-0000-7000-8000-000000000002")
	if a == b {
		t.Fatalf("two say ids, one sender: %q", a)
	}
	if a != "uds:/run/repose/say-0199aaaa-0000-7000-8000-000000000001.sock" {
		t.Fatalf("from = %q", a)
	}
	if From("0199aaaa-0000-7000-8000-000000000001") != a {
		t.Fatal("a resend of one say id is another sender")
	}
	if got := From("../x y\n"); got != "uds:/run/repose/say-xy.sock" {
		t.Fatalf("an odd id gives %q", got)
	}
}
