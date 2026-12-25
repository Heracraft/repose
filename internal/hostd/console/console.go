// Package console captures a guest's serial output. Cloud Hypervisor cannot
// reopen a log file for rotation, so the runner passes `--serial socket=`
// and a Tailer copies the socket into console.log, rotating at 64 MB and
// keeping 3 old files. Fluent Bit tails the current file. What one guest
// adds to its log is rate-limited, so a guest printing without pause cannot
// fill the host's shared log buffer or the log store (DECISIONS I-452).
package console

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"time"
)

// Defaults from workstream 03 §5.13, and the rate limit of I-452: 2 KiB a
// second sustained, with 1 MiB at once, which a boot log fits in.
const (
	RotateBytes = 64 << 20
	Keep        = 3
	RateBytes   = 2 << 10
	BurstBytes  = 1 << 20
)

// DetachMax bounds how long an ending capture waits for the hypervisor to
// let go of the connection (see detach).
var DetachMax = 2 * time.Second

// checkEvery is how often a capture looks whether its machine can still
// write to its console (see check).
const (
	checkEvery = time.Minute
	checkAgain = 2 * time.Second
	// hostd's own start needs a moment to reach the machine, so a release
	// that fails is tried each checkAgain for checkFast, and is a failure
	// worth telling after blockedAfter.
	checkFast    = time.Minute
	blockedAfter = 5 * time.Minute
)

// Tailer copies one guest's console socket into its log.
type Tailer struct {
	Socket string
	Log    string
	Rotate int64
	Keep   int
	// Retry is the reconnect interval while the socket is absent.
	Retry time.Duration
	// Rate and Burst are a token bucket on what reaches the log, in bytes:
	// Rate a second, Burst at once; Rate 0 is unlimited. Output over it is
	// still read from the socket, so the guest's console never stalls,
	// and dropped; one line in the log then says how much went.
	Rate  int64
	Burst int64
	// Now is the clock; nil means time.Now.
	Now func() time.Time
	// ID names the guest in Store, which holds a copy of the connection
	// while hostd is away; a nil Store holds none.
	ID    string
	Store *Store
	// Conn is the connection the last hostd left for this guest, if any
	// (Store.Take); Run reads on from it.
	Conn *net.UnixConn
	// Release has the machine let go of a console its hypervisor no longer
	// reads (I-2714); nil leaves it. Released hears of a success, and once
	// of a failure that lasted blockedAfter. It is tried on either way.
	Release  func(context.Context) error
	Released func(err error)

	mu      sync.Mutex
	written int64
	f       *os.File
	tokens  float64
	filled  time.Time
	dropped int64
}

// New returns a Tailer with the documented defaults.
func New(socket, log string) *Tailer {
	return &Tailer{Socket: socket, Log: log, Rotate: RotateBytes, Keep: Keep, Retry: 500 * time.Millisecond, Rate: RateBytes, Burst: BurstBytes}
}

func (t *Tailer) now() time.Time {
	if t.Now != nil {
		return t.Now()
	}
	return time.Now()
}

// allow takes n bytes from the bucket, refilled for the time since the
// last call; false means the bytes are over the limit.
func (t *Tailer) allow(n int) bool {
	if t.Rate <= 0 {
		return true
	}
	now := t.now()
	if t.filled.IsZero() {
		t.tokens = float64(t.Burst)
	} else if d := now.Sub(t.filled); d > 0 {
		t.tokens += d.Seconds() * float64(t.Rate)
		if t.tokens > float64(t.Burst) {
			t.tokens = float64(t.Burst)
		}
	}
	t.filled = now
	if t.tokens < float64(n) {
		return false
	}
	t.tokens -= float64(n)
	return true
}

// ErrNotNow is Release's answer for a machine that nobody waits in now.
var ErrNotNow = errors.New("not now")

// NotCaptured is the last line in the log of a machine that was released:
// it has no console from here to its next start.
const NotCaptured = "[repose: no console from here to the next start]"

// droppedLine is the line the log gets in place of output over the limit.
func (t *Tailer) droppedLine() []byte {
	return []byte(fmt.Sprintf("\n[repose: %d bytes of console output dropped, over the limit of %d bytes a second]\n", t.dropped, t.Rate))
}

func (t *Tailer) open() error {
	f, err := os.OpenFile(t.Log, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o640)
	if err != nil {
		return err
	}
	st, err := f.Stat()
	if err != nil {
		_ = f.Close() // stat failed; nothing was written
		return err
	}
	t.f, t.written = f, st.Size()
	return nil
}

func (t *Tailer) rotate() error {
	if t.f != nil {
		_ = t.f.Close() // rotating; the old file is renamed next
		t.f = nil
	}
	for i := t.Keep; i >= 1; i-- {
		from := t.Log
		if i > 1 {
			from = fmt.Sprintf("%s.%d", t.Log, i-1)
		}
		to := fmt.Sprintf("%s.%d", t.Log, i)
		if err := os.Rename(from, to); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	return t.open()
}

// Write appends to the log, rotating when the size cap is reached. Output
// over the rate limit is counted and dropped, and reported as written, so
// the caller keeps reading the socket.
func (t *Tailer) Write(p []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.Log == "" {
		return len(p), nil // read only to end a connection (Store.Detach)
	}
	if !t.allow(len(p)) {
		t.dropped += int64(len(p))
		return len(p), nil
	}
	if t.dropped > 0 {
		if err := t.write(t.droppedLine()); err != nil {
			return 0, err
		}
		t.dropped = 0
	}
	if err := t.write(p); err != nil {
		return 0, err
	}
	return len(p), nil
}

func (t *Tailer) write(p []byte) error {
	if t.f == nil {
		if err := t.open(); err != nil {
			return err
		}
	}
	if t.written+int64(len(p)) > t.Rotate {
		if err := t.rotate(); err != nil {
			return err
		}
	}
	n, err := t.f.Write(p)
	t.written += int64(n)
	return err
}

// Close closes the log, first noting any output dropped since the last
// write.
func (t *Tailer) Close() error {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.dropped > 0 {
		_ = t.write(t.droppedLine()) // best effort: the capture is ending either way
		t.dropped = 0
	}
	if t.f == nil {
		return nil
	}
	err := t.f.Close()
	t.f = nil
	return err
}

// Run connects to the socket (retrying while the hypervisor is starting)
// and copies until ctx ends. A dropped connection is retried, since a
// guest restart recreates the socket.
func (t *Tailer) Run(ctx context.Context) error {
	defer func() { _ = t.Close() }() // the log is append-only; nothing is lost on a close error
	if err := os.MkdirAll(filepath.Dir(t.Log), 0o750); err != nil {
		return err
	}
	c := t.Conn
	for {
		if c == nil {
			c, _ = t.Store.dial(t.ID, t.Socket) // the hypervisor is not there yet
		}
		if c != nil {
			if err := t.copy(ctx, c); err != nil {
				return err
			}
			c = nil
		}
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(t.Retry):
		}
	}
}

// copy reads one connection into the log until either side ends it. Its
// error is the log's.
func (t *Tailer) copy(ctx context.Context, c *net.UnixConn) error {
	buf := make([]byte, 32<<10)
	cut := make(chan struct{})
	stop := context.AfterFunc(ctx, func() {
		defer close(cut)
		_ = c.SetReadDeadline(time.Now()) // ends the read below
	})
	detach := func() error {
		if !stop() {
			<-cut // or its deadline would end detach's reading too
		}
		return t.detach(c, buf)
	}
	defer stop()
	pid := peerPID(c)
	var gone goneReader
	check := time.Now() // the first look is at once: the last hostd may have left the machine waiting
	for {
		if !time.Now().Before(check) {
			check = time.Now().Add(gone.look(ctx, t, pid))
		}
		_ = c.SetReadDeadline(check) // a closed connection says so on the read
		if ctx.Err() != nil {
			return detach()
		}
		n, rerr := c.Read(buf)
		if n > 0 {
			if _, werr := t.Write(buf[:n]); werr != nil {
				return errors.Join(werr, detach()) // giving up on the log, not on the machine
			}
		}
		if rerr != nil && !errors.Is(rerr, os.ErrDeadlineExceeded) {
			_ = c.Close() // the hypervisor closed it, so nothing is unread
			t.Store.drop(t.ID)
			return nil
		}
	}
}

// detach ends a connection while the hypervisor may still be writing.
// Closing a unix socket with bytes unread hands the peer ECONNRESET, and
// Cloud Hypervisor 53's serial thread exits on that error with the dead
// connection still in place: every later byte the guest writes fails, the
// UART's transmit-empty interrupt never comes, and whoever writes to the
// console in the guest waits for good (I-186, I-2713). So this side only
// says it is done writing. The hypervisor reads that as the end, lets go
// of the connection and keeps further output in its own buffer; everything
// it had sent is read here up to its close.
//
// A hypervisor that does not close in time leaves a copy in the Store,
// which the next hostd takes over.
func (t *Tailer) detach(c *net.UnixConn, buf []byte) error {
	defer func() { _ = c.Close() }() // read to the end, or the Store has a copy
	if runtime.GOOS == "darwin" {
		return nil // a Mac's launcher drops a reader that is gone
	}
	_ = c.CloseWrite() // fails only on a connection that is gone, and the read then says so
	_ = c.SetReadDeadline(time.Now().Add(DetachMax))
	var werr error
	for {
		n, rerr := c.Read(buf)
		if n > 0 && werr == nil {
			_, werr = t.Write(buf[:n])
		}
		if rerr != nil {
			if !errors.Is(rerr, os.ErrDeadlineExceeded) {
				t.Store.drop(t.ID)
			}
			return werr
		}
	}
}

// threadGone is readerGone; tests replace it.
var threadGone = readerGone

// goneReader is what one connection's looks at its hypervisor found.
type goneReader struct {
	since          time.Time // the first look that found the thread gone
	released, told bool
}

// look has the machine release its console when the hypervisor lost the
// thread that reads it, and says when to look again. It acts from the
// second look on: a hypervisor that starts has no such thread yet.
func (g *goneReader) look(ctx context.Context, t *Tailer, pid int) time.Duration {
	if t.Release == nil || g.released || pid == 0 || !threadGone(pid) {
		g.since = time.Time{}
		return checkEvery
	}
	if g.since.IsZero() {
		g.since = time.Now()
		return checkAgain
	}
	err := t.Release(ctx)
	switch {
	case err == nil:
		g.released = true
		_, _ = t.Write([]byte("\n" + NotCaptured + "\n")) // the log says itself why it ends here
		if t.Released != nil {
			t.Released(nil)
		}
		return checkEvery
	case errors.Is(err, ErrNotNow):
		g.since = time.Time{}
		return checkEvery
	}
	if time.Since(g.since) > blockedAfter && !g.told && ctx.Err() == nil {
		g.told = true
		if t.Released != nil {
			t.Released(err)
		}
	}
	if time.Since(g.since) < checkFast {
		return checkAgain
	}
	return checkEvery
}

// Detach ends every connection the last hostd left that no capture took:
// its machine is gone, or hostd no longer runs it.
func (s *Store) Detach() {
	for _, id := range s.left() {
		if c := s.Take(id); c != nil {
			t := &Tailer{ID: id, Store: s}
			_ = t.detach(c, make([]byte, 32<<10)) // nothing is written
		}
	}
}
