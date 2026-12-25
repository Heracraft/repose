package hold

import (
	"bufio"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"syscall"

	"github.com/klauspost/compress/zstd"
)

// segSize is how much of the journal lies uncompressed. An agent repeats
// itself: pi sends a command's whole output again with each new line of it, so
// a segment that holds many repeats packs 20 to 60 times smaller.
const segSize = 2 << 20

var errFull = errors.New("hold: the journal is at its limit")

// journal is a row of files "j.<first number>" on a tmpfs, the last one open
// for appending, the ones before it packed as "j.<first number>.z". Its
// methods are called with the holder's lock.
type journal struct {
	dir    string
	capOwn int64 // for this agent
	capAll int64 // for every agent on the machine, counted over dir's siblings
	segs   []segment
	last   uint64 // the newest record's number
	cur    *os.File
	size   int64         // of cur
	grown  int64         // bytes added since the limits were looked at
	pack   func(segment) // told of a segment that is full
}

// limitEvery is how many bytes pass between two looks at the limits.
const limitEvery = 256 << 10

type segment struct {
	first  uint64
	size   int64 // on the tmpfs
	packed bool
}

func (j *journal) path(s segment) string {
	p := filepath.Join(j.dir, "j."+strconv.FormatUint(s.first, 10))
	if s.packed {
		p += ".z"
	}
	return p
}

// add writes one record. A refusal leaves the journal as it was.
func (j *journal) add(r Rec) error {
	b := appendRec(nil, r)
	if j.cur == nil || j.size >= segSize {
		if err := j.roll(r.Seq); err != nil {
			return err
		}
	}
	if j.grown += int64(len(b)); j.grown >= limitEvery || j.size == 0 {
		if err := j.room(int64(len(b))); err != nil {
			return err
		}
		j.grown = 0
	}
	// At the known size: a write that a full tmpfs cut short is written over.
	if _, err := j.cur.WriteAt(b, j.size); err != nil {
		return err
	}
	j.size += int64(len(b))
	j.segs[len(j.segs)-1].size = j.size
	j.last = r.Seq
	return nil
}

// holding returns the file to read for the records from seq on, and whether it
// is the newest one. ok is false when there is nothing.
func (j *journal) holding(seq uint64) (s segment, newest, ok bool) {
	if len(j.segs) == 0 || seq > j.last {
		return segment{}, false, false
	}
	i := len(j.segs) - 1
	for i > 0 && j.segs[i].first > seq {
		i--
	}
	return j.segs[i], i == len(j.segs)-1, true
}

// after is the first number of the file that follows s, 0 when s is gone.
func (j *journal) after(s segment) uint64 {
	for i := range len(j.segs) - 1 {
		if j.segs[i].first == s.first {
			return j.segs[i+1].first
		}
	}
	return 0
}

func (j *journal) roll(seq uint64) error {
	s := segment{first: seq}
	f, err := os.OpenFile(j.path(s), os.O_CREATE|os.O_TRUNC|os.O_RDWR, 0o600)
	if err != nil {
		return err
	}
	if j.cur != nil {
		_ = j.cur.Close()
		j.pack(j.segs[len(j.segs)-1])
	}
	j.cur, j.size = f, 0
	j.segs = append(j.segs, s)
	return nil
}

// room says whether n more bytes keep the agent and the machine in their limits.
func (j *journal) room(n int64) error {
	var own int64
	for _, s := range j.segs {
		own += s.size
	}
	if own+n > j.capOwn {
		return errFull
	}
	all := n
	files, _ := filepath.Glob(filepath.Join(filepath.Dir(j.dir), "*", "j.*"))
	for _, f := range files {
		if st, err := os.Stat(f); err == nil {
			all += st.Size()
		}
	}
	if all > j.capAll {
		return errFull
	}
	return nil
}

// trim drops what lies below seq. The files are dropped whole, so records just
// below seq can stay; with nothing left to keep the journal is empty.
func (j *journal) trim(seq, next uint64) {
	if seq >= next {
		for _, s := range j.segs {
			_ = os.Remove(j.path(s))
		}
		if j.cur != nil {
			_ = j.cur.Close()
		}
		j.segs, j.cur, j.size, j.grown, j.last = nil, nil, 0, 0, 0
		return
	}
	for len(j.segs) > 1 && j.segs[1].first <= seq {
		_ = os.Remove(j.path(j.segs[0]))
		j.segs = j.segs[1:]
	}
}

// packed takes the segment that packFile has packed.
func (j *journal) packed(first uint64, size int64) {
	for i, s := range j.segs {
		if s.first == first {
			_ = os.Remove(j.path(s))
			j.segs[i].packed, j.segs[i].size = true, size
			return
		}
	}
	_ = os.Remove(j.path(segment{first: first, packed: true})) // trimmed meanwhile
}

// packFile writes the packed twin of a full segment and returns its size.
func packFile(path string) (int64, error) {
	in, err := os.Open(path)
	if err != nil {
		return 0, err
	}
	defer func() { _ = in.Close() }()
	tmp := path + ".z.new"
	out, err := os.OpenFile(tmp, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return 0, err
	}
	enc, err := zstd.NewWriter(out, zstd.WithEncoderLevel(zstd.SpeedFastest), zstd.WithEncoderConcurrency(1),
		zstd.WithWindowSize(segSize), zstd.WithLowerEncoderMem(true))
	if err == nil {
		_, err = io.Copy(enc, in)
		if cerr := enc.Close(); err == nil {
			err = cerr
		}
	}
	size, serr := out.Seek(0, io.SeekCurrent)
	for _, e := range []error{serr, out.Close()} {
		if err == nil {
			err = e
		}
	}
	if err == nil {
		err = os.Rename(tmp, path+".z")
	}
	if err != nil {
		_ = os.Remove(tmp)
	}
	return size, err
}

// openSegment reads a segment's records, packed or not, up to limit bytes of
// an unpacked one.
func openSegment(path string, packed bool, limit int64) (*segReader, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	r := &segReader{f: f}
	if !packed {
		r.br = bufio.NewReaderSize(io.LimitReader(f, limit), 64<<10)
		return r, nil
	}
	r.dec, err = zstd.NewReader(f, zstd.WithDecoderConcurrency(1), zstd.WithDecoderLowmem(true), zstd.WithDecoderMaxWindow(8<<20))
	if err != nil {
		_ = f.Close()
		return nil, err
	}
	r.br = bufio.NewReaderSize(r.dec, 64<<10)
	return r, nil
}

type segReader struct {
	f   *os.File
	dec *zstd.Decoder
	br  *bufio.Reader
}

func (r *segReader) close() {
	if r.dec != nil {
		r.dec.Close()
	}
	_ = r.f.Close()
}

// next returns the next whole record, or false at the end. A record that a
// crash cut short ends the segment.
func (r *segReader) next() (Rec, bool) {
	rec, err := readRec(r.br)
	return rec, err == nil
}

// diskSegments lists the segments a holder that is gone left in dir.
func diskSegments(dir string) []segment {
	var out []segment
	files, _ := filepath.Glob(filepath.Join(dir, "j.*"))
	for _, f := range files {
		name, packed := strings.CutSuffix(strings.TrimPrefix(filepath.Base(f), "j."), ".z")
		first, err := strconv.ParseUint(name, 10, 64)
		st, serr := os.Stat(f)
		if err != nil || serr != nil {
			continue // "j.7.z.new": a packing that was cut
		}
		if packed { // the unpacked twin goes last, so both can be there
			if _, err := os.Stat(filepath.Join(dir, "j."+name)); err == nil {
				continue
			}
		}
		out = append(out, segment{first: first, size: st.Size(), packed: packed})
	}
	sort.Slice(out, func(a, b int) bool { return out[a].first < out[b].first })
	return out
}

// lock takes dir for a holder's whole life. That it is taken is how a daemon
// tells a holder that is slow from one that is gone.
func lock(dir string) (*os.File, error) {
	f, err := os.OpenFile(filepath.Join(dir, "lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = f.Close()
		return nil, fmt.Errorf("hold: %w", err)
	}
	return f, nil
}

func splitWrite(b []byte) (note, in []byte, ok bool) {
	if len(b) < 4 {
		return nil, nil, false
	}
	n := int64(binary.BigEndian.Uint32(b))
	if n > int64(len(b)-4) {
		return nil, nil, false
	}
	return b[4 : 4+n], b[4+n:], true
}
