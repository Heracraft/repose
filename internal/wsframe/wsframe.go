// Package wsframe reads and writes RFC 6455 frames, and accepts an
// upgrade on the server side. It is the framing the CDP bridge has used
// since DECISIONS I-292's sibling work (internal/cli/bridgews.go), lifted
// out of internal/cli so the api's browser-view stream can share it
// rather than taking a WebSocket dependency.
//
// The message cap is the caller's, not a constant here: the bridge needs
// tens of MB for a full-page screenshot, and the view's stream needs
// 1 MiB. A shared default would be whichever caller was written first.
//
// No extension is ever agreed to: Accept answers with no
// Sec-WebSocket-Extensions header, so no peer compresses, and a frame
// with a reserved bit set ends the connection.
package wsframe

import (
	"bufio"
	"crypto/rand"
	"crypto/sha1"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
)

// Opcodes of RFC 6455 §5.2. Op >= OpClose is a control frame.
const (
	OpCont   = 0x0
	OpText   = 0x1
	OpBinary = 0x2
	OpClose  = 0x8
	OpPing   = 0x9
	OpPong   = 0xA
)

// ErrTooLarge is a frame or a message over the caller's cap. A caller
// that must tell this apart from a peer that simply went away -- the
// browser view's stream closes with a different outcome -- tests for it
// with errors.Is.
var ErrTooLarge = errors.New("wsframe: over the message cap")

// Frame is one frame as it was read.
type Frame struct {
	Fin     bool
	RSV     byte
	Op      byte
	Payload []byte // unmasked
	Raw     []byte // as it was read, for a proxy that passes it on whole
}

// maskPool amortizes crypto/rand syscalls across 1024 WebSocket frames per refill
// while preserving full CSPRNG masking keys per RFC 6455 §5.3.
var maskPool struct {
	mu  sync.Mutex
	buf [4096]byte
	pos int
}

func nextMaskKey() [4]byte {
	var key [4]byte
	maskPool.mu.Lock()
	if maskPool.pos == 0 || maskPool.pos+4 > len(maskPool.buf) {
		_, _ = rand.Read(maskPool.buf[:])
		maskPool.pos = 0
	}
	copy(key[:], maskPool.buf[maskPool.pos:maskPool.pos+4])
	maskPool.pos += 4
	maskPool.mu.Unlock()
	return key
}

// maskBytes XORs p in place with the 4-byte RFC 6455 masking key, processing
// 8 bytes per iteration on 64-bit platforms.
func maskBytes(p []byte, key [4]byte) {
	n := len(p)
	if n == 0 {
		return
	}
	i := 0
	if n >= 8 {
		var key8 [8]byte
		copy(key8[0:4], key[:])
		copy(key8[4:8], key[:])
		k64 := binary.LittleEndian.Uint64(key8[:])
		for ; i+8 <= n; i += 8 {
			v := binary.LittleEndian.Uint64(p[i:i+8]) ^ k64
			binary.LittleEndian.PutUint64(p[i:i+8], v)
		}
	}
	for ; i < n; i++ {
		p[i] ^= key[i&3]
	}
}

// ReadFrame reads one frame, refusing a payload longer than max bytes
// before any of it is allocated.
func ReadFrame(r *bufio.Reader, max int64) (Frame, error) {
	return readFrame(r, max, true)
}

// ReadFramePayload reads one frame without preserving Frame.Raw, avoiding an
// extra payload copy for masked frames when the caller only inspects Payload.
func ReadFramePayload(r *bufio.Reader, max int64) (Frame, error) {
	return readFrame(r, max, false)
}

func readFrame(r *bufio.Reader, max int64, keepRaw bool) (Frame, error) {
	var h [2]byte
	if _, err := io.ReadFull(r, h[:]); err != nil {
		return Frame{}, err
	}
	f := Frame{Fin: h[0]&0x80 != 0, RSV: h[0] & 0x70, Op: h[0] & 0x0f}
	masked := h[1]&0x80 != 0
	n := uint64(h[1] & 0x7f)
	var hdr [14]byte
	hdr[0], hdr[1] = h[0], h[1]
	hdrLen := 2
	switch n {
	case 126:
		if _, err := io.ReadFull(r, hdr[hdrLen:hdrLen+2]); err != nil {
			return Frame{}, err
		}
		n = uint64(binary.BigEndian.Uint16(hdr[hdrLen : hdrLen+2]))
		hdrLen += 2
	case 127:
		if _, err := io.ReadFull(r, hdr[hdrLen:hdrLen+8]); err != nil {
			return Frame{}, err
		}
		n = binary.BigEndian.Uint64(hdr[hdrLen : hdrLen+8])
		hdrLen += 8
	}
	if max > 0 && n > uint64(max) {
		return Frame{}, fmt.Errorf("%w: a frame of %d bytes", ErrTooLarge, n)
	}
	var key [4]byte
	if masked {
		if _, err := io.ReadFull(r, key[:]); err != nil {
			return Frame{}, err
		}
		copy(hdr[hdrLen:hdrLen+4], key[:])
		hdrLen += 4
	}

	if !keepRaw {
		var p []byte
		if n > 0 {
			p = make([]byte, n)
			if _, err := io.ReadFull(r, p); err != nil {
				return Frame{}, err
			}
			if masked {
				maskBytes(p, key)
			}
		}
		f.Payload = p
		return f, nil
	}

	// Single allocation for unmasked frames: Raw holds [hdr|payload] and Payload
	// aliases Raw[hdrLen:] with zero extra copy.
	if !masked {
		buf := make([]byte, uint64(hdrLen)+n)
		copy(buf, hdr[:hdrLen])
		if n > 0 {
			if _, err := io.ReadFull(r, buf[hdrLen:]); err != nil {
				return Frame{}, err
			}
		}
		f.Raw = buf
		f.Payload = buf[hdrLen:]
		return f, nil
	}

	// Masked frame with keepRaw: read into Raw[hdrLen:], then copy and unmask
	// into Payload so Raw stays exact on-wire bytes.
	raw := make([]byte, uint64(hdrLen)+n)
	copy(raw, hdr[:hdrLen])
	if n > 0 {
		if _, err := io.ReadFull(r, raw[hdrLen:]); err != nil {
			return Frame{}, err
		}
		p := make([]byte, n)
		copy(p, raw[hdrLen:])
		maskBytes(p, key)
		f.Payload = p
	}
	f.Raw = raw
	return f, nil
}

// Encode is one final frame; masked is the client's side.
func Encode(op byte, payload []byte, masked bool) []byte {
	hdrLen := 2
	n := len(payload)
	switch {
	case n < 126:
	case n <= 0xffff:
		hdrLen += 2
	default:
		hdrLen += 8
	}
	if masked {
		hdrLen += 4
	}
	b := make([]byte, hdrLen+n)
	b[0] = 0x80 | op
	var m byte
	if masked {
		m = 0x80
	}
	pos := 2
	switch {
	case n < 126:
		b[1] = m | byte(n)
	case n <= 0xffff:
		b[1] = m | 126
		binary.BigEndian.PutUint16(b[2:4], uint16(n))
		pos = 4
	default:
		b[1] = m | 127
		binary.BigEndian.PutUint64(b[2:10], uint64(n))
		pos = 10
	}
	if !masked {
		copy(b[pos:], payload)
		return b
	}
	key := nextMaskKey()
	copy(b[pos:pos+4], key[:])
	pos += 4
	copy(b[pos:], payload)
	maskBytes(b[pos:], key)
	return b
}

// WriteUnmasked writes one final unmasked frame to w without allocating or
// copying payload (using scatter-gather writev when w supports it).
func WriteUnmasked(w io.Writer, op byte, payload []byte) error {
	var hdr [10]byte
	hdr[0] = 0x80 | op
	n := len(payload)
	hdrLen := 2
	switch {
	case n < 126:
		hdr[1] = byte(n)
	case n <= 0xffff:
		hdr[1] = 126
		binary.BigEndian.PutUint16(hdr[2:4], uint16(n))
		hdrLen = 4
	default:
		hdr[1] = 127
		binary.BigEndian.PutUint64(hdr[2:10], uint64(n))
		hdrLen = 10
	}
	if n == 0 {
		_, err := w.Write(hdr[:hdrLen])
		return err
	}
	bufs := net.Buffers{hdr[:hdrLen], payload}
	_, err := bufs.WriteTo(w)
	return err
}

// ReadMessage reads one whole data message, of at most max bytes. Control
// frames, which may arrive between a message's fragments, go to onControl
// as they come.
func ReadMessage(r *bufio.Reader, max int64, onControl func(Frame) error) (op byte, payload, raw []byte, err error) {
	return readMessage(r, max, onControl, true)
}

// ReadMessagePayload reads one whole data message without constructing or
// copying raw wire frames. Use this when the caller does not forward raw bytes.
func ReadMessagePayload(r *bufio.Reader, max int64, onControl func(Frame) error) (op byte, payload []byte, err error) {
	op, payload, _, err = readMessage(r, max, onControl, false)
	return op, payload, err
}

func readMessage(r *bufio.Reader, max int64, onControl func(Frame) error, keepRaw bool) (op byte, payload, raw []byte, err error) {
	var frames int
	for {
		f, err := readFrame(r, max, keepRaw)
		if err != nil {
			return 0, nil, nil, err
		}
		if f.RSV != 0 {
			return 0, nil, nil, errors.New("websocket frame with a reserved bit set (an extension that was not agreed to)")
		}
		if f.Op >= OpClose {
			if onControl != nil {
				if err := onControl(f); err != nil {
					return 0, nil, nil, err
				}
			}
			continue
		}
		switch {
		case op == 0 && f.Op == OpCont:
			return 0, nil, nil, errors.New("websocket continuation with no message")
		case op != 0 && f.Op != OpCont:
			return 0, nil, nil, errors.New("websocket message inside another")
		case op == 0:
			op = f.Op
		}
		frames++
		if frames == 1 && f.Fin {
			// Single-frame fast path (99%+ of traffic): avoid allocating and
			// copying payload and raw a second time.
			return op, f.Payload, f.Raw, nil
		}
		payload = append(payload, f.Payload...)
		if keepRaw {
			raw = append(raw, f.Raw...)
		}
		if max > 0 && int64(len(payload)) > max {
			return 0, nil, nil, fmt.Errorf("%w: over %d bytes", ErrTooLarge, max)
		}
		if f.Fin {
			return op, payload, raw, nil
		}
	}
}

// acceptGUID is RFC 6455 §1.3's magic value.
const acceptGUID = "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"

// AcceptKey is the Sec-WebSocket-Accept value for a client's key.
func AcceptKey(key string) string {
	// sha1 is what RFC 6455 §4.2.2 names for this value; it carries no
	// security claim and is not a choice this code gets to make.
	sum := sha1.Sum([]byte(key + acceptGUID))
	return base64.StdEncoding.EncodeToString(sum[:])
}

// Accept answers an upgrade and hands back the hijacked connection. It
// agrees to no extension and no subprotocol: the answer carries neither
// header, so a client that offered compression does not get it.
//
// The caller owns the connection from here and must close it.
func Accept(w http.ResponseWriter, r *http.Request) (net.Conn, *bufio.ReadWriter, error) {
	if !strings.EqualFold(r.Header.Get("Upgrade"), "websocket") {
		return nil, nil, errors.New("not a websocket upgrade")
	}
	if r.Header.Get("Sec-WebSocket-Version") != "13" {
		return nil, nil, errors.New("websocket version 13 only")
	}
	key := r.Header.Get("Sec-WebSocket-Key")
	if key == "" {
		return nil, nil, errors.New("no Sec-WebSocket-Key")
	}
	hj, ok := w.(http.Hijacker)
	if !ok {
		return nil, nil, errors.New("the response cannot be hijacked")
	}
	c, brw, err := hj.Hijack()
	if err != nil {
		return nil, nil, err
	}
	_, err = fmt.Fprintf(c, "HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Accept: %s\r\n\r\n", AcceptKey(key))
	if err != nil {
		_ = c.Close()
		return nil, nil, err
	}
	return c, brw, nil
}
