// Package handover replaces a running program with the one now on disk on the
// same listening sockets, so that nobody who connects is refused and what is
// under way in the old process can end there (docs/interfaces/guest-layer.md,
// "guestd", DECISIONS I-2709). The gateway does the same with code of its own
// (cmd/gateway, I-471).
//
// The two processes take turns: the new one says that it runs, the old one stops
// its work and says go, the new one starts its work and says that it serves.
package handover

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

// GuestdSocket is where a guestd is asked to hand over.
const GuestdSocket = "/run/repose/guestd.sock"

const (
	envNames = "REPOSE_HANDOVER_LISTENERS"
	envPipes = "REPOSE_HANDOVER_PIPES"

	wordRuns   = "runs"
	wordGo     = "go"
	wordServes = "serves"
)

var (
	// RunLimit is how long the new program may take to run at all. The old one
	// has given nothing up until then, so a machine under load can have time.
	RunLimit = 30 * time.Second
	// ServeLimit is how long it may take from go until it serves.
	ServeLimit = 30 * time.Second
)

// Socket is a listening socket by the name both sides know it by.
type Socket struct {
	Name string
	File *os.File
}

// Pass returns a copy of a listener's socket for a successor. It is not the
// listener's own File: handing that to a child turns the shared socket to
// blocking mode, and then the old process hangs in accept until somebody
// connects once more.
func Pass(name string, ln syscall.Conn) (Socket, error) {
	raw, err := ln.SyscallConn()
	if err != nil {
		return Socket{}, err
	}
	var dup int
	var dupErr error
	if err := raw.Control(func(fd uintptr) { dup, dupErr = unix.FcntlInt(fd, unix.F_DUPFD_CLOEXEC, 0) }); err != nil {
		return Socket{}, err
	}
	if dupErr != nil {
		return Socket{}, dupErr
	}
	return Socket{Name: name, File: os.NewFile(uintptr(dup), name)}, nil
}

// Successor is the new process, as the old one sees it.
type Successor struct {
	cmd  *exec.Cmd
	say  *os.File
	hear *bufio.Reader
	pipe *os.File

	ended chan struct{}
}

// Gone is closed when the successor has ended and nobody took over from it, by
// the word of the control socket at path. Until the old process ends too, nobody
// else hears of that: systemd is not the successor's parent. It is the parent of
// one that a successor started, once that successor has ended.
func (s *Successor) Gone(path string) <-chan struct{} {
	gone := make(chan struct{})
	go func() {
		<-s.ended
		if !Answers(path) {
			close(gone)
		}
	}()
	return gone
}

// Answers reports whether a program that can hand over runs.
func Answers(path string) bool {
	c, err := net.DialTimeout("unix", path, 2*time.Second)
	if err != nil {
		return false
	}
	_ = c.Close()
	return true
}

// Start runs exe with args on the given sockets, and returns when it says that
// it runs. The files are closed.
func Start(exe string, args []string, socks []Socket) (*Successor, error) {
	names := make([]string, 0, len(socks))
	files := make([]*os.File, 0, len(socks)+2)
	for _, s := range socks {
		names, files = append(names, s.Name), append(files, s.File)
	}
	shut := func() {
		for _, f := range files {
			_ = f.Close()
		}
	}
	hearR, hearW, err := os.Pipe()
	if err != nil {
		shut()
		return nil, err
	}
	sayR, sayW, err := os.Pipe()
	if err != nil {
		shut()
		_, _ = hearR.Close(), hearW.Close()
		return nil, err
	}
	at := 3 + len(files)
	files = append(files, hearW, sayR)
	cmd := exec.Command(exe, args...)
	cmd.Env = append(os.Environ(), envNames+"="+strings.Join(names, ","), envPipes+"="+strconv.Itoa(at))
	cmd.Stdout, cmd.Stderr, cmd.ExtraFiles = os.Stdout, os.Stderr, files
	s := &Successor{cmd: cmd, say: sayW, hear: bufio.NewReader(hearR), pipe: hearR, ended: make(chan struct{})}
	err = cmd.Start()
	// Before the wait: with this side's own copy of the pipe open, a successor
	// that dies would look like one that is slow.
	shut()
	if err != nil {
		_, _ = hearR.Close(), sayW.Close()
		return nil, err
	}
	go func() { _ = cmd.Wait(); close(s.ended) }()
	if err := s.expect(wordRuns, RunLimit); err != nil {
		s.Kill()
		return nil, err
	}
	return s, nil
}

func (s *Successor) expect(word string, limit time.Duration) error {
	_ = s.pipe.SetReadDeadline(time.Now().Add(limit))
	got, err := s.hear.ReadString('\n')
	if got = strings.TrimSpace(got); got == word {
		return nil
	}
	if err == nil {
		err = fmt.Errorf("it said %q", got)
	}
	return fmt.Errorf("the new process did not say %q: %w", word, err)
}

// Go lets the successor work, and returns when it serves.
func (s *Successor) Go() error {
	if _, err := s.say.WriteString(wordGo + "\n"); err != nil {
		return err
	}
	return s.expect(wordServes, ServeLimit)
}

// PID is the successor's process.
func (s *Successor) PID() int { return s.cmd.Process.Pid }

// Kill ends a successor that is not wanted.
func (s *Successor) Kill() {
	_ = s.cmd.Process.Kill()
	_, _ = s.pipe.Close(), s.say.Close()
}

// Inherited is what a program finds that was started by the one before it.
type Inherited struct {
	Listeners map[string]net.Listener
	say       *os.File
	hear      *os.File
}

// FromParent returns what the program before this one passed on, nil when this
// one was started in the ordinary way.
func FromParent() (*Inherited, error) {
	at, err := strconv.Atoi(os.Getenv(envPipes))
	names := os.Getenv(envNames)
	_, _ = os.Unsetenv(envPipes), os.Unsetenv(envNames)
	if err != nil {
		return nil, nil
	}
	in := &Inherited{Listeners: map[string]net.Listener{}, say: os.NewFile(uintptr(at), "say"), hear: os.NewFile(uintptr(at+1), "hear")}
	for fd := 3; fd <= at+1; fd++ {
		syscall.CloseOnExec(fd)
	}
	for i, name := range strings.Split(names, ",") {
		if name == "" {
			continue
		}
		f := os.NewFile(uintptr(3+i), name)
		ln, err := net.FileListener(f)
		_ = f.Close()
		if err != nil {
			return nil, fmt.Errorf("take over the listener %s: %w", name, err)
		}
		in.Listeners[name] = ln
	}
	return in, nil
}

// Await says that this program runs, and returns when the one before it has
// stopped its work. When that one dies instead, it returns an error.
func (in *Inherited) Await() error {
	if _, err := in.say.WriteString(wordRuns + "\n"); err != nil {
		return err
	}
	got, err := bufio.NewReader(in.hear).ReadString('\n')
	_ = in.hear.Close()
	if strings.TrimSpace(got) != wordGo {
		if err == nil || errors.Is(err, io.EOF) {
			err = errors.New("it ended")
		}
		return fmt.Errorf("the process before this one did not hand over: %w", err)
	}
	return nil
}

// Serving says that this program does the work now.
func (in *Inherited) Serving() {
	_, _ = in.say.WriteString(wordServes + "\n")
	_ = in.say.Close()
}

// ---------- the word from the unit's ExecReload ----------

type request struct {
	Exe string `json:"exe"`
}

type reply struct {
	PID   int    `json:"pid,omitempty"`
	Error string `json:"error,omitempty"`
}

// Control is the socket on which a running program is asked to hand over.
type Control struct {
	ln *net.UnixListener
}

// ListenControl makes the socket, for root alone.
func ListenControl(path string) (*Control, error) {
	if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
		return nil, err
	}
	ln, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		return nil, err
	}
	ln.SetUnlinkOnClose(false) // by then it can be the next program's
	if err := os.Chmod(path, 0o600); err != nil {
		_ = ln.Close()
		return nil, err
	}
	return &Control{ln: ln}, nil
}

// Serve calls hand for each request, one at a time, and answers with what comes
// back. It returns after the first that succeeded.
func (c *Control) Serve(hand func(exe string) (pid int, err error)) {
	for {
		conn, err := c.ln.Accept()
		if err != nil {
			return
		}
		_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
		var q request
		if json.NewDecoder(conn).Decode(&q) != nil || q.Exe == "" {
			_ = conn.Close()
			continue
		}
		pid, err := hand(q.Exe)
		r := reply{PID: pid}
		if err != nil {
			r.Error = err.Error()
		}
		_ = json.NewEncoder(conn).Encode(r)
		_ = conn.Close()
		if err == nil {
			_ = c.ln.Close()
			return
		}
	}
}

// Close stops taking requests.
func (c *Control) Close() { _ = c.ln.Close() }

// Ask is what ExecReload does: it asks the running program to hand over to exe,
// and returns when exe serves.
func Ask(path, exe string) (pid int, err error) {
	conn, err := net.DialTimeout("unix", path, 5*time.Second)
	if err != nil {
		return 0, fmt.Errorf("nobody to take over from: %w", err)
	}
	defer func() { _ = conn.Close() }()
	_ = conn.SetDeadline(time.Now().Add(RunLimit + ServeLimit + 15*time.Second))
	if err := json.NewEncoder(conn).Encode(request{Exe: exe}); err != nil {
		return 0, err
	}
	var r reply
	if err := json.NewDecoder(conn).Decode(&r); err != nil {
		return 0, fmt.Errorf("the running program ended in the middle: %w", err)
	}
	if r.Error != "" {
		return 0, errors.New(r.Error)
	}
	return r.PID, nil
}
