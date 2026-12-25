//go:build linux

package console

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/sys/unix"

	"github.com/heracraft/repose/internal/hostd/shell"
)

// Store has systemd hold a copy of each console connection, in hostd's
// unit's file descriptor store. A hostd that is killed then closes none of
// them: the hypervisor keeps writing into the connection and, once that is
// full, into its own buffer, and the next hostd reads on where this one
// stopped. Without it the kernel closes the connections with bytes unread,
// which ends the serial thread of Cloud Hypervisor 53 (I-2713). A nil Store
// holds nothing.
type Store struct {
	notify string
	log    *slog.Logger

	mu   sync.Mutex
	kept map[string]*net.UnixConn
}

const (
	storePrefix = "console-"
	storeMax    = 1024
)

// OpenStore takes over what systemd kept from the last hostd, and gives
// hostd's unit a store when it has none: an update brings the binary only,
// so the setting is hostd's own to make. It lives in /run, a drop-in no
// other hostd reads.
func OpenStore(ctx context.Context, r shell.Runner, log *slog.Logger) *Store {
	s := &Store{notify: "/run/systemd/notify", log: log, kept: map[string]*net.UnixConn{}}
	s.inherit()
	unit := ownUnit()
	if unit == "" {
		return nil // not a service: a test or a shell
	}
	if err := ensureStore(ctx, r, unit); err != nil {
		log.Warn("no store for console connections", "event", "console_store", "err", err.Error())
		return nil
	}
	return s
}

func (s *Store) inherit() {
	n, _ := strconv.Atoi(os.Getenv("LISTEN_FDS"))
	pid, _ := strconv.Atoi(os.Getenv("LISTEN_PID"))
	names := strings.Split(os.Getenv("LISTEN_FDNAMES"), ":")
	for _, k := range []string{"LISTEN_FDS", "LISTEN_PID", "LISTEN_FDNAMES", "NOTIFY_SOCKET"} {
		_ = os.Unsetenv(k) // not for the programs hostd starts
	}
	if pid != os.Getpid() {
		return
	}
	for i := range n {
		unix.CloseOnExec(3 + i)
		f := os.NewFile(uintptr(3+i), "console")
		if i >= len(names) || !strings.HasPrefix(names[i], storePrefix) {
			continue // not ours to judge
		}
		c, err := net.FileConn(f)
		_ = f.Close() // FileConn has its own copy
		if uc, ok := c.(*net.UnixConn); err == nil && ok {
			s.kept[strings.TrimPrefix(names[i], storePrefix)] = uc
		}
	}
}

// ownUnit is the service hostd runs in, "" outside one.
func ownUnit() string {
	b, err := os.ReadFile("/proc/self/cgroup")
	if err != nil {
		return ""
	}
	u := filepath.Base(strings.TrimSpace(string(b)))
	if !strings.HasSuffix(u, ".service") || strings.HasPrefix(u, "user@") {
		return ""
	}
	return u
}

func ensureStore(ctx context.Context, r shell.Runner, unit string) error {
	size := func() int {
		out, err := r.Run(ctx, "systemctl", "show", "-p", "FileDescriptorStoreMax", "--value", unit)
		if err != nil {
			return 0
		}
		n, _ := strconv.Atoi(strings.TrimSpace(string(out.Stdout)))
		return n
	}
	if size() > 0 {
		return nil
	}
	dir := "/run/systemd/system/" + unit + ".d"
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	// Preserve keeps the store through a stop as well (systemd 254 on;
	// older ones say they do not know it and go on).
	conf := fmt.Sprintf("# Written by hostd at its start (DECISIONS I-2713).\n[Service]\nFileDescriptorStoreMax=%d\nFileDescriptorStorePreserve=yes\n", storeMax)
	if err := os.WriteFile(filepath.Join(dir, "50-repose-console.conf"), []byte(conf), 0o644); err != nil {
		return err
	}
	if _, err := r.Run(ctx, "systemctl", "daemon-reload"); err != nil {
		return err
	}
	if size() == 0 {
		return errors.New("the unit's setting did not take")
	}
	return nil
}

// Take returns the connection the last hostd left for id, once.
func (s *Store) Take(id string) *net.UnixConn {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	c := s.kept[id]
	delete(s.kept, id)
	return c
}

// left lists the connections nobody has taken.
func (s *Store) left() []string {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	var ids []string
	for id := range s.kept {
		ids = append(ids, id)
	}
	return ids
}

// dial connects to the console socket. systemd has its copy before the
// connection exists: the hypervisor sends all it has buffered at once.
func (s *Store) dial(id, path string) (*net.UnixConn, error) {
	if s == nil {
		return net.DialUnix("unix", nil, &net.UnixAddr{Name: path, Net: "unix"})
	}
	if _, err := os.Stat(path); err != nil {
		return nil, err
	}
	fd, err := unix.Socket(unix.AF_UNIX, unix.SOCK_STREAM|unix.SOCK_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	f := os.NewFile(uintptr(fd), "console")
	defer func() { _ = f.Close() }() // the connection below is a copy
	if err := s.send("FDSTORE=1\nFDPOLL=0\nFDNAME="+storePrefix+id, fd); err != nil {
		// Capture without a copy is what every hostd did before.
		s.log.Warn("console connection not stored", "event", "console_store", "guest_id", id, "err", err.Error())
	}
	if err := unix.Connect(fd, &unix.SockaddrUnix{Name: path}); err != nil {
		s.drop(id)
		return nil, err
	}
	c, err := net.FileConn(f)
	if err != nil {
		s.drop(id)
		return nil, err
	}
	return c.(*net.UnixConn), nil
}

// drop has systemd let go of id's connection.
func (s *Store) drop(id string) {
	if s == nil {
		return
	}
	if err := s.send("FDSTOREREMOVE=1\nFDNAME="+storePrefix+id, -1); err != nil {
		s.log.Warn("stored console connection not removed", "event", "console_store", "guest_id", id, "err", err.Error())
	}
}

// send notifies systemd and waits until it has read the message.
func (s *Store) send(msg string, fd int) error {
	sock, err := unix.Socket(unix.AF_UNIX, unix.SOCK_DGRAM|unix.SOCK_CLOEXEC, 0)
	if err != nil {
		return err
	}
	defer func() { _ = unix.Close(sock) }() // a datagram socket; nothing is pending
	to := &unix.SockaddrUnix{Name: s.notify}
	var rights []byte
	if fd >= 0 {
		rights = unix.UnixRights(fd)
	}
	if err := unix.Sendmsg(sock, []byte(msg), rights, to, 0); err != nil {
		return err
	}
	// BARRIER: systemd closes its copy of the pipe's end once it got this
	// far.
	var p [2]int
	if err := unix.Pipe2(p[:], unix.O_CLOEXEC); err != nil {
		return err
	}
	defer func() { _ = unix.Close(p[0]) }() // nothing is ever written to it
	err = unix.Sendmsg(sock, []byte("BARRIER=1"), unix.UnixRights(p[1]), to, 0)
	_ = unix.Close(p[1]) // systemd has the last copy
	if err != nil {
		return err
	}
	fds := []unix.PollFd{{Fd: int32(p[0])}}
	for end := time.Now().Add(5 * time.Second); ; {
		n, err := unix.Poll(fds, int(max(0, time.Until(end).Milliseconds())))
		switch {
		case errors.Is(err, unix.EINTR):
		case err != nil:
			return err
		case n == 0:
			return errors.New("systemd did not answer")
		default:
			return nil
		}
	}
}

// peerPID is the hypervisor: the process that listens on the socket.
func peerPID(c *net.UnixConn) int {
	rc, err := c.SyscallConn()
	if err != nil {
		return 0
	}
	pid := 0
	_ = rc.Control(func(fd uintptr) { // pid stays 0 on an error
		if u, err := unix.GetsockoptUcred(int(fd), unix.SOL_SOCKET, unix.SO_PEERCRED); err == nil {
			pid = int(u.Pid)
		}
	})
	return pid
}
