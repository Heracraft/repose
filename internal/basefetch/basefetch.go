// Package basefetch downloads one published file: in pieces over a few
// connections, written in order and hashed as it lands, so what is on disk
// is always a good start of the file and a stop at any point goes on from
// its length (DECISIONS I-2675). hostd's base image cache uses it, and so
// does `repose host add`, which starts the first base before there is a
// hostd. A file is published whole or, over the size of a release asset, as
// <url>.part0, <url>.part1, ... (DECISIONS I-1504).
//
// Nothing here trusts a server: a file gets its name only when its SHA-256
// is the one asked for.
package basefetch

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	pieceBytes = 8 << 20
	conns      = 4
	slots      = 8 // pieces held in memory at most, 64 MB

	// Suffix is what a file that is not finished is called beside its
	// name. An older hostd's is ".part"; it would take one of ours for its
	// own and ask past the end of the first part, so ours has another.
	Suffix = ".pieces"
	oldTmp = ".part"

	// DefaultStall is how long a connection may send nothing.
	DefaultStall = 60 * time.Second
	// defaultTries is how often a piece fails in a row, with nothing
	// received, before the file does: about a minute with the waits.
	defaultTries = 8
	maxWait      = 10 * time.Second
	// slowAfter is how long the piece everything else waits for keeps a
	// connection of its own before it gets a new one.
	slowAfter = 10 * time.Second
)

// Client is the default client: HTTP/1.1, since over HTTP/2 the pieces
// would share one connection, and no deadline on a whole request, since the
// stall window bounds it.
var Client = &http.Client{Transport: &http.Transport{
	Proxy:                 http.ProxyFromEnvironment,
	DialContext:           (&net.Dialer{Timeout: 10 * time.Second, KeepAlive: 15 * time.Second}).DialContext,
	TLSHandshakeTimeout:   10 * time.Second,
	ResponseHeaderTimeout: 30 * time.Second,
	MaxIdleConnsPerHost:   conns,
	IdleConnTimeout:       30 * time.Second,
	TLSNextProto:          map[string]func(string, *tls.Conn) http.RoundTripper{},
}}

// Fetcher downloads files. The zero value works.
type Fetcher struct {
	HTTP  *http.Client
	Stall time.Duration
	// Floor is how many bytes a connection has to bring in each Stall window,
	// or it is given up; 0 asks only for some.
	Floor int64
	// Tries and Wait tune the retries; Wait is the first pause, which
	// doubles to 10 s.
	Tries int
	Wait  time.Duration
	// Conns is how many connections a file comes over, 4 when 0.
	Conns int
	// Hold runs a request when it may use the line, and ends its context
	// when it no longer may; what arrived is kept and the request goes on
	// later. nil runs it at once.
	Hold func(context.Context, func(context.Context) error) error
	// OnBytes hears of bytes as they arrive, and of those found on disk.
	// It gets a negative number when bytes turn out to be worthless.
	OnBytes func(int64)
	OnRetry func(error)
	// Start is another start of the file with the digest, or nil: bytes
	// that are read before the network is asked, and trusted as little.
	Start func(sha256 string) *os.File
	// Stop, once closed, lets the pieces under way arrive and ends the
	// download there with ErrStopped, so none of them is asked for twice.
	Stop <-chan struct{}
}

// ErrStopped is a download that Stop ended.
var ErrStopped = errors.New("stopped")

func (f *Fetcher) client() *http.Client {
	if f.HTTP != nil {
		return f.HTTP
	}
	return Client
}

func (f *Fetcher) stall() time.Duration {
	if f.Stall > 0 {
		return f.Stall
	}
	return DefaultStall
}

func (f *Fetcher) tries() int {
	if f.Tries > 0 {
		return f.Tries
	}
	return defaultTries
}

func (f *Fetcher) hold(ctx context.Context, do func(context.Context) error) error {
	if f.Hold != nil {
		return f.Hold(ctx, do)
	}
	return do(ctx)
}

func (f *Fetcher) count(n int64) {
	if f.OnBytes != nil && n != 0 {
		f.OnBytes(n)
	}
}

// pause waits before try n+1; false when ctx ended.
func (f *Fetcher) pause(ctx context.Context, n int, err error) bool {
	if f.OnRetry != nil {
		f.OnRetry(err)
	}
	w := f.Wait
	if w <= 0 {
		w = 500 * time.Millisecond
	}
	select {
	case <-ctx.Done():
		return false
	case <-time.After(min(w<<min(n-1, 10), maxWait)):
		return true
	}
}

// ---- where the bytes are ----------------------------------------------

// asset is one published object: a whole file or one part of it.
type asset struct {
	url  string
	size int64

	mu sync.Mutex
	// direct is where the last request ended up. GitHub redirects each
	// asset request to a signed address that lasts some minutes, and
	// asking for it again for every piece costs a round trip each.
	direct string
}

func (a *asset) target() string {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.direct != "" {
		return a.direct
	}
	return a.url
}

func (a *asset) learn(u string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.direct = u
}

// Layout is a file as it is published.
type Layout struct {
	assets []*asset
	// Size is the file's, or -1 when the server does not say because it
	// gives no ranges.
	Size int64
}

// errNoRange is a server that sends the whole file whatever is asked.
var errNoRange = errors.New("the server gives no ranges")

// Layout asks how url is published.
func (f *Fetcher) Layout(ctx context.Context, url string) (Layout, error) {
	whole, err := f.probe(ctx, url)
	switch {
	case err == nil:
		return Layout{assets: []*asset{whole}, Size: whole.size}, nil
	case errors.Is(err, errNoRange):
		return Layout{assets: []*asset{whole}, Size: -1}, nil
	case !notFound(err):
		return Layout{}, err
	}
	// The parts end at the first that is not there. They are asked for a
	// few at a time: one after another cost most of a second at GitHub.
	const batch = 3
	l := Layout{}
	for from := 0; ; from += batch {
		var as [batch]*asset
		var errs [batch]error
		var wg sync.WaitGroup
		for i := range batch {
			wg.Add(1)
			go func() {
				defer wg.Done()
				as[i], errs[i] = f.probe(ctx, fmt.Sprintf("%s.part%d", url, from+i))
			}()
		}
		wg.Wait()
		for i := range batch {
			switch {
			case errs[i] == nil:
				if l.Size >= 0 {
					l.Size += as[i].size
				}
			case errors.Is(errs[i], errNoRange):
				l.Size = -1
			case notFound(errs[i]) && len(l.assets) > 0:
				return l, nil
			default:
				return Layout{}, errs[i]
			}
			l.assets = append(l.assets, as[i])
		}
	}
}

// Layouts is Layout for several files at once.
func (f *Fetcher) Layouts(ctx context.Context, urls ...string) ([]Layout, error) {
	ls, errs := make([]Layout, len(urls)), make([]error, len(urls))
	var wg sync.WaitGroup
	for i, u := range urls {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ls[i], errs[i] = f.Layout(ctx, u)
		}()
	}
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			return nil, fmt.Errorf("file %d: %w", i, err)
		}
	}
	return ls, nil
}

func (f *Fetcher) probe(ctx context.Context, url string) (*asset, error) {
	for n := 1; ; n++ {
		a, err := f.probeOnce(ctx, url)
		if err == nil || errors.Is(err, errNoRange) || n >= f.tries() || !Retryable(err) || !f.pause(ctx, n, err) {
			return a, err
		}
	}
}

func (f *Fetcher) probeOnce(ctx context.Context, url string) (*asset, error) {
	a := &asset{url: url}
	if p, ok := strings.CutPrefix(url, "file://"); ok {
		st, err := os.Stat(p)
		if errors.Is(err, os.ErrNotExist) {
			return nil, &StatusError{Status: http.StatusNotFound}
		}
		if err != nil {
			return nil, err
		}
		a.size = st.Size()
		return a, nil
	}
	resp, err := f.get(ctx, url, 0, 1)
	if err != nil {
		return nil, err
	}
	_ = resp.Body.Close() // one byte, or a whole file that is not wanted yet
	if resp.StatusCode == http.StatusOK {
		return a, errNoRange
	}
	_, total, _ := strings.Cut(resp.Header.Get("Content-Range"), "/")
	if a.size, err = strconv.ParseInt(total, 10, 64); err != nil {
		return a, errNoRange
	}
	a.learn(resp.Request.URL.String())
	return a, nil
}

// get asks for n bytes of url from off, or for all of it when n is 0.
func (f *Fetcher) get(ctx context.Context, url string, off, n int64) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	if n > 0 {
		req.Header.Set("Range", fmt.Sprintf("bytes=%d-%d", off, off+n-1))
	}
	resp, err := f.client().Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusPartialContent {
		_ = resp.Body.Close() // a refusal's body is not read
		return nil, &StatusError{Status: resp.StatusCode}
	}
	return resp, nil
}

// ---- the file ------------------------------------------------------------

type piece struct {
	a    *asset
	off  int64 // in a
	buf  []byte
	n    int64 // of buf, what has arrived
	err  error
	done chan struct{}

	mu   sync.Mutex
	stop context.CancelFunc // ends the request that runs now
}

// restart ends the piece's request, which goes on over a new connection.
func (p *piece) restart() {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.stop != nil {
		p.stop()
	}
}

// File downloads the file lay describes to dest, which it names only when
// its SHA-256 is want. When ctx ends, dest+Suffix holds what arrived, for
// the next call.
func (f *Fetcher) File(ctx context.Context, lay Layout, dest, want string) error {
	tmp := dest + Suffix
	if _, err := os.Lstat(tmp); errors.Is(err, os.ErrNotExist) {
		// What a hostd before this one had fetched is a start of the file.
		_ = os.Rename(dest+oldTmp, tmp)
	}
	_ = os.Remove(dest + oldTmp)
	_ = os.Remove(dest + oldTmp + "s") // the older hostd's count of the parts
	out, err := os.OpenFile(tmp, os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		return &DiskError{err}
	}
	defer func() { _ = out.Close() }() // synced below when it matters
	h := sha256.New()
	var at int64
	if st, err := out.Stat(); err != nil {
		return &DiskError{err}
	} else if lay.Size < 0 || st.Size() > lay.Size {
		if err := out.Truncate(0); err != nil {
			return &DiskError{err}
		}
	} else if at, err = io.Copy(h, out); err != nil {
		return &DiskError{err}
	}
	f.count(at)
	if f.Start != nil && lay.Size >= 0 {
		n, err := f.copyStart(ctx, f.Start(want), at, lay.Size, io.MultiWriter(h, diskWriter{out}))
		at += n
		if err != nil {
			return err
		}
	}
	resumed := at > 0
	if lay.Size < 0 {
		at, err = f.stream(ctx, lay, out, h)
	} else {
		at, err = f.pieces(ctx, lay, at, io.MultiWriter(h, diskWriter{out}))
	}
	if err != nil {
		return err
	}
	if got := hex.EncodeToString(h.Sum(nil)); got != want {
		_ = os.Remove(tmp) // a wrong file is not continued
		f.count(-at)
		return &ChecksumError{Name: filepath.Base(dest), Got: got, Want: want, Resumed: resumed}
	}
	if err := out.Sync(); err != nil {
		return &DiskError{err}
	}
	if err := os.Rename(tmp, dest); err != nil {
		return &DiskError{err}
	}
	return nil
}

// copyStart copies what start has from at on. What can not be read is left to
// the network; only this side's disk, and ctx, end the download.
func (f *Fetcher) copyStart(ctx context.Context, start *os.File, at, size int64, out io.Writer) (n int64, err error) {
	if start == nil {
		return 0, nil
	}
	defer func() { _ = start.Close() }() // read only
	if _, err := start.Seek(at, io.SeekStart); err != nil {
		return 0, nil
	}
	b := make([]byte, 1<<20)
	for at+n < size {
		if ctx.Err() != nil {
			return n, ctx.Err()
		}
		k, rerr := start.Read(b[:min(int64(len(b)), size-at-n)])
		w, err := out.Write(b[:k])
		n += int64(w)
		f.count(int64(w))
		if err != nil {
			return n, err
		}
		if rerr != nil || k == 0 {
			break
		}
	}
	return n, nil
}

type diskWriter struct{ f *os.File }

func (w diskWriter) Write(b []byte) (int, error) {
	n, err := w.f.Write(b)
	if err != nil {
		err = &DiskError{err}
	}
	return n, err
}

// pieces writes the file from at on, in order.
func (f *Fetcher) pieces(ctx context.Context, lay Layout, at int64, out io.Writer) (int64, error) {
	ctx, cancel := context.WithCancel(ctx)
	var wg sync.WaitGroup
	defer wg.Wait()
	defer cancel()

	stop := f.Stop                   // nil waits for ever
	free := make(chan []byte, slots) // the memory this takes
	for range slots {
		free <- nil
	}
	order := make(chan *piece, slots) // as they are written
	work := make(chan *piece)
	wg.Add(1)
	go func() {
		defer wg.Done()
		defer close(work)
		defer close(order)
		skip := at
		for _, a := range lay.assets {
			if skip >= a.size {
				skip -= a.size
				continue
			}
			for off := skip; off < a.size; off += pieceBytes {
				var b []byte
				select {
				case <-stop:
					return
				default:
				}
				select {
				case b = <-free: // in order, so the next piece to write has one
				case <-stop:
					return
				case <-ctx.Done():
					return
				}
				if b == nil {
					b = make([]byte, pieceBytes)
				}
				p := &piece{a: a, off: off, buf: b[:min(pieceBytes, a.size-off)], done: make(chan struct{})}
				select {
				case work <- p:
					order <- p // has room for every slot
				case <-stop:
					return
				case <-ctx.Done():
					return
				}
			}
			skip = 0
		}
	}()
	var busy atomic.Int32
	n := f.Conns
	if n <= 0 {
		n = conns
	}
	for range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for p := range work {
				busy.Add(1)
				p.err = f.piece(ctx, p)
				busy.Add(-1)
				close(p.done)
			}
		}()
	}
	for p := range order {
		slow := time.NewTicker(slowAfter)
		for waiting := true; waiting; {
			select {
			case <-p.done:
				waiting = false
			case <-slow.C:
				if busy.Load() == 1 {
					p.restart() // one slow connection holds up the rest
				}
			}
		}
		slow.Stop()
		n, err := out.Write(p.buf[:p.n])
		at += int64(n)
		if err == nil {
			err = p.err
		}
		if err != nil {
			return at, err
		}
		free <- p.buf[:cap(p.buf)]
	}
	if at < lay.Size {
		if err := ctx.Err(); err != nil {
			return at, err
		}
		return at, ErrStopped
	}
	return at, nil
}

// piece fills p, going on after a break from what it has.
func (f *Fetcher) piece(ctx context.Context, p *piece) error {
	for fails := 0; ; {
		had := p.n
		err := f.hold(ctx, func(ctx context.Context) error { return f.pieceOnce(ctx, p) })
		if err == nil {
			return nil
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if p.n > had {
			fails = 0
		}
		if fails++; fails >= f.tries() || !Retryable(err) {
			return err
		}
		if !f.pause(ctx, fails, err) {
			return ctx.Err()
		}
	}
}

func (f *Fetcher) pieceOnce(ctx context.Context, p *piece) error {
	if path, ok := strings.CutPrefix(p.a.url, "file://"); ok {
		in, err := os.Open(path)
		if err != nil {
			return err
		}
		defer func() { _ = in.Close() }() // read only
		n, err := in.ReadAt(p.buf[p.n:], p.off+p.n)
		p.n += int64(n)
		f.count(int64(n))
		if p.n == int64(len(p.buf)) {
			return nil
		}
		return err
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	p.mu.Lock()
	p.stop = cancel
	p.mu.Unlock()
	url := p.a.target()
	resp, err := f.get(ctx, url, p.off+p.n, int64(len(p.buf))-p.n)
	if err != nil {
		var se *StatusError
		if url == p.a.url || !errors.As(err, &se) || se.Status >= 500 {
			return err
		}
		// The signed address has run out: ask the published one again.
		p.a.learn("")
		if resp, err = f.get(ctx, p.a.url, p.off+p.n, int64(len(p.buf))-p.n); err != nil {
			return err
		}
	}
	defer func() { _ = resp.Body.Close() }() // read to the end or given up
	if resp.StatusCode != http.StatusPartialContent {
		return errNoRange
	}
	p.a.learn(resp.Request.URL.String())
	body := f.watched(resp.Body, cancel)
	defer body.stop()
	for p.n < int64(len(p.buf)) {
		n, err := body.Read(p.buf[p.n:])
		p.n += int64(n)
		f.count(int64(n))
		if err != nil && p.n < int64(len(p.buf)) {
			if errors.Is(err, io.EOF) {
				err = io.ErrUnexpectedEOF
			}
			return err
		}
	}
	// To its end, so the connection is used again.
	_, _ = io.CopyN(io.Discard, resp.Body, 1)
	return nil
}

// stream is the file from a server that gives no ranges: one request an
// asset, from the start each time.
func (f *Fetcher) stream(ctx context.Context, lay Layout, out *os.File, h hash.Hash) (int64, error) {
	for try := 1; ; try++ {
		n, err := f.streamOnce(ctx, lay, out, h)
		if err == nil {
			return n, nil
		}
		f.count(-n)
		if ctx.Err() != nil || try >= 3 || !Retryable(err) || !f.pause(ctx, try, err) {
			return 0, err
		}
	}
}

func (f *Fetcher) streamOnce(ctx context.Context, lay Layout, out *os.File, h hash.Hash) (n int64, err error) {
	h.Reset()
	if err := out.Truncate(0); err != nil {
		return 0, &DiskError{err}
	}
	if _, err := out.Seek(0, io.SeekStart); err != nil {
		return 0, &DiskError{err}
	}
	for _, a := range lay.assets {
		err := f.hold(ctx, func(ctx context.Context) error {
			ctx, cancel := context.WithCancel(ctx)
			defer cancel()
			resp, err := f.get(ctx, a.url, 0, 0)
			if err != nil {
				return err
			}
			defer func() { _ = resp.Body.Close() }() // read to the end or given up
			body := f.watched(resp.Body, cancel)
			defer body.stop()
			body.count = f.count
			k, err := io.Copy(io.MultiWriter(h, diskWriter{out}), body)
			n += k
			return err
		})
		if err != nil {
			return n, err
		}
	}
	return n, nil
}

// watched ends a request that sends nothing for the stall window.
type watched struct {
	r       io.Reader
	t       *time.Timer
	window  time.Duration
	floor   int64
	got     atomic.Int64 // in this window, with a floor
	fired   atomic.Bool
	stopped atomic.Bool
	count   func(int64)
}

func (f *Fetcher) watched(r io.Reader, cancel func()) *watched {
	w := &watched{r: r, window: f.stall(), floor: f.Floor}
	w.t = time.AfterFunc(time.Hour, func() {
		if w.stopped.Load() {
			return
		}
		if w.floor > 0 && w.got.Swap(0) >= w.floor {
			if !w.stopped.Load() {
				w.t.Reset(w.window)
			}
			return
		}
		w.fired.Store(true)
		cancel()
	})
	w.t.Reset(w.window)
	return w
}

func (w *watched) stop() { w.stopped.Store(true); w.t.Stop() }

func (w *watched) Read(b []byte) (int, error) {
	n, err := w.r.Read(b)
	if n > 0 {
		if w.floor > 0 {
			w.got.Add(int64(n))
		} else {
			w.t.Reset(w.window)
		}
		if w.count != nil {
			w.count(int64(n))
		}
	}
	if err != nil && w.fired.Load() {
		err = &StallError{Window: w.window}
	}
	return n, err
}

// ---- what went wrong -----------------------------------------------------

// ChecksumError is a whole file that is not the one asked for.
type ChecksumError struct {
	Name, Got, Want string
	// Resumed is set when a part of it was on disk before.
	Resumed bool
}

func (e *ChecksumError) Error() string {
	return fmt.Sprintf("%s: checksum %s, not %s", e.Name, e.Got, e.Want)
}

// StatusError is a server's refusal.
type StatusError struct{ Status int }

func (e *StatusError) Error() string { return fmt.Sprintf("the server answered %d", e.Status) }

// StallError is a connection that sent nothing for Window.
type StallError struct{ Window time.Duration }

func (e *StallError) Error() string { return fmt.Sprintf("no data for %s", e.Window) }

// DiskError is this machine's own disk.
type DiskError struct{ Err error }

func (e *DiskError) Error() string { return "image cache: " + e.Err.Error() }
func (e *DiskError) Unwrap() error { return e.Err }

func notFound(err error) bool {
	var se *StatusError
	return errors.As(err, &se) && se.Status == http.StatusNotFound
}

// Reason is err in one word, for a log line and a metric.
func Reason(err error) string {
	var ce *ChecksumError
	var se *StatusError
	var st *StallError
	var de *DiskError
	switch {
	case errors.As(err, &ce):
		return "checksum"
	case errors.As(err, &se):
		return "status"
	case errors.As(err, &st):
		return "stall"
	case errors.As(err, &de):
		return "disk"
	}
	return "network"
}

// Retryable is whether the same request may work later: a stall, a broken
// connection or a busy server, and not a refusal, a disk or a wrong file.
func Retryable(err error) bool {
	var se *StatusError
	if errors.As(err, &se) {
		return se.Status == http.StatusTooManyRequests || se.Status == http.StatusRequestTimeout || se.Status >= 500
	}
	var ce *ChecksumError
	var de *DiskError
	return !errors.As(err, &ce) && !errors.As(err, &de) && !errors.Is(err, errNoRange)
}
