package app

import (
	"context"
	"errors"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/backoff"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/keepalive"

	hostdv1 "github.com/heracraft/repose/internal/gen/hostd/v1"
	"github.com/heracraft/repose/internal/obs/instrument"
)

// Aliases keep app.go readable; they are the proto types the stream uses.
type (
	hello     = hostdv1.Hello
	heartbeat = hostdv1.Heartbeat
	command   = hostdv1.Command
)

// streamDialer adapts rotatingDialer to stream.Dialer.
type streamDialer struct{ d *rotatingDialer }

func (s streamDialer) Dial(ctx context.Context) (hostdv1.HostService_SessionClient, func(), error) {
	s.d.mu.Lock()
	inner := s.d.inner
	s.d.mu.Unlock()
	return inner.Dial(ctx)
}

// DialHostService opens a HostServiceClient over the daemon's current rotated
// mTLS identity for unary RPCs such as PresignSnapshot, GetParkPublicKey, and
// UnwrapParkKey (DECISIONS I-2592). Callers must invoke the returned close func.
func (d *Daemon) DialHostService(_ context.Context) (hostdv1.HostServiceClient, func(), error) {
	if d == nil || d.dialer == nil {
		return nil, nil, errors.New("hostd: api dialer not initialized")
	}
	d.dialer.mu.Lock()
	inner := d.dialer.inner
	d.dialer.mu.Unlock()

	opts := append([]grpc.DialOption{
		grpc.WithTransportCredentials(credentials.NewTLS(inner.TLS)),
		grpc.WithKeepaliveParams(keepalive.ClientParameters{Time: 30 * time.Second, Timeout: 10 * time.Second, PermitWithoutStream: true}),
	}, instrument.GRPCDialOptions()...)
	if inner.NetDial != nil {
		opts = append(opts, grpc.WithContextDialer(inner.NetDial),
			grpc.WithConnectParams(grpc.ConnectParams{Backoff: backoff.Config{BaseDelay: time.Second, Multiplier: 1.6, Jitter: 0.2, MaxDelay: 10 * time.Second}, MinConnectTimeout: 3 * time.Second}))
	}
	conn, err := grpc.NewClient(inner.Addr, opts...)
	if err != nil {
		return nil, nil, err
	}
	return hostdv1.NewHostServiceClient(conn), func() { _ = conn.Close() }, nil
}
