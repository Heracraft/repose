package app

import (
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"log/slog"

	"github.com/heracraft/repose/internal/hostd/connfwd"
	"github.com/heracraft/repose/internal/hostd/guest"
)

// connectorForward builds the connector forward (DECISIONS I-1844): the
// host's certificate, read at each connection so a rotation needs no
// restart, and the api's CA, which issued the proxy's certificate. The
// socket's group is the hypervisor's, so Cloud Hypervisor can connect.
func (d *Daemon) connectorForward(o Options, guestUser string, roots *x509.CertPool, lookup func(string) (int, int, error), log *slog.Logger) (*connfwd.Forwarder, error) {
	if lookup == nil {
		lookup = guest.LookupUser
	}
	user := guestUser
	if user == "" {
		user = o.GuestUser
	}
	if user == "" {
		user = "hostd"
	}
	_, gid, err := lookup(user)
	if err != nil {
		return nil, fmt.Errorf("connector forward: guest user %s: %w", user, err)
	}
	f, err := connfwd.New(connfwd.Config{
		ProxyURL: "https://" + o.ConnectorProxy, RootCAs: roots, ServerName: o.ConnectorProxyServerName, SocketGID: gid, Log: log,
		ClientCert: func() (*tls.Certificate, error) {
			d.idMu.Lock()
			defer d.idMu.Unlock()
			c := d.id.Cert
			return &c, nil
		},
	})
	if err != nil {
		return nil, err
	}
	log.Info("connector forward on", "event", "start", "part", "connector_forward")
	return f, nil
}
