package desktopd

import (
	"bufio"
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"
)

func TestIPCUpgradeAuthAndMultiplex(t *testing.T) {
	srv, err := NewServer(Config{
		Mode:       "demo",
		ListenAddr: "127.0.0.1:0",
		SocketPath: "",
	})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	info, err := srv.Start()
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer func() { _ = srv.Shutdown(context.Background()) }()

	// Unauthenticated upgrade is rejected with 401.
	resp, err := http.Get("http://" + info.Addr + "/desktop/v1/ipc")
	if err != nil {
		t.Fatalf("unauth GET: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("unauth status = %d, want 401", resp.StatusCode)
	}

	// Authenticated upgrade succeeds with 101 Switching Protocols.
	conn, err := net.DialTimeout("tcp", info.Addr, 2*time.Second)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer func() { _ = conn.Close() }()

	reqText := fmt.Sprintf("GET /desktop/v1/ipc HTTP/1.1\r\nHost: %s\r\nAuthorization: Bearer %s\r\nConnection: Upgrade\r\nUpgrade: repose-ipc\r\n\r\n", info.Addr, info.Token)
	if _, err := conn.Write([]byte(reqText)); err != nil {
		t.Fatalf("write upgrade: %v", err)
	}
	br := bufio.NewReader(conn)
	statusLine, err := br.ReadString('\n')
	if err != nil {
		t.Fatalf("read status line: %v", err)
	}
	if !strings.Contains(statusLine, "101") {
		t.Fatalf("status line = %q, want 101", statusLine)
	}
	// Drain upgrade response headers.
	for {
		line, err := br.ReadString('\n')
		if err != nil {
			t.Fatalf("read header: %v", err)
		}
		if line == "\r\n" || line == "\n" {
			break
		}
	}

	// Send health + fleet + forbidden path frames.
	frames := []ipcRequestFrame{
		{ID: 1, Method: "GET", Path: "/desktop/v1/health"},
		{ID: 2, Method: "GET", Path: "/desktop/v1/fleet"},
		{ID: 3, Method: "GET", Path: "/etc/passwd"},
	}
	for _, f := range frames {
		b, _ := json.Marshal(f)
		if _, err := conn.Write(append(b, '\n')); err != nil {
			t.Fatalf("write frame %d: %v", f.ID, err)
		}
	}

	got := map[uint64]ipcResponseFrame{}
	for range frames {
		line, err := br.ReadBytes('\n')
		if err != nil {
			t.Fatalf("read resp frame: %v", err)
		}
		var rf ipcResponseFrame
		if err := json.Unmarshal(line, &rf); err != nil {
			t.Fatalf("unmarshal resp frame: %v", err)
		}
		got[rf.ID] = rf
	}

	if got[1].Status != http.StatusOK || !strings.Contains(got[1].Body, `"mode":"demo"`) {
		t.Fatalf("health resp unexpected: %+v", got[1])
	}
	if got[2].Status != http.StatusOK || !strings.Contains(got[2].Body, `"kanali"`) {
		t.Fatalf("fleet resp unexpected: %+v", got[2])
	}
	if got[3].Status != http.StatusForbidden {
		t.Fatalf("forbidden path status = %d, want 403", got[3].Status)
	}
}

func TestIPCV2BinaryFraming(t *testing.T) {
	srv, err := NewServer(Config{
		Mode:       "demo",
		ListenAddr: "127.0.0.1:0",
		SocketPath: "",
	})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	info, err := srv.Start()
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer func() { _ = srv.Shutdown(context.Background()) }()

	conn, err := net.DialTimeout("tcp", info.Addr, 2*time.Second)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer func() { _ = conn.Close() }()

	reqText := fmt.Sprintf("GET /desktop/v1/ipc HTTP/1.1\r\nHost: %s\r\nAuthorization: Bearer %s\r\nConnection: Upgrade\r\nUpgrade: repose-ipc-v2\r\n\r\n", info.Addr, info.Token)
	if _, err := conn.Write([]byte(reqText)); err != nil {
		t.Fatalf("write upgrade: %v", err)
	}
	br := bufio.NewReader(conn)
	statusLine, err := br.ReadString('\n')
	if err != nil || !strings.Contains(statusLine, "101") {
		t.Fatalf("statusLine = %q, err = %v", statusLine, err)
	}
	for {
		line, err := br.ReadString('\n')
		if err != nil {
			t.Fatalf("read header: %v", err)
		}
		if line == "\r\n" || line == "\n" {
			break
		}
	}

	writeFrame := func(id uint32, methodCode uint8, reqPath string, body string) {
		var hdr [12]byte
		binary.LittleEndian.PutUint32(hdr[0:4], id)
		hdr[4] = methodCode
		hdr[5] = 0
		binary.LittleEndian.PutUint16(hdr[6:8], uint16(len(reqPath)))
		binary.LittleEndian.PutUint32(hdr[8:12], uint32(len(body)))
		if _, err := conn.Write(hdr[:]); err != nil {
			t.Fatalf("write hdr: %v", err)
		}
		if _, err := conn.Write([]byte(reqPath)); err != nil {
			t.Fatalf("write path: %v", err)
		}
		if len(body) > 0 {
			if _, err := conn.Write([]byte(body)); err != nil {
				t.Fatalf("write body: %v", err)
			}
		}
	}

	readFrame := func() (uint32, uint16, string) {
		var hdr [12]byte
		if _, err := io.ReadFull(br, hdr[:]); err != nil {
			t.Fatalf("read resp hdr: %v", err)
		}
		id := binary.LittleEndian.Uint32(hdr[0:4])
		status := binary.LittleEndian.Uint16(hdr[4:6])
		flags := binary.LittleEndian.Uint16(hdr[6:8])
		bodyLen := binary.LittleEndian.Uint32(hdr[8:12])
		if flags&ipcV2RespFlagHeaders != 0 {
			var hlen [2]byte
			if _, err := io.ReadFull(br, hlen[:]); err != nil {
				t.Fatalf("read hdr len: %v", err)
			}
			skip := make([]byte, binary.LittleEndian.Uint16(hlen[:]))
			if _, err := io.ReadFull(br, skip); err != nil {
				t.Fatalf("read hdrs: %v", err)
			}
		}
		body := make([]byte, bodyLen)
		if _, err := io.ReadFull(br, body); err != nil {
			t.Fatalf("read body: %v", err)
		}
		return id, status, string(body)
	}

	writeFrame(10, 0, "/desktop/v1/health", "")
	writeFrame(11, 0, "/desktop/v1/fleet", "")
	writeFrame(12, 0, "/etc/passwd", "")

	seen := map[uint32]struct {
		status uint16
		body   string
	}{}
	for i := 0; i < 3; i++ {
		id, status, body := readFrame()
		seen[id] = struct {
			status uint16
			body   string
		}{status: status, body: body}
	}

	if seen[10].status != 200 || !strings.Contains(seen[10].body, `"mode":"demo"`) {
		t.Fatalf("health v2 resp = %+v", seen[10])
	}
	if seen[11].status != 200 || !strings.Contains(seen[11].body, `"kanali"`) {
		t.Fatalf("fleet v2 resp = %+v", seen[11])
	}
	if seen[12].status != 403 {
		t.Fatalf("forbidden v2 resp = %+v", seen[12])
	}
}

func TestIPCV2WorkspaceStateHeadersAndConflict(t *testing.T) {
	srv, err := NewServer(Config{
		Mode:       "demo",
		ListenAddr: "127.0.0.1:0",
		SocketPath: "",
	})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	info, err := srv.Start()
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer func() { _ = srv.Shutdown(context.Background()) }()

	conn, err := net.DialTimeout("tcp", info.Addr, 2*time.Second)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer func() { _ = conn.Close() }()

	reqText := fmt.Sprintf("GET /desktop/v1/ipc HTTP/1.1\r\nHost: %s\r\nAuthorization: Bearer %s\r\nConnection: Upgrade\r\nUpgrade: repose-ipc-v2\r\n\r\n", info.Addr, info.Token)
	if _, err := conn.Write([]byte(reqText)); err != nil {
		t.Fatalf("write upgrade: %v", err)
	}
	br := bufio.NewReader(conn)
	for {
		line, err := br.ReadString('\n')
		if err != nil {
			t.Fatalf("read header: %v", err)
		}
		if line == "\r\n" || line == "\n" {
			break
		}
	}

	writeFrame := func(id uint32, methodCode uint8, reqPath string, headers map[string]string, body string) {
		var hdrBytes []byte
		var flags uint8
		if len(headers) > 0 {
			hdrBytes, _ = json.Marshal(headers)
			flags = ipcV2FlagHasHeaders
		}
		var hdr [12]byte
		binary.LittleEndian.PutUint32(hdr[0:4], id)
		hdr[4] = methodCode
		hdr[5] = flags
		binary.LittleEndian.PutUint16(hdr[6:8], uint16(len(reqPath)))
		binary.LittleEndian.PutUint32(hdr[8:12], uint32(len(body)))
		_, _ = conn.Write(hdr[:])
		_, _ = conn.Write([]byte(reqPath))
		if flags != 0 {
			var hlen [2]byte
			binary.LittleEndian.PutUint16(hlen[:], uint16(len(hdrBytes)))
			_, _ = conn.Write(hlen[:])
			_, _ = conn.Write(hdrBytes)
		}
		if len(body) > 0 {
			_, _ = conn.Write([]byte(body))
		}
	}

	readFrame := func() (uint32, uint16, map[string]string, string) {
		var hdr [12]byte
		if _, err := io.ReadFull(br, hdr[:]); err != nil {
			t.Fatalf("read resp hdr: %v", err)
		}
		id := binary.LittleEndian.Uint32(hdr[0:4])
		status := binary.LittleEndian.Uint16(hdr[4:6])
		flags := binary.LittleEndian.Uint16(hdr[6:8])
		bodyLen := binary.LittleEndian.Uint32(hdr[8:12])
		outHdrs := map[string]string{}
		if flags&ipcV2RespFlagHeaders != 0 {
			var hlen [2]byte
			if _, err := io.ReadFull(br, hlen[:]); err != nil {
				t.Fatalf("read hdr len: %v", err)
			}
			raw := make([]byte, binary.LittleEndian.Uint16(hlen[:]))
			if _, err := io.ReadFull(br, raw); err != nil {
				t.Fatalf("read hdrs: %v", err)
			}
			if err := json.Unmarshal(raw, &outHdrs); err != nil {
				t.Fatalf("unmarshal hdrs: %v", err)
			}
		}
		body := make([]byte, bodyLen)
		if bodyLen > 0 {
			if _, err := io.ReadFull(br, body); err != nil {
				t.Fatalf("read body: %v", err)
			}
		}
		return id, status, outHdrs, string(body)
	}

	// 1. GET -> 200 with etag + cache-control headers.
	writeFrame(1, 0, "/desktop/v1/workspace-state", nil, "")
	id, status, hdrs, body := readFrame()
	if id != 1 || status != 200 || hdrs["etag"] != `"ws-rev-0"` || hdrs["cache-control"] != "no-store" {
		t.Fatalf("GET v2 unexpected: id=%d status=%d hdrs=%v body=%s", id, status, hdrs, body)
	}

	// 2. GET with If-None-Match -> 304 Not Modified with etag and empty body.
	writeFrame(2, 0, "/desktop/v1/workspace-state", map[string]string{"If-None-Match": `"ws-rev-0"`}, "")
	id, status, hdrs, body = readFrame()
	if id != 2 || status != 304 || hdrs["etag"] != `"ws-rev-0"` || body != "" {
		t.Fatalf("304 v2 unexpected: id=%d status=%d hdrs=%v body=%q", id, status, hdrs, body)
	}

	// 3. PUT (methodCode 2) -> 200 with etag "ws-rev-1".
	writeFrame(3, 2, "/desktop/v1/workspace-state", map[string]string{"Content-Type": "application/json"}, `{"base_revision":0,"state":{"version":1,"rail_group_mode":"groups"}}`)
	id, status, hdrs, body = readFrame()
	if id != 3 || status != 200 || hdrs["etag"] != `"ws-rev-1"` || !strings.Contains(body, `"revision":1`) {
		t.Fatalf("PUT v2 unexpected: id=%d status=%d hdrs=%v body=%s", id, status, hdrs, body)
	}

	// 4. Stale PUT -> 409 Conflict with latest state in error.detail.
	writeFrame(4, 2, "/desktop/v1/workspace-state", map[string]string{"Content-Type": "application/json"}, `{"base_revision":0,"state":{"version":1,"rail_group_mode":"recent"}}`)
	id, status, hdrs, body = readFrame()
	if id != 4 || status != 409 || !strings.Contains(body, `"conflict"`) || !strings.Contains(body, `"revision":1`) {
		t.Fatalf("409 v2 unexpected: id=%d status=%d hdrs=%v body=%s", id, status, hdrs, body)
	}
}

func TestIPCV2CancelFrameCancelsHandlerContext(t *testing.T) {
	srv, err := NewServer(Config{
		Mode:       "demo",
		ListenAddr: "127.0.0.1:0",
		SocketPath: "",
	})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}

	started := make(chan struct{})
	canceled := make(chan struct{})
	srv.mux.HandleFunc("GET /desktop/v1/workspace/test-block", func(w http.ResponseWriter, r *http.Request) {
		close(started)
		<-r.Context().Done()
		close(canceled)
		w.WriteHeader(http.StatusRequestTimeout)
	})

	info, err := srv.Start()
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer func() { _ = srv.Shutdown(context.Background()) }()

	conn, err := net.DialTimeout("tcp", info.Addr, 2*time.Second)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer func() { _ = conn.Close() }()

	reqText := fmt.Sprintf("GET /desktop/v1/ipc HTTP/1.1\r\nHost: %s\r\nAuthorization: Bearer %s\r\nConnection: Upgrade\r\nUpgrade: repose-ipc-v2\r\n\r\n", info.Addr, info.Token)
	if _, err := conn.Write([]byte(reqText)); err != nil {
		t.Fatalf("write upgrade: %v", err)
	}
	br := bufio.NewReader(conn)
	for {
		line, err := br.ReadString('\n')
		if err != nil {
			t.Fatalf("read header: %v", err)
		}
		if line == "\r\n" || line == "\n" {
			break
		}
	}

	// Send slow blocking request with id=42 (contains "/workspace" so demo runs it async).
	slowPath := "/desktop/v1/workspace/test-block"
	var reqHdr [12]byte
	binary.LittleEndian.PutUint32(reqHdr[0:4], 42)
	reqHdr[4] = 0 // GET
	reqHdr[5] = 0
	binary.LittleEndian.PutUint16(reqHdr[6:8], uint16(len(slowPath)))
	binary.LittleEndian.PutUint32(reqHdr[8:12], 0)
	if _, err := conn.Write(append(reqHdr[:], []byte(slowPath)...)); err != nil {
		t.Fatalf("write slow req: %v", err)
	}

	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for slow handler to start")
	}

	// Send Binary IPC v2 cancel frame for id=42 (methodCode = ipcV2MethodCancel = 0xff).
	var cancelHdr [12]byte
	binary.LittleEndian.PutUint32(cancelHdr[0:4], 42)
	cancelHdr[4] = ipcV2MethodCancel
	cancelHdr[5] = 0
	binary.LittleEndian.PutUint16(cancelHdr[6:8], 0)
	binary.LittleEndian.PutUint32(cancelHdr[8:12], 0)
	if _, err := conn.Write(cancelHdr[:]); err != nil {
		t.Fatalf("write cancel frame: %v", err)
	}

	select {
	case <-canceled:
	case <-time.After(500 * time.Millisecond):
		t.Fatal("expected IPC v2 cancel frame to cancel handler context promptly")
	}

	// Verify connection remains healthy for subsequent requests (and no stale frame for id=42 arrives).
	healthPath := "/desktop/v1/health"
	var hHdr [12]byte
	binary.LittleEndian.PutUint32(hHdr[0:4], 43)
	hHdr[4] = 0
	binary.LittleEndian.PutUint16(hHdr[6:8], uint16(len(healthPath)))
	if _, err := conn.Write(append(hHdr[:], []byte(healthPath)...)); err != nil {
		t.Fatalf("write health req: %v", err)
	}

	_ = conn.SetReadDeadline(time.Now().Add(2 * time.Second))
	var respHdr [12]byte
	if _, err := io.ReadFull(br, respHdr[:]); err != nil {
		t.Fatalf("read health resp hdr: %v", err)
	}
	gotID := binary.LittleEndian.Uint32(respHdr[0:4])
	gotStatus := binary.LittleEndian.Uint16(respHdr[4:6])
	if gotID != 43 || gotStatus != 200 {
		t.Fatalf("expected health response id=43 status=200 after cancel, got id=%d status=%d", gotID, gotStatus)
	}
}
