package basedisk

import (
	"encoding/binary"
	"errors"
	"io"
)

// The handshake of a network block device for a client that is a program, not
// the kernel: QEMU, and macOS's Virtualization framework.
const (
	nbdMagic       = 0x4e42444d41474943 // NBDMAGIC
	nbdOptMagic    = 0x49484156454f5054 // IHAVEOPT
	nbdOptReply    = 0x0003e889045565a9
	nbdNoZeroes    = 2
	nbdOptExport   = 1
	nbdOptAbort    = 2
	nbdOptInfo     = 6
	nbdOptGo       = 7
	nbdRepAck      = 1
	nbdRepInfo     = 3
	nbdRepUnknown  = 1<<31 | 1
	nbdMaxOptBytes = 64 << 10
)

// handshake offers the image under any name and returns when the client goes
// on to read it.
func (e *export) handshake(c io.ReadWriter) error {
	be := binary.BigEndian
	hello := be.AppendUint64(nil, nbdMagic)
	hello = be.AppendUint64(hello, nbdOptMagic)
	if _, err := c.Write(be.AppendUint16(hello, 1|nbdNoZeroes)); err != nil {
		return err
	}
	var b [16]byte
	if _, err := io.ReadFull(c, b[:4]); err != nil {
		return err
	}
	noZeroes := be.Uint32(b[:])&nbdNoZeroes != 0
	size := be.AppendUint64(nil, uint64(e.img.ix.Size))
	size = be.AppendUint16(size, nbdHasFlags|nbdReadOnly)
	for {
		if _, err := io.ReadFull(c, b[:]); err != nil {
			return err
		}
		opt, n := be.Uint32(b[8:]), be.Uint32(b[12:])
		if be.Uint64(b[:]) != nbdOptMagic || n > nbdMaxOptBytes {
			return errors.New("not an option")
		}
		if _, err := io.CopyN(io.Discard, c, int64(n)); err != nil {
			return err
		}
		reply := func(kind uint32, body []byte) error {
			r := be.AppendUint64(nil, nbdOptReply)
			r = be.AppendUint32(r, opt)
			r = be.AppendUint32(r, kind)
			r = be.AppendUint32(r, uint32(len(body)))
			_, err := c.Write(append(r, body...))
			return err
		}
		switch opt {
		case nbdOptExport:
			if !noZeroes {
				size = append(size, make([]byte, 124)...)
			}
			_, err := c.Write(size)
			return err
		case nbdOptAbort:
			_ = reply(nbdRepAck, nil) // it is leaving
			return io.EOF
		case nbdOptInfo, nbdOptGo:
			if err := errors.Join(reply(nbdRepInfo, append([]byte{0, 0}, size...)), reply(nbdRepAck, nil)); err != nil {
				return err
			}
			if opt == nbdOptGo {
				return nil
			}
		default:
			if err := reply(nbdRepUnknown, nil); err != nil {
				return err
			}
		}
	}
}
