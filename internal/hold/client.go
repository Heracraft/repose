package hold

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

var (
	// ErrSilent: the holder lives and does not answer. Its journal is not to be
	// touched; try again, or Kill it.
	ErrSilent = errors.New("the agent's holder does not answer")
	// ErrLeft: the holder is gone, and what it wrote is in the directory.
	ErrLeft  = errors.New("the agent's holder is gone")
	errTaken = errors.New("another daemon has the agent")
	// ErrLost ends a CLI whose holder went away without its exit.
	ErrLost = errors.New("the agent stopped before it finished, send a message to go on")
)

const (
	startLimit  = 10 * time.Second
	attachLimit = 2 * time.Second
	replayLimit = 20 * time.Second // between two records
	writeLimit  = 10 * time.Second
	maxUnread   = 8 << 20
)

// StartOptions are how a daemon starts a CLI under a holder.
type StartOptions struct {
	Wrap   []string // put in front of the holder's command, such as systemd-run
	Bin    string   // repose-hold
	Base   string   // the directory of all journals
	ID     string
	Agent  string
	CapOwn int64
	CapAll int64
	Stderr io.Writer
	Daemon string // this daemon's version, for people who look
}

// Proc is a held CLI as the daemon sees it.
type Proc struct {
	Dir   string
	Hello Hello

	// OnNote gets this daemon's own notes back with their numbers, and OnLossy
	// hears when the journal takes nothing more, and when it does again. Set
	// both before Follow or Replay; they are called from the reading side.
	OnNote  func(Rec)
	OnLossy func(bool)

	conn    net.Conn
	leaving atomic.Bool
	taken   atomic.Bool
	br      *bufio.Reader
	wmu     sync.Mutex
	out     *pipe
	errw    io.Writer

	mu   sync.Mutex
	done chan struct{}
	exit error
}

// Start runs cmd under a new holder. Call Follow to get its output.
func Start(o StartOptions, cmd *exec.Cmd) (*Proc, error) {
	dir := filepath.Join(o.Base, o.ID)
	args := append(append([]string{}, o.Wrap...), o.Bin, "--dir", dir, "--agent", o.Agent,
		"--cap", strconv.FormatInt(o.CapOwn, 10), "--cap-all", strconv.FormatInt(o.CapAll, 10), "--", cmd.Path)
	args = append(args, cmd.Args[1:]...)
	hc := exec.Command(args[0], args[1:]...)
	hc.Dir, hc.Env = cmd.Dir, cmd.Env
	hc.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	pr, pw, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	defer func() { _ = pr.Close() }()
	hc.Stdout = pw
	err = hc.Start()
	_ = pw.Close()
	if err != nil {
		return nil, err
	}
	go func() { _ = hc.Wait() }()
	_ = pr.SetReadDeadline(time.Now().Add(startLimit))
	line, err := bufio.NewReader(pr).ReadBytes('\n')
	var said struct {
		Error string `json:"error"`
	}
	if err == nil {
		err = json.Unmarshal(line, &said)
	}
	if err == nil && said.Error != "" {
		err = errors.New(said.Error)
	}
	var p *Proc
	if err == nil {
		p, err = Attach(dir, o.Daemon, o.Stderr)
	}
	if err != nil {
		_ = hc.Process.Kill()
		Kill(dir)
		_ = os.RemoveAll(dir)
		return nil, fmt.Errorf("the holder did not start: %w", err)
	}
	return p, nil
}

func newProc(dir string, stderr io.Writer) *Proc {
	if stderr == nil {
		stderr = io.Discard
	}
	return &Proc{Dir: dir, out: newPipe(), errw: stderr, done: make(chan struct{})}
}

// Attach takes over the CLI held in dir; the daemon attached before is cut
// off. It fails with ErrSilent or ErrLeft. After it, call Notes if you need
// them, and then Replay or Follow once.
func Attach(dir, daemon string, stderr io.Writer) (*Proc, error) {
	return attachAfter(dir, AttachAsk{Proto: Proto, Daemon: daemon}, stderr)
}

func attachAfter(dir string, ask AttachAsk, stderr io.Writer) (*Proc, error) {
	p := newProc(dir, stderr)
	c, err := net.DialTimeout("unix", filepath.Join(dir, "s"), attachLimit)
	if err == nil {
		p.conn, p.br = c, bufio.NewReaderSize(c, 256<<10)
		_ = c.SetDeadline(time.Now().Add(attachLimit))
		var r Rec
		if err = p.send(KindAttach, mustJSON(ask)); err == nil {
			r, err = readRec(p.br)
		}
		if err == nil && (r.Kind != KindHello || json.Unmarshal(r.Data, &p.Hello) != nil) {
			err = errors.New("hold: no hello")
		}
		if err == nil {
			_ = c.SetDeadline(time.Time{})
			return p, nil
		}
		_ = c.Close()
	}
	switch {
	case !alive(dir):
		return nil, ErrLeft
	case errors.Is(err, io.EOF) && ask.After != 0:
		return nil, errTaken
	}
	return nil, ErrSilent
}

// alive reports whether a holder has dir.
func alive(dir string) bool {
	f, err := os.Open(filepath.Join(dir, "lock"))
	if err != nil {
		return false
	}
	defer func() { _ = f.Close() }()
	return errors.Is(syscall.Flock(int(f.Fd()), syscall.LOCK_SH|syscall.LOCK_NB), syscall.EWOULDBLOCK)
}

// OpenLeft reads what a holder that is gone left in dir. The CLI counts as
// ended; one that still runs is killed, since nobody can talk to it.
func OpenLeft(dir string, stderr io.Writer) (*Proc, error) {
	p := newProc(dir, stderr)
	b, err := os.ReadFile(filepath.Join(dir, "meta"))
	if err == nil {
		err = json.Unmarshal(b, &p.Hello)
	}
	if err != nil {
		return nil, err
	}
	killCLI(p.Hello)
	p.Hello.PID = 0
	p.Hello.Pin, _ = os.ReadFile(filepath.Join(dir, "pin"))
	return p, nil
}

// Kill ends the holder in dir and its CLI.
func Kill(dir string) {
	b, err := os.ReadFile(filepath.Join(dir, "meta"))
	var h Hello
	if err != nil || json.Unmarshal(b, &h) != nil {
		return
	}
	if alive(dir) && h.Holder > 1 {
		_ = syscall.Kill(h.Holder, syscall.SIGKILL)
		for end := time.Now().Add(2 * time.Second); alive(dir) && time.Now().Before(end); {
			time.Sleep(10 * time.Millisecond)
		}
	}
	killCLI(h)
}

func killCLI(h Hello) {
	if h.PID > 1 && h.StartTick != "" && startTick(h.PID) == h.StartTick {
		_ = syscall.Kill(-h.PID, syscall.SIGKILL)
	}
}

// Item is one step of the history: a whole line from the CLI without its
// newline, a note, or a gap.
type Item struct {
	Kind byte
	Seq  uint64
	At   time.Time
	Line []byte
}

// Notes returns the daemon's notes and the gaps between them.
func (p *Proc) Notes() ([]Item, error) {
	var out []Item
	take := func(r Rec) {
		if r.Kind == KindNote || r.Kind == KindGap {
			out = append(out, Item{r.Kind, r.Seq, time.UnixMilli(r.At), r.Data})
		}
	}
	if p.conn == nil {
		p.readLeft(0, take)
		return out, nil
	}
	if err := p.send(KindRead, mustJSON(Read{Kinds: string([]byte{KindNote, KindGap})})); err != nil {
		return nil, err
	}
	_, err := p.until(take)
	return out, err
}

// Replay hands fn what happened from seq on, in order, and returns when that
// is over. What the CLI says from then on is on Stdout; so is a line of which
// only the beginning was there, and an exit counts from then on.
func (p *Proc) Replay(seq uint64, fn func(Item)) error {
	var part []byte
	var partAt time.Time
	var exit *Rec
	take := func(r Rec) {
		at := time.UnixMilli(r.At)
		switch r.Kind {
		case KindOut:
			for d := r.Data; len(d) > 0; {
				if len(part) == 0 {
					partAt = at
				}
				i := bytes.IndexByte(d, '\n')
				if i < 0 {
					part = append(part, d...)
					break
				}
				fn(Item{KindOut, r.Seq, partAt, append(part, d[:i]...)})
				part, d = nil, d[i+1:]
			}
		case KindErr:
			_, _ = p.errw.Write(r.Data)
		case KindGap:
			part = nil // its end is in the hole
			fn(Item{r.Kind, r.Seq, at, r.Data})
		case KindNote:
			fn(Item{r.Kind, r.Seq, at, r.Data})
		case KindExit:
			exit = &r
		}
	}
	if p.conn == nil {
		p.readLeft(seq, take)
		p.out.write(part)
		if exit != nil {
			p.live(*exit)
		} else {
			p.finish(ErrLost)
		}
		return nil
	}
	if err := p.send(KindRead, mustJSON(Read{From: seq, Live: true})); err != nil {
		return err
	}
	if _, err := p.until(take); err != nil {
		p.finish(ErrLost)
		return err
	}
	p.out.write(part)
	if exit != nil {
		p.live(*exit)
	}
	go p.read()
	return nil
}

// Follow puts everything the CLI says on Stdout, from its first byte.
func (p *Proc) Follow() error {
	if err := p.send(KindRead, mustJSON(Read{Live: true})); err != nil {
		return err
	}
	go p.read()
	return nil
}

// until reads frames up to the end of what was asked for.
func (p *Proc) until(take func(Rec)) (Rec, error) {
	for {
		// A holder that stops in the middle must not hold up the daemon.
		_ = p.conn.SetReadDeadline(time.Now().Add(replayLimit))
		r, err := readRec(p.br)
		if err != nil {
			_ = p.conn.Close()
			if alive(p.Dir) {
				return r, ErrSilent
			}
			return r, ErrLeft
		}
		if r.Kind == KindEnd {
			_ = p.conn.SetReadDeadline(time.Time{})
			return r, nil
		}
		take(r)
	}
}

func (p *Proc) readLeft(seq uint64, take func(Rec)) {
	for _, s := range diskSegments(p.Dir) {
		path := filepath.Join(p.Dir, "j."+strconv.FormatUint(s.first, 10))
		if s.packed {
			path += ".z"
		}
		r, err := openSegment(path, s.packed, s.size)
		if err != nil {
			continue
		}
		for {
			rec, ok := r.next()
			if !ok {
				break
			}
			if rec.Seq >= seq {
				take(rec)
			}
		}
		r.close()
	}
}

// PeekNotes reads the notes and gaps of a journal from its files, for a holder
// that does not answer. It changes nothing.
func PeekNotes(dir string) []Item {
	var out []Item
	newProc(dir, nil).readLeft(0, func(r Rec) {
		if r.Kind == KindNote || r.Kind == KindGap {
			out = append(out, Item{r.Kind, r.Seq, time.UnixMilli(r.At), r.Data})
		}
	})
	return out
}

func (p *Proc) read() {
	for {
		r, err := readRec(p.br)
		if err != nil {
			if !p.leaving.Load() {
				p.giveUp()
			}
			p.finish(ErrLost)
			return
		}
		p.live(r)
	}
}

// giveUp ends a CLI that this daemon has lost, so it does not work on where
// nobody sees it. One that a newer daemon has taken over is left alone.
func (p *Proc) giveUp() {
	if again, err := attachAfter(p.Dir, AttachAsk{Proto: Proto, After: p.Hello.Attach}, nil); err == nil {
		_ = again.conn.Close()
	} else if errors.Is(err, errTaken) {
		p.taken.Store(true)
		return
	}
	Kill(p.Dir)
	killCLI(p.Hello)
}

func (p *Proc) live(r Rec) {
	switch r.Kind {
	case KindOut:
		p.out.write(r.Data)
	case KindErr:
		_, _ = p.errw.Write(r.Data)
	case KindNote:
		if p.OnNote != nil {
			p.OnNote(r)
		}
	case KindGap, KindLossy:
		if p.OnLossy != nil {
			p.OnLossy(r.Kind == KindLossy)
		}
	case KindExit:
		var x Exit
		_ = json.Unmarshal(r.Data, &x)
		var err error
		if x.Signal != 0 {
			err = fmt.Errorf("signal: %s", syscall.Signal(x.Signal))
		} else if x.Code != 0 {
			err = fmt.Errorf("exit status %d", x.Code)
		}
		p.finish(err)
	}
}

func (p *Proc) finish(err error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	select {
	case <-p.done:
		return
	default:
	}
	p.exit = err
	close(p.done)
	p.out.end()
}

func (p *Proc) send(kind byte, data []byte) error {
	if p.conn == nil {
		return io.ErrClosedPipe
	}
	p.wmu.Lock()
	defer p.wmu.Unlock()
	_ = p.conn.SetWriteDeadline(time.Now().Add(writeLimit))
	_, err := p.conn.Write(appendRec(nil, Rec{Kind: kind, Data: data}))
	if err != nil { // half a frame may be out: nothing after it would be read right
		_ = p.conn.Close()
	}
	return err
}

// WriteNoted hands b to the CLI's stdin and keeps note, both or neither. Only
// the note is in the journal: what b was is for the note to say. Either may be
// empty.
func (p *Proc) WriteNoted(note, b []byte) error {
	select {
	case <-p.done:
		return io.ErrClosedPipe
	default:
	}
	d := make([]byte, 0, 4+len(note)+len(b))
	d = binary.BigEndian.AppendUint32(d, uint32(len(note)))
	return p.send(KindWrite, append(append(d, note...), b...))
}

// Write hands one whole message to the CLI's stdin.
func (p *Proc) Write(b []byte) (int, error) {
	if err := p.WriteNoted(nil, b); err != nil {
		return 0, err
	}
	return len(b), nil
}

// Close closes the CLI's stdin.
func (p *Proc) Close() error { return p.send(KindClose, nil) }

// Pin keeps a value for the next daemon, whatever is trimmed.
func (p *Proc) Pin(b []byte) error { return p.send(KindPin, b) }

// Trim says that the records below seq are not needed.
func (p *Proc) Trim(seq uint64) error {
	return p.send(KindTrim, binary.BigEndian.AppendUint64(nil, seq))
}

// Forget removes the journal of a CLI that has ended.
func (p *Proc) Forget() {
	if p.conn == nil {
		_ = os.RemoveAll(p.Dir)
		return
	}
	if p.send(KindBye, nil) != nil && !alive(p.Dir) {
		_ = os.RemoveAll(p.Dir)
	}
}

// Leave lets the CLI run on without this daemon.
func (p *Proc) Leave() {
	p.leaving.Store(true)
	if p.conn != nil {
		_ = p.conn.Close()
	}
}

// Lost reports that the CLI is another daemon's now, or nobody's: this one left
// it, or a newer one has come.
func (p *Proc) Lost() bool { return p.leaving.Load() || p.taken.Load() }

// Stdout is what the CLI says after Follow, or after the history of Replay.
func (p *Proc) Stdout() io.ReadCloser { return p.out }

// Done is closed when the CLI has ended or its holder is lost.
func (p *Proc) Done() <-chan struct{} { return p.done }

// Wait returns how the CLI ended.
func (p *Proc) Wait() error { <-p.done; return p.exit }

// pipe is a bounded pipe whose writer waits, as the CLI's own pipe does.
type pipe struct {
	mu     sync.Mutex
	cond   *sync.Cond
	b      []byte
	ended  bool // no more comes
	closed bool // nobody reads
}

func newPipe() *pipe { p := &pipe{}; p.cond = sync.NewCond(&p.mu); return p }

func (p *pipe) write(b []byte) {
	if len(b) == 0 {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	for len(p.b) > maxUnread && !p.closed {
		p.cond.Wait()
	}
	if !p.closed {
		p.b = append(p.b, b...)
	}
	p.cond.Broadcast()
}

func (p *pipe) end() { p.mu.Lock(); p.ended = true; p.mu.Unlock(); p.cond.Broadcast() }

func (p *pipe) Close() error {
	p.mu.Lock()
	p.closed, p.b = true, nil
	p.mu.Unlock()
	p.cond.Broadcast()
	return nil
}

func (p *pipe) Read(b []byte) (int, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for len(p.b) == 0 {
		if p.ended || p.closed {
			return 0, io.EOF
		}
		p.cond.Wait()
	}
	n := copy(b, p.b)
	if p.b = p.b[n:]; len(p.b) == 0 {
		p.b = nil
	}
	p.cond.Broadcast()
	return n, nil
}

// Shorten removes the oldest files of a journal that nobody holds until the rest
// takes limit bytes at most.
func Shorten(dir string, limit int64) {
	segs := diskSegments(dir)
	var all int64
	for _, s := range segs {
		all += s.size
	}
	for _, s := range segs {
		if all <= limit {
			return
		}
		path := filepath.Join(dir, "j."+strconv.FormatUint(s.first, 10))
		if s.packed {
			path += ".z"
		}
		if os.Remove(path) == nil {
			all -= s.size
		}
	}
}
