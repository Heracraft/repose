package app

import (
	"context"
	"crypto/tls"
	"net/http"
	"time"

	"github.com/google/uuid"

	"github.com/heracraft/repose/internal/api/connectors"
	"github.com/heracraft/repose/internal/api/connectors/github"
	"github.com/heracraft/repose/internal/api/events"
	"github.com/heracraft/repose/internal/api/oidc"
	"github.com/heracraft/repose/internal/api/ops"
	cn "github.com/heracraft/repose/internal/connectors"
	"github.com/heracraft/repose/internal/connproxyclient"
	"github.com/heracraft/repose/internal/db"
)

// setupConnectors builds the connectors service from the config: the
// proxy client with the api's own client certificate (common name
// connector-api, from the api's CA), the issuer's signer in Key Vault (an
// in-memory key under REPOSE_DEV), and the STS endpoint for the AWS check.
func (a *App) setupConnectors(ctx context.Context) error {
	c := &connectors.Service{Pool: a.pool, Log: a.log, APIBase: a.cfg.Slack.APIBase}
	if c.APIBase == "" {
		c.APIBase = a.cfg.APIResource
	}
	c.Gate.Store(a.cfg.ConnectorsGate)
	if a.cfg.ConnectorProxyURL != "" {
		cert, err := a.ca.X509().ClientTLS(connproxyclient.CNAPI)
		if err != nil {
			return err
		}
		hc := &http.Client{Timeout: 30 * time.Second, Transport: &http.Transport{
			TLSClientConfig:   &tls.Config{Certificates: []tls.Certificate{cert}, RootCAs: a.ca.X509().Pool(), MinVersion: tls.VersionTLS12},
			ForceAttemptHTTP2: true,
		}}
		c.Proxy = connproxyclient.New(a.cfg.ConnectorProxyURL, hc)
	}
	switch {
	case a.cfg.OIDCKeyVaultURL != "":
		s, err := oidc.NewAzureSigner(a.cfg.OIDCKeyVaultURL, a.cfg.OIDCKeyName, nil)
		if err != nil {
			return err
		}
		c.Issuer = oidc.New(a.cfg.OIDCIssuer, s)
	case a.cfg.Dev:
		s, err := oidc.NewLocalSigner("dev")
		if err != nil {
			return err
		}
		a.log.Warn("REPOSE_DEV=1: the OIDC issuer signs with an in-memory key", "event", "dev_oidc")
		c.Issuer = oidc.New(a.cfg.OIDCIssuer, s)
	}
	if a.cfg.STSEndpoint != "" {
		c.STS = &connectors.HTTPSTS{Endpoint: a.cfg.STSEndpoint}
	}
	c.Secrets = a.sec
	if a.cfg.GitHubAppKey != "" {
		app, err := github.New(a.cfg.GitHubAppID, a.cfg.GitHubAppSlug, a.cfg.GitHubAppClientID, a.cfg.GitHubAppClientSecret, []byte(a.cfg.GitHubAppKey))
		if err != nil {
			return err
		}
		c.GitHub = app
	}
	if a.cfg.EntraAuthority != "" {
		c.Entra = &connectors.HTTPEntra{Authority: a.cfg.EntraAuthority}
	}
	if a.cfg.GoogleSTSEndpoint != "" {
		c.GoogleSTS = &connectors.HTTPGoogleSTS{Endpoint: a.cfg.GoogleSTSEndpoint}
	}
	c.Push = func(ctx context.Context, projectID uuid.UUID) (uuid.UUID, error) {
		pid := projectID
		return a.engine.Enqueue(ctx, a.pool, ops.NewOp{Kind: ops.KindUpdateConnectors, ProjectID: &pid, Phases: ops.PlanUpdateConnectors()}, true)
	}
	c.Notify = func(ctx context.Context, userID, connectorID uuid.UUID, kind string) {
		var name string
		if err := a.pool.QueryRow(ctx, "select name from connectors where id = $1", connectorID).Scan(&name); err != nil {
			return
		}
		if _, err := events.InsertUserNotice(ctx, a.pool, userID, time.Now(), events.KindConnectorBroken, connectors.BrokenNotice(cn.Kind(kind), name)); err != nil {
			a.log.Warn("connector notice not sent", "event", "connector_broken", "connector_id", connectorID.String(), "err", err.Error())
		}
	}
	a.connectors = c
	a.engine.SetConnectors(c)
	a.questions.Grants = c
	a.events.SetConnectorAuth(c.GuestAuthFailed)
	return nil
}

// connectorLoop runs the connectors' minute tick and daily sweep.
func (a *App) connectorLoop(ctx context.Context) {
	tick := time.NewTicker(time.Minute)
	defer tick.Stop()
	lastSweep := time.Time{}
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-tick.C:
			release, ok, err := db.TryLock(ctx, a.pool, db.LockConnectors)
			if err != nil || !ok {
				continue
			}
			if err := a.connectors.Tick(ctx); err != nil && ctx.Err() == nil {
				a.log.Error("connector tick", "event", "connector_tick_fail", "err", err.Error())
			}
			if now.Sub(lastSweep) >= 24*time.Hour {
				if err := a.connectors.Sweep(ctx); err != nil && ctx.Err() == nil {
					a.log.Error("connector sweep", "event", "connector_sweep_fail", "err", err.Error())
				}
				lastSweep = now
			}
			release()
		}
	}
}
