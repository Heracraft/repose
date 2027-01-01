package hostports

import (
	"bufio"
	"context"
	"io"
	"net"
	"strings"
	"testing"

	guestdv1 "github.com/heracraft/repose/internal/gen/guestd/v1"
)

func TestHandlerForwardsAndReconciles(t *testing.T) {
	// Pick a free ephemeral guest port by binding and closing.
	probe, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	guestPort := uint32(probe.Addr().(*net.TCPAddr).Port)
	_ = probe.Close()

	h := New(nil, func(ctx context.Context) (net.Conn, error) {
		c, s := net.Pipe()
		go func() {
			defer func() { _ = s.Close() }()
			r := bufio.NewReader(s)
			line, err := r.ReadString('\n')
			if err != nil {
				return
			}
			if strings.TrimSpace(line) != "CONNECT 11434" {
				_, _ = io.WriteString(s, "ERR bad\n")
				return
			}
			_, _ = io.WriteString(s, "OK\n")
			msg, err := r.ReadString('\n')
			if err != nil {
				return
			}
			_, _ = io.WriteString(s, "echo:"+msg)
		}()
		return c, nil
	})
	defer h.Close()

	if err := h.Set([]*guestdv1.HostPort{{GuestPort: guestPort, HostPort: 11434}}); err != nil {
		t.Fatalf("Set: %v", err)
	}

	conn, err := net.Dial("tcp4", probe.Addr().String())
	if err != nil {
		t.Fatalf("dial guest port: %v", err)
	}
	_, _ = io.WriteString(conn, "ping\n")
	got, err := bufio.NewReader(conn).ReadString('\n')
	_ = conn.Close()
	if err != nil || got != "echo:ping\n" {
		t.Fatalf("got %q (%v)", got, err)
	}

	// Clearing removes the listener cleanly.
	if err := h.Set(nil); err != nil {
		t.Fatalf("Set(nil): %v", err)
	}
	if c2, err := net.Dial("tcp4", probe.Addr().String()); err == nil {
		_ = c2.Close()
		t.Fatalf("expected port %d to be closed after Set(nil)", guestPort)
	}
}
