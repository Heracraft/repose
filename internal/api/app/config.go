// Package app assembles the api process from its environment
// (05-control-plane-api.md §5.1, §5.14): the HTTP app, the gRPC app with
// the ops driver and background loops, or both in one process for
// development and tests.
package app

import (
	"errors"
	"fmt"
	miners "github.com/heracraft/repose/internal/abuse"
	"github.com/heracraft/repose/internal/api/secrets"
	"github.com/heracraft/repose/internal/api/slack"
	"github.com/heracraft/repose/internal/api/webhooks"
	"github.com/heracraft/repose/internal/billing"
	"os"
	"strconv"
	"strings"
)

// Config is read from the environment Coolify injects.
type Config struct {
	Mode           string // http | grpc | all
	Listen         string
	GRPCListen     string
	InternalListen string
	// Connectors (DECISIONS I-1834..I-1862). ConnectorProxyURL is the
	// proxy's management address (https://10.200.3.4:8446); empty leaves
	// relayed connectors unable to connect or grant.
	// ConnectorProxyListen is the listener the proxy pulls the api's
	// state and keys from, behind its client certificate; empty is off.
	// ConnectorsGate keeps connectors off for every account whose
	// users.connectors_enabled is false (I-1862). OIDCIssuer is the
	// issuer URL; OIDCKeyVaultURL and OIDCKeyName the Key Vault RSA key
	// that signs (I-1854). STSEndpoint is AWS STS for the connect check.
	ConnectorProxyURL    string
	ConnectorProxyListen string
	ConnectorsGate       bool
	OIDCIssuer           string
	OIDCKeyVaultURL      string
	OIDCKeyName          string
	// Pluggable OIDC signing key backend and dual-JWKS overlap (DECISIONS I-2592;
	// wired by WS-A).
	OIDCKeyBackend    string
	OIDCKMSKeyID      string
	OIDCExtraKMSKeyID string
	OIDCExtraJWKSJSON string
	STSEndpoint       string
	// Slice D. The GitHub App (proposal §11.4): its client id or app id,
	// slug, OAuth client id and secret (the install's code exchange) and
	// PEM private key, a platform credential like the Polar key; no key
	// leaves GitHub off. EntraAuthority and GoogleSTSEndpoint are the Azure
	// and GCP connect checks' token endpoints.
	GitHubAppID           string
	GitHubAppSlug         string
	GitHubAppClientID     string
	GitHubAppClientSecret string
	GitHubAppKey          string
	EntraAuthority        string
	GoogleSTSEndpoint     string
	MetricsListen         string
	Migrate               bool
	// KeyVault, when set, replaces the Azure Key Vault (or the in-memory
	// dev vault); tests use it to share one vault across processes.
	KeyVault secrets.KeyVault
	// Reseal tunes the background pass that binds name-only secret rows
	// to their project at start (DECISIONS I-474); tests shorten it.
	Reseal secrets.ResealOptions

	DatabaseURL     string
	LogtoIssuer     string
	LogtoM2MID      string
	LogtoM2MSecret  string
	APIResource     string
	KeyVaultURL     string
	KeyVaultKeyName string
	// Pluggable DEK key backend (aws-kms | azure-kv | file) and cutover fallback
	// (DECISIONS I-2592; wired by WS-A).
	KeyBackend               string
	KeyKMSKeyID              string
	KeyFileDir               string
	KeyFilePrimary           string
	KeyFileAutoInit          bool
	KeyFallbackAzureVaultURL string
	KeyFallbackAzureKeyName  string
	AWSRegion                string
	// Snapshot storage backend (s3 | azure) and cutover dual-read fallback
	// (DECISIONS I-2592; wired by WS-B).
	SnapshotBackend            string
	SnapshotS3Bucket           string
	SnapshotS3Region           string
	SnapshotS3Endpoint         string
	BlobAccountURL             string
	BlobContainer              string
	BlobFallbackAzureURL       string
	BlobFallbackAzureContainer string
	// Control-plane park/freeze wrapping key backend for fleet hosts
	// (DECISIONS I-2592; wired by WS-C).
	ParkKeyBackend  string
	ParkKMSKeyID    string
	ParkKeyFileDir  string
	GRPCServerCert  string
	GRPCServerKey   string
	GRPCServerNames []string
	GatewayHost     string
	// ViewRelayAddr is VIEW_RELAY_ADDR: the edge's browser-view relay on
	// the WireGuard address (`10.255.0.1:6081`, DECISIONS I-1216). Empty
	// switches the dashboard's view off, and its mint route then answers
	// `unavailable`. There is no CA variable beside it: the relay's
	// server certificate is issued by the api's own CA, which this
	// process already holds.
	ViewRelayAddr string
	// PreviewOrigin is PREVIEW_ORIGIN (e.g. https://preview.repose.run,
	// trailing slash trimmed) and PreviewSigningKey / PreviewSigningKeyFile
	// hold the shared HMAC-SHA256 signing key for edge-direct Option A1
	// app previews (DECISIONS I-2087). Either unset disables preview minting
	// fail-closed (503 preview_unconfigured).
	PreviewOrigin         string
	PreviewSigningKey     string
	PreviewSigningKeyFile string
	// WebhookHost is the one public name webhook routes answer on
	// (DECISIONS I-1110). It is in the URLs tenants paste into providers'
	// dashboards, so it is kept for good.
	WebhookHost  string
	GatewayPort  int
	ResendAPIKey string
	// Slack is the Slack app's credentials (DECISIONS I-1800):
	// SLACK_CLIENT_ID, SLACK_CLIENT_SECRET and SLACK_SIGNING_SECRET. With
	// any of them unset the Slack channel is off.
	Slack slack.Config
	// WebPushKey is WEBPUSH_VAPID_PRIVATE_KEY (DECISIONS I-1926): the
	// VAPID private key that signs browser notifications, a P-256 scalar
	// in base64url. Unset, or unreadable, web push is off and the api
	// starts as before.
	WebPushKey   string
	NotifyFrom   string
	DashboardURL string
	BaseRef      string
	// CLIReleasesURL is CLI_RELEASES_URL: the redirect naming the newest
	// CLI release (DECISIONS I-626). Empty means GitHub's releases/latest,
	// except with REPOSE_DEV=1; "off" reads none.
	CLIReleasesURL string
	ReplicaID      string
	// SeatsTotal is SEATS_TOTAL: the fleet's seats when the operator sets
	// it (DECISIONS I-290); 0 derives the count from the ready hosts. There
	// is no off switch: a fleet that must never waitlist sets it very high.
	SeatsTotal int
	// SeatMuxPct is SEAT_MUX_PCT: freeze-multiplexing factor for derived
	// host seats (default 100 for Azure, tunable to 150-180 on NVMe bare
	// metal; DECISIONS I-2582).
	SeatMuxPct int
	// HostThawHeadroomPct is HOST_THAW_HEADROOM_PCT: percentage of each
	// fleet host's usable RAM kept free from new placements whenever frozen
	// guests live on it (default 15, valid 0..100; 100 restores 1:1 legacy
	// reservation, DECISIONS I-2582).
	HostThawHeadroomPct int
	// FrozenRetentionDays is FROZEN_RETENTION_DAYS: days a fleet machine
	// may remain frozen before auto-stop with disk snapshot reclaims its
	// frz-rst-* volume (default 14, 0 disables; DECISIONS I-2582).
	FrozenRetentionDays int
	// WaitlistPercentSet says WAITLIST_PERCENT was in the environment; it
	// is ignored since I-290 and logged once so the operator removes it.
	WaitlistPercentSet bool
	// AbuseList is ABUSE_LIST: the operator's miner and watch names, added
	// to the shipped list (internal/abuse, DECISIONS I-1826). It lives in
	// the deployment's environment, never in this repository.
	AbuseList *miners.List
	// AbuseListBad is the numbers of ABUSE_LIST's lines left out.
	AbuseListBad []int
	// Dev enables the in-memory Key Vault and self-issued certificates;
	// it is refused unless REPOSE_DEV=1 and never in a container with a
	// KEYVAULT_URL.
	Dev bool
}

func env(name, def string) string {
	if v := os.Getenv(name); v != "" {
		return v
	}
	return def
}

// FromEnv reads the configuration.
func FromEnv() (Config, error) {
	c := Config{
		Mode:                  env("API_MODE", "all"),
		Listen:                env("API_LISTEN", ":8080"),
		GRPCListen:            env("API_GRPC_LISTEN", ":8443"),
		InternalListen:        env("API_INTERNAL_LISTEN", ":8444"),
		ConnectorProxyURL:     os.Getenv("CONNECTOR_PROXY_URL"),
		ConnectorProxyListen:  os.Getenv("API_CONNECTOR_PROXY_LISTEN"),
		ConnectorsGate:        os.Getenv("CONNECTORS_GATE") != "off",
		OIDCIssuer:            env("OIDC_ISSUER", "https://id.repose.run"),
		OIDCKeyVaultURL:       os.Getenv("OIDC_KEYVAULT_URL"),
		OIDCKeyName:           env("OIDC_KEY_NAME", "repose-oidc-signing"),
		OIDCKeyBackend:        os.Getenv("OIDC_KEY_BACKEND"),
		OIDCKMSKeyID:          os.Getenv("OIDC_KMS_KEY_ID"),
		OIDCExtraKMSKeyID:     os.Getenv("OIDC_EXTRA_KMS_KEY_ID"),
		OIDCExtraJWKSJSON:     os.Getenv("OIDC_EXTRA_JWKS_JSON"),
		STSEndpoint:           env("AWS_STS_ENDPOINT", "https://sts.amazonaws.com/"),
		GitHubAppID:           os.Getenv("GITHUB_APP_ID"),
		GitHubAppSlug:         os.Getenv("GITHUB_APP_SLUG"),
		GitHubAppClientID:     os.Getenv("GITHUB_APP_CLIENT_ID"),
		GitHubAppClientSecret: os.Getenv("GITHUB_APP_CLIENT_SECRET"),
		GitHubAppKey:          os.Getenv("GITHUB_APP_PRIVATE_KEY"),
		EntraAuthority:        env("AZURE_AUTHORITY_HOST", "https://login.microsoftonline.com"),
		GoogleSTSEndpoint:     env("GOOGLE_STS_ENDPOINT", "https://sts.googleapis.com/v1/token"),
		MetricsListen:         env("API_METRICS_LISTEN", ":9103"),
		DatabaseURL:           os.Getenv("DATABASE_URL"),
		LogtoIssuer:           strings.TrimRight(os.Getenv("LOGTO_ISSUER"), "/"),
		LogtoM2MID:            os.Getenv("LOGTO_M2M_CLIENT_ID"),
		LogtoM2MSecret:        os.Getenv("LOGTO_M2M_CLIENT_SECRET"),
		// API_RESOURCE keeps the old name after the move to repose.run: it
		// is the opaque audience Logto issues tokens for, not an address,
		// and every installed CLI asks for it (DECISIONS I-1156).
		APIResource:                env("API_RESOURCE", "https://api.repose.herakraft.co"),
		KeyVaultURL:                os.Getenv("KEYVAULT_URL"),
		KeyVaultKeyName:            env("KEYVAULT_KEY_NAME", "repose-dek-kek"),
		KeyBackend:                 os.Getenv("KEY_BACKEND"),
		KeyKMSKeyID:                os.Getenv("KEY_KMS_KEY_ID"),
		KeyFileDir:                 os.Getenv("KEY_FILE_DIR"),
		KeyFilePrimary:             os.Getenv("KEY_FILE_PRIMARY"),
		KeyFileAutoInit:            os.Getenv("KEY_FILE_AUTO_INIT") == "1",
		KeyFallbackAzureVaultURL:   os.Getenv("KEY_FALLBACK_AZURE_VAULT_URL"),
		KeyFallbackAzureKeyName:    env("KEY_FALLBACK_AZURE_KEY_NAME", "repose-dek-kek"),
		AWSRegion:                  os.Getenv("AWS_REGION"),
		SnapshotBackend:            os.Getenv("SNAPSHOT_BACKEND"),
		SnapshotS3Bucket:           os.Getenv("SNAPSHOT_S3_BUCKET"),
		SnapshotS3Region:           os.Getenv("SNAPSHOT_S3_REGION"),
		SnapshotS3Endpoint:         os.Getenv("SNAPSHOT_S3_ENDPOINT"),
		BlobAccountURL:             os.Getenv("BLOB_ACCOUNT_URL"),
		BlobContainer:              env("BLOB_CONTAINER", "repose-snapshots"),
		BlobFallbackAzureURL:       os.Getenv("BLOB_FALLBACK_AZURE_URL"),
		BlobFallbackAzureContainer: env("BLOB_FALLBACK_AZURE_CONTAINER", env("BLOB_CONTAINER", "repose-snapshots")),
		ParkKeyBackend:             os.Getenv("PARK_KEY_BACKEND"),
		ParkKMSKeyID:               os.Getenv("PARK_KMS_KEY_ID"),
		ParkKeyFileDir:             os.Getenv("PARK_KEY_FILE_DIR"),
		GRPCServerCert:             os.Getenv("GRPC_SERVER_CERT"),
		GRPCServerKey:              os.Getenv("GRPC_SERVER_KEY"),
		GatewayHost:                env("GATEWAY_HOST", "ssh.repose.run"),
		ViewRelayAddr:              os.Getenv("VIEW_RELAY_ADDR"),
		PreviewOrigin:              strings.TrimRight(os.Getenv("PREVIEW_ORIGIN"), "/"),
		PreviewSigningKey:          os.Getenv("PREVIEW_SIGNING_KEY"),
		PreviewSigningKeyFile:      os.Getenv("PREVIEW_SIGNING_KEY_FILE"),
		WebhookHost:                env("WEBHOOK_HOST", webhooks.DefaultHostname),
		ResendAPIKey:               os.Getenv("RESEND_API_KEY"),
		Slack: slack.Config{ClientID: os.Getenv("SLACK_CLIENT_ID"), ClientSecret: os.Getenv("SLACK_CLIENT_SECRET"), SigningSecret: os.Getenv("SLACK_SIGNING_SECRET"),
			// The api's public origin, which Slack's OAuth redirect must
			// name exactly as the app's manifest does (ops/slack).
			APIBase: env("API_PUBLIC_URL", "https://api.repose.run")},
		WebPushKey:     os.Getenv("WEBPUSH_VAPID_PRIVATE_KEY"),
		NotifyFrom:     env("NOTIFY_FROM", "repose <notify@mailing.repose.run>"),
		DashboardURL:   env("DASHBOARD_URL", billing.DefaultDashboardURL),
		BaseRef:        os.Getenv("BASE_REF"),
		CLIReleasesURL: os.Getenv("CLI_RELEASES_URL"),
		ReplicaID:      env("REPLICA_ID", ""),
		Dev:            os.Getenv("REPOSE_DEV") == "1",
		// On by default: a Coolify pre-deployment command runs in the
		// previous container and is skipped when there is none, so the
		// process that serves the new schema is the one that has to apply
		// it (DECISIONS I-90). db.MigrateUp serialises replicas on an
		// advisory lock.
		Migrate: os.Getenv("API_MIGRATE") != "0",
	}
	if names := os.Getenv("GRPC_SERVER_NAMES"); names != "" {
		c.GRPCServerNames = strings.Split(names, ",")
	}
	port, err := strconv.Atoi(env("GATEWAY_PORT", "22"))
	if err != nil {
		return c, errors.New("GATEWAY_PORT is not a number")
	}
	c.GatewayPort = port
	seats, err := strconv.Atoi(env("SEATS_TOTAL", "0"))
	if err != nil || seats < 0 {
		return c, errors.New("SEATS_TOTAL must be a whole number, 0 to derive the seats from the hosts")
	}
	c.SeatsTotal = seats
	muxPct, err := strconv.Atoi(env("SEAT_MUX_PCT", "100"))
	if err != nil || muxPct < 100 || muxPct > 300 {
		return c, errors.New("SEAT_MUX_PCT must be between 100 and 300")
	}
	c.SeatMuxPct = muxPct
	headroomPct, err := strconv.Atoi(env("HOST_THAW_HEADROOM_PCT", "15"))
	if err != nil || headroomPct < 0 || headroomPct > 100 {
		return c, errors.New("HOST_THAW_HEADROOM_PCT must be between 0 and 100")
	}
	c.HostThawHeadroomPct = headroomPct
	retentionDays, err := strconv.Atoi(env("FROZEN_RETENTION_DAYS", "14"))
	if err != nil || retentionDays < 0 {
		return c, errors.New("FROZEN_RETENTION_DAYS must be a whole number (0 disables)")
	}
	c.FrozenRetentionDays = retentionDays
	c.WaitlistPercentSet = os.Getenv("WAITLIST_PERCENT") != ""
	// A bad line never stops the api (cr-sec P1-1): it is left out and
	// its number logged and counted at start.
	al, bad := miners.Parse(os.Getenv("ABUSE_LIST"))
	c.AbuseList, c.AbuseListBad = miners.Default.With(al), bad
	if c.ReplicaID == "" {
		h, err := os.Hostname()
		if err != nil || h == "" {
			h = "replica"
		}
		c.ReplicaID = h
	}
	return c, c.Validate()
}

// Wave 0 config validation hooks so WS-A, WS-B, and WS-C validate their
// backend settings without colliding on config.go (DECISIONS I-2592).
var (
	validateKeyBackend = defaultValidateKeyBackend
	configValidators   []func(Config) error
)

func defaultValidateKeyBackend(c Config) error {
	if c.KeyVaultURL == "" && !c.Dev {
		return errors.New("KEYVAULT_URL is required (or REPOSE_DEV=1 for the in-memory key vault)")
	}
	return nil
}

// Validate checks what every mode needs.
func (c Config) Validate() error {
	switch c.Mode {
	case "http", "grpc", "all":
	default:
		return fmt.Errorf("API_MODE must be http, grpc or all (got %q)", c.Mode)
	}
	if c.DatabaseURL == "" {
		return errors.New("DATABASE_URL is required")
	}
	if err := validateKeyBackend(c); err != nil {
		return err
	}
	for _, fn := range configValidators {
		if err := fn(c); err != nil {
			return err
		}
	}
	if c.Mode != "grpc" && c.LogtoIssuer == "" && !c.Dev {
		return errors.New("LOGTO_ISSUER is required for the http app")
	}
	if c.Mode != "grpc" && (c.LogtoM2MID == "" || c.LogtoM2MSecret == "") && !c.Dev {
		return errors.New("LOGTO_M2M_CLIENT_ID and LOGTO_M2M_CLIENT_SECRET are required for the http app")
	}
	if (c.GRPCServerCert == "") != (c.GRPCServerKey == "") {
		return errors.New("GRPC_SERVER_CERT and GRPC_SERVER_KEY go together")
	}
	// With no files the grpc listener's certificate is issued from the
	// api's own CA in Postgres for GRPC_SERVER_NAMES at start
	// (hostmgr.TLSConfig, pki.ServerTLS), which is what hosts verify
	// against anyway; nothing else can sign one (DECISIONS I-87). Files
	// remain for a certificate somebody else issued.
	if c.Mode != "http" && c.GRPCServerCert == "" && len(c.GRPCServerNames) == 0 && !c.Dev {
		return errors.New("GRPC_SERVER_NAMES is required for the grpc app when GRPC_SERVER_CERT is not set")
	}
	return nil
}
