package hold

import (
	"bufio"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"math"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime/debug"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

const (
	// maxPending bounds what waits in the holder's own memory: for a daemon
	// that reads slowly, or for room in the journal. Past it the holder stops
	// reading the CLI, which then waits on its pipe as it would with no holder.
	maxPending = 4 << 20
	// maxStdin bounds what the CLI has not read yet. Past it the daemon waits.
	maxStdin = 64 << 20
	// drainAfterExit is how long output still counts once the CLI is gone: a
	// server it started can hold the pipe for ever.
	drainAfterExit = 2 * time.Second
	stopGrace      = 8 * time.Second
	lossyRetry     = time.Second
	lastWords      = 300 * time.Millisecond
)

// Options are what `repose-hold` is started with.
type Options struct {
	Dir    string // of its own, beside those of the other agents
	Agent  string
	CapOwn int64
	CapAll int64
	Argv   []string
	Say    io.Writer // the daemon that starts this one reads one line from it
}

type holder struct {
	dir   string
	hello Hello

	mu       sync.Mutex
	cond     *sync.Cond
	j        journal
	next     uint64
	unsaved  []Rec // what the journal refused and no daemon has yet
	unsavedN int
	lossy    bool // something was handed on and is not in the journal
	retryAt  time.Time
	exited   bool
	peer     *peer
	met      bool   // a daemon was here
	entering bool   // one is being let in
	attached uint64 // how many daemons so far
	bye      chan struct{}
	byeOnce  sync.Once
	toPack   chan segment

	in      [][]byte
	inN     int
	inClose bool
	inDead  bool
}

// peer is the attached daemon. A later one takes its place.
type peer struct {
	c     net.Conn
	live  bool
	queue [][]byte
	n     int
	gone  bool
	deaf  bool
}

func (h *holder) addLocked(kind byte, data []byte) {
	if h.lossy {
		h.endLossyLocked()
	}
	if h.lossy && (h.peer == nil || !h.peer.live) {
		// From here on nothing is lost, it waits. What waits comes after the
		// hole, so the mark waits before it.
		h.unsaved = append(h.unsaved, Rec{Kind: KindGap, Seq: h.next, At: time.Now().UnixMilli()})
		h.unsavedN += headLen
		h.next++
		h.lossy = false
	}
	r := Rec{Kind: kind, Seq: h.next, At: time.Now().UnixMilli(), Data: data}
	h.next++
	stored := h.storeLocked(r)
	if p := h.peer; p != nil && p.live {
		if !stored {
			h.setLossyLocked()
		}
		h.sendLocked(p, r)
	} else if !stored {
		h.unsaved = append(h.unsaved, r)
		h.unsavedN += headLen + len(data)
	}
	h.cond.Broadcast()
}

// storeLocked puts r into the journal, after everything that waits for room.
func (h *holder) storeLocked(r Rec) bool {
	return !h.lossy && h.saveLocked() && h.j.add(r) == nil
}

func (h *holder) saveLocked() bool {
	for len(h.unsaved) > 0 {
		r := h.unsaved[0]
		if h.j.add(r) != nil {
			return false
		}
		h.unsaved = h.unsaved[1:]
		h.unsavedN -= headLen + len(r.Data)
	}
	h.unsaved = nil
	return true
}

func (h *holder) setLossyLocked() {
	if h.lossy {
		return
	}
	h.lossy, h.retryAt = true, time.Now().Add(lossyRetry)
	if h.peer != nil && h.peer.live {
		h.sendLocked(h.peer, Rec{Kind: KindLossy, Seq: h.next})
	}
}

// endLossyLocked keeps records again when there is room, and marks the hole: a
// turn that began before the mark cannot be read from the journal.
func (h *holder) endLossyLocked() {
	if time.Now().Before(h.retryAt) {
		return
	}
	h.retryAt = time.Now().Add(lossyRetry)
	gap := Rec{Kind: KindGap, Seq: h.next, At: time.Now().UnixMilli()}
	if h.j.room(limitEvery) != nil || h.j.add(gap) != nil {
		return
	}
	h.next++
	h.lossy = false
	if h.peer != nil && h.peer.live {
		h.sendLocked(h.peer, gap)
	}
}

func (h *holder) sendLocked(p *peer, r Rec) {
	if p.deaf {
		return
	}
	b := appendRec(nil, r)
	p.queue = append(p.queue, b)
	p.n += len(b)
	h.cond.Broadcast()
}

// pump takes the CLI's output. It waits while too much is on its way.
func (h *holder) pump(r io.Reader, kind byte) {
	buf := make([]byte, 64<<10)
	for {
		n, err := r.Read(buf)
		if n > 0 {
			h.mu.Lock()
			for h.pendingLocked() > maxPending {
				h.cond.Wait()
			}
			h.addLocked(kind, append([]byte(nil), buf[:n]...))
			h.mu.Unlock()
		}
		if err != nil {
			return
		}
	}
}

func (h *holder) pendingLocked() int {
	if h.peer != nil && h.peer.live {
		return h.peer.n
	}
	return h.unsavedN
}

func (h *holder) feed(w io.WriteCloser) {
	for {
		h.mu.Lock()
		for len(h.in) == 0 && !h.inClose {
			h.cond.Wait()
		}
		if len(h.in) == 0 {
			h.inDead = true
			h.mu.Unlock()
			_ = w.Close()
			return
		}
		b := h.in[0]
		h.mu.Unlock()
		_, err := w.Write(b)
		h.mu.Lock()
		h.in = h.in[1:]
		h.inN -= len(b)
		if err != nil {
			h.in, h.inN, h.inDead = nil, 0, true
		}
		h.cond.Broadcast()
		h.mu.Unlock()
		if err != nil {
			_ = w.Close()
			return
		}
	}
}

// packer packs full segments one at a time, away from the lock.
func (h *holder) packer() {
	for s := range h.toPack {
		size, err := packFile(filepath.Join(h.dir, "j."+strconv.FormatUint(s.first, 10)))
		if err == nil {
			h.mu.Lock()
			h.j.packed(s.first, size)
			h.mu.Unlock()
		}
		debug.FreeOSMemory() // the packer's tables are larger than the holder
	}
}

func (h *holder) serve(c net.Conn) {
	br := bufio.NewReaderSize(c, 64<<10)
	_ = c.SetDeadline(time.Now().Add(5 * time.Second))
	var ask AttachAsk
	if r, err := readRec(br); err != nil || r.Kind != KindAttach || json.Unmarshal(r.Data, &ask) != nil {
		_ = c.Close() // not a daemon: the one that is attached stays
		return
	}
	h.mu.Lock()
	if ask.After != 0 && ask.After != h.attached {
		h.mu.Unlock()
		_ = c.Close()
		return
	}
	// What a daemon said before it died can still be unread. It counts, so its
	// connection is read to the end first. One that lives is put out.
	late := false
	wait := time.AfterFunc(lastWords, func() { h.mu.Lock(); late = true; h.mu.Unlock(); h.cond.Broadcast() })
	for h.entering || h.peer != nil && !late {
		h.cond.Wait()
	}
	wait.Stop()
	if ask.After != 0 && ask.After != h.attached { // somebody came meanwhile
		h.mu.Unlock()
		_ = c.Close()
		return
	}
	h.entering = true
	h.attached++
	hello := h.hello
	hello.Head, hello.Lossy, hello.Attach = h.next, h.lossy, h.attached
	hello.Pin, _ = os.ReadFile(filepath.Join(h.dir, "pin"))
	h.mu.Unlock()
	// A daemon that asked and gave up while this process was stopped is not
	// there to hear it, and must not put out the one that came after it.
	if _, err := c.Write(appendRec(nil, Rec{Kind: KindHello, Data: mustJSON(hello)})); err != nil {
		_ = c.Close()
		h.mu.Lock()
		h.entering = false
		h.cond.Broadcast()
		h.mu.Unlock()
		return
	}
	_ = c.SetDeadline(time.Time{})
	p := &peer{c: c}
	h.mu.Lock()
	if old := h.peer; old != nil {
		old.gone = true
		_ = old.c.Close()
	}
	h.peer, h.met, h.entering = p, true, false
	h.cond.Broadcast()
	h.mu.Unlock()
	go h.write(p)
	for {
		r, err := readRec(br)
		if err != nil || !h.take(p, r) {
			break
		}
	}
	_ = c.Close()
	h.mu.Lock()
	p.gone = true
	if h.peer == p {
		h.peer = nil
	}
	h.cond.Broadcast()
	h.mu.Unlock()
}

// take does what one frame of a daemon asks. It reports false when the daemon
// is no longer the one attached: nothing it says counts then.
func (h *holder) take(p *peer, r Rec) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.peer != p {
		return false
	}
	switch r.Kind {
	case KindRead:
		var q Read
		if json.Unmarshal(r.Data, &q) != nil {
			return false
		}
		go h.replay(p, q)
	case KindWrite:
		note, in, ok := splitWrite(r.Data)
		if !ok {
			return false
		}
		for h.inN > maxStdin && !h.inDead && !p.gone {
			h.cond.Wait()
		}
		if h.peer != p {
			return false
		}
		if len(note) > 0 {
			h.addLocked(KindNote, note)
		}
		if len(in) > 0 && !h.inDead && !h.inClose {
			h.in = append(h.in, in)
			h.inN += len(in)
		}
	case KindClose:
		h.inClose = true
	case KindPin:
		tmp := filepath.Join(h.dir, "pin.new")
		if os.WriteFile(tmp, r.Data, 0o600) == nil {
			_ = os.Rename(tmp, filepath.Join(h.dir, "pin"))
		}
	case KindTrim:
		if len(r.Data) == 8 {
			seq := binary.BigEndian.Uint64(r.Data)
			h.j.trim(seq, h.next)
			if seq >= h.next && h.lossy {
				h.lossy = false // nobody needs what is missing
				h.sendLocked(p, Rec{Kind: KindGap, Seq: h.next})
			}
			h.retryAt = time.Time{}
		}
	case KindBye:
		if h.exited {
			h.byeOnce.Do(func() { close(h.bye) })
		}
	}
	h.cond.Broadcast()
	return true
}

func (h *holder) write(p *peer) {
	for {
		h.mu.Lock()
		for len(p.queue) == 0 && !p.gone {
			h.cond.Wait()
		}
		if p.gone {
			h.mu.Unlock()
			return
		}
		b := p.queue[0]
		h.mu.Unlock()
		if _, err := p.c.Write(b); err != nil {
			// It hears nothing more. What it said before is still to be read, and
			// serve ends after that.
			h.mu.Lock()
			p.deaf, p.live, p.queue, p.n = true, false, nil, 0
			h.cond.Broadcast()
			h.mu.Unlock()
			return
		}
		h.mu.Lock()
		p.queue = p.queue[1:]
		p.n -= len(b)
		h.cond.Broadcast()
		h.mu.Unlock()
	}
}

// replay sends the records a daemon asked for, from the files, so that what a
// long turn wrote is never in memory at once. The newest file is read with the
// lock held: after it nothing is missing, and addLocked goes on from there.
func (h *holder) replay(p *peer, q Read) {
	from := q.From
	send := func(r Rec) {
		if r.Seq < from {
			return
		}
		from = r.Seq + 1
		if q.Kinds == "" || strings.IndexByte(q.Kinds, r.Kind) >= 0 {
			h.sendLocked(p, r)
		}
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	for {
		for p.n > maxPending && !p.gone {
			h.cond.Wait()
		}
		if p.gone {
			return
		}
		s, newest, ok := h.j.holding(from)
		if !ok {
			break
		}
		r, err := openSegment(h.j.path(s), s.packed, s.size)
		if err != nil {
			_ = p.c.Close()
			return
		}
		for {
			if !newest {
				h.mu.Unlock()
			}
			rec, more := r.next()
			if !newest {
				h.mu.Lock()
			}
			if !more {
				break
			}
			for !newest && p.n > maxPending && !p.gone {
				h.cond.Wait()
			}
			send(rec)
		}
		r.close()
		if newest {
			break
		}
		from = max(from, h.j.after(s)) // a file cut short must not be read for ever
	}
	for _, r := range h.unsaved {
		send(r)
	}
	h.sendLocked(p, Rec{Kind: KindEnd, Seq: h.next})
	if q.Live && !p.deaf {
		p.live = true
		if len(h.unsaved) > 0 { // handed on now, and in no file
			h.unsaved, h.unsavedN = nil, 0
			h.setLossyLocked()
		}
	}
	h.cond.Broadcast()
}

// Main runs the CLI and serves its journal until the CLI has ended and the
// attached daemon knows it. It writes one line to o.Say when the socket is up:
// the Hello, or an error.
func Main(o Options) int {
	say := func(v any) { _, _ = o.Say.Write(append(mustJSON(v), '\n')) }
	fail := func(err error) int {
		say(map[string]string{"error": err.Error()})
		return 1
	}
	if err := os.MkdirAll(o.Dir, 0o700); err != nil {
		return fail(err)
	}
	held, err := lock(o.Dir)
	if err != nil {
		return fail(err)
	}
	defer func() { _ = held.Close() }()
	h := &holder{dir: o.Dir, next: 1, bye: make(chan struct{}), toPack: make(chan segment, 1024)}
	h.cond = sync.NewCond(&h.mu)
	h.j = journal{dir: o.Dir, capOwn: o.CapOwn, capAll: o.CapAll, pack: func(s segment) {
		select {
		case h.toPack <- s:
		default: // it stays unpacked
		}
	}}
	path, err := exec.LookPath(o.Argv[0])
	if err != nil {
		_ = os.RemoveAll(o.Dir)
		return fail(err)
	}
	self, err := os.Executable()
	if err != nil {
		return fail(err)
	}
	cmd := exec.Command(self, append([]string{gateArg, path}, o.Argv...)...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return fail(err)
	}
	outR, outW, err := os.Pipe()
	if err != nil {
		return fail(err)
	}
	errR, errW, err := os.Pipe()
	if err != nil {
		return fail(err)
	}
	cmd.Stdout, cmd.Stderr = outW, errW
	gateR, gateW, err := os.Pipe()
	if err != nil {
		return fail(err)
	}
	saidR, saidW, err := os.Pipe()
	if err != nil {
		return fail(err)
	}
	cmd.ExtraFiles = []*os.File{gateR, saidW}
	ln, err := net.Listen("unix", filepath.Join(o.Dir, "s"))
	if err != nil {
		return fail(err)
	}
	_ = os.Chmod(filepath.Join(o.Dir, "s"), 0o600)
	stop := make(chan os.Signal, 1)
	signal.Notify(stop, syscall.SIGTERM)
	signal.Ignore(syscall.SIGHUP, syscall.SIGINT, syscall.SIGPIPE) // Gate gives the CLI its own back
	if err := cmd.Start(); err != nil {
		_ = os.RemoveAll(o.Dir)
		return fail(err)
	}
	for _, f := range []*os.File{outW, errW, gateR, saidW} {
		_ = f.Close()
	}
	h.hello = Hello{Proto: Proto, Holder: os.Getpid(), PID: cmd.Process.Pid, StartTick: startTick(cmd.Process.Pid), Agent: o.Agent}
	// The CLI runs once it is written down who it is. A holder that is killed
	// before that leaves nothing at work that nobody knows of.
	err = os.WriteFile(filepath.Join(o.Dir, "meta"), mustJSON(h.hello), 0o600)
	if err == nil {
		_, err = gateW.Write([]byte{1})
	}
	_ = gateW.Close()
	if err == nil {
		if said, _ := io.ReadAll(saidR); len(said) > 0 {
			err = errors.New(string(said))
		}
	}
	_ = saidR.Close()
	if err != nil {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		_ = os.RemoveAll(o.Dir)
		return fail(err)
	}
	say(h.hello)
	if null, err := os.OpenFile("/dev/null", os.O_RDWR, 0); err == nil {
		for fd := range 3 {
			_ = unix.Dup2(int(null.Fd()), fd)
		}
	}

	go h.feed(stdin)
	go h.packer()
	var readers sync.WaitGroup
	readers.Go(func() { h.pump(outR, KindOut) })
	readers.Go(func() { h.pump(errR, KindErr) })
	go func() {
		for range time.Tick(time.Second) { // room can come back while the CLI is silent
			h.mu.Lock()
			if len(h.unsaved) > 0 && h.saveLocked() {
				h.cond.Broadcast()
			}
			h.mu.Unlock()
		}
	}()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go h.serve(c)
		}
	}()
	go func() {
		<-stop // the slice stops, and the CLI was told as well
		time.Sleep(stopGrace)
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	}()

	x := exitOf(cmd.Wait())
	drained := make(chan struct{})
	go func() { readers.Wait(); close(drained) }()
	select {
	case <-drained:
	case <-time.After(drainAfterExit):
	}
	h.mu.Lock()
	h.exited = true
	// The last few records, a gap before them and the exit go in, whatever the
	// limits say: the files are all that the next daemon has.
	h.j.capOwn, h.j.capAll, h.retryAt = math.MaxInt64, math.MaxInt64, time.Time{}
	h.addLocked(KindExit, mustJSON(x))
	h.mu.Unlock()

	// An attached daemon says that it has read this. With none, the files are
	// all the next one needs: the lock is free then, and it reads them itself.
	// A CLI can end before the daemon that started it has come, which is not the
	// same as none.
	gone := make(chan struct{})
	time.AfterFunc(startLimit, func() { h.mu.Lock(); h.met = true; h.mu.Unlock(); h.cond.Broadcast() })
	go func() {
		h.mu.Lock()
		for h.peer != nil || !h.met {
			h.cond.Wait()
		}
		h.mu.Unlock()
		close(gone)
	}()
	select {
	case <-h.bye:
		_ = ln.Close()
		_ = os.RemoveAll(o.Dir)
	case <-gone:
	}
	return 0
}

// gateArg makes repose-hold the CLI's place to wait: `repose-hold --gate PATH
// ARGV...` becomes PATH once the holder says so, with the same process number,
// and ends when the holder is gone first.
const gateArg = "--gate"

// Gate does that when it is asked for, and returns otherwise.
func Gate(args []string) {
	if len(args) < 3 || args[0] != gateArg {
		return
	}
	gate, said := os.NewFile(3, "gate"), os.NewFile(4, "said")
	syscall.CloseOnExec(3)
	syscall.CloseOnExec(4)
	if n, _ := gate.Read(make([]byte, 1)); n == 1 {
		// What a process ignores, every program that it starts ignores too, down
		// to a script in one of the agent's commands. What it catches is default
		// again after the exec.
		signal.Notify(make(chan os.Signal, 1), syscall.SIGHUP, syscall.SIGINT, syscall.SIGPIPE)
		err := syscall.Exec(args[1], args[2:], os.Environ())
		_, _ = said.WriteString(args[1] + ": " + err.Error())
	}
	os.Exit(127)
}

func exitOf(err error) Exit {
	var x Exit
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		x.Code = ee.ExitCode()
		if ws, ok := ee.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
			x.Signal = int(ws.Signal())
		}
	} else if err != nil {
		x.Code = 1
	}
	return x
}

// startTick is when pid started, in ticks since the boot, or "". It tells a
// process from a later one with its number.
func startTick(pid int) string {
	b, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return ""
	}
	// The name in parentheses can hold spaces and parentheses.
	f := strings.Fields(string(b[strings.LastIndexByte(string(b), ')')+1:]))
	if len(f) < 20 {
		return ""
	}
	return f[19]
}
