package basedisk

import (
	"net"
	"os"
	"sync"

	"github.com/heracraft/repose/internal/obs"
)

// Recorder serves a whole image and notes which blocks are read, once and in
// order: what CI makes the packs from.
type Recorder struct {
	d *image

	mu     sync.Mutex
	seen   map[int]bool
	blocks []int
}

// NewRecorder serves the image at root to whoever connects to l.
func NewRecorder(root string, l net.Listener) (*Recorder, error) {
	f, err := os.Open(root)
	if err != nil {
		return nil, err
	}
	st, err := f.Stat()
	if err != nil {
		return nil, err
	}
	r := &Recorder{d: newImage(&Index{Size: st.Size()}, f, obs.Nop(obs.ComponentHostd)), seen: map[int]bool{}}
	for i := range r.d.have {
		r.d.have[i] = true
	}
	r.d.onRead = func(off int64, n int) {
		r.mu.Lock()
		defer r.mu.Unlock()
		for i := int(off / Block); i <= int((off+int64(n)-1)/Block); i++ {
			if !r.seen[i] {
				r.seen[i] = true
				r.blocks = append(r.blocks, i)
			}
		}
	}
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			go func() {
				defer func() { _ = c.Close() }() // the client left
				e := &export{img: r.d}
				if e.handshake(c) == nil {
					_ = e.serve(c)
				}
			}()
		}
	}()
	return r, nil
}

// Take is the blocks read since the last Take.
func (r *Recorder) Take() []int {
	r.mu.Lock()
	defer r.mu.Unlock()
	b := r.blocks
	r.blocks = nil
	return b
}
