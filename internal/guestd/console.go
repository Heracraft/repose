package guestd

import (
	"io"
	"os"
	"strconv"
	"sync"

	"golang.org/x/sys/unix"
)

// ConsoleTee writes each log line to w and to the machine's console, so
// hostd's console log carries guestd's lines. A console nobody reads takes
// none and is not waited for: the line is then missing there and is still
// in the journal. journald used to write them, waits for a console, and
// stopped every program that logs with it (DECISIONS I-2715).
func ConsoleTee(w io.Writer, path string) io.Writer {
	if path == "" {
		return w
	}
	return &consoleTee{w: w, path: path, fd: -1, prefix: "guestd[" + strconv.Itoa(os.Getpid()) + "]: "}
}

type consoleTee struct {
	w      io.Writer
	path   string
	prefix string

	mu  sync.Mutex
	fd  int
	cut bool // the last line did not go out whole
}

func (c *consoleTee) Write(p []byte) (int, error) {
	c.mu.Lock()
	c.console(p)
	c.mu.Unlock()
	return c.w.Write(p)
}

func (c *consoleTee) console(p []byte) {
	line := []byte(c.prefix + string(p))
	if c.cut {
		line = append([]byte("\n"), line...)
	}
	for range 2 { // a getty that starts hangs up on whoever had it open
		if c.fd < 0 {
			fd, err := unix.Open(c.path, unix.O_WRONLY|unix.O_NOCTTY|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
			if err != nil {
				return
			}
			c.fd = fd
		}
		n, err := unix.Write(c.fd, line)
		if err == nil || err == unix.EAGAIN {
			c.cut = max(n, 0) < len(line) && (n > 0 || c.cut)
			return
		}
		_ = unix.Close(c.fd) // hung up; opened again
		c.fd = -1
	}
}
