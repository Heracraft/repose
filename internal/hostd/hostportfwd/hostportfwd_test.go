package hostportfwd

import (
	"bufio"
	"context"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestParsePorts(t *testing.T) {
	got, err := ParsePorts("11434, 8080:8081")
	if err != nil {
		t.Fatalf("ParsePorts: %v", err)
	}
	if len(got) != 2 || got[0] != (PortMapping{11434, 11434}) || got[1] != (PortMapping{8080, 8081}) {
		t.Fatalf("unexpected mappings: %+v", got)
	}
	for _, bad := range []string{"80", "2375", "2376", "5000", "5300", "5301", "5353", "5355", "5900", "6080", "6081", "9222", "9224", "9227", "9228", "9229", "8080,8080:8082", "abc"} {
		if _, err := ParsePorts(bad); err == nil {
			t.Fatalf("expected error for %q", bad)
		}
	}
}

func TestLoadPortsFile(t *testing.T) {
	dir := t.TempDir()
	missing, err := LoadPortsFile(filepath.Join(dir, "nope"))
	if err != nil || len(missing) != 0 {
		t.Fatalf("missing file: got %v, %v", missing, err)
	}
	p := filepath.Join(dir, "share-ports")
	if err := os.WriteFile(p, []byte("# local servers\n11434\n8080:9090 # remapped\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := LoadPortsFile(p)
	if err != nil {
		t.Fatalf("LoadPortsFile: %v", err)
	}
	if len(got) != 2 || got[1] != (PortMapping{8080, 9090}) {
		t.Fatalf("got %+v", got)
	}
}

func TestForwarderAllowsAndRefusesPorts(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ln.Close() }()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func(conn net.Conn) {
				defer func() { _ = conn.Close() }()
				_, _ = io.Copy(conn, conn)
			}(c)
		}
	}()
	tcpPort := uint32(ln.Addr().(*net.TCPAddr).Port)

	fwd, err := New(Config{
		Ports:     []PortMapping{{GuestPort: 11434, HostPort: tcpPort}},
		SocketGID: -1,
		DialHost: func(ctx context.Context, hostPort uint32) (net.Conn, error) {
			return net.Dial("tcp", ln.Addr().String())
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer fwd.Close()

	dir := t.TempDir()
	if err := fwd.Start("g-1", dir); err != nil {
		t.Fatal(err)
	}
	sock := filepath.Join(dir, SocketName)

	// Disallowed port refused cleanly.
	c1, err := net.Dial("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.WriteString(c1, "CONNECT 19999\n")
	resp, _ := bufio.NewReader(c1).ReadString('\n')
	_ = c1.Close()
	if !strings.HasPrefix(resp, "ERR port_not_allowed") {
		t.Fatalf("disallowed port got %q", resp)
	}

	// Allowed port echoes payload bidirectionally.
	c2, err := net.Dial("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c2.Close() }()
	_, _ = io.WriteString(c2, "CONNECT "+strings.TrimSpace(strings.Split(ln.Addr().String(), ":")[1])+"\n")
	r2 := bufio.NewReader(c2)
	okLine, err := r2.ReadString('\n')
	if err != nil || okLine != "OK\n" {
		t.Fatalf("handshake got %q (%v)", okLine, err)
	}
	_, _ = io.WriteString(c2, "hello-host\n")
	echo, err := r2.ReadString('\n')
	if err != nil || echo != "hello-host\n" {
		t.Fatalf("echo got %q (%v)", echo, err)
	}
}
