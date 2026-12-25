package basedisk

import (
	"bufio"
	"encoding/binary"
	"errors"
	"io"
	"sync"
	"sync/atomic"
)

// The network block device protocol, after its handshake: read only.
// https://github.com/NetworkBlockDevice/nbd/blob/master/doc/proto.md
const (
	nbdRequest = 0x25609513
	nbdReply   = 0x67446698

	nbdCmdRead  = 0
	nbdCmdClose = 2
	nbdCmdFlush = 3

	nbdHasFlags = 1
	nbdReadOnly = 2

	nbdEIO    = 5
	nbdEINVAL = 22

	// maxRead is the largest read answered; the kernel asks for much less.
	maxRead = 32 << 20
	// atOnce is how many reads of one machine are under way, waiting ones
	// included: more than the 128 the kernel's queue holds.
	atOnce = 256
)

// export is one machine's view of the image.
type export struct {
	img  *image
	gone atomic.Bool
}

// drop answers every read of the machine with an error, those that wait
// too, so that a hypervisor that was told to end can.
func (e *export) drop() {
	e.gone.Store(true)
	e.img.mu.Lock()
	e.img.cond.Broadcast()
	e.img.mu.Unlock()
}

var readBufs = sync.Pool{New: func() any { b := make([]byte, 0, 256<<10); return &b }}

// serve answers requests on c until it closes.
func (e *export) serve(c io.ReadWriteCloser) error {
	be := binary.BigEndian
	r := bufio.NewReader(c)
	var wmu sync.Mutex
	var wg sync.WaitGroup
	defer wg.Wait()
	slots := make(chan struct{}, atOnce)
	reply := func(cookie uint64, code uint32, b []byte) {
		wmu.Lock()
		defer wmu.Unlock()
		var h [16]byte
		be.PutUint32(h[:], nbdReply)
		be.PutUint32(h[4:], code)
		be.PutUint64(h[8:], cookie)
		if _, err := c.Write(h[:]); err == nil && len(b) > 0 {
			_, _ = c.Write(b) // a dead connection ends the read loop too
		}
	}
	var h [28]byte
	for {
		if _, err := io.ReadFull(r, h[:]); err != nil {
			return err
		}
		if be.Uint32(h[:]) != nbdRequest {
			return errors.New("not a request")
		}
		cmd, cookie := be.Uint16(h[6:]), be.Uint64(h[8:])
		off, n := be.Uint64(h[16:]), be.Uint32(h[24:])
		switch cmd {
		case nbdCmdRead:
			size := uint64(e.img.ix.Size)
			if n == 0 || n > maxRead || off > size || uint64(n) > size-off {
				reply(cookie, nbdEINVAL, nil)
				continue
			}
			slots <- struct{}{}
			wg.Go(func() {
				defer func() { <-slots }()
				bp := readBufs.Get().(*[]byte)
				defer readBufs.Put(bp)
				if cap(*bp) < int(n) {
					*bp = make([]byte, n)
				}
				b := (*bp)[:n]
				if err := e.img.read(b, int64(off), e.gone.Load); err != nil {
					reply(cookie, nbdEIO, nil)
					return
				}
				reply(cookie, 0, b)
			})
		case nbdCmdClose:
			return nil
		case nbdCmdFlush:
			reply(cookie, 0, nil)
		default:
			reply(cookie, nbdEINVAL, nil)
		}
	}
}
