package app

import (
	"context"
	"log/slog"
	"net"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/heracraft/repose/internal/hostd/hostdns"
	hnet "github.com/heracraft/repose/internal/hostd/net"
)

var hostNamesOnce struct {
	sync.Once
	p *hostdns.Proxy
}

// hostNames is the proxy that answers the machines' lookups with this
// host's resolver, one per process: a Mac's network starts before the
// daemon does. Nil on repose's own servers, whose machines ask public
// resolvers as before (DECISIONS I-2680).
func hostNames(o Options) *hostdns.Proxy {
	if !o.OwnedHost {
		return nil
	}
	hostNamesOnce.Do(func() { hostNamesOnce.p = newHostNames() })
	return hostNamesOnce.p
}

// namesEvery is how often the firewall's rules are looked at (a reload of
// the host's ruleset flushes them) and a bind that failed is tried again.
const namesEvery = 10 * time.Second

// namesPorts are the ports hostd answers on, the first pair that is free:
// below the range the kernel hands to programs at random, so no other
// program comes to hold them, or gets a machine's question, by chance.
var namesPorts = []int{15353, 15453, 15553, 15653}

// serveNames answers on the guests' gateway address until ctx ends, UDP and
// TCP on one port number; the firewall sends the machines' port 53 there.
// The sockets hear the guests' bridge and nothing else: the address is the
// host's, and a computer on the owner's network with a route to it would
// be answered too. The bridge may not be there yet, since it comes up with
// the host. The rules are made only once hostd holds both sockets.
func serveNames(ctx context.Context, p *hostdns.Proxy, n *hnet.Real, gateway string, log *slog.Logger) {
	var wg sync.WaitGroup
	defer wg.Wait()
	said := ""
	say := func(err error) {
		if err == nil || err.Error() == said {
			return
		}
		said = err.Error()
		log.Warn("name lookups of the machines not served", "event", "host_dns", "err", said)
	}
	port, device := 0, 0
	stop := func() {}
	defer func() { stop() }()
	bind := func(want int) error {
		// A socket stays with the device it was bound to. Should the bridge
		// be made again, the socket hears nobody, so it is bound again.
		bridge, err := net.InterfaceByName(n.Bridge)
		if err != nil {
			return err
		}
		lc := net.ListenConfig{Control: onlyOn(n.Bridge)}
		at := net.JoinHostPort(gateway, strconv.Itoa(want))
		u, err := lc.ListenPacket(ctx, "udp4", at)
		if err != nil {
			return err
		}
		l, err := lc.Listen(ctx, "tcp4", at)
		if err != nil {
			_ = u.Close() // both or neither
			return err
		}
		sctx, cancel := context.WithCancel(ctx)
		port, device, stop = want, bridge.Index, cancel
		log.Info("name lookups of the machines served by this host's resolver", "event", "host_dns")
		wg.Add(3)
		go func() { defer wg.Done(); _ = p.ServeUDP(sctx, u) }() // ends with sctx
		go func() { defer wg.Done(); _ = p.ServeTCP(sctx, l) }() // same
		go func() { defer wg.Done(); <-sctx.Done(); _ = u.Close(); _ = l.Close() }()
		return nil
	}
	try := func() error {
		// The pair the last hostd had goes first: the host's connection
		// tracking sends a question that is asked again where the first
		// one went.
		var err error
		for _, want := range append([]int{n.DNSPort(ctx)}, namesPorts...) {
			if !slices.Contains(namesPorts, want) {
				continue
			}
			if err = bind(want); err == nil {
				return nil
			}
		}
		return err
	}
	t := time.NewTicker(namesEvery)
	defer t.Stop()
	for {
		if b, err := net.InterfaceByName(n.Bridge); port != 0 && (err != nil || b.Index != device) {
			stop()
			port = 0
		}
		if port == 0 {
			say(try())
		}
		if port != 0 {
			say(n.OpenDNS(ctx, gateway, port))
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}
