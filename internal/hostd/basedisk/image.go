package basedisk

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"os"
	"sync"
	"time"

	"github.com/klauspost/compress/zstd"

	"github.com/heracraft/repose/internal/basefetch"
)

const (
	// aheadBlocks is what a read that found nothing fetches at least, half a
	// megabyte, since what lies behind a wanted block is mostly wanted next.
	aheadBlocks = 8
	// packConns leaves a waiting read its share of the line beside a pack.
	packConns = 2
	// early is how many packs come without giving way to waiting reads: what
	// a boot reads and the agent most people start.
	early = 2
	// restBlocks is a piece of the rest, 8 MB.
	restBlocks    = 128
	restWorkers   = 4
	demandWorkers = 4
	// quiet is how long after a machine last waited the rest stays off the
	// line: longer than the gap between two reads of a program that starts.
	quiet = 300 * time.Millisecond
	// turn is how long the rest stays off for a machine that never stops
	// reading, and how long it then has the line all the same: the machine
	// needs its image whole more than its next read a little sooner.
	turn = 2 * time.Second
	// packMisses is how many blocks of one pack are asked for at least, and a
	// hundredth of a large one, before all of it is wanted. A read ahead past
	// a file's end touches the next file's first blocks, and a service that
	// looks which agents there are reads a few of each; an agent that starts
	// reads hundreds.
	packMisses = 4
	// maxAside is how many blocks may not be the listed ones before the list
	// is taken for another image's.
	maxAside = 256
)

var errDropped = errors.New("the machine is gone")

// image is the file that is arriving.
type image struct {
	ix  *Index
	sha string // the whole image's digest, which names it in a seed
	f   *os.File
	lay basefetch.Layout
	log *slog.Logger
	// fetch is the source; its Hold is set for each use.
	fetch basefetch.Fetcher
	// packURL is where a pack is.
	packURL func(Pack) string
	// onRead hears of each read (Record).
	onRead func(off int64, n int)
	// seed gives a start of a file by digest, or nil.
	seed func(sha256 string) *os.File

	mu      sync.Mutex
	cond    *sync.Cond    // a block came, a reader or a wish changed
	changed chan struct{} // the same, for basefetch.Hold
	have    []bool
	n       int          // of have
	wrong   map[int]int  // how often the image itself had another block than the list
	aside   map[int]bool // so twice: in the file, unread until the whole is checked
	broken  error        // too many of those
	stop    func()       // ends run
	asked   map[int]int  // a machine waits and no pack brings it: its turn
	turns   int          // given out in asked
	flying  map[int]bool // asked and being fetched
	in      map[int]int  // the pack a block is in
	packs   []packState
	demand  int // fetches for a waiting machine, running
	// services is how many of those are for a pack that is Background.
	services int
	busy     time.Time // when a machine last waited
	wakeAt   time.Time // when wakeIn's timer runs, zero with none
	held     time.Time // since when the rest has not had the line to itself
	waits    int
	waited   time.Duration
	diskErr  error // this host's own disk failed
}

type packState struct {
	running, done, wanted bool
	misses                int
}

func newImage(ix *Index, f *os.File, log *slog.Logger) *image {
	d := &image{ix: ix, f: f, log: log, changed: make(chan struct{}),
		have: make([]bool, ix.Len()), wrong: map[int]int{}, aside: map[int]bool{}, asked: map[int]int{}, flying: map[int]bool{}, in: map[int]int{},
		packs: make([]packState, len(ix.Packs))}
	d.cond = sync.NewCond(&d.mu)
	for p, pk := range ix.Packs {
		for _, i := range pk.Blocks {
			d.in[i] = p
		}
	}
	return d
}

// wake tells everyone who waits that something changed. d.mu is held.
func (d *image) wake() {
	d.cond.Broadcast()
	close(d.changed)
	d.changed = make(chan struct{})
}

// wakeIn is wake after a while. One timer runs at a time: everyone whom a
// wake reaches may ask for the next. d.mu is held.
func (d *image) wakeIn(w time.Duration) {
	at := time.Now().Add(w)
	if !d.wakeAt.IsZero() && !at.Before(d.wakeAt) {
		return
	}
	d.wakeAt = at
	time.AfterFunc(w, func() {
		d.mu.Lock()
		defer d.mu.Unlock()
		if d.wakeAt.Equal(at) {
			d.wakeAt = time.Time{}
		}
		d.wake()
	})
}

// scan takes what an earlier process had written, block by block, and trusts
// none of it unread.
func (d *image) scan(ctx context.Context) {
	b := make([]byte, Block)
	for i := 0; i < d.ix.Len() && ctx.Err() == nil; i++ {
		if next, ok := dataFrom(d.f, int64(i)*Block); !ok {
			return // holes to the end
		} else if j := int(next / Block); j > i {
			i = j
		}
		k := d.ix.length(i)
		if n, _ := d.f.ReadAt(b[:k], int64(i)*Block); n == k && d.ix.check(i, b[:k]) {
			d.mark(i)
		}
	}
}

func (d *image) mark(i int) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if !d.have[i] {
		d.have[i] = true
		d.n++
	}
	delete(d.asked, i)
	delete(d.aside, i)
	d.cond.Broadcast()
}

func (d *image) has(i int) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.have[i]
}

// put writes block i when it is the one the list names; false is one that is
// not. An error is this host's disk.
func (d *image) put(i int, b []byte) (bool, error) {
	if d.has(i) {
		return true, nil
	}
	if !d.ix.check(i, b) {
		d.mu.Lock()
		delete(d.in, i) // its pack does not bring it: who waits asks for it alone
		d.wake()
		d.mu.Unlock()
		return false, nil
	}
	if err := d.write(i, b); err != nil {
		return false, err
	}
	d.mark(i)
	return true, nil
}

func (d *image) write(i int, b []byte) error {
	if _, err := d.f.WriteAt(b, int64(i)*Block); err != nil {
		d.mu.Lock()
		first := d.diskErr == nil
		d.diskErr = err
		d.mu.Unlock()
		if first {
			d.log.Error("this host's disk took no block", "event", "base_disk", "err", err.Error())
		}
		return &basefetch.DiskError{Err: err}
	}
	return nil
}

// refuse notes that the image itself has other bytes for block i than the
// list. After the second time they are kept, unread: the list may be what is
// wrong, and the digest of the whole image, which the api names too, says so
// in the end. Nobody else waits for this block meanwhile.
func (d *image) refuse(i int, b []byte) error {
	d.mu.Lock()
	d.wrong[i]++
	n := d.wrong[i]
	d.mu.Unlock()
	if n < 2 {
		return nil
	}
	if err := d.write(i, b); err != nil {
		return err
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if !d.have[i] && !d.aside[i] {
		d.aside[i] = true
		d.log.Warn("a block is not the one the list names, twice; the whole image decides", "event", "base_disk", "block", i)
	}
	delete(d.asked, i)
	if len(d.aside) > maxAside && d.broken == nil {
		d.broken = &errSource{&basefetch.ChecksumError{Name: IndexFile, Want: "this image's"}}
		if d.stop != nil {
			d.stop()
		}
	}
	d.wake()
	return nil
}

// settle makes every block readable: the whole image has the digest the api
// names.
func (d *image) settle() {
	d.mu.Lock()
	defer d.mu.Unlock()
	if len(d.aside) > 0 {
		d.log.Warn("the list was wrong and the image is right", "event", "base_disk", "blocks", len(d.aside))
	}
	d.fill()
}

// fill marks all of the image as here. d.mu is held.
func (d *image) fill() {
	for i := range d.have {
		d.have[i] = true
	}
	d.n = len(d.have)
	clear(d.aside)
	clear(d.asked)
	d.wake()
}

// becomes answers from f on, the whole image as somebody else fetched and
// checked it, and returns how many of the blocks that were here are others in
// it. Nothing fetches into d any more.
func (d *image) becomes(f *os.File) (other int) {
	b := make([]byte, Block)
	for i := range d.have {
		if k := d.ix.length(i); d.has(i) {
			if n, _ := f.ReadAt(b[:k], int64(i)*Block); n != k || !d.ix.check(i, b[:k]) {
				other++
			}
		}
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	d.f = f
	d.fill()
	return other
}

// read fills b from off once every block of it is there. gone ends the wait.
func (d *image) read(b []byte, off int64, gone func() bool) error {
	if d.onRead != nil {
		d.onRead(off, len(b))
	}
	first, last := int(off/Block), int((off+int64(len(b))-1)/Block)
	d.mu.Lock()
	var since time.Time
	for i := first; i <= last; i++ {
		for !d.have[i] {
			if gone() {
				d.mu.Unlock()
				return errDropped
			}
			if since.IsZero() {
				since = time.Now()
				d.waits++
			}
			d.busy = time.Now()
			d.ask(i)
			d.cond.Wait()
		}
	}
	if !since.IsZero() {
		d.waited += time.Since(since)
	}
	f := d.f
	d.mu.Unlock()
	if gone() {
		return errDropped
	}
	_, err := f.ReadAt(b, off)
	return err
}

// ask makes sure block i is on its way: by the pack that brings it, by its
// pack once enough of that pack is wanted, or by itself. d.mu is held.
func (d *image) ask(i int) {
	if _, ok := d.asked[i]; ok || d.flying[i] || d.aside[i] {
		return
	}
	if p, ok := d.in[i]; ok && !d.packs[p].done {
		s := &d.packs[p]
		// It comes, in the order it was read before. Not with a pack that gives
		// way to waiting reads: that one would wait for this read, and this read
		// for it.
		if s.running && (s.wanted || p < early && !d.wantedRuns()) {
			return
		}
		if s.misses++; !d.ix.Packs[p].Background && s.misses > max(packMisses, len(d.ix.Packs[p].Blocks)/100) && !s.wanted {
			s.wanted = true
			d.log.Info("a machine wants a pack", "event", "base_disk", "pack", d.ix.Packs[p].Name)
			d.wake()
			return
		}
	}
	d.turns++
	d.asked[i] = d.turns
	d.wake()
}

func (d *image) wantedRuns() bool {
	for i := range d.packs {
		if d.packs[i].wanted && !d.packs[i].done {
			return true
		}
	}
	return false
}

// run fetches until all of the image is here or ctx ends.
func (d *image) run(ctx context.Context) error {
	ctx, cancel := context.WithCancel(ctx)
	d.mu.Lock()
	d.stop = cancel
	d.mu.Unlock()
	var wg sync.WaitGroup
	defer wg.Wait()
	defer cancel()
	context.AfterFunc(ctx, func() { d.mu.Lock(); d.wake(); d.mu.Unlock() }) // the workers see the end
	for range demandWorkers {
		wg.Go(func() { d.demands(ctx) })
	}
	// The packs in the order of the list, and beside them any that a machine
	// turned out to want.
	wg.Go(func() {
		for p := range d.packs {
			d.pack(ctx, p)
		}
	})
	wg.Go(func() {
		for ctx.Err() == nil {
			d.mu.Lock()
			p := -1
			for i := range d.packs {
				if s := &d.packs[i]; s.wanted && !s.running && !s.done {
					p = i
				}
			}
			if p < 0 {
				d.cond.Wait()
				d.mu.Unlock()
				continue
			}
			d.mu.Unlock()
			d.pack(ctx, p)
		}
	})
	d.rest(ctx)
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.broken != nil {
		return d.broken
	}
	return ctx.Err()
}

// service is whether block i is of a pack that nobody waits for as a whole.
func (d *image) service(i int) bool {
	p, ok := d.in[i]
	return ok && d.ix.Packs[p].Background
}

// nextAsked is the block to fetch next, first come, first served, or -1. What
// services read comes one at a time, so that a dozen of them starting together
// do not take the line from what a person waits for. d.mu is held.
func (d *image) nextAsked() int {
	next, first := -1, d.turns+1
	for i, turn := range d.asked {
		if turn < first && (d.services == 0 || !d.service(i)) {
			next, first = i, turn
		}
	}
	return next
}

// demands fetches what machines wait for, neighbours together.
func (d *image) demands(ctx context.Context) {
	buf := make([]byte, aheadBlocks*Block)
	wait := retryWait{}
	for {
		d.mu.Lock()
		lo := d.nextAsked()
		for ; lo < 0 && ctx.Err() == nil; lo = d.nextAsked() {
			d.cond.Wait()
		}
		if ctx.Err() != nil {
			d.mu.Unlock()
			return
		}
		service := d.service(lo)
		if service {
			d.services++
		}
		hi := lo
		for hi < len(d.have) && hi-lo < aheadBlocks && !d.have[hi] && !d.flying[hi] && !d.aside[hi] {
			d.flying[hi] = true
			delete(d.asked, hi)
			hi++
		}
		delete(d.asked, lo)
		d.demand++
		d.wake()
		d.mu.Unlock()
		ok := lo == hi || d.blocks(ctx, d.fetch, lo, hi, buf)
		d.mu.Lock()
		for i := lo; i < hi; i++ {
			delete(d.flying, i)
		}
		d.demand--
		if service {
			d.services--
		}
		d.busy = time.Now()
		d.wake() // who still waits asks again
		d.mu.Unlock()
		wait.after(ctx, ok)
	}
}

// retryWait paces a worker whose source or disk fails: half a second,
// doubling to ten.
type retryWait struct{ w time.Duration }

func (r *retryWait) after(ctx context.Context, ok bool) {
	if ok {
		r.w = 0
		return
	}
	r.w = min(max(2*r.w, 500*time.Millisecond), 10*time.Second)
	select {
	case <-ctx.Done():
	case <-time.After(r.w):
	}
}

// blocks fetches blocks [lo,hi) of the image itself; false when some of them
// are still not here.
func (d *image) blocks(ctx context.Context, f basefetch.Fetcher, lo, hi int, buf []byte) bool {
	off := int64(lo) * Block
	b := buf[:min(int64(hi)*Block, d.ix.Size)-off]
	if err := f.Range(ctx, d.lay, b, off); err != nil {
		if ctx.Err() == nil {
			d.log.Warn("blocks did not arrive; they are asked for again", "event", "base_disk", "reason", basefetch.Reason(err))
		}
		return false
	}
	all := true
	for i := lo; i < hi; i++ {
		n := d.ix.length(i)
		ok, err := d.put(i, b[:n])
		if err == nil && !ok {
			err = d.refuse(i, b[:n])
		}
		if err != nil {
			return false
		}
		all = all && ok
		b = b[n:]
	}
	return all
}

// holdPack lets a pack nobody waits for use the line only while no machine
// waits for another.
func (d *image) holdPack(p int) func(context.Context, func(context.Context) error) error {
	return func(ctx context.Context, do func(context.Context) error) error {
		return basefetch.Hold(ctx, func() (bool, <-chan struct{}) {
			d.mu.Lock()
			defer d.mu.Unlock()
			if d.packs[p].wanted || p == 0 { // no machine does without the first
				return true, d.changed
			}
			return !d.wantedRuns() && (p < early || d.calm()), d.changed
		}, do)
	}
}

// pack fetches pack p once. What it does not bring, a wrong block or the end
// of a pack that broke off, comes with the rest or when a machine asks.
func (d *image) pack(ctx context.Context, p int) {
	pk := d.ix.Packs[p]
	d.mu.Lock()
	missing := 0
	for _, i := range pk.Blocks {
		if !d.have[i] {
			missing++
		}
	}
	if d.packs[p].running || d.packs[p].done {
		d.mu.Unlock()
		return
	}
	// The start of a pack is needed to read its end, so one that is mostly
	// here is finished by its blocks and not fetched again.
	if missing*2 < len(pk.Blocks) {
		d.packs[p].done = true
		if d.packs[p].wanted || p == 0 {
			for _, i := range pk.Blocks {
				if !d.have[i] {
					d.turns++
					d.asked[i] = d.turns
				}
			}
		}
		d.wake()
		d.mu.Unlock()
		return
	}
	d.packs[p].running = true
	d.wake()
	d.mu.Unlock()
	start := time.Now()
	err := d.unpack(ctx, p)
	d.mu.Lock()
	d.packs[p].running, d.packs[p].done = false, true
	d.wake()
	d.mu.Unlock()
	if ctx.Err() == nil {
		d.log.Info("pack in", "event", "base_disk", "pack", pk.Name, "bytes", pk.Size, "duration_ms", time.Since(start).Milliseconds(), "ok", err == nil)
	}
}

func (d *image) unpack(ctx context.Context, p int) error {
	pk := d.ix.Packs[p]
	ctx, cancel := context.WithCancel(ctx)
	pr, pw := io.Pipe()
	var wg sync.WaitGroup
	defer wg.Wait()
	defer cancel()
	defer func() { _ = pr.Close() }() // ends the writer's side
	wg.Go(func() {
		var at int64
		if s := d.seed; s != nil {
			if in := s(pk.SHA256); in != nil {
				at, _ = io.Copy(pw, io.LimitReader(in, pk.Size))
				_ = in.Close() // read only
			}
		}
		f := d.fetch
		f.Hold, f.Conns = d.holdPack(p), packConns
		wait := retryWait{}
		for at < pk.Size && ctx.Err() == nil {
			lay, err := f.Layout(ctx, d.packURL(pk))
			if err == nil {
				at, err = f.Stream(ctx, lay, at, pw)
			}
			if err != nil && !basefetch.Retryable(err) || errors.Is(err, io.ErrClosedPipe) {
				_ = pw.CloseWithError(err) // the reader's error
				return
			}
			wait.after(ctx, err == nil)
		}
		_ = pw.Close() // the reader sees the end
	})
	z, err := zstd.NewReader(pr, zstd.WithDecoderConcurrency(1), zstd.WithDecoderMaxMemory(256<<20))
	if err != nil {
		return err
	}
	defer z.Close()
	b := make([]byte, Block)
	for _, i := range pk.Blocks {
		n := d.ix.length(i)
		if _, err := io.ReadFull(z, b[:n]); err != nil {
			return err
		}
		if _, err := d.put(i, b[:n]); err != nil {
			return err
		}
	}
	return nil
}

// calm is whether what nobody waits for may use the line: no read waits, or
// it is that side's turn. d.mu is held.
func (d *image) calm() bool {
	left := quiet - time.Since(d.busy)
	if len(d.asked) == 0 && d.demand == 0 && left <= 0 {
		d.held = time.Time{}
		return true
	}
	now := time.Now()
	if d.held.IsZero() {
		d.held = now
	}
	switch off := now.Sub(d.held); {
	case off < turn:
		d.wakeIn(min(turn-off, max(left, 10*time.Millisecond)))
		return false
	case off < 2*turn:
		d.wakeIn(2*turn - off)
		return true
	}
	d.held = now
	d.wakeIn(turn)
	return false
}

// rest fetches every block that is not here, front to back, while no machine
// waits and no pack comes. It returns when all of it is here.
func (d *image) rest(ctx context.Context) {
	hold := func(ctx context.Context, do func(context.Context) error) error {
		return basefetch.Hold(ctx, func() (bool, <-chan struct{}) {
			d.mu.Lock()
			defer d.mu.Unlock()
			for i := range d.packs {
				if !d.packs[i].done {
					return false, d.changed
				}
			}
			return d.calm(), d.changed
		}, do)
	}
	d.fromSeed(ctx)
	var wg sync.WaitGroup
	var at int
	taken := map[int]bool{}
	next := func() (lo, hi int) { // d.mu is held
		off := func(i int) bool { return d.have[i] || d.aside[i] || taken[i] }
		for ; at < len(d.have) && off(at); at++ {
		}
		lo = at
		for hi = lo; hi < len(d.have) && hi-lo < restBlocks && !off(hi); hi++ {
			taken[hi] = true
		}
		return lo, hi
	}
	for range restWorkers {
		wg.Go(func() {
			buf := make([]byte, restBlocks*Block)
			wait := retryWait{}
			f := d.fetch
			f.Hold = hold
			for ctx.Err() == nil {
				d.mu.Lock()
				if d.n+len(d.aside) == len(d.have) {
					d.mu.Unlock()
					return
				}
				lo, hi := next()
				if lo == hi { // the last ones are another worker's
					d.cond.Wait()
					d.mu.Unlock()
					continue
				}
				d.mu.Unlock()
				ok := d.blocks(ctx, f, lo, hi, buf)
				d.mu.Lock()
				for i := lo; i < hi; i++ {
					delete(taken, i)
				}
				if !ok {
					at = min(at, lo)
				}
				d.wake()
				d.mu.Unlock()
				wait.after(ctx, ok)
			}
		})
	}
	wg.Wait()
}

// fromSeed takes the blocks of a start of the image itself.
func (d *image) fromSeed(ctx context.Context) {
	if d.seed == nil {
		return
	}
	in := d.seed(d.sha)
	if in == nil {
		return
	}
	defer func() { _ = in.Close() }() // read only
	b := make([]byte, Block)
	for i := 0; i < d.ix.Len() && ctx.Err() == nil; i++ {
		n := d.ix.length(i)
		if _, err := io.ReadFull(in, b[:n]); err != nil {
			return
		}
		if d.has(i) || !d.ix.check(i, b[:n]) {
			continue
		}
		if _, err := d.put(i, b[:n]); err != nil {
			return
		}
	}
}

// abort ends any wait in ready when fetching has stopped. Existing machines
// keep reading what is here until becomes hands them the whole image.
func (d *image) abort(err error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.broken == nil {
		d.broken = err
	}
	d.wake()
}

// ready waits until the blocks are here.
func (d *image) ready(ctx context.Context, blocks ...int) error {
	stop := context.AfterFunc(ctx, func() { d.mu.Lock(); d.cond.Broadcast(); d.mu.Unlock() })
	defer stop()
	d.mu.Lock()
	defer d.mu.Unlock()
	for _, i := range blocks {
		if !d.have[i] {
			d.ask(i)
		}
	}
	for _, i := range blocks {
		for !d.have[i] {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if d.broken != nil {
				return d.broken
			}
			d.ask(i)
			d.cond.Wait()
		}
	}
	return nil
}

// packed is the size of pack name as it is published.
func (d *image) packed(name string) int64 {
	for _, p := range d.ix.Packs {
		if p.Name == name {
			return p.Size
		}
	}
	return 0
}

// amount is how many of the blocks of pack name are here, and of all.
func (d *image) amount(name string) (packHave, packAll, have, all int) {
	d.mu.Lock()
	defer d.mu.Unlock()
	for _, p := range d.ix.Packs {
		if p.Name == name {
			packAll = len(p.Blocks)
			for _, i := range p.Blocks {
				if d.have[i] {
					packHave++
				}
			}
		}
	}
	return packHave, packAll, d.n, len(d.have)
}
