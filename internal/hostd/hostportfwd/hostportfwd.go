// Package hostportfwd is hostd's half of opt-in Mac host-localhost port
// sharing over vsock port 5301 (DECISIONS I-2810).
//
// Pure networking transport: serves <guest dir>/vsock.sock_5301 when
// --mac-share-ports is configured, verifies the requested host port against
// the explicit allowlist, dials 127.0.0.1:<port> (fallback [::1]:<port>),
// and splices bytes bidirectionally. Off by default.
package hostportfwd

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/heracraft/repose/internal/obs"
)

// VsockPort is the guest-initiated vsock port for host-localhost forwarding.
const VsockPort uint32 = 5301

// SocketName is the Unix socket path inside each guest directory where
// repose-vm forwards guest connections to CID 2 port 5301.
var SocketName = fmt.Sprintf("vsock.sock_%d", VsockPort)

const (
	MaxPorts         = 16
	MaxConns         = 64
	HandshakeTimeout = 5 * time.Second
	DialTimeout      = 5 * time.Second
)

// PortMapping maps a guest loopback port to a host localhost port.
type PortMapping struct {
	GuestPort uint32
	HostPort  uint32
}

// deniedPorts blocks Repose platform ports and sensitive local daemon ports.
var deniedPorts = map[uint32]bool{
	2375: true, // Docker unencrypted TCP
	2376: true, // Docker TLS TCP
	5000: true, // guestd vsock / registry
	5300: true, // connector relay vsock
	5301: true, // host-port relay vsock
	5353: true, // mDNS
	5355: true, // LLMNR
	5900: true, // guest VNC
	6080: true, // guest noVNC
	6081: true, // browser view relay
	9222: true, // laptop Chrome DevTools
	9224: true, // guest browser CDP
	9225: true, // guest browser CDP
	9226: true, // guest browser CDP
	9227: true, // guest trigger receiver
	9228: true, // guest connector listener
	9229: true, // Node inspector
}

// ValidatePort checks a single TCP port for host-localhost forwarding.
func ValidatePort(p uint32) error {
	if p < 1024 || p > 65535 {
		return fmt.Errorf("port %d must be between 1024 and 65535", p)
	}
	if deniedPorts[p] {
		return fmt.Errorf("port %d is reserved and cannot be shared", p)
	}
	return nil
}

// ParsePorts parses a comma- or whitespace-separated list of PORT or
// GUEST:HOST entries.
func ParsePorts(spec string) ([]PortMapping, error) {
	spec = strings.TrimSpace(spec)
	if spec == "" {
		return nil, nil
	}
	tokens := strings.FieldsFunc(spec, func(r rune) bool {
		return r == ',' || r == ' ' || r == '\t' || r == '\n' || r == '\r'
	})
	var out []PortMapping
	seenGuest := make(map[uint32]bool, len(tokens))
	for _, tok := range tokens {
		tok = strings.TrimSpace(tok)
		if tok == "" {
			continue
		}
		if len(out) >= MaxPorts {
			return nil, fmt.Errorf("at most %d shared host ports are allowed", MaxPorts)
		}
		var gp, hp uint32
		if left, right, ok := strings.Cut(tok, ":"); ok {
			g, err := parsePortNum(left)
			if err != nil {
				return nil, fmt.Errorf("invalid guest port in %q: %w", tok, err)
			}
			h, err := parsePortNum(right)
			if err != nil {
				return nil, fmt.Errorf("invalid host port in %q: %w", tok, err)
			}
			gp, hp = g, h
		} else {
			p, err := parsePortNum(tok)
			if err != nil {
				return nil, fmt.Errorf("invalid port %q: %w", tok, err)
			}
			gp, hp = p, p
		}
		if err := ValidatePort(gp); err != nil {
			return nil, fmt.Errorf("guest %w", err)
		}
		if err := ValidatePort(hp); err != nil {
			return nil, fmt.Errorf("host %w", err)
		}
		if seenGuest[gp] {
			return nil, fmt.Errorf("duplicate guest port %d", gp)
		}
		seenGuest[gp] = true
		out = append(out, PortMapping{GuestPort: gp, HostPort: hp})
	}
	return out, nil
}

func parsePortNum(s string) (uint32, error) {
	n, err := strconv.ParseUint(strings.TrimSpace(s), 10, 32)
	if err != nil {
		return 0, fmt.Errorf("must be a port number")
	}
	return uint32(n), nil
}

// LoadPortsFile reads port mappings from an optional config file (comments
// starting with '#' and empty lines are ignored). A missing file returns nil.
func LoadPortsFile(path string) ([]PortMapping, error) {
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var lines []string
	for _, line := range strings.Split(string(b), "\n") {
		if i := strings.IndexByte(line, '#'); i >= 0 {
			line = line[:i]
		}
		if s := strings.TrimSpace(line); s != "" {
			lines = append(lines, s)
		}
	}
	return ParsePorts(strings.Join(lines, ","))
}

// Config configures a host-localhost port forwarder.
type Config struct {
	Ports     []PortMapping
	SocketGID int
	Log       *slog.Logger
	// DialHost overrides the upstream localhost dialer (tests).
	DialHost func(ctx context.Context, hostPort uint32) (net.Conn, error)
}

// Forwarder binds <guest dir>/vsock.sock_5301 for each running guest.
type Forwarder struct {
	cfg     Config
	allowed map[uint32]bool
	log     *slog.Logger

	mu     sync.Mutex
	guests map[string]*guestListener
}

type guestListener struct {
	id   string
	path string
	ln   net.Listener
	sem  chan struct{}
	done chan struct{}
}

// New validates cfg and returns a Forwarder.
func New(cfg Config) (*Forwarder, error) {
	if len(cfg.Ports) == 0 {
		return nil, errors.New("hostportfwd: at least one port is required")
	}
	if len(cfg.Ports) > MaxPorts {
		return nil, fmt.Errorf("hostportfwd: at most %d ports are allowed", MaxPorts)
	}
	allowed := make(map[uint32]bool, len(cfg.Ports))
	for _, m := range cfg.Ports {
		if err := ValidatePort(m.GuestPort); err != nil {
			return nil, fmt.Errorf("hostportfwd: guest %w", err)
		}
		if err := ValidatePort(m.HostPort); err != nil {
			return nil, fmt.Errorf("hostportfwd: host %w", err)
		}
		allowed[m.HostPort] = true
	}
	log := cfg.Log
	if log == nil {
		log = obs.Nop(obs.ComponentHostd)
	}
	return &Forwarder{
		cfg:     cfg,
		allowed: allowed,
		log:     log,
		guests:  make(map[string]*guestListener),
	}, nil
}

// Start binds <dir>/vsock.sock_5301 for guestID.
func (f *Forwarder) Start(guestID, dir string) error {
	f.mu.Lock()
	if _, ok := f.guests[guestID]; ok {
		f.mu.Unlock()
		return nil
	}
	path := filepath.Join(dir, SocketName)
	_ = os.Remove(path)
	ln, err := net.Listen("unix", path)
	if err != nil {
		f.mu.Unlock()
		return err
	}
	if f.cfg.SocketGID >= 0 {
		_ = os.Chown(path, -1, f.cfg.SocketGID)
	}
	_ = os.Chmod(path, 0o660)
	gl := &guestListener{
		id:   guestID,
		path: path,
		ln:   ln,
		sem:  make(chan struct{}, MaxConns),
		done: make(chan struct{}),
	}
	f.guests[guestID] = gl
	f.mu.Unlock()

	go f.serve(gl)
	return nil
}

// Stop closes and removes the listener for guestID.
func (f *Forwarder) Stop(guestID string) {
	f.mu.Lock()
	gl := f.guests[guestID]
	delete(f.guests, guestID)
	f.mu.Unlock()
	if gl == nil {
		return
	}
	_ = gl.ln.Close()
	<-gl.done
	_ = os.Remove(gl.path)
}

// Close stops all guest listeners.
func (f *Forwarder) Close() {
	f.mu.Lock()
	ids := make([]string, 0, len(f.guests))
	for id := range f.guests {
		ids = append(ids, id)
	}
	f.mu.Unlock()
	for _, id := range ids {
		f.Stop(id)
	}
}

func (f *Forwarder) serve(gl *guestListener) {
	defer close(gl.done)
	for {
		c, err := gl.ln.Accept()
		if err != nil {
			return
		}
		select {
		case gl.sem <- struct{}{}:
			go func() {
				defer func() { <-gl.sem }()
				f.handleConn(gl.id, c)
			}()
		default:
			_, _ = io.WriteString(c, "ERR too_many_connections\n")
			_ = c.Close()
		}
	}
}

func (f *Forwarder) handleConn(guestID string, c net.Conn) {
	defer func() { _ = c.Close() }()
	_ = c.SetDeadline(time.Now().Add(HandshakeTimeout))
	lr := io.LimitReader(c, 64)
	line, err := bufio.NewReader(lr).ReadString('\n')
	if err != nil {
		return
	}
	fields := strings.Fields(line)
	if len(fields) != 2 || fields[0] != "CONNECT" {
		_, _ = io.WriteString(c, "ERR invalid_request\n")
		return
	}
	port, err := parsePortNum(fields[1])
	if err != nil || !f.allowed[port] {
		_, _ = io.WriteString(c, "ERR port_not_allowed\n")
		return
	}
	_ = c.SetDeadline(time.Time{})

	ctx, cancel := context.WithTimeout(context.Background(), DialTimeout)
	up, err := f.dialHost(ctx, port)
	cancel()
	if err != nil {
		_, _ = io.WriteString(c, "ERR dial_failed\n")
		return
	}
	defer func() { _ = up.Close() }()

	if _, err := io.WriteString(c, "OK\n"); err != nil {
		return
	}
	f.log.Debug("host port forwarded", "event", "host_port_forward", "guest_id", guestID, "host_port", port)

	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		_, _ = io.Copy(up, c)
		if cw, ok := up.(interface{ CloseWrite() error }); ok {
			_ = cw.CloseWrite()
		}
	}()
	go func() {
		defer wg.Done()
		_, _ = io.Copy(c, up)
		if cw, ok := c.(interface{ CloseWrite() error }); ok {
			_ = cw.CloseWrite()
		}
	}()
	wg.Wait()
}

func (f *Forwarder) dialHost(ctx context.Context, port uint32) (net.Conn, error) {
	if f.cfg.DialHost != nil {
		return f.cfg.DialHost(ctx, port)
	}
	var d net.Dialer
	c, err := d.DialContext(ctx, "tcp4", fmt.Sprintf("127.0.0.1:%d", port))
	if err == nil {
		return c, nil
	}
	return d.DialContext(ctx, "tcp6", fmt.Sprintf("[::1]:%d", port))
}
