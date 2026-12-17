package desktopd

import (
	"bufio"
	"context"
	"crypto/des"
	"crypto/rand"
	"crypto/tls"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/heracraft/repose/internal/wsframe"
)

const (
	rfbProtoVersion = "RFB 003.008\n"
	rfbSecNone      = 1
	rfbSecVncAuth   = 2

	demoRFBWidth  = 1280
	demoRFBHeight = 800
)

// validateWSUpgrade checks the required RFC 6455 client upgrade headers
// before dialing or authenticating an upstream connection.
func validateWSUpgrade(r *http.Request) error {
	if !strings.EqualFold(r.Header.Get("Upgrade"), "websocket") {
		return errors.New("not a websocket upgrade")
	}
	if r.Header.Get("Sec-WebSocket-Version") != "13" {
		return errors.New("websocket version 13 only")
	}
	if r.Header.Get("Sec-WebSocket-Key") == "" {
		return errors.New("missing Sec-WebSocket-Key")
	}
	return nil
}

// acceptWSBinary upgrades an HTTP request to RFC 6455 WebSocket, echoing the
// "binary" subprotocol when offered by RFB/VNC clients.
func acceptWSBinary(w http.ResponseWriter, r *http.Request) (net.Conn, *bufio.ReadWriter, error) {
	if err := validateWSUpgrade(r); err != nil {
		return nil, nil, err
	}
	key := r.Header.Get("Sec-WebSocket-Key")
	hj, ok := w.(http.Hijacker)
	if !ok {
		return nil, nil, errors.New("response cannot be hijacked")
	}
	c, brw, err := hj.Hijack()
	if err != nil {
		return nil, nil, err
	}
	protoHeader := ""
	for _, p := range strings.Split(r.Header.Get("Sec-WebSocket-Protocol"), ",") {
		if strings.EqualFold(strings.TrimSpace(p), "binary") {
			protoHeader = "Sec-WebSocket-Protocol: binary\r\n"
			break
		}
	}
	_, err = fmt.Fprintf(c,
		"HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Accept: %s\r\n%s\r\n",
		wsframe.AcceptKey(key), protoHeader)
	if err != nil {
		_ = c.Close()
		return nil, nil, err
	}
	return c, brw, nil
}

// wsBinaryStream adapts a hijacked WebSocket connection to an io.ReadWriteCloser
// carrying raw binary payloads over RFC 6455 binary frames.
type wsBinaryStream struct {
	conn    net.Conn
	br      *bufio.Reader
	pending []byte
	writeMu sync.Mutex
	closed  bool
}

func newWSBinaryStream(conn net.Conn, br *bufio.Reader) *wsBinaryStream {
	if br == nil {
		br = bufio.NewReader(conn)
	}
	return &wsBinaryStream{conn: conn, br: br}
}

func (s *wsBinaryStream) Read(p []byte) (int, error) {
	for len(s.pending) == 0 {
		op, payload, _, err := wsframe.ReadMessage(s.br, 4<<20, func(f wsframe.Frame) error {
			switch f.Op {
			case wsframe.OpPing:
				s.writeMu.Lock()
				defer s.writeMu.Unlock()
				_, werr := s.conn.Write(wsframe.Encode(wsframe.OpPong, f.Payload, false))
				return werr
			case wsframe.OpClose:
				return io.EOF
			}
			return nil
		})
		if err != nil {
			return 0, err
		}
		if op == wsframe.OpBinary || op == wsframe.OpText {
			s.pending = payload
		}
	}
	n := copy(p, s.pending)
	s.pending = s.pending[n:]
	return n, nil
}

func (s *wsBinaryStream) Write(p []byte) (int, error) {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	if s.closed {
		return 0, net.ErrClosed
	}
	// Chunk large writes into 256 KiB frames so clients stay responsive.
	const maxChunk = 256 << 10
	written := 0
	for len(p) > 0 {
		n := len(p)
		if n > maxChunk {
			n = maxChunk
		}
		if _, err := s.conn.Write(wsframe.Encode(wsframe.OpBinary, p[:n], false)); err != nil {
			return written, err
		}
		written += n
		p = p[n:]
	}
	return written, nil
}

func (s *wsBinaryStream) Close() error {
	s.writeMu.Lock()
	if !s.closed {
		s.closed = true
		var closeBody [2]byte
		binary.BigEndian.PutUint16(closeBody[:], 1000)
		_, _ = s.conn.Write(wsframe.Encode(wsframe.OpClose, closeBody[:], false))
	}
	s.writeMu.Unlock()
	return s.conn.Close()
}

// ---------- RFB 3.8 Authentication & Handshake ----------

func rfbAuthenticate(guest io.ReadWriter, password string) error {
	var version [12]byte
	if _, err := io.ReadFull(guest, version[:]); err != nil {
		return fmt.Errorf("rfb read server version: %w", err)
	}
	if string(version[:8]) != "RFB 003." {
		return errors.New("rfb invalid server version")
	}
	if _, err := guest.Write([]byte(rfbProtoVersion)); err != nil {
		return err
	}
	var count [1]byte
	if _, err := io.ReadFull(guest, count[:]); err != nil {
		return fmt.Errorf("rfb read security count: %w", err)
	}
	if count[0] == 0 {
		return errors.New("rfb server refused connection")
	}
	types := make([]byte, count[0])
	if _, err := io.ReadFull(guest, types); err != nil {
		return fmt.Errorf("rfb read security types: %w", err)
	}
	hasNone, hasVncAuth := false, false
	for _, t := range types {
		if t == rfbSecNone {
			hasNone = true
		}
		if t == rfbSecVncAuth {
			hasVncAuth = true
		}
	}
	if hasVncAuth {
		if _, err := guest.Write([]byte{rfbSecVncAuth}); err != nil {
			return err
		}
		var challenge [16]byte
		if _, err := io.ReadFull(guest, challenge[:]); err != nil {
			return fmt.Errorf("rfb read challenge: %w", err)
		}
		resp, err := vncAuthDES(password, challenge[:])
		if err != nil {
			return err
		}
		if _, err := guest.Write(resp); err != nil {
			return err
		}
	} else if hasNone {
		if _, err := guest.Write([]byte{rfbSecNone}); err != nil {
			return err
		}
	} else {
		return errors.New("rfb server offered no supported auth")
	}
	var result [4]byte
	if _, err := io.ReadFull(guest, result[:]); err != nil {
		return fmt.Errorf("rfb read security result: %w", err)
	}
	if binary.BigEndian.Uint32(result[:]) != 0 {
		return errors.New("rfb authentication rejected")
	}
	return nil
}

func rfbOfferNone(client io.ReadWriter) error {
	if _, err := client.Write([]byte(rfbProtoVersion)); err != nil {
		return err
	}
	var version [12]byte
	if _, err := io.ReadFull(client, version[:]); err != nil {
		return fmt.Errorf("rfb read client version: %w", err)
	}
	if string(version[:8]) != "RFB 003." {
		return errors.New("rfb invalid client version")
	}
	if _, err := client.Write([]byte{1, rfbSecNone}); err != nil {
		return err
	}
	var chosen [1]byte
	if _, err := io.ReadFull(client, chosen[:]); err != nil {
		return fmt.Errorf("rfb read client security type: %w", err)
	}
	if chosen[0] != rfbSecNone {
		return errors.New("rfb client selected unsupported security type")
	}
	_, err := client.Write([]byte{0, 0, 0, 0})
	return err
}

func vncAuthDES(password string, challenge []byte) ([]byte, error) {
	if len(challenge) != 16 {
		return nil, errors.New("rfb invalid challenge length")
	}
	var key [8]byte
	copy(key[:], password)
	for i, b := range key {
		key[i] = reverseByteBits(b)
	}
	block, err := des.NewCipher(key[:])
	if err != nil {
		return nil, err
	}
	out := make([]byte, 16)
	block.Encrypt(out[:8], challenge[:8])
	block.Encrypt(out[8:], challenge[8:])
	return out, nil
}

func reverseByteBits(b byte) byte {
	var out byte
	for i := 0; i < 8; i++ {
		out <<= 1
		out |= b & 1
		b >>= 1
	}
	return out
}

// tryPipeSSHVNCStream runs VncAuth against guestConn BEFORE upgrading the
// HTTP client to WebSocket. If RFB authentication fails or hits EOF before
// client upgrade, it closes guestConn, leaves w untouched, and returns false
// so callers can refresh stale VNC passwords or fall back cleanly.
func tryPipeSSHVNCStream(w http.ResponseWriter, r *http.Request, guestConn net.Conn, password string, onViewer func(int)) bool {
	defer func() { _ = guestConn.Close() }()

	if err := validateWSUpgrade(r); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_argument", err.Error(), nil)
		return true
	}

	_ = guestConn.SetDeadline(time.Now().Add(10 * time.Second))
	if err := rfbAuthenticate(guestConn, password); err != nil {
		return false
	}
	_ = guestConn.SetDeadline(time.Time{})

	wsConn, brw, err := acceptWSBinary(w, r)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid_argument", err.Error(), nil)
		return true
	}
	defer func() { _ = wsConn.Close() }()
	if onViewer != nil {
		onViewer(1)
		defer onViewer(-1)
	}

	stream := newWSBinaryStream(wsConn, brw.Reader)
	_ = wsConn.SetDeadline(time.Now().Add(10 * time.Second))
	if err := rfbOfferNone(stream); err != nil {
		return true
	}
	_ = wsConn.SetDeadline(time.Time{})

	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		_, _ = io.Copy(guestConn, stream)
		_ = guestConn.Close()
	}()
	go func() {
		defer wg.Done()
		buf := make([]byte, 32<<10)
		for {
			n, rerr := guestConn.Read(buf)
			if n > 0 {
				if _, werr := stream.Write(buf[:n]); werr != nil {
					break
				}
			}
			if rerr != nil {
				break
			}
		}
		_ = stream.Close()
	}()
	wg.Wait()
	return true
}

// ---------- Generic Upstream WebSocket Proxy (Gateway RFB / Cloud PTY / Local WS) ----------

// performWSClientHandshake runs an RFC 6455 client upgrade over an already-dialed
// connection, sending reqURI verbatim without url.Parse fragment unescaping.
func performWSClientHandshake(conn net.Conn, hostHeader, reqURI string, extraHeaders http.Header, subprotocol string) (net.Conn, *bufio.Reader, error) {
	var keyBytes [16]byte
	_, _ = rand.Read(keyBytes[:])
	wsKey := base64.StdEncoding.EncodeToString(keyBytes[:])

	if reqURI == "" {
		reqURI = "/"
	}
	if hostHeader == "" {
		hostHeader = "localhost"
	}

	var reqBuf strings.Builder
	fmt.Fprintf(&reqBuf, "GET %s HTTP/1.1\r\n", reqURI)
	fmt.Fprintf(&reqBuf, "Host: %s\r\n", hostHeader)
	reqBuf.WriteString("Upgrade: websocket\r\n")
	reqBuf.WriteString("Connection: Upgrade\r\n")
	reqBuf.WriteString("Sec-WebSocket-Version: 13\r\n")
	fmt.Fprintf(&reqBuf, "Sec-WebSocket-Key: %s\r\n", wsKey)
	if subprotocol != "" {
		fmt.Fprintf(&reqBuf, "Sec-WebSocket-Protocol: %s\r\n", subprotocol)
	}
	for k, vals := range extraHeaders {
		for _, v := range vals {
			fmt.Fprintf(&reqBuf, "%s: %s\r\n", k, v)
		}
	}
	reqBuf.WriteString("\r\n")

	_ = conn.SetDeadline(time.Now().Add(15 * time.Second))
	if _, err := io.WriteString(conn, reqBuf.String()); err != nil {
		_ = conn.Close()
		return nil, nil, err
	}
	br := bufio.NewReader(conn)
	statusLine, err := br.ReadString('\n')
	if err != nil {
		_ = conn.Close()
		return nil, nil, err
	}
	if !strings.Contains(statusLine, " 101 ") {
		_ = conn.Close()
		return nil, nil, fmt.Errorf("upstream websocket upgrade failed: %s", strings.TrimSpace(statusLine))
	}
	for {
		line, err := br.ReadString('\n')
		if err != nil {
			_ = conn.Close()
			return nil, nil, err
		}
		if strings.TrimRight(line, "\r\n") == "" {
			break
		}
	}
	_ = conn.SetDeadline(time.Time{})
	return conn, br, nil
}

// dialUnixWS dials a Unix domain socket and performs an RFC 6455 client
// upgrade sending reqURI verbatim (no url.Parse fragment unescaping).
func dialUnixWS(ctx context.Context, sockPath, reqURI, subprotocol string) (net.Conn, *bufio.Reader, error) {
	dialer := &net.Dialer{Timeout: 10 * time.Second}
	conn, err := dialer.DialContext(ctx, "unix", sockPath)
	if err != nil {
		return nil, nil, err
	}
	return performWSClientHandshake(conn, "localhost", reqURI, nil, subprotocol)
}

// dialUpstreamWS connects to an http/https/ws/wss/unix WebSocket URL and
// performs the RFC 6455 client upgrade handshake.
func dialUpstreamWS(ctx context.Context, rawURL string, extraHeaders http.Header, subprotocol string) (net.Conn, *bufio.Reader, error) {
	u, err := url.Parse(rawURL)
	if err != nil {
		return nil, nil, err
	}
	var conn net.Conn
	dialer := &net.Dialer{Timeout: 10 * time.Second}
	switch u.Scheme {
	case "unix":
		conn, err = dialer.DialContext(ctx, "unix", u.Path)
	case "https", "wss":
		host := u.Host
		if !strings.Contains(host, ":") {
			host += ":443"
		}
		rawConn, derr := dialer.DialContext(ctx, "tcp", host)
		if derr != nil {
			return nil, nil, derr
		}
		tlsConn := tls.Client(rawConn, &tls.Config{
			ServerName: u.Hostname(),
			MinVersion: tls.VersionTLS12,
		})
		if herr := tlsConn.HandshakeContext(ctx); herr != nil {
			_ = rawConn.Close()
			return nil, nil, herr
		}
		conn = tlsConn
	default:
		host := u.Host
		if !strings.Contains(host, ":") {
			host += ":80"
		}
		conn, err = dialer.DialContext(ctx, "tcp", host)
	}
	if err != nil {
		return nil, nil, err
	}

	reqPath := u.RequestURI()
	if u.Scheme == "unix" {
		reqPath = u.Fragment
		if reqPath == "" {
			reqPath = "/"
		}
	}
	return performWSClientHandshake(conn, u.Host, reqPath, extraHeaders, subprotocol)
}

// tryProxyWebSocket dials upstream via dialFn BEFORE calling acceptWSBinary(w, r).
// If dialFn fails (dial error or non-101 upgrade), it returns false without
// writing to w so callers can transparently fall back to another transport.
func tryProxyWebSocket(w http.ResponseWriter, r *http.Request, dialFn func(context.Context) (net.Conn, *bufio.Reader, error), onViewer func(int)) bool {
	if err := validateWSUpgrade(r); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_argument", err.Error(), nil)
		return true
	}

	upConn, upBR, err := dialFn(r.Context())
	if err != nil {
		return false
	}
	defer func() { _ = upConn.Close() }()

	clientConn, clientBRW, err := acceptWSBinary(w, r)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid_argument", err.Error(), nil)
		return true
	}
	defer func() { _ = clientConn.Close() }()
	if onViewer != nil {
		onViewer(1)
		defer onViewer(-1)
	}

	var clientWriteMu, upWriteMu sync.Mutex
	var wg sync.WaitGroup
	wg.Add(2)

	// Client -> Upstream (masked)
	go func() {
		defer wg.Done()
		for {
			op, payload, _, rerr := wsframe.ReadMessage(clientBRW.Reader, 8<<20, func(f wsframe.Frame) error {
				switch f.Op {
				case wsframe.OpPing:
					clientWriteMu.Lock()
					_, werr := clientConn.Write(wsframe.Encode(wsframe.OpPong, f.Payload, false))
					clientWriteMu.Unlock()
					return werr
				case wsframe.OpClose:
					upWriteMu.Lock()
					_, _ = upConn.Write(wsframe.Encode(wsframe.OpClose, f.Payload, true))
					upWriteMu.Unlock()
					return io.EOF
				}
				return nil
			})
			if rerr != nil {
				break
			}
			upWriteMu.Lock()
			_, werr := upConn.Write(wsframe.Encode(op, payload, true))
			upWriteMu.Unlock()
			if werr != nil {
				break
			}
		}
		_ = upConn.Close()
	}()

	// Upstream -> Client (unmasked)
	go func() {
		defer wg.Done()
		for {
			op, payload, _, rerr := wsframe.ReadMessage(upBR, 8<<20, func(f wsframe.Frame) error {
				switch f.Op {
				case wsframe.OpPing:
					upWriteMu.Lock()
					_, werr := upConn.Write(wsframe.Encode(wsframe.OpPong, f.Payload, true))
					upWriteMu.Unlock()
					return werr
				case wsframe.OpClose:
					clientWriteMu.Lock()
					_, _ = clientConn.Write(wsframe.Encode(wsframe.OpClose, f.Payload, false))
					clientWriteMu.Unlock()
					return io.EOF
				}
				return nil
			})
			if rerr != nil {
				break
			}
			clientWriteMu.Lock()
			_, werr := clientConn.Write(wsframe.Encode(op, payload, false))
			clientWriteMu.Unlock()
			if werr != nil {
				break
			}
		}
		_ = clientConn.Close()
	}()

	wg.Wait()
	return true
}

// proxyWebSocket upgrades the client request and bridges frames bidirectionally
// with an upstream WebSocket server (masking client->upstream, unmasked server->client).
func proxyWebSocket(w http.ResponseWriter, r *http.Request, upstreamURL string, extraHeaders http.Header, subprotocol string, onViewer func(int)) {
	ok := tryProxyWebSocket(w, r, func(ctx context.Context) (net.Conn, *bufio.Reader, error) {
		return dialUpstreamWS(ctx, upstreamURL, extraHeaders, subprotocol)
	}, onViewer)
	if !ok {
		writeError(w, http.StatusBadGateway, "upstream_unreachable", "Could not connect to upstream WebSocket.", nil)
	}
}

// ---------- Interactive Synthetic Demo RFB 3.8 Server ----------

type rfbPixelFormat struct {
	bpp        uint8
	depth      uint8
	bigEndian  uint8
	trueColor  uint8
	redMax     uint16
	greenMax   uint16
	blueMax    uint16
	redShift   uint8
	greenShift uint8
	blueShift  uint8
}

func defaultRFBPixelFormat() rfbPixelFormat {
	// Standard 32-bit little-endian BGRX (blue at byte 0, green at 1, red at 2).
	return rfbPixelFormat{
		bpp: 32, depth: 24, bigEndian: 0, trueColor: 1,
		redMax: 255, greenMax: 255, blueMax: 255,
		redShift: 16, greenShift: 8, blueShift: 0,
	}
}

// serveDemoRFB serves a complete RFB 3.8 session over WebSocket rendering an
// interactive synthetic Chromium browser window for --mode demo.
func serveDemoRFB(w http.ResponseWriter, r *http.Request, machineSlug string, onViewer func(int)) {
	wsConn, brw, err := acceptWSBinary(w, r)
	if err != nil {
		return
	}
	defer func() { _ = wsConn.Close() }()
	if onViewer != nil {
		onViewer(1)
		defer onViewer(-1)
	}

	stream := newWSBinaryStream(wsConn, brw.Reader)
	_ = wsConn.SetDeadline(time.Now().Add(10 * time.Second))
	if err := rfbOfferNone(stream); err != nil {
		return
	}
	// Read ClientInit (1 byte shared-flag).
	var clientInit [1]byte
	if _, err := io.ReadFull(stream, clientInit[:]); err != nil {
		return
	}
	_ = wsConn.SetDeadline(time.Time{})

	pf := defaultRFBPixelFormat()
	width, height := uint16(demoRFBWidth), uint16(demoRFBHeight)
	desktopName := fmt.Sprintf("Repose Browser (%s)", machineSlug)

	// Send ServerInit.
	var initBuf []byte
	initBuf = binary.BigEndian.AppendUint16(initBuf, width)
	initBuf = binary.BigEndian.AppendUint16(initBuf, height)
	initBuf = append(initBuf, pf.bpp, pf.depth, pf.bigEndian, pf.trueColor)
	initBuf = binary.BigEndian.AppendUint16(initBuf, pf.redMax)
	initBuf = binary.BigEndian.AppendUint16(initBuf, pf.greenMax)
	initBuf = binary.BigEndian.AppendUint16(initBuf, pf.blueMax)
	initBuf = append(initBuf, pf.redShift, pf.greenShift, pf.blueShift, 0, 0, 0)
	initBuf = binary.BigEndian.AppendUint32(initBuf, uint32(len(desktopName)))
	initBuf = append(initBuf, desktopName...)
	if _, err := stream.Write(initBuf); err != nil {
		return
	}

	state := &demoRFBState{
		machine: machineSlug,
		width:   int(width),
		height:  int(height),
		urlBar:  "http://localhost:5173/dashboard",
		cursorX: 640,
		cursorY: 400,
		pf:      pf,
		dirty:   true,
	}

	flushPending := func() error {
		if !state.pendingUpdate || !state.dirty {
			return nil
		}
		state.pendingUpdate = false
		state.dirty = false
		state.frameCount++
		frame := state.renderRawRect(state.pendingX, state.pendingY, state.pendingW, state.pendingH)
		_, err := stream.Write(frame)
		return err
	}

	// Process RFB client messages until disconnect.
	for {
		var msgType [1]byte
		if _, err := io.ReadFull(stream, msgType[:]); err != nil {
			return
		}
		switch msgType[0] {
		case 0: // SetPixelFormat (19 bytes)
			var body [19]byte
			if _, err := io.ReadFull(stream, body[:]); err != nil {
				return
			}
			state.pf = rfbPixelFormat{
				bpp:        body[3],
				depth:      body[4],
				bigEndian:  body[5],
				trueColor:  body[6],
				redMax:     binary.BigEndian.Uint16(body[7:9]),
				greenMax:   binary.BigEndian.Uint16(body[9:11]),
				blueMax:    binary.BigEndian.Uint16(body[11:13]),
				redShift:   body[13],
				greenShift: body[14],
				blueShift:  body[15],
			}
			state.dirty = true
			if err := flushPending(); err != nil {
				return
			}

		case 2: // SetEncodings
			var hdr [3]byte
			if _, err := io.ReadFull(stream, hdr[:]); err != nil {
				return
			}
			numEnc := int(binary.BigEndian.Uint16(hdr[1:3]))
			if numEnc > 0 {
				skip := make([]byte, numEnc*4)
				if _, err := io.ReadFull(stream, skip); err != nil {
					return
				}
			}

		case 3: // FramebufferUpdateRequest (9 bytes)
			var req [9]byte
			if _, err := io.ReadFull(stream, req[:]); err != nil {
				return
			}
			incremental := req[0] != 0
			rx := int(binary.BigEndian.Uint16(req[1:3]))
			ry := int(binary.BigEndian.Uint16(req[3:5]))
			rw := int(binary.BigEndian.Uint16(req[5:7]))
			rh := int(binary.BigEndian.Uint16(req[7:9]))
			if rx >= state.width || ry >= state.height || rw == 0 || rh == 0 {
				continue
			}
			if rx+rw > state.width {
				rw = state.width - rx
			}
			if ry+rh > state.height {
				rh = state.height - ry
			}
			if incremental && !state.dirty {
				state.pendingUpdate = true
				state.pendingX = rx
				state.pendingY = ry
				state.pendingW = rw
				state.pendingH = rh
				continue
			}
			state.pendingUpdate = false
			state.dirty = false
			state.frameCount++
			frame := state.renderRawRect(rx, ry, rw, rh)
			if _, err := stream.Write(frame); err != nil {
				return
			}

		case 4: // KeyEvent (7 bytes)
			var body [7]byte
			if _, err := io.ReadFull(stream, body[:]); err != nil {
				return
			}
			down := body[0] != 0
			keysym := binary.BigEndian.Uint32(body[3:7])
			if down {
				if keysym == 0xff08 && len(state.typed) > 0 { // BackSpace
					state.typed = state.typed[:len(state.typed)-1]
					state.dirty = true
				} else if keysym >= 0x20 && keysym <= 0x7e {
					if len(state.typed) < 48 {
						state.typed += string(rune(keysym))
					}
					state.dirty = true
				}
			}
			if err := flushPending(); err != nil {
				return
			}

		case 5: // PointerEvent (5 bytes)
			var body [5]byte
			if _, err := io.ReadFull(stream, body[:]); err != nil {
				return
			}
			buttons := body[0]
			x := int(binary.BigEndian.Uint16(body[1:3]))
			y := int(binary.BigEndian.Uint16(body[3:5]))
			if x != state.cursorX || y != state.cursorY {
				state.cursorX = x
				state.cursorY = y
				state.dirty = true
			}
			if buttons&1 != 0 && !state.mouseDown {
				state.clicks++
				state.lastClickX, state.lastClickY = x, y
				state.dirty = true
			}
			state.mouseDown = buttons&1 != 0
			if err := flushPending(); err != nil {
				return
			}

		case 6: // ClientCutText
			var hdr [7]byte
			if _, err := io.ReadFull(stream, hdr[:]); err != nil {
				return
			}
			n := int(binary.BigEndian.Uint32(hdr[3:7]))
			if n > 0 && n <= 1<<20 {
				skip := make([]byte, n)
				if _, err := io.ReadFull(stream, skip); err != nil {
					return
				}
			}

		case 251: // SetDesktopSize (7 bytes header + numScreens * 16)
			var hdr [7]byte
			if _, err := io.ReadFull(stream, hdr[:]); err != nil {
				return
			}
			numScreens := int(hdr[5])
			if numScreens > 0 && numScreens <= 16 {
				skip := make([]byte, numScreens*16)
				if _, err := io.ReadFull(stream, skip); err != nil {
					return
				}
			}

		default:
			return
		}
	}
}

type demoRFBState struct {
	machine       string
	width         int
	height        int
	urlBar        string
	typed         string
	cursorX       int
	cursorY       int
	mouseDown     bool
	clicks        int
	lastClickX    int
	lastClickY    int
	frameCount    int
	pf            rfbPixelFormat
	dirty         bool
	pendingUpdate bool
	pendingX      int
	pendingY      int
	pendingW      int
	pendingH      int
}

func (s *demoRFBState) packPixel(r, g, b uint8) [4]byte {
	var px uint32
	if s.pf.bpp == 32 && s.pf.trueColor == 1 {
		px = (uint32(r) << s.pf.redShift) | (uint32(g) << s.pf.greenShift) | (uint32(b) << s.pf.blueShift)
	} else {
		px = (uint32(r) << 16) | (uint32(g) << 8) | uint32(b)
	}
	var out [4]byte
	if s.pf.bigEndian != 0 {
		binary.BigEndian.PutUint32(out[:], px)
	} else {
		binary.LittleEndian.PutUint32(out[:], px)
	}
	return out
}

func (s *demoRFBState) renderRawRect(rx, ry, rw, rh int) []byte {
	// Render full synthetic canvas then slice requested rect.
	canvas := make([]byte, s.width*s.height*4)
	fillRect := func(x0, y0, w, h int, r, g, b uint8) {
		px := s.packPixel(r, g, b)
		x1, y1 := x0+w, y0+h
		if x0 < 0 {
			x0 = 0
		}
		if y0 < 0 {
			y0 = 0
		}
		if x1 > s.width {
			x1 = s.width
		}
		if y1 > s.height {
			y1 = s.height
		}
		for y := y0; y < y1; y++ {
			rowOff := y * s.width * 4
			for x := x0; x < x1; x++ {
				off := rowOff + x*4
				canvas[off] = px[0]
				canvas[off+1] = px[1]
				canvas[off+2] = px[2]
				canvas[off+3] = px[3]
			}
		}
	}

	// Background (deep slate #0f172a)
	fillRect(0, 0, s.width, s.height, 15, 23, 42)
	// Browser top tab bar (#1e293b)
	fillRect(0, 0, s.width, 40, 30, 41, 59)
	// Active tab (#334155)
	fillRect(88, 6, 320, 34, 51, 65, 85)
	// Traffic lights
	fillRect(16, 14, 12, 12, 239, 68, 68)
	fillRect(36, 14, 12, 12, 245, 158, 11)
	fillRect(56, 14, 12, 12, 34, 197, 94)
	// Address bar strip (#1e293b + omnibox #0f172a)
	fillRect(0, 40, s.width, 44, 30, 41, 59)
	fillRect(120, 48, s.width-240, 28, 15, 23, 42)
	// Divider line
	fillRect(0, 84, s.width, 1, 51, 65, 85)

	// Content viewport header card
	fillRect(48, 116, s.width-96, 110, 30, 41, 59)
	fillRect(48, 116, 6, 110, 56, 189, 248) // accent stripe

	// Three status metric cards
	cardW := (s.width - 96 - 48) / 3
	for i := 0; i < 3; i++ {
		cx := 48 + i*(cardW+24)
		fillRect(cx, 256, cardW, 140, 30, 41, 59)
		switch i {
		case 0:
			fillRect(cx, 256, cardW, 4, 34, 197, 94) // green
		case 1:
			fillRect(cx, 256, cardW, 4, 56, 189, 248) // cyan
		case 2:
			fillRect(cx, 256, cardW, 4, 168, 85, 247) // purple
		}
	}

	// Interactive preview panel
	fillRect(48, 428, s.width-96, 320, 23, 33, 52)
	fillRect(48, 428, s.width-96, 36, 36, 49, 74)

	// Render crisp bitmap labels
	drawText := func(x, y, scale int, text string, r, g, b uint8) {
		cx := x
		for _, ch := range strings.ToUpper(text) {
			glyph, ok := rfbFont5x7[ch]
			if !ok {
				cx += 6 * scale
				continue
			}
			for row := 0; row < 7; row++ {
				bits := glyph[row]
				for col := 0; col < 5; col++ {
					if (bits>>(4-col))&1 != 0 {
						fillRect(cx+col*scale, y+row*scale, scale, scale, r, g, b)
					}
				}
			}
			cx += 6 * scale
		}
	}

	drawText(104, 16, 2, "REPOSE "+s.machine, 226, 232, 240)
	drawText(134, 56, 2, s.urlBar, 148, 163, 184)
	drawText(76, 138, 3, "LIVE GUEST CHROMIUM", 248, 250, 252)
	drawText(76, 178, 2, fmt.Sprintf("MACHINE %s  FRAME %d  CLICKS %d", s.machine, s.frameCount, s.clicks), 148, 163, 184)

	drawText(72, 282, 2, "VITE DEV 5173", 134, 239, 172)
	drawText(72, 318, 3, "ACTIVE", 248, 250, 252)

	drawText(72+cardW+24, 282, 2, "RFB 3.8 STREAM", 125, 211, 252)
	drawText(72+cardW+24, 318, 3, "1280X800", 248, 250, 252)

	drawText(72+2*(cardW+24), 282, 2, "CDP BRIDGE", 216, 180, 254)
	drawText(72+2*(cardW+24), 318, 3, "READY", 248, 250, 252)

	drawText(72, 440, 2, "INTERACTIVE VIEWPORT", 203, 213, 225)
	if s.typed != "" {
		drawText(72, 496, 2, "INPUT: "+s.typed, 56, 189, 248)
	} else {
		drawText(72, 496, 2, "CLICK OR TYPE TO INTERACT", 148, 163, 184)
	}
	if s.clicks > 0 {
		fillRect(s.lastClickX-8, s.lastClickY-8, 16, 16, 56, 189, 248)
		drawText(72, 536, 2, fmt.Sprintf("LAST CLICK %d,%d", s.lastClickX, s.lastClickY), 134, 239, 172)
	}

	// Cursor crosshair
	fillRect(s.cursorX-6, s.cursorY-1, 13, 3, 248, 250, 252)
	fillRect(s.cursorX-1, s.cursorY-6, 3, 13, 248, 250, 252)

	// Build FramebufferUpdate header (4 bytes) + 1 Raw rect header (12 bytes) + pixels.
	bppBytes := 4
	out := make([]byte, 0, 16+rw*rh*bppBytes)
	out = append(out, 0, 0) // message-type=0, padding=0
	out = binary.BigEndian.AppendUint16(out, 1)
	out = binary.BigEndian.AppendUint16(out, uint16(rx))
	out = binary.BigEndian.AppendUint16(out, uint16(ry))
	out = binary.BigEndian.AppendUint16(out, uint16(rw))
	out = binary.BigEndian.AppendUint16(out, uint16(rh))
	out = binary.BigEndian.AppendUint32(out, 0) // Raw encoding

	for y := ry; y < ry+rh; y++ {
		start := (y*s.width + rx) * 4
		out = append(out, canvas[start:start+rw*4]...)
	}
	return out
}

// Minimal 5x7 uppercase bitmap font for synthetic demo RFB labels.
var rfbFont5x7 = map[rune][7]uint8{
	'A': {0x0e, 0x11, 0x11, 0x1f, 0x11, 0x11, 0x11},
	'B': {0x1e, 0x11, 0x11, 0x1e, 0x11, 0x11, 0x1e},
	'C': {0x0e, 0x11, 0x10, 0x10, 0x10, 0x11, 0x0e},
	'D': {0x1e, 0x11, 0x11, 0x11, 0x11, 0x11, 0x1e},
	'E': {0x1f, 0x10, 0x10, 0x1e, 0x10, 0x10, 0x1f},
	'F': {0x1f, 0x10, 0x10, 0x1e, 0x10, 0x10, 0x10},
	'G': {0x0e, 0x11, 0x10, 0x17, 0x11, 0x11, 0x0f},
	'H': {0x11, 0x11, 0x11, 0x1f, 0x11, 0x11, 0x11},
	'I': {0x0e, 0x04, 0x04, 0x04, 0x04, 0x04, 0x0e},
	'J': {0x07, 0x02, 0x02, 0x02, 0x12, 0x12, 0x0c},
	'K': {0x11, 0x12, 0x14, 0x18, 0x14, 0x12, 0x11},
	'L': {0x10, 0x10, 0x10, 0x10, 0x10, 0x10, 0x1f},
	'M': {0x11, 0x1b, 0x15, 0x15, 0x11, 0x11, 0x11},
	'N': {0x11, 0x19, 0x15, 0x13, 0x11, 0x11, 0x11},
	'O': {0x0e, 0x11, 0x11, 0x11, 0x11, 0x11, 0x0e},
	'P': {0x1e, 0x11, 0x11, 0x1e, 0x10, 0x10, 0x10},
	'Q': {0x0e, 0x11, 0x11, 0x11, 0x15, 0x12, 0x0d},
	'R': {0x1e, 0x11, 0x11, 0x1e, 0x14, 0x12, 0x11},
	'S': {0x0f, 0x10, 0x10, 0x0e, 0x01, 0x01, 0x1e},
	'T': {0x1f, 0x04, 0x04, 0x04, 0x04, 0x04, 0x04},
	'U': {0x11, 0x11, 0x11, 0x11, 0x11, 0x11, 0x0e},
	'V': {0x11, 0x11, 0x11, 0x11, 0x11, 0x0a, 0x04},
	'W': {0x11, 0x11, 0x11, 0x15, 0x15, 0x1b, 0x11},
	'X': {0x11, 0x11, 0x0a, 0x04, 0x0a, 0x11, 0x11},
	'Y': {0x11, 0x11, 0x0a, 0x04, 0x04, 0x04, 0x04},
	'Z': {0x1f, 0x01, 0x02, 0x04, 0x08, 0x10, 0x1f},
	'0': {0x0e, 0x11, 0x13, 0x15, 0x19, 0x11, 0x0e},
	'1': {0x04, 0x0c, 0x04, 0x04, 0x04, 0x04, 0x0e},
	'2': {0x0e, 0x11, 0x01, 0x06, 0x08, 0x10, 0x1f},
	'3': {0x1e, 0x01, 0x01, 0x0e, 0x01, 0x01, 0x1e},
	'4': {0x02, 0x06, 0x0a, 0x12, 0x1f, 0x02, 0x02},
	'5': {0x1f, 0x10, 0x1e, 0x01, 0x01, 0x11, 0x0e},
	'6': {0x0e, 0x10, 0x10, 0x1e, 0x11, 0x11, 0x0e},
	'7': {0x1f, 0x01, 0x02, 0x04, 0x08, 0x08, 0x08},
	'8': {0x0e, 0x11, 0x11, 0x0e, 0x11, 0x11, 0x0e},
	'9': {0x0e, 0x11, 0x11, 0x0f, 0x01, 0x01, 0x0e},
	':': {0x00, 0x04, 0x04, 0x00, 0x04, 0x04, 0x00},
	'/': {0x01, 0x02, 0x02, 0x04, 0x08, 0x08, 0x10},
	'.': {0x00, 0x00, 0x00, 0x00, 0x00, 0x0c, 0x0c},
	'-': {0x00, 0x00, 0x00, 0x1f, 0x00, 0x00, 0x00},
	',': {0x00, 0x00, 0x00, 0x00, 0x04, 0x04, 0x08},
	' ': {0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00},
}
