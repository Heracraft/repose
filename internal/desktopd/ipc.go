package desktopd

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
)

// ipcRequestFrame is one multiplexed request sent over the authenticated
// persistent `Upgrade: repose-ipc` connection between Electron main and
// repose-desktopd.
type ipcRequestFrame struct {
	ID      uint64            `json:"id"`
	Method  string            `json:"m"`
	Path    string            `json:"p"`
	Headers map[string]string `json:"h,omitempty"`
	Body    string            `json:"b,omitempty"`
}

// ipcResponseFrame is one multiplexed response written back over the
// persistent `Upgrade: repose-ipc` connection.
type ipcResponseFrame struct {
	ID      uint64            `json:"id"`
	Status  int               `json:"s"`
	Headers map[string]string `json:"h,omitempty"`
	Body    string            `json:"b"`
}

// ipcResponseRecorder is a lightweight in-memory http.ResponseWriter used to
// dispatch framed IPC requests directly through the server's mux without
// HTTP/1.1 wire framing overhead.
type ipcResponseRecorder struct {
	header http.Header
	status int
	buf    bytes.Buffer
}

var ipcRecorderPool = sync.Pool{
	New: func() any {
		return &ipcResponseRecorder{
			header: make(http.Header, 4),
		}
	},
}

func (r *ipcResponseRecorder) reset() {
	for k := range r.header {
		delete(r.header, k)
	}
	r.status = http.StatusOK
	r.buf.Reset()
}

func (r *ipcResponseRecorder) Header() http.Header { return r.header }

func (r *ipcResponseRecorder) WriteHeader(code int) {
	r.status = code
}

func (r *ipcResponseRecorder) Write(p []byte) (int, error) {
	return r.buf.Write(p)
}

var (
	ipcUpgradeResp   = []byte("HTTP/1.1 101 Switching Protocols\r\nConnection: Upgrade\r\nUpgrade: repose-ipc\r\n\r\n")
	ipcUpgradeRespV2 = []byte("HTTP/1.1 101 Switching Protocols\r\nConnection: Upgrade\r\nUpgrade: repose-ipc-v2\r\n\r\n")
)

const (
	ipcV2MethodCancel    uint8  = 0xff
	ipcV2FlagHasHeaders  uint8  = 1 << 0
	ipcV2RespFlagJSONCT  uint16 = 1 << 0
	ipcV2RespFlagHeaders uint16 = 1 << 1
	ipcV2MaxBodyBytes    uint32 = 16 << 20
	ipcV2MaxHeadersBytes uint16 = 32 << 10
	ipcV2JSONContentType        = "application/json; charset=utf-8"
)

var ipcV2Methods = [...]string{
	0: http.MethodGet,
	1: http.MethodPost,
	2: http.MethodPut,
	3: http.MethodPatch,
	4: http.MethodDelete,
	5: http.MethodHead,
}

// handleIPCUpgrade upgrades an already-authenticated request (verified by
// authMiddleware) into a persistent multiplexed RPC stream dispatched directly
// to s.mux:
//   - `Upgrade: repose-ipc`    -> NDJSON framing (backwards-compatible)
//   - `Upgrade: repose-ipc-v2` -> zero-double-JSON length-prefixed binary framing
//
// Both preserve 100% route, handler, and bearer-token security semantics.
func (s *Server) handleIPCUpgrade(w http.ResponseWriter, r *http.Request) {
	upg := r.Header.Get("Upgrade")
	isV2 := strings.EqualFold(upg, "repose-ipc-v2")
	if !isV2 && !strings.EqualFold(upg, "repose-ipc") {
		writeError(w, http.StatusUpgradeRequired, "upgrade_required", "Expected Upgrade: repose-ipc or repose-ipc-v2.", nil)
		return
	}
	hj, ok := w.(http.Hijacker)
	if !ok {
		writeError(w, http.StatusInternalServerError, "internal", "Connection hijacking is not supported.", nil)
		return
	}
	conn, rw, err := hj.Hijack()
	if err != nil {
		return
	}
	defer func() { _ = conn.Close() }()

	if tc, ok := conn.(*net.TCPConn); ok {
		_ = tc.SetNoDelay(true)
	}

	if isV2 {
		if _, err := conn.Write(ipcUpgradeRespV2); err != nil {
			return
		}
	} else {
		if _, err := conn.Write(ipcUpgradeResp); err != nil {
			return
		}
	}

	// Track connection close on server shutdown.
	s.registerIPCConn(conn)
	defer s.unregisterIPCConn(conn)

	if isV2 {
		s.serveIPCV2(conn, rw.Reader)
		return
	}
	s.serveIPCV1(conn, rw.Reader)
}

func (s *Server) serveIPCV1(conn net.Conn, br *bufio.Reader) {
	var writeMu sync.Mutex
	bw := bufio.NewWriterSize(conn, 16*1024)

	writeResp := func(resp ipcResponseFrame) error {
		buf := jsonBufPool.Get().(*bytes.Buffer)
		buf.Reset()
		enc := json.NewEncoder(buf)
		enc.SetEscapeHTML(false)
		if err := enc.Encode(resp); err != nil {
			if buf.Cap() <= 64<<10 {
				jsonBufPool.Put(buf)
			}
			return err
		}
		writeMu.Lock()
		_, werr := bw.Write(buf.Bytes())
		if werr == nil {
			werr = bw.Flush()
		}
		writeMu.Unlock()
		if buf.Cap() <= 64<<10 {
			jsonBufPool.Put(buf)
		}
		return werr
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	var wg sync.WaitGroup
	defer wg.Wait()

	for {
		line, err := br.ReadBytes('\n')
		if err != nil {
			if len(line) == 0 {
				return
			}
		}
		trimmed := bytes.TrimSpace(line)
		if len(trimmed) == 0 {
			if err != nil {
				return
			}
			continue
		}

		var frame ipcRequestFrame
		if jerr := json.Unmarshal(trimmed, &frame); jerr != nil {
			_ = writeResp(ipcResponseFrame{
				ID:     frame.ID,
				Status: http.StatusBadRequest,
				Body:   `{"error":{"code":"invalid_argument","message":"Invalid IPC frame."}}`,
			})
			if err != nil {
				return
			}
			continue
		}

		// Fast-path truly instant in-memory GETs inline on the reader goroutine
		// (avoids goroutine spawn latency); run any request that can touch the
		// network, control-plane API, or guest workspace concurrently so nothing
		// can ever head-of-line block the IPC channel.
		if s.isInstantLocalGet(frame.Method, frame.Path) {
			resp := s.dispatchIPCFrame(ctx, frame)
			if werr := writeResp(resp); werr != nil {
				return
			}
		} else {
			wg.Add(1)
			go func(f ipcRequestFrame) {
				defer wg.Done()
				resp := s.dispatchIPCFrame(ctx, f)
				_ = writeResp(resp)
			}(frame)
		}

		if err != nil {
			return
		}
	}
}

// serveIPCV2 serves the zero-double-JSON binary length-prefixed IPC protocol.
// Request wire format:
//   [0..3]  uint32 id (LE)
//   [4]     uint8  methodCode (0=GET, 1=POST, 2=PUT, 3=PATCH, 4=DELETE, 5=HEAD, 0xFF=CANCEL)
//   [5]     uint8  flags (bit0 = headers JSON follows path)
//   [6..7]  uint16 pathLen (LE)
//   [8..11] uint32 bodyLen (LE)
//   path[pathLen]
//   if flags&1: uint16 hdrLen (LE) + hdrJson[hdrLen]
//   body[bodyLen]
//
// Cancel frame: methodCode=0xFF, flags=0, pathLen=0, bodyLen=0, id=<target reqID>.
// Cancels the in-flight handler's context for reqID without emitting a response frame.
//
// Response wire format:
//   [0..3]  uint32 id (LE)
//   [4..5]  uint16 status (LE)
//   [6..7]  uint16 flags (bit0 = standard JSON content-type shorthand, bit1 = custom headers JSON follows)
//   [8..11] uint32 bodyLen (LE)
//   if flags&2: uint16 hdrLen (LE) + hdrJson[hdrLen]
//   body[bodyLen]
func (s *Server) serveIPCV2(conn net.Conn, br *bufio.Reader) {
	var writeMu sync.Mutex
	bw := bufio.NewWriterSize(conn, 32*1024)

	writeRawResp := func(id uint32, status int, headers http.Header, body []byte) error {
		var flags uint16
		var hdrBytes []byte

		if len(headers) == 0 {
			if len(body) > 0 {
				flags = ipcV2RespFlagJSONCT
			}
		} else if len(headers) == 1 && len(headers["Content-Type"]) == 1 && headers["Content-Type"][0] == ipcV2JSONContentType {
			flags = ipcV2RespFlagJSONCT
		} else {
			outHeaders := make(map[string]string, len(headers))
			for k, vals := range headers {
				if len(vals) > 0 {
					outHeaders[strings.ToLower(k)] = strings.Join(vals, ", ")
				}
			}
			var err error
			hdrBytes, err = json.Marshal(outHeaders)
			if err != nil {
				return err
			}
			flags = ipcV2RespFlagHeaders
		}

		var hdr [12]byte
		binary.LittleEndian.PutUint32(hdr[0:4], id)
		binary.LittleEndian.PutUint16(hdr[4:6], uint16(status))
		binary.LittleEndian.PutUint16(hdr[6:8], flags)
		binary.LittleEndian.PutUint32(hdr[8:12], uint32(len(body)))

		writeMu.Lock()
		_, werr := bw.Write(hdr[:])
		if werr == nil && len(hdrBytes) > 0 {
			var hlen [2]byte
			binary.LittleEndian.PutUint16(hlen[:], uint16(len(hdrBytes)))
			_, werr = bw.Write(hlen[:])
			if werr == nil {
				_, werr = bw.Write(hdrBytes)
			}
		}
		if werr == nil && len(body) > 0 {
			_, werr = bw.Write(body)
		}
		if werr == nil {
			werr = bw.Flush()
		}
		writeMu.Unlock()
		return werr
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	var (
		cancelMu sync.Mutex
		cancels  = make(map[uint32]context.CancelFunc)
	)

	var wg sync.WaitGroup
	defer wg.Wait()

	var hdrBuf [12]byte
	var pathScratch [512]byte

	for {
		if _, err := io.ReadFull(br, hdrBuf[:]); err != nil {
			return
		}
		id := binary.LittleEndian.Uint32(hdrBuf[0:4])
		methodCode := hdrBuf[4]
		flags := hdrBuf[5]
		pathLen := binary.LittleEndian.Uint16(hdrBuf[6:8])
		bodyLen := binary.LittleEndian.Uint32(hdrBuf[8:12])

		if bodyLen > ipcV2MaxBodyBytes {
			return
		}

		var reqPath string
		if pathLen > 0 {
			if int(pathLen) <= len(pathScratch) {
				if _, err := io.ReadFull(br, pathScratch[:pathLen]); err != nil {
					return
				}
				reqPath = string(pathScratch[:pathLen])
			} else {
				pbuf := make([]byte, pathLen)
				if _, err := io.ReadFull(br, pbuf); err != nil {
					return
				}
				reqPath = string(pbuf)
			}
		}

		var reqHeaders map[string]string
		if flags&ipcV2FlagHasHeaders != 0 {
			var hlenBuf [2]byte
			if _, err := io.ReadFull(br, hlenBuf[:]); err != nil {
				return
			}
			hlen := binary.LittleEndian.Uint16(hlenBuf[:])
			if hlen > ipcV2MaxHeadersBytes {
				return
			}
			if hlen > 0 {
				hbuf := make([]byte, hlen)
				if _, err := io.ReadFull(br, hbuf); err != nil {
					return
				}
				_ = json.Unmarshal(hbuf, &reqHeaders)
			}
		}

		var bodyBytes []byte
		if bodyLen > 0 {
			bodyBytes = make([]byte, bodyLen)
			if _, err := io.ReadFull(br, bodyBytes); err != nil {
				return
			}
		}

		if methodCode == ipcV2MethodCancel {
			cancelMu.Lock()
			reqCancel := cancels[id]
			delete(cancels, id)
			cancelMu.Unlock()
			if reqCancel != nil {
				reqCancel()
			}
			continue
		}

		method := http.MethodGet
		if int(methodCode) < len(ipcV2Methods) {
			method = ipcV2Methods[methodCode]
		}

		dispatchOne := func(reqCtx context.Context, reqID uint32, m, p string, hdrs map[string]string, body []byte) error {
			if !strings.HasPrefix(p, "/desktop/v1/") {
				return writeRawResp(reqID, http.StatusForbidden, nil, []byte(`{"error":{"code":"forbidden","message":"IPC requests must target /desktop/v1/*"}}`))
			}
			// Direct zero-mux fast path for the highest-frequency read-only endpoints
			// (skips http.Request, url.URL, http.Header, and ServeMux route matching).
			if m == http.MethodGet && len(hdrs) == 0 && len(body) == 0 {
				switch p {
				case "/desktop/v1/health":
					return s.writeIPCV2JSON(writeRawResp, reqID, http.StatusOK, s.backend.Health(reqCtx))
				case "/desktop/v1/fleet":
					fleet, err := s.backend.Fleet(reqCtx)
					if err == nil {
						return s.writeIPCV2JSON(writeRawResp, reqID, http.StatusOK, fleet)
					}
					if reqCtx.Err() != nil {
						return nil
					}
				case "/desktop/v1/tunnels":
					tunnels, err := s.backend.Tunnels(reqCtx, "")
					if err == nil {
						return s.writeIPCV2JSON(writeRawResp, reqID, http.StatusOK, tunnels)
					}
					if reqCtx.Err() != nil {
						return nil
					}
				case "/desktop/v1/asks":
					asks, err := s.backend.Asks(reqCtx, "", "")
					if err == nil {
						return s.writeIPCV2JSON(writeRawResp, reqID, http.StatusOK, asks)
					}
					if reqCtx.Err() != nil {
						return nil
					}
				}
			}
			rec := ipcRecorderPool.Get().(*ipcResponseRecorder)
			rec.reset()
			req := buildIPCRequest(reqCtx, m, p, hdrs, body)
			s.mux.ServeHTTP(rec, req)
			var werr error
			if reqCtx.Err() == nil {
				werr = writeRawResp(reqID, rec.status, rec.header, rec.buf.Bytes())
			}
			if rec.buf.Cap() <= 64<<10 {
				ipcRecorderPool.Put(rec)
			}
			return werr
		}

		if s.isInstantLocalGet(method, reqPath) {
			if err := dispatchOne(ctx, id, method, reqPath, reqHeaders, bodyBytes); err != nil {
				return
			}
		} else {
			reqCtx, reqCancel := context.WithCancel(ctx)
			cancelMu.Lock()
			cancels[id] = reqCancel
			cancelMu.Unlock()

			wg.Add(1)
			go func(rctx context.Context, rcancel context.CancelFunc, reqID uint32, m, p string, hdrs map[string]string, body []byte) {
				defer wg.Done()
				defer func() {
					cancelMu.Lock()
					delete(cancels, reqID)
					cancelMu.Unlock()
					rcancel()
				}()
				_ = dispatchOne(rctx, reqID, m, p, hdrs, body)
			}(reqCtx, reqCancel, id, method, reqPath, reqHeaders, bodyBytes)
		}
	}
}

// isInstantLocalGet reports whether a request is guaranteed to execute strictly
// in memory with zero network or subprocess I/O and can safely run inline on
// the IPC reader goroutine without head-of-line blocking concurrent frames.
func (s *Server) isInstantLocalGet(method, reqPath string) bool {
	if method != "" && method != http.MethodGet {
		return false
	}
	if s.backend.Mode() == "demo" {
		return !strings.Contains(reqPath, "/workspace")
	}
	switch reqPath {
	case "/desktop/v1/health", "/desktop/v1/tunnels":
		return true
	}
	return false
}

func (s *Server) writeIPCV2JSON(
	writeRaw func(id uint32, status int, headers http.Header, body []byte) error,
	reqID uint32,
	status int,
	v any,
) error {
	buf := jsonBufPool.Get().(*bytes.Buffer)
	buf.Reset()
	enc := json.NewEncoder(buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		if buf.Cap() <= 64<<10 {
			jsonBufPool.Put(buf)
		}
		return err
	}
	b := buf.Bytes()
	if len(b) > 0 && b[len(b)-1] == '\n' {
		b = b[:len(b)-1]
	}
	err := writeRaw(reqID, status, nil, b)
	if buf.Cap() <= 64<<10 {
		jsonBufPool.Put(buf)
	}
	return err
}

// buildIPCRequest builds an *http.Request for an in-process mux dispatch without
// full URL scheme/host parsing overhead on the common fast path.
func buildIPCRequest(ctx context.Context, method, rawPath string, headers map[string]string, body []byte) *http.Request {
	pathPart := rawPath
	rawQuery := ""
	if qIdx := strings.IndexByte(rawPath, '?'); qIdx >= 0 {
		pathPart = rawPath[:qIdx]
		rawQuery = rawPath[qIdx+1:]
	}
	u := &url.URL{
		Path:     pathPart,
		RawQuery: rawQuery,
	}
	if strings.IndexByte(pathPart, '%') >= 0 {
		if decoded, err := url.PathUnescape(pathPart); err == nil {
			u.RawPath = pathPart
			u.Path = decoded
		}
	}

	var bodyRC io.ReadCloser
	if len(body) > 0 {
		bodyRC = io.NopCloser(bytes.NewReader(body))
	} else {
		bodyRC = http.NoBody
	}

	var hdr http.Header
	if len(headers) > 0 {
		hdr = make(http.Header, len(headers))
		for k, v := range headers {
			hdr.Set(k, v)
		}
	} else {
		hdr = make(http.Header)
	}

	req := &http.Request{
		Method:        method,
		URL:           u,
		Proto:         "HTTP/1.1",
		ProtoMajor:    1,
		ProtoMinor:    1,
		Header:        hdr,
		Body:          bodyRC,
		ContentLength: int64(len(body)),
		Host:          "127.0.0.1",
		RequestURI:    rawPath,
	}
	return req.WithContext(ctx)
}

func (s *Server) dispatchIPCFrame(ctx context.Context, frame ipcRequestFrame) ipcResponseFrame {
	if !strings.HasPrefix(frame.Path, "/desktop/v1/") {
		return ipcResponseFrame{
			ID:     frame.ID,
			Status: http.StatusForbidden,
			Headers: map[string]string{
				"content-type": ipcV2JSONContentType,
			},
			Body: `{"error":{"code":"forbidden","message":"IPC requests must target /desktop/v1/*"}}`,
		}
	}

	method := frame.Method
	if method == "" {
		method = http.MethodGet
	}

	var bodyBytes []byte
	if frame.Body != "" {
		bodyBytes = []byte(frame.Body)
	}
	req := buildIPCRequest(ctx, method, frame.Path, frame.Headers, bodyBytes)

	rec := ipcRecorderPool.Get().(*ipcResponseRecorder)
	rec.reset()

	s.mux.ServeHTTP(rec, req)

	outHeaders := make(map[string]string, len(rec.header))
	for k, vals := range rec.header {
		if len(vals) > 0 {
			outHeaders[strings.ToLower(k)] = strings.Join(vals, ", ")
		}
	}
	resp := ipcResponseFrame{
		ID:      frame.ID,
		Status:  rec.status,
		Headers: outHeaders,
		Body:    rec.buf.String(),
	}
	if rec.buf.Cap() <= 64<<10 {
		ipcRecorderPool.Put(rec)
	}
	return resp
}
