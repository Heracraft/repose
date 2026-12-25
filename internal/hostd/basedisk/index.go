// Package basedisk gives a machine its read-only root disk while the image
// behind it is still arriving (DECISIONS I-2678).
//
// One process per base image, a unit of its own that outlives hostd, fetches
// the image in the order a machine reads it: what a boot reads, then the
// agents, then the rest. It writes a block only when the block's hash is in
// the list whose checksum the api named, and it holds a read until its block
// is there. On x86 a machine reads through a device-mapper device over the
// kernel's nbd; when the image is whole that device is pointed at the
// finished file and the process ends, with the machine running on.
package basedisk

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/klauspost/compress/zstd"
)

// Block is the piece an image is hashed and fetched in.
const Block = 64 << 10

// IndexFile is the block list's name beside the image it lists.
const IndexFile = "rootfs.blocks"

// Boot is the pack a machine needs to start.
const Boot = "boot"

// Index lists an image's blocks. The file is one line of JSON, then the
// SHA-256 of every block, 32 bytes each.
type Index struct {
	Size  int64  `json:"size"`
	Packs []Pack `json:"packs"`

	sums []byte
}

// Pack is a published file with some of the blocks, in the order a machine
// read them, zstd over the lot. Its own digest names it in a seed; what
// comes out of it is checked block by block like anything else.
type Pack struct {
	Name   string `json:"name"`
	File   string `json:"file"`
	SHA256 string `json:"sha256"`
	Size   int64  `json:"size"`
	Blocks []int  `json:"blocks"`
	// Background is a pack that nobody waits for as a whole: what services
	// read by themselves after a boot. A read of it brings its block and does
	// not pull the pack forward, before what a person waits for.
	Background bool `json:"background,omitempty"`
}

// Len is how many blocks the image has.
func (ix *Index) Len() int { return int((ix.Size + Block - 1) / Block) }

// edges are the blocks a host itself reads of a new device, where the marks of
// the disk formats that udev's blkid knows would be. Read with strace on
// Ubuntu 24.04; one that is missing here only makes a start wait.
func (ix *Index) edges() (l []int) {
	n := ix.Len()
	for _, i := range []int{0, 1, 2, 3, 4, 5, 6, 7, 8, 16, 32, 64} {
		if i < n {
			l = append(l, i)
		}
	}
	for i := max(n-26, 0); i < n; i++ {
		l = append(l, i)
	}
	return l
}

func (ix *Index) length(i int) int { return int(min(Block, ix.Size-int64(i)*Block)) }

// check is whether b is block i.
func (ix *Index) check(i int, b []byte) bool {
	h := sha256.Sum256(b)
	return bytes.Equal(h[:], ix.sums[i*sha256.Size:(i+1)*sha256.Size])
}

// Encode is the index as it is published.
func (ix *Index) Encode() ([]byte, error) {
	j, err := json.Marshal(ix)
	if err != nil {
		return nil, err
	}
	return append(append(j, '\n'), ix.sums...), nil
}

// maxImage bounds what a list may make this host allocate.
const maxImage = 64 << 30

// Parse reads a published index.
func Parse(b []byte) (*Index, error) {
	head, sums, ok := bytes.Cut(b, []byte("\n"))
	ix := &Index{}
	if !ok || json.Unmarshal(head, ix) != nil {
		return nil, errors.New("not a block list")
	}
	if ix.Size < 4*Block || ix.Size > maxImage || ix.Size%4096 != 0 || len(sums) != ix.Len()*sha256.Size {
		return nil, fmt.Errorf("a block list of %d bytes does not fit an image of %d", len(sums), ix.Size)
	}
	for _, p := range ix.Packs {
		if p.Name == "" || p.File == "" || strings.ContainsAny(p.File, "/?#") {
			return nil, errors.New("a pack without a proper name")
		}
		for _, i := range p.Blocks {
			if i < 0 || i >= ix.Len() {
				return nil, fmt.Errorf("pack %s names block %d of %d", p.Name, i, ix.Len())
			}
		}
	}
	ix.sums = sums
	return ix, nil
}

// Checker compares an image written to it, front to back, with the list.
type Checker struct {
	ix  *Index
	buf []byte
	i   int
}

// Checker returns a Checker of the image ix lists.
func (ix *Index) Checker() *Checker { return &Checker{ix: ix} }

func (c *Checker) Write(b []byte) (int, error) {
	n := len(b)
	for len(b) > 0 {
		k := min(Block-len(c.buf), len(b))
		c.buf, b = append(c.buf, b[:k]...), b[k:]
		if len(c.buf) == Block {
			if err := c.next(); err != nil {
				return 0, err
			}
		}
	}
	return n, nil
}

func (c *Checker) next() error {
	if c.i >= c.ix.Len() || c.ix.length(c.i) != len(c.buf) || !c.ix.check(c.i, c.buf) {
		return fmt.Errorf("the list names another block %d than the image has", c.i)
	}
	c.i, c.buf = c.i+1, c.buf[:0]
	return nil
}

// Close checks the last block and that none is missing.
func (c *Checker) Close() error {
	if len(c.buf) > 0 {
		if err := c.next(); err != nil {
			return err
		}
	}
	if c.i != c.ix.Len() {
		return fmt.Errorf("the image ends at block %d and its list at %d", c.i, c.ix.Len())
	}
	return nil
}

// List is a pack to make: its name and its blocks in the order they are
// wanted.
type List struct {
	Name       string
	Blocks     []int
	Background bool
}

// Publish writes the index of the image at root, and a pack for each list,
// into dir. A block goes into the first pack that lists it.
func Publish(root, dir string, lists []List) (*Index, error) {
	f, err := os.Open(root)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }() // read only
	st, err := f.Stat()
	if err != nil {
		return nil, err
	}
	ix := &Index{Size: st.Size()}
	b := make([]byte, Block)
	for i := range ix.Len() {
		n := ix.length(i)
		if _, err := f.ReadAt(b[:n], int64(i)*Block); err != nil {
			return nil, err
		}
		h := sha256.Sum256(b[:n])
		ix.sums = append(ix.sums, h[:]...)
	}
	seen := make([]bool, ix.Len())
	for _, l := range lists {
		if l.Name == Boot {
			l.Blocks = append(ix.edges(), l.Blocks...)
		}
		p := Pack{Name: l.Name, File: "hot-" + l.Name + ".zst", Background: l.Background}
		if err := writePack(f, ix, l, &p, seen, dir); err != nil {
			return nil, fmt.Errorf("pack %s: %w", l.Name, err)
		}
		ix.Packs = append(ix.Packs, p)
	}
	enc, err := ix.Encode()
	if err != nil {
		return nil, err
	}
	return ix, os.WriteFile(dir+"/"+IndexFile, enc, 0o644)
}

func writePack(root io.ReaderAt, ix *Index, l List, p *Pack, seen []bool, dir string) error {
	out, err := os.Create(dir + "/" + p.File)
	if err != nil {
		return err
	}
	defer func() { _ = out.Close() }() // closed below when it matters
	h := sha256.New()
	z, err := zstd.NewWriter(io.MultiWriter(out, h), zstd.WithEncoderLevel(zstd.SpeedBestCompression), zstd.WithEncoderConcurrency(1))
	if err != nil {
		return err
	}
	b := make([]byte, Block)
	for _, i := range l.Blocks {
		if i < 0 || i >= ix.Len() || seen[i] {
			continue
		}
		seen[i] = true
		p.Blocks = append(p.Blocks, i)
		n := ix.length(i)
		if _, err := root.ReadAt(b[:n], int64(i)*Block); err != nil {
			return err
		}
		if _, err := z.Write(b[:n]); err != nil {
			return err
		}
	}
	if err := z.Close(); err != nil {
		return err
	}
	if p.Size, err = out.Seek(0, io.SeekEnd); err != nil {
		return err
	}
	p.SHA256 = hex.EncodeToString(h.Sum(nil))
	return out.Close()
}
