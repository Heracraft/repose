// Package hostmgr is the server side of docs/interfaces/grpc-hostd.md:
// Register turns a join token into a host identity, Rotate reissues the
// host's mTLS certificate, and Session holds one stream per connected
// host, dispatching Hello, Heartbeat, Result, Samples, Event and BuildLog
// to the handlers the rest of the api registers, and sending commands
// down. A host silent for 90 s is marked unreachable by Sweep.
package hostmgr

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/tls"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/netip"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"golang.org/x/crypto/curve25519"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/keepalive"
	"google.golang.org/grpc/peer"
	"google.golang.org/grpc/status"

	"github.com/heracraft/repose/internal/api/metrics"
	"github.com/heracraft/repose/internal/api/pki"
	"github.com/heracraft/repose/internal/api/store"
	"github.com/heracraft/repose/internal/db"
	hostdv1 "github.com/heracraft/repose/internal/gen/hostd/v1"
	"github.com/heracraft/repose/internal/localaddr"
)

// ErrHostNotConnected is returned by Send when the host has no stream.
var ErrHostNotConnected = errors.New("host not connected")

// UnreachableAfter is the heartbeat silence that marks a host unreachable.
const UnreachableAfter = 90 * time.Second

// JoinTokenValidity is how long a minted join token can be used.
const JoinTokenValidity = 24 * time.Hour

// Settings keys for the edge WireGuard hub (`repose-admin edge init`) and
// for the Loki every host ships to (`repose-admin edge loki`). They are
// settings rather than environment variables for the same reason: they
// name machines outside this deployment, they change without the api
// changing, and a redeploy of the api to move a log sink is a redeploy
// nobody should need (DECISIONS I-95).
const (
	SettingEdgeWGPubkey   = "edge_wg_pubkey"
	SettingEdgeWGEndpoint = "edge_wg_endpoint"
	SettingLokiURL        = "loki_url"
)

// PeersChannel is the Postgres channel that wakes the edge's held ask for
// its peers (GET /internal/hosts, DECISIONS I-2734).
const PeersChannel = "host_peers"

// NotifyPeers tells the edge that a host's key, address or place on the
// hub changed, at the commit when q is a transaction. Every writer of
// those calls it; a change by one that does not is found when the held
// ask ends, 25 s at most.
func NotifyPeers(ctx context.Context, q store.Querier) error {
	_, err := q.Exec(ctx, "select pg_notify($1, '')", PeersChannel)
	return err
}

// Handlers are called for incoming messages. Every handler is optional.
type Handlers struct {
	// Hello may refuse the message: the stream then closes, and hostd
	// sends Hello again when it reconnects. The resume rows are written
	// this way (DECISIONS I-645), so a failed insert is never lost.
	Hello     func(ctx context.Context, hostID uuid.UUID, h *hostdv1.Hello) error
	Heartbeat func(ctx context.Context, hostID uuid.UUID, hb *hostdv1.Heartbeat)
	Result    func(ctx context.Context, hostID uuid.UUID, r *hostdv1.Result)
	Samples   func(ctx context.Context, hostID uuid.UUID, s *hostdv1.Samples)
	Event     func(ctx context.Context, hostID uuid.UUID, e *hostdv1.Event) bool
	BuildLog  func(ctx context.Context, hostID uuid.UUID, l *hostdv1.BuildLog)
}

// ParkKeyWrapper backs HostService.GetParkPublicKey and
// HostService.UnwrapParkKey (DECISIONS I-2592). Satisfied by
// keys.PublicWrapper (WS-A) without importing internal/keys from Wave 0.
type ParkKeyWrapper interface {
	PublicKey(ctx context.Context) (pub *rsa.PublicKey, version string, err error)
	Unwrap(ctx context.Context, wrapped []byte, version string) (plaintext []byte, err error)
}

// SnapshotPresigner backs HostService.PresignSnapshot (DECISIONS I-2592).
// Implemented by internal/api/snapshots in WS-B; nil leaves PresignSnapshot
// returning codes.Unimplemented.
type SnapshotPresigner interface {
	Presign(ctx context.Context, req *hostdv1.PresignSnapshotRequest) (*hostdv1.PresignSnapshotResponse, error)
}

// BYOPresigner backs HostService.PresignSnapshot for owned hosts using an
// account-scoped BYO S3-compatible bucket (DECISIONS I-3048). Owned hosts
// never fall back to SnapshotPresigner.
type BYOPresigner interface {
	PresignForStore(ctx context.Context, storeID uuid.UUID, req *hostdv1.PresignSnapshotRequest) (*hostdv1.PresignSnapshotResponse, error)
}

// Wave 0 extension hooks for WS-D (internal/api/hostmgr/hostfacts.go) to
// persist provider/region/sku/cpu_model and populate Rotate's resp.Edge
// without colliding on hostmgr.go (DECISIONS I-2592).
var (
	onRegisterHostFacts func(ctx context.Context, tx db.Tx, hostID uuid.UUID, info *hostdv1.HostInfo) error
	onRotateHostFacts   func(ctx context.Context, pool *db.Pool, h *store.Host, info *hostdv1.HostInfo, resp *hostdv1.RegisterResponse) error
	onHelloHostFacts    func(ctx context.Context, pool *db.Pool, hostID uuid.UUID, h *hostdv1.Hello) error
)

// Server is the HostService implementation.
type Server struct {
	hostdv1.UnimplementedHostServiceServer
	pool      *db.Pool
	ca        *pki.CA
	log       *slog.Logger
	m         *metrics.M
	replicaID string
	handlers  Handlers
	// hostCAPub returns the SSH Host CA's public line for RegisterResponse
	// (I-139); nil when no SSH CA is wired (some tests), which sends none.
	hostCAPub func() string
	// parkKey backs GetParkPublicKey and UnwrapParkKey (WS-C; I-2592).
	parkKey ParkKeyWrapper
	// snapshotPresigner backs PresignSnapshot for fleet hosts (WS-B; I-2592).
	snapshotPresigner SnapshotPresigner
	// byoPresigner backs PresignSnapshot for owned hosts with BYO S3 storage
	// (DECISIONS I-3048).
	byoPresigner BYOPresigner
	// presignUploads tracks server-side upload_id -> (host_id, blob_path)
	// bindings per Server instance (WS-B; I-2592).
	presignUploads sync.Map

	mu       sync.Mutex
	sessions map[uuid.UUID]*session
}

type session struct {
	stream hostdv1.HostService_SessionServer
	sendMu sync.Mutex
	id     uint64
}

// New builds a server.
func New(pool *db.Pool, ca *pki.CA, replicaID string, m *metrics.M, log *slog.Logger) *Server {
	return &Server{pool: pool, ca: ca, log: log.With("component", "api"), m: m, replicaID: replicaID, sessions: map[uuid.UUID]*session{}}
}

// SetHostCAPub wires the SSH Host CA's public line into Register and
// Rotate responses (before serving).
func (s *Server) SetHostCAPub(f func() string) { s.hostCAPub = f }

// SetParkKeyWrapper wires the asymmetric wrapper used by GetParkPublicKey
// and UnwrapParkKey (before serving; DECISIONS I-2592).
func (s *Server) SetParkKeyWrapper(w ParkKeyWrapper) { s.parkKey = w }

// SetSnapshotPresigner wires the presigned snapshot backend used by
// PresignSnapshot for fleet hosts (before serving; DECISIONS I-2592).
func (s *Server) SetSnapshotPresigner(p SnapshotPresigner) { s.snapshotPresigner = p }

// SetBYOPresigner wires the account-scoped BYO S3 presigner used by
// PresignSnapshot for owned hosts (before serving; DECISIONS I-3048).
func (s *Server) SetBYOPresigner(p BYOPresigner) { s.byoPresigner = p }

// PresignUploads returns the per-server map binding multipart upload_id values
// to their owning (host_id, blob_path) tuples (DECISIONS I-2592; used by WS-B).
func (s *Server) PresignUploads() *sync.Map { return &s.presignUploads }

func (s *Server) hostCAPubLine() string {
	if s.hostCAPub == nil {
		return ""
	}
	return strings.TrimSpace(s.hostCAPub())
}

// SetHandlers installs the message handlers (before serving).
func (s *Server) SetHandlers(h Handlers) { s.handlers = h }

// TLSConfig is the listener configuration: the server certificate given,
// or one issued by the host CA for names when none is; client
// certificates are verified against the host CA when presented (Register
// has none).
func (s *Server) TLSConfig(serverCert *tls.Certificate, names ...string) (*tls.Config, error) {
	cert := serverCert
	if cert == nil {
		c, err := s.ca.ServerTLS(names...)
		if err != nil {
			return nil, err
		}
		cert = &c
	}
	return &tls.Config{Certificates: []tls.Certificate{*cert}, ClientAuth: tls.VerifyClientCertIfGiven, ClientCAs: s.ca.Pool(), MinVersion: tls.VersionTLS13}, nil
}

// GRPCServer builds the gRPC server with keepalive settings matching
// hostd's client.
func (s *Server) GRPCServer(tlsCfg *tls.Config) *grpc.Server {
	opts := []grpc.ServerOption{
		grpc.KeepaliveParams(keepalive.ServerParameters{Time: 30 * time.Second, Timeout: 10 * time.Second}),
		grpc.KeepaliveEnforcementPolicy(keepalive.EnforcementPolicy{MinTime: 10 * time.Second, PermitWithoutStream: true}),
		grpc.MaxRecvMsgSize(64 << 20),
	}
	if tlsCfg != nil {
		opts = append(opts, grpc.Creds(credentials.NewTLS(tlsCfg)))
	}
	gs := grpc.NewServer(opts...)
	hostdv1.RegisterHostServiceServer(gs, s)
	return gs
}

// --- join tokens --------------------------------------------------------

// JoinTokenRequest is one mint. Owner is the account that owns the
// machine (DECISIONS I-1366); nil mints for a host repose runs, which is
// what `repose-admin hosts add` does.
type JoinTokenRequest struct {
	Name     string
	Provider string
	SKU      string
	Region   string
	Reissue  bool
	Owner    *uuid.UUID
}

// MintJoinToken creates a host row (or reissues for an existing
// unregistered host) and returns the single-use token; only its hash is
// stored.
func MintJoinToken(ctx context.Context, pool *db.Pool, name, provider, sku, region string, reissue bool) (string, error) {
	var token string
	err := db.InTx(ctx, pool, func(tx db.Tx) error {
		var err error
		token, _, err = MintJoinTokenIn(ctx, tx, JoinTokenRequest{Name: name, Provider: provider, SKU: sku, Region: region, Reissue: reissue})
		return err
	})
	return token, err
}

// MintJoinTokenIn is MintJoinToken inside a transaction the caller owns,
// and returns the host's id with the token. `POST /hosts` uses it so the
// plan's host limit is counted and the row inserted in one transaction:
// two requests at once must not both see room for the last host.
func MintJoinTokenIn(ctx context.Context, tx db.Tx, req JoinTokenRequest) (string, uuid.UUID, error) {
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return "", uuid.Nil, err
	}
	token := base64.RawURLEncoding.EncodeToString(raw)
	sum := sha256.Sum256([]byte(token))
	hash := hex.EncodeToString(sum[:])
	expires := time.Now().Add(JoinTokenValidity)
	h, err := hostByName(ctx, tx, req)
	if err != nil && !errors.Is(err, db.ErrNotFound) {
		return "", uuid.Nil, err
	}
	if h != nil {
		if h.RegisteredAt != nil && !req.Reissue {
			return "", uuid.Nil, fmt.Errorf("host %s is already registered; pass --reissue to mint a new token for a re-imaged host", req.Name)
		}
		// `draining` and the old serials go with the state. A retired or
		// lost host is reissued by exactly this path (`hosts rotate-cert`
		// sends you here, I-432), and `hosts retire` left draining set,
		// so without this the machine would register, reach `ready` and
		// still take no placement.
		// provider is what the caller knows the machine is before it
		// registers (I-1700); none keeps the row's.
		_, err := tx.Exec(ctx, `update hosts set join_token_hash = $2, join_token_expires_at = $3,
			registered_at = null, state = 'registering', draining = false,
			cert_serial = null, prev_cert_serial = null, provider = coalesce($4, provider)
			where id = $1`, h.ID, hash, expires, nilIfEmpty(req.Provider))
		if err != nil {
			return "", uuid.Nil, err
		}
		if h.WGPubkey != nil {
			if err := NotifyPeers(ctx, tx); err != nil {
				return "", uuid.Nil, err
			}
		}
		if req.Owner == nil || (h.State != "retired" && h.State != "lost") {
			return token, h.ID, nil
		}
		// A removed host of an account's takes the name for whatever
		// machine joins under it next (POST /hosts, I-1366), and that
		// machine has said
		// nothing yet: what the old one reported goes, so a host that has
		// never answered is not listed as last seen hours ago with the old
		// machine's memory, and its provider is the caller's word, not the
		// old row's (ENG-219, DECISIONS I-1746). The id, the addresses
		// PrepareHub reuses and the history that points at the row stay.
		_, err = tx.Exec(ctx, `update hosts set provider = $2, sku = $3, region = $4,
			hostname = null, mem_bytes = 0, vcpus = 0, cores = 0, pool_bytes = 0, free_mem_bytes = 0, pool_free_bytes = 0,
			pool_unavailable = false, load1 = 0, running_guests = 0, last_heartbeat_at = null, nixos_system = null,
			arch = null, cpu_model = null, ch_version = null, features = '{}', session_locked = false, memory_short = false, other_programs_bytes = 0,
			hostd_version = null, update_outcome = null, update_version = null, update_from = null, update_at = null,
			update_hold_until = null, update_hold_sent = null, freeze_state = null, freeze_choice = null, freeze_sent = null,
			voice_state = null, voice_choice = null, voice_sent = null, voice_model = null, voice_ready = false, created_at = now()
			where id = $1`, h.ID, nilIfEmpty(req.Provider), nilIfEmpty(req.SKU), nilIfEmpty(req.Region))
		return token, h.ID, err
	}
	id := store.NewID()
	_, err = tx.Exec(ctx, "insert into hosts (id, name, provider, sku, region, state, join_token_hash, join_token_expires_at, owner_account_id) values ($1, $2, $3, $4, $5, 'registering', $6, $7, $8)",
		id, req.Name, nilIfEmpty(req.Provider), nilIfEmpty(req.SKU), nilIfEmpty(req.Region), hash, expires, req.Owner)
	return token, id, err
}

// HubBootstrap is the WireGuard material a host that has no route to the
// api's VNet address needs before its first Register (DECISIONS I-1380,
// settling what I-92 and I-1382 left open): its own private key, its hub
// address, and the edge's public key and endpoint. The api mints it at
// `repose host add`, stores the public half on the host's row, and the
// edge's wgsync peers the host from GET /internal/hosts at once
// (NotifyPeers), so the tunnel exists before the machine first boots. Register then
// travels over it, to the api's gRPC at the control plane's hub address
// (I-1382), and mints a fresh key pair as it always has: the key that
// passed through the user's terminal in the install step is dead after
// registration. The api keeps no copy of PrivateKey.
type HubBootstrap struct {
	PrivateKey   string `json:"private_key"`
	Address      string `json:"address"`
	EdgePubkey   string `json:"edge_pubkey"`
	EdgeEndpoint string `json:"edge_endpoint"`
}

// JoinBundle is what the install step's `%s` carries for a host the user
// owns (`install.argument` of POST /hosts): the join token and, when the
// deployment has a hub, the bootstrap material. One base64url string, so
// it survives a shell line, a copy button and a plist.
type JoinBundle struct {
	Version int           `json:"v"`
	Token   string        `json:"token"`
	WG      *HubBootstrap `json:"wg,omitempty"`
}

// JoinBundleVersion is the `v` of every bundle this api writes; a reader
// refuses what it does not know rather than guessing at the fields.
const JoinBundleVersion = 1

// EncodeJoinBundle renders the bundle the install step carries.
func EncodeJoinBundle(b JoinBundle) (string, error) {
	if b.Version == 0 {
		b.Version = JoinBundleVersion
	}
	raw, err := json.Marshal(b)
	if err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(raw), nil
}

// DecodeJoinBundle reads a bundle back; the appliance's join unit does
// the same in shell (nix/hosts/mac.nix), and this is the reference.
func DecodeJoinBundle(s string) (JoinBundle, error) {
	raw, err := base64.RawURLEncoding.DecodeString(strings.TrimSpace(s))
	if err != nil {
		return JoinBundle{}, fmt.Errorf("join bundle: %w", err)
	}
	var b JoinBundle
	if err := json.Unmarshal(raw, &b); err != nil {
		return JoinBundle{}, fmt.Errorf("join bundle: %w", err)
	}
	if b.Version != JoinBundleVersion {
		return JoinBundle{}, fmt.Errorf("join bundle: version %d, want %d", b.Version, JoinBundleVersion)
	}
	if b.Token == "" {
		return JoinBundle{}, errors.New("join bundle: no token")
	}
	return b, nil
}

// PrepareHub gives a host row that has not registered yet its place on
// the hub: the guest /22 and wg address Register would otherwise allocate
// (kept if the row already has them, so a reissued token changes no
// address), and a bootstrap key pair whose public half goes on the row.
// From this moment GET /internal/hosts lists the host and the edge peers
// it. nil, nil when the deployment has recorded no edge (`repose-admin
// edge init`): the install step then carries the token alone, which is
// what a host on the api's own VNet needs anyway.
func PrepareHub(ctx context.Context, tx db.Tx, hostID uuid.UUID) (*HubBootstrap, error) {
	edgePub, err := store.Setting(ctx, tx, SettingEdgeWGPubkey)
	if err != nil {
		return nil, err
	}
	edgeEndpoint, err := store.Setting(ctx, tx, SettingEdgeWGEndpoint)
	if err != nil {
		return nil, err
	}
	if edgePub == "" || edgeEndpoint == "" {
		return nil, nil
	}
	var registered *time.Time
	var cidr *netip.Prefix
	var wgIP *netip.Addr
	if err := tx.QueryRow(ctx, "select registered_at, guest_cidr, wg_ip from hosts where id = $1 for update", hostID).Scan(&registered, &cidr, &wgIP); err != nil {
		return nil, err
	}
	if registered != nil {
		return nil, fmt.Errorf("host %s is registered; a hub bootstrap is for a host that has not", hostID)
	}
	if cidr == nil || wgIP == nil {
		seq, err := nextSlot(ctx, tx)
		if err != nil {
			return nil, err
		}
		c, ip, err := allocate(seq)
		if err != nil {
			return nil, err
		}
		cidr, wgIP = &c, &ip
	}
	priv, pub, err := wgKeypair()
	if err != nil {
		return nil, err
	}
	if _, err := tx.Exec(ctx, "update hosts set guest_cidr = $2, wg_ip = $3, wg_pubkey = $4 where id = $1", hostID, *cidr, *wgIP, pub); err != nil {
		return nil, err
	}
	if err := NotifyPeers(ctx, tx); err != nil {
		return nil, err
	}
	return &HubBootstrap{PrivateKey: priv, Address: wgIP.String() + "/16", EdgePubkey: edgePub, EdgeEndpoint: edgeEndpoint}, nil
}

// hostByName resolves the row a mint would reuse: among the hosts repose
// runs for an operator mint, and among the account's own for an owner's,
// because names are unique per owner since migration 0048.
func hostByName(ctx context.Context, tx db.Tx, req JoinTokenRequest) (*store.Host, error) {
	if req.Owner != nil {
		return store.GetAccountHostByName(ctx, tx, *req.Owner, req.Name)
	}
	return store.GetHostByName(ctx, tx, req.Name)
}

func nilIfEmpty(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

// wgReservedOffsets are the host offsets in 10.255.0.0/16 that allocate
// steps over, ascending. The monitoring server has held 10.255.0.3 since
// I-170, picked by hand when nothing had taken it; a host handed that
// address takes Grafana's scrapes and every host's Loki writes with it,
// and the next edge rebuild takes it back and leaves the host without
// metrics or operator SSH (DECISIONS I-359, I-782). Operator peers sit in
// 10.255.254.0/24, outside this plan, and need no entry here.
var wgReservedOffsets = []uint32{3}

// allocate derives a host's guest /22 from 10.64.0.0/12 and its WireGuard
// address from 10.255.0.0/16 (the edge is 10.255.0.1) by sequence number:
// the nth host registered gets the nth address after the edge's that
// wgReservedOffsets does not hold. The /22 stays a plain function of n.
func allocate(n int64) (netip.Prefix, netip.Addr, error) {
	if n < 1 || n > MaxSlots {
		return netip.Prefix{}, netip.Addr{}, fmt.Errorf("host sequence %d out of range", n)
	}
	base := uint32(10)<<24 | uint32(64)<<16
	cidrInt := base + uint32(n-1)*1024
	cidr := netip.AddrFrom4([4]byte{byte(cidrInt >> 24), byte(cidrInt >> 16), byte(cidrInt >> 8), byte(cidrInt)})
	off := uint32(n + 1)
	for _, r := range wgReservedOffsets {
		if r <= off {
			off++
		}
	}
	wgInt := uint32(10)<<24 | uint32(255)<<16 | off
	wg := netip.AddrFrom4([4]byte{byte(wgInt >> 24), byte(wgInt >> 16), byte(wgInt >> 8), byte(wgInt)})
	return netip.PrefixFrom(cidr, 22), wg, nil
}

// MaxSlots is how many hosts the address plan holds at once: allocate's
// thousand guest /22s in 10.64.0.0/12 and hub addresses in the edge's
// hostCIDR 10.255.0.0/22 (nix/edge/default.nix, I-1382). Every account's
// hosts and repose's own share it.
const MaxSlots = 1000

// MaxWaitingHosts is how many hosts one account may have that have not
// joined yet: added, with a token still good, and not registered. Each
// holds a slot until its token expires, so without a cap one account
// could hold every slot for a day (ENG-211). A host that joins stops
// counting at once, so a customer installing a rack adds the next ten as
// soon as the first ten are up.
const MaxWaitingHosts = 10

// MaxWaitingHostsUnpaid is MaxWaitingHosts for an account that pays
// nothing: no live plan, or a plan with no price (ENG-215, I-1754). Such
// an account costs nothing to make, so ten slots each would let a few
// hundred of them hold every address for a day; one is enough to install
// the host it is adding.
const MaxWaitingHostsUnpaid = 1

// ErrNoSlot is nextSlot's answer when every slot is held by a host.
// `POST /hosts` answers it as `503 unavailable`, `detail.reason`
// `host_address_exhausted`, never a 500 (ENG-215, I-1754).
var ErrNoSlot = errors.New("every host address is in use")

// releaseSlotsSQL frees the addresses of the rows of hosts users own
// that no machine can use again (ENG-211): one the user removed that
// holds no project (the edge stops peering a retired host, and a project
// left on one keeps a guest address inside its range), and one that
// never registered before its token expired or was cleared (the edge
// stops peering it at expiry, and Register refuses its token). Such a row
// asked for again by name gets new addresses, as a row that never had
// any does. Hosts repose runs keep theirs: an operator reissues a retired
// one by name and expects the address it had.
const releaseSlotsSQL = `update hosts h set guest_cidr = null, wg_ip = null, wg_pubkey = null
	 where h.owner_account_id is not null
	   and (h.guest_cidr is not null or h.wg_ip is not null)
	   and ((h.state = 'retired' and not exists (select 1 from projects p where p.host_id = h.id and p.destroyed_at is null))
	     or (h.state = 'registering' and h.registered_at is null and (h.join_token_hash is null or h.join_token_expires_at <= now())))`

// nextSlot is the sequence number allocate turns into a new host's
// addresses. Until ENG-211 it was nextval('host_seq'), so every host add
// spent a number for good, a removed or never-installed host's included,
// and allocate refuses past MaxSlots for every account: one account that
// adds and removes hosts in a loop stopped host adds for everyone. Now a
// number is free while no row holds its addresses, and the lowest free
// one below the sequence's high-water mark is taken first; with none
// free, the sequence moves on as before. An api from before this one
// takes nextval alone, which never returns a number this one has taken:
// a reused number is below the mark, a new one is the sequence's own.
// The mark itself is never reused, because it may be a number an older
// api has just taken in a transaction this one cannot see yet.
func nextSlot(ctx context.Context, tx db.Tx) (int64, error) {
	if _, err := tx.Exec(ctx, "select pg_advisory_xact_lock($1)", db.LockHostAddress); err != nil {
		return 0, err
	}
	if _, err := tx.Exec(ctx, releaseSlotsSQL); err != nil {
		return 0, err
	}
	var mark int64
	var called bool
	if err := tx.QueryRow(ctx, "select last_value, is_called from host_seq").Scan(&mark, &called); err != nil {
		return 0, err
	}
	if !called {
		mark = 0
	}
	if mark > MaxSlots {
		mark = MaxSlots
	}
	if mark > 0 {
		held, err := heldSlots(ctx, tx)
		if err != nil {
			return 0, err
		}
		for n := int64(1); n < mark; n++ {
			if !held[n] {
				return n, nil
			}
		}
	}
	var n int64
	if err := tx.QueryRow(ctx, "select nextval('host_seq')").Scan(&n); err != nil {
		return 0, err
	}
	if n > MaxSlots {
		return 0, ErrNoSlot
	}
	return n, nil
}

// heldSlots is the sequence numbers whose guest range or hub address a
// host row holds, by allocate's own arithmetic read backwards.
func heldSlots(ctx context.Context, tx db.Tx) (map[int64]bool, error) {
	byCIDR := make(map[netip.Prefix]int64, MaxSlots)
	byWG := make(map[netip.Addr]int64, MaxSlots)
	for n := int64(1); n <= MaxSlots; n++ {
		c, ip, err := allocate(n)
		if err != nil {
			return nil, err
		}
		byCIDR[c], byWG[ip] = n, n
	}
	rows, err := tx.Query(ctx, "select guest_cidr, wg_ip from hosts where guest_cidr is not null or wg_ip is not null")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	held := map[int64]bool{}
	for rows.Next() {
		var c *netip.Prefix
		var ip *netip.Addr
		if err := rows.Scan(&c, &ip); err != nil {
			return nil, err
		}
		if c != nil {
			if n, ok := byCIDR[c.Masked()]; ok {
				held[n] = true
			}
		}
		if ip != nil {
			if n, ok := byWG[*ip]; ok {
				held[n] = true
			}
		}
	}
	return held, rows.Err()
}

// wgKeypair generates a WireGuard key pair, base64 encoded.
func wgKeypair() (priv, pub string, err error) {
	var k [32]byte
	if _, err := rand.Read(k[:]); err != nil {
		return "", "", err
	}
	k[0] &= 248
	k[31] &= 127
	k[31] |= 64
	p, err := curve25519.X25519(k[:], curve25519.Basepoint)
	if err != nil {
		return "", "", err
	}
	return base64.StdEncoding.EncodeToString(k[:]), base64.StdEncoding.EncodeToString(p), nil
}

// --- RPCs ---------------------------------------------------------------

// hostFromPeer is the host id (the verified leaf's CN) and the serial of
// the certificate the peer presented.
func hostFromPeer(ctx context.Context) (uuid.UUID, string, bool) {
	p, ok := peer.FromContext(ctx)
	if !ok {
		return uuid.Nil, "", false
	}
	ti, ok := p.AuthInfo.(credentials.TLSInfo)
	if !ok || len(ti.State.VerifiedChains) == 0 || len(ti.State.VerifiedChains[0]) == 0 {
		return uuid.Nil, "", false
	}
	leaf := ti.State.VerifiedChains[0][0]
	id, err := uuid.Parse(leaf.Subject.CommonName)
	if err != nil || leaf.SerialNumber == nil {
		return uuid.Nil, "", false
	}
	return id, leaf.SerialNumber.String(), true
}

// admit is the check behind Rotate, Session and every heartbeat (DECISIONS
// I-432): a host marked lost or retired is refused, and so is any
// certificate other than the host's current one or the one the last
// rotate replaced (kept until the host connects with the new one).
func admit(state string, certSerial, prevCertSerial *string, serial string) error {
	if state == "lost" || state == "retired" {
		return status.Error(codes.PermissionDenied, "host is "+state)
	}
	if certSerial != nil && *certSerial == serial {
		return nil
	}
	if prevCertSerial != nil && *prevCertSerial == serial {
		return nil
	}
	return status.Error(codes.PermissionDenied, "certificate is not the host's current one")
}

// authHost resolves and admits the calling host.
func (s *Server) authHost(ctx context.Context, rpc string) (*store.Host, string, error) {
	hostID, serial, ok := hostFromPeer(ctx)
	if !ok {
		return nil, "", status.Error(codes.Unauthenticated, "client certificate required")
	}
	h, err := store.GetHost(ctx, s.pool, hostID)
	if err != nil {
		return nil, "", status.Error(codes.PermissionDenied, "unknown host")
	}
	if err := admit(h.State, h.CertSerial, h.PrevCertSerial, serial); err != nil {
		s.log.Warn("host refused", "event", rpc, "host_id", hostID.String(), "state", h.State, "code", status.Code(err).String())
		return nil, "", err
	}
	return h, serial, nil
}

// Register implements the unary registration: one token, one host.
func (s *Server) Register(ctx context.Context, req *hostdv1.RegisterRequest) (*hostdv1.RegisterResponse, error) {
	tok := strings.TrimSpace(req.JoinToken)
	if tok == "" {
		return nil, status.Error(codes.InvalidArgument, "join token required")
	}
	sum := sha256.Sum256([]byte(tok))
	hash := hex.EncodeToString(sum[:])
	var resp *hostdv1.RegisterResponse
	var refused error
	err := db.InTx(ctx, s.pool, func(tx db.Tx) error {
		var h store.Host
		row, err := tx.Query(ctx, "select id, name, registered_at, join_token_expires_at, guest_cidr, wg_ip from hosts where join_token_hash = $1 for update", hash)
		if err != nil {
			return err
		}
		found := row.Next()
		if found {
			if err := row.Scan(&h.ID, &h.Name, &h.RegisteredAt, &h.JoinTokenExpiresAt, &h.GuestCIDR, &h.WGIP); err != nil {
				row.Close()
				return err
			}
		}
		row.Close()
		if !found {
			refused = status.Error(codes.PermissionDenied, "join token invalid")
			return nil
		}
		if h.RegisteredAt != nil {
			refused = status.Error(codes.PermissionDenied, "join token already used")
			return nil
		}
		if h.JoinTokenExpiresAt != nil && time.Now().After(*h.JoinTokenExpiresAt) {
			refused = status.Error(codes.PermissionDenied, "join token expired")
			return nil
		}
		// A host PrepareHub placed on the hub at `host add` keeps its
		// addresses: the edge already routes its guest range and peers
		// its wg address, and a fresh allocation would leave that peer
		// pointing at a range nobody uses. The key pair is always new.
		var cidr netip.Prefix
		var wgIP netip.Addr
		if h.GuestCIDR != nil && h.WGIP != nil {
			cidr, wgIP = *h.GuestCIDR, *h.WGIP
		} else {
			seq, err := nextSlot(ctx, tx)
			if err != nil {
				return err
			}
			if cidr, wgIP, err = allocate(seq); err != nil {
				return err
			}
		}
		wgPriv, wgPub, err := wgKeypair()
		if err != nil {
			return err
		}
		certPEM, keyPEM, serial, err := s.ca.IssueClient(h.ID.String(), pki.HostCertValidity)
		if err != nil {
			return err
		}
		info := req.Info
		if info == nil {
			info = &hostdv1.HostInfo{}
		}
		if _, err := tx.Exec(ctx, `update hosts set registered_at = now(), join_token_hash = null, guest_cidr = $2, wg_ip = $3, wg_pubkey = $4,
			hostname = $5, sku = coalesce(nullif($6, ''), sku), mem_bytes = $7, vcpus = $8, pool_bytes = $9, nixos_system = $10, ch_version = $11,
			cert_serial = $12, prev_cert_serial = null, cert_expires_at = $13, state = 'registering',
			cores = case when $14::int > 0 then $14::int when $8::int > 1 then $8::int / 2 else 0 end,
			arch = $15, provider = `+providerFromOS("$16")+`
			where id = $1`,
			h.ID, cidr, wgIP, wgPub, nilIfEmpty(info.Hostname), info.Sku, int64(info.MemBytes), int32(info.Vcpus), int64(info.PoolBytes), nilIfEmpty(info.NixosSystem), nilIfEmpty(info.ChVersion),
			serial, time.Now().Add(pki.HostCertValidity), int32(info.Cores), nilIfEmpty(cleanArch(info.Arch)), cleanArch(info.Os)); err != nil {
			return err
		}
		if err := NotifyPeers(ctx, tx); err != nil {
			return err
		}
		if onRegisterHostFacts != nil {
			if err := onRegisterHostFacts(ctx, tx, h.ID, info); err != nil {
				return err
			}
		}
		resp = &hostdv1.RegisterResponse{HostId: h.ID.String(), ClientCert: certPEM, ClientKey: keyPEM, GuestCidr: cidr.String(), HostCaPub: s.hostCAPubLine()}
		edgePub, err := store.Setting(ctx, tx, SettingEdgeWGPubkey)
		if err != nil {
			return err
		}
		edgeEndpoint, err := store.Setting(ctx, tx, SettingEdgeWGEndpoint)
		if err != nil {
			return err
		}
		if edgePub != "" && edgeEndpoint != "" {
			resp.WgPrivateKey = wgPriv
			resp.Edge = &hostdv1.WireguardPeer{Endpoint: edgeEndpoint, PublicKey: edgePub, Address: wgIP.String() + "/16", AllowedIps: []string{"10.255.0.0/16"}}
		}
		// Empty when no Loki has been recorded, which the host renders as
		// an empty LOKI_HOST and Fluent Bit reads as "do not ship".
		if resp.LokiUrl, err = store.Setting(ctx, tx, SettingLokiURL); err != nil {
			return err
		}
		_, err = store.Audit(ctx, tx, "host:"+h.ID.String(), "host_register", h.Name, map[string]any{"guest_cidr": cidr.String()})
		return err
	})
	if err != nil {
		s.log.Error("register failed", "event", "register", "err", err.Error())
		return nil, status.Error(codes.Internal, "registration failed")
	}
	if refused != nil {
		s.log.Warn("register refused", "event", "register", "code", status.Code(refused).String())
		return nil, refused
	}
	s.log.Info("host registered", "event", "register", "host_id", resp.HostId)
	return resp, nil
}

// Rotate reissues the certificate of the authenticated host.
func (s *Server) Rotate(ctx context.Context, req *hostdv1.RegisterRequest) (*hostdv1.RegisterResponse, error) {
	h, presented, err := s.authHost(ctx, "rotate")
	if err != nil {
		return nil, err
	}
	certPEM, keyPEM, serial, err := s.ca.IssueClient(h.ID.String(), pki.HostCertValidity)
	if err != nil {
		return nil, status.Error(codes.Internal, "issue failed")
	}
	info := req.Info
	if info == nil {
		info = &hostdv1.HostInfo{}
	}
	// The presented certificate stays valid until the host connects with
	// the new one; the state guard closes the race with mark-lost.
	//
	// A rotate is the only later chance to record what the host now
	// reports: Register runs once per host, because the join token is
	// single use, so an upgraded hostd's physical cores arrive here
	// (DECISIONS I-735). A field the host sends as 0 keeps the recorded
	// value, so an older hostd changes nothing, and a hostd that reports
	// threads but no cores gets the same vcpus / 2 reading Register gives
	// it. mem_bytes and provider follow the same rule (I-1746).
	tag, err := s.pool.Exec(ctx, `update hosts set cert_serial = $2, prev_cert_serial = $4, cert_expires_at = $3,
		vcpus = case when $5::int > 0 then $5::int else hosts.vcpus end,
		cores = case when $6::int > 0 then $6::int when $5::int > 1 then $5::int / 2 else hosts.cores end,
		arch = case when $7 <> '' then $7 else hosts.arch end,
		mem_bytes = case when $8::bigint > 0 then $8::bigint else hosts.mem_bytes end,
		provider = `+providerFromOS("$9")+`
		where id = $1 and state not in ('lost', 'retired')`,
		h.ID, serial, time.Now().Add(pki.HostCertValidity), presented, int32(info.Vcpus), int32(info.Cores), cleanArch(info.Arch), int64(info.MemBytes), cleanArch(info.Os))
	if err != nil {
		return nil, status.Error(codes.Internal, "rotate failed")
	}
	if tag.RowsAffected() == 0 {
		return nil, status.Error(codes.PermissionDenied, "host is no longer active")
	}
	s.log.Info("certificate rotated", "event", "rotate", "host_id", h.ID.String())
	resp := &hostdv1.RegisterResponse{HostId: h.ID.String(), ClientCert: certPEM, ClientKey: keyPEM, HostCaPub: s.hostCAPubLine()}
	if h.GuestCIDR != nil {
		resp.GuestCidr = h.GuestCIDR.String()
	}
	// Rotate is the only later chance to tell a host about a Loki that was
	// recorded after it registered, so it carries the current value too.
	if resp.LokiUrl, err = store.Setting(ctx, s.pool, SettingLokiURL); err != nil {
		s.log.Error("rotate: loki setting", "event", "rotate", "err", err.Error())
		return nil, status.Error(codes.Internal, "rotate failed")
	}
	if onRotateHostFacts != nil {
		if err := onRotateHostFacts(ctx, s.pool, h, info, resp); err != nil {
			s.log.Error("rotate: host facts", "event", "rotate", "err", err.Error())
			return nil, status.Error(codes.Internal, "rotate failed")
		}
	}
	return resp, nil
}

var sessionSeq uint64

// Session is the long-lived stream.
func (s *Server) Session(stream hostdv1.HostService_SessionServer) error {
	ctx := stream.Context()
	h, serial, err := s.authHost(ctx, "stream_connect")
	if err != nil {
		return err
	}
	hostID := h.ID
	if h.PrevCertSerial != nil && h.CertSerial != nil && *h.CertSerial == serial {
		// The rotated certificate reached the host; the old one is done.
		if _, err := s.pool.Exec(ctx, "update hosts set prev_cert_serial = null where id = $1 and cert_serial = $2", hostID, serial); err != nil {
			s.log.Error("clear previous certificate failed", "event", "stream_connect", "host_id", hostID.String(), "err", err.Error())
		}
	}
	log := s.log.With("host_id", hostID.String())
	s.mu.Lock()
	sessionSeq++
	sess := &session{stream: stream, id: sessionSeq}
	s.sessions[hostID] = sess
	s.mu.Unlock()
	s.m.GRPCStreams.Set(float64(s.connectedCount()))
	if _, err := s.pool.Exec(ctx, "insert into host_sessions (host_id, replica_id, since) values ($1, $2, now()) on conflict (host_id) do update set replica_id = excluded.replica_id, since = now()", hostID, s.replicaID); err != nil {
		log.Error("host session record failed", "event", "stream_connect", "err", err.Error())
	}
	log.Info("host connected", "event", "stream_connect")
	defer func() {
		s.mu.Lock()
		if cur := s.sessions[hostID]; cur != nil && cur.id == sess.id {
			delete(s.sessions, hostID)
		}
		s.mu.Unlock()
		s.m.GRPCStreams.Set(float64(s.connectedCount()))
		_, _ = s.pool.Exec(context.Background(), "delete from host_sessions where host_id = $1 and replica_id = $2", hostID, s.replicaID) // best effort at disconnect; Sweep fixes the rest
		log.Info("host disconnected", "event", "stream_disconnect")
	}()
	for {
		msg, err := stream.Recv()
		if err != nil {
			if errors.Is(err, io.EOF) || ctx.Err() != nil {
				return nil
			}
			return err
		}
		switch m := msg.Msg.(type) {
		case *hostdv1.HostMessage_Hello:
			if err := s.onHello(ctx, hostID, m.Hello); err != nil {
				return status.Error(codes.Unavailable, "hello not recorded; reconnect")
			}
		case *hostdv1.HostMessage_Heartbeat:
			// A host marked lost or retired, or whose certificate was
			// superseded, loses an open stream at its next heartbeat.
			if err := s.onHeartbeat(ctx, hostID, serial, m.Heartbeat); err != nil {
				return err
			}
		case *hostdv1.HostMessage_Result:
			if s.handlers.Result != nil {
				s.handlers.Result(ctx, hostID, m.Result)
			}
		case *hostdv1.HostMessage_Samples:
			s.m.SamplesTotal.Inc()
			if s.handlers.Samples != nil {
				s.handlers.Samples(ctx, hostID, m.Samples)
			}
		case *hostdv1.HostMessage_Event:
			ack := true
			if s.handlers.Event != nil {
				ack = s.handlers.Event(ctx, hostID, m.Event)
			}
			if ack {
				_ = s.sendTo(sess, &hostdv1.ApiMessage{Msg: &hostdv1.ApiMessage_Ack{Ack: &hostdv1.Ack{EventId: m.Event.EventId}}}) // the host re-sends unacked events
			}
		case *hostdv1.HostMessage_Log:
			if s.handlers.BuildLog != nil {
				s.handlers.BuildLog(ctx, hostID, m.Log)
			}
		}
	}
}

func (s *Server) connectedCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.sessions)
}

// helloKey carries, in the context the Hello handler gets, the host's
// last heartbeat before this Hello: when the api last heard from it,
// which onHello overwrites (DECISIONS I-645).
type helloKey struct{}

// LastHeardBefore is the host's last_heartbeat_at before the Hello being
// handled, or nil.
func LastHeardBefore(ctx context.Context) *time.Time {
	t, _ := ctx.Value(helloKey{}).(*time.Time)
	return t
}

func (s *Server) onHello(ctx context.Context, hostID uuid.UUID, h *hostdv1.Hello) error {
	// pool_bytes follows the pool as autoextend grows it; a hostd older
	// than I-586 sends 0, which keeps the registered size.
	// pool_unavailable (I-644) is absent from an older hostd, which reads
	// as false: today's behaviour. The previous last_heartbeat_at is read
	// in the same statement, before it is overwritten: the resume needs
	// when the host went quiet (I-645).
	var lastHeard *time.Time
	// features (I-701) is what this hostd can do; an older one sends none,
	// which reads as nothing beyond the commands every hostd takes.
	features := h.Features
	if features == nil {
		features = []string{}
	}
	localAddrs := localaddr.SanitizeList(h.GetLocalAddrs())
	if localAddrs == nil {
		localAddrs = []string{}
	}
	// mem_bytes, vcpus and cores are what the host has at this hostd's
	// start (I-1746): Register ran once, and an appliance given more
	// memory since was listed with what it had then (ENG-244). 0 from an
	// older hostd keeps the recorded figure.
	if err := s.pool.QueryRow(ctx, `update hosts h set state = case when h.state in ('registering','unreachable') then 'ready' else h.state end, free_mem_bytes = $2, pool_free_bytes = $3, pool_bytes = case when $4::bigint > 0 then $4::bigint else h.pool_bytes end, pool_unavailable = $5, features = $6, arch = case when $7 <> '' then $7 else h.arch end, last_heartbeat_at = now(),
		mem_bytes = case when $8::bigint > 0 then $8::bigint else h.mem_bytes end,
		vcpus = case when $9::int > 0 then $9::int else h.vcpus end,
		cores = case when $10::int > 0 then $10::int else h.cores end,
		provider = `+providerFromOS("$11")+`,
		local_addrs = case when h.owner_account_id is not null then $12::text[] else '{}'::text[] end
		from (select id, last_heartbeat_at from hosts where id = $1 for update) prev where h.id = prev.id returning prev.last_heartbeat_at`,
		hostID, int64(h.FreeMemBytes), int64(h.PoolFreeBytes), int64(h.PoolBytes), h.PoolUnavailable, features, cleanArch(h.Arch),
		int64(h.MemBytes), int32(h.Vcpus), int32(h.Cores), cleanArch(h.Os), localAddrs).Scan(&lastHeard); err != nil {
		s.log.Error("hello update failed", "event", "hello", "host_id", hostID.String(), "err", err.Error())
	}
	if onHelloHostFacts != nil {
		if err := onHelloHostFacts(ctx, s.pool, hostID, h); err != nil {
			s.log.Error("hello host facts update failed", "event", "hello", "host_id", hostID.String(), "err", err.Error())
		}
	}
	s.log.Info("hello", "event", "hello", "host_id", hostID.String(), "guests", len(h.Guests), "pool_unavailable", h.PoolUnavailable, "boot_id", h.HostBootId)
	if s.handlers.Hello != nil {
		if err := s.handlers.Hello(context.WithValue(ctx, helloKey{}, lastHeard), hostID, h); err != nil {
			s.log.Error("hello not handled; closing the stream so the host sends it again", "event", "hello", "host_id", hostID.String(), "err", err.Error())
			// The Hello was not taken, so neither is its heartbeat: the
			// resent one must read when the host really went quiet, or a
			// stop asked for during the outage would not count.
			if _, rerr := s.pool.Exec(ctx, "update hosts set last_heartbeat_at = $2 where id = $1", hostID, lastHeard); rerr != nil {
				s.log.Error("last heartbeat not put back after a refused hello", "event", "hello", "host_id", hostID.String(), "err", rerr.Error())
			}
			return err
		}
	}
	return nil
}

// providerFromOS is the SQL for hosts.provider once the host has said
// which operating system it runs, the placeholder p holding hostd's os
// ("" from a hostd older than I-1746). Only a host an account owns is
// changed, and only by what it says: "darwin" is "mac", and a Linux host
// is "metal" unless its row already says "mac". Before, the row kept the
// caller's word at mint, and
// `repose-admin hosts add` said "azure" for every host it made, an own
// Mac included (ENG-173). A host repose runs keeps what the operator
// recorded.
func providerFromOS(p string) string {
	return `case when owner_account_id is null or ` + p + ` = '' then provider
		when ` + p + ` = 'darwin' then 'mac'
		when provider = 'mac' then 'mac'
		else 'metal' end`
}

// cleanArch returns a trimmed CPU architecture identifier ("x86_64",
// "aarch64") or "" for anything else, so a store path or malformed value
// never lands in hosts.arch (ENG-89, DECISIONS I-1448).
func cleanArch(s string) string {
	s = strings.TrimSpace(s)
	if len(s) == 0 || len(s) > 32 {
		return ""
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c < 'a' || c > 'z') && (c < '0' || c > '9') && c != '_' {
			return ""
		}
	}
	return s
}

func (s *Server) onHeartbeat(ctx context.Context, hostID uuid.UUID, serial string, hb *hostdv1.Heartbeat) error {
	var state string
	var certSerial, prevCertSerial *string
	localAddrs := localaddr.SanitizeList(hb.GetLocalAddrs())
	if localAddrs == nil {
		localAddrs = []string{}
	}
	err := s.pool.QueryRow(ctx, `update hosts set free_mem_bytes = $2, pool_free_bytes = $3, load1 = $4, running_guests = $5, draining = $6,
		pool_bytes = case when $7::bigint > 0 then $7::bigint else pool_bytes end, pool_unavailable = $8, session_locked = $9, memory_short = $10, other_programs_bytes = $11,
		local_addrs = case when owner_account_id is not null and 'local_edge' = any(features) then $12::text[] else local_addrs end,
		state = case when state = 'unreachable' then 'ready' when $6 and state = 'ready' then 'draining' when not $6 and state = 'draining' then 'ready' else state end,
		last_heartbeat_at = now() where id = $1 returning state, cert_serial, prev_cert_serial`,
		hostID, int64(hb.FreeMemBytes), int64(hb.PoolFreeBytes), hb.Load1, int32(hb.RunningGuests), hb.Draining, int64(hb.PoolBytes), hb.PoolUnavailable, hb.SessionLocked, hb.MemoryShort, int64(hb.OtherProgramsBytes), localAddrs).Scan(&state, &certSerial, &prevCertSerial)
	if err != nil {
		s.log.Error("heartbeat update failed", "event", "heartbeat", "host_id", hostID.String(), "err", err.Error())
		return nil
	}
	if err := admit(state, certSerial, prevCertSerial, serial); err != nil {
		s.log.Warn("host refused", "event", "heartbeat", "host_id", hostID.String(), "state", state, "code", status.Code(err).String())
		return err
	}
	if s.handlers.Heartbeat != nil {
		s.handlers.Heartbeat(ctx, hostID, hb)
	}
	return nil
}

func (s *Server) sendTo(sess *session, m *hostdv1.ApiMessage) error {
	sess.sendMu.Lock()
	defer sess.sendMu.Unlock()
	return sess.stream.Send(m)
}

// Connected reports whether a host has a stream on this replica.
func (s *Server) Connected(hostID uuid.UUID) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, ok := s.sessions[hostID]
	return ok
}

// Send delivers a command to a connected host. When the host's stream is
// on another replica (host_sessions) the caller retries; with one replica
// that never happens.
func (s *Server) Send(ctx context.Context, hostID uuid.UUID, cmd *hostdv1.Command) error {
	s.mu.Lock()
	sess := s.sessions[hostID]
	s.mu.Unlock()
	if sess == nil {
		return ErrHostNotConnected
	}
	if err := s.sendTo(sess, &hostdv1.ApiMessage{Msg: &hostdv1.ApiMessage_Command{Command: cmd}}); err != nil {
		return fmt.Errorf("%w: %v", ErrHostNotConnected, err)
	}
	s.log.Info("command sent", "event", "command_send", "host_id", hostID.String(), "command_id", cmd.CommandId, "kind", Kind(cmd))
	return nil
}

// Kind names a command.
func Kind(cmd *hostdv1.Command) string {
	switch cmd.Cmd.(type) {
	case *hostdv1.Command_CreateGuest:
		return "CreateGuest"
	case *hostdv1.Command_StartGuest:
		return "StartGuest"
	case *hostdv1.Command_StopGuest:
		return "StopGuest"
	case *hostdv1.Command_DestroyGuest:
		return "DestroyGuest"
	case *hostdv1.Command_ResizeVolume:
		return "ResizeVolume"
	case *hostdv1.Command_Build:
		return "Build"
	case *hostdv1.Command_ApplyConfig:
		return "ApplyConfig"
	case *hostdv1.Command_Snapshot:
		return "Snapshot"
	case *hostdv1.Command_Restore:
		return "Restore"
	case *hostdv1.Command_UpdateSecrets:
		return "UpdateSecrets"
	case *hostdv1.Command_SetPrincipals:
		return "SetPrincipals"
	case *hostdv1.Command_Exec:
		return "Exec"
	case *hostdv1.Command_Drain:
		return "Drain"
	case *hostdv1.Command_AnswerQuestion:
		return "AnswerQuestion"
	case *hostdv1.Command_SayToAgent:
		return "SayToAgent"
	case *hostdv1.Command_PauseGuest:
		return "PauseGuest"
	case *hostdv1.Command_WakeGuest:
		return "WakeGuest"
	case *hostdv1.Command_SetBurst:
		return "SetBurst"
	case *hostdv1.Command_SetTriggers:
		return "SetTriggers"
	case *hostdv1.Command_RunTrigger:
		return "RunTrigger"
	case *hostdv1.Command_WriteTriggerPrompt:
		return "WriteTriggerPrompt"
	case *hostdv1.Command_DeleteSnapshot:
		return "DeleteSnapshot"
	case *hostdv1.Command_RestartHost:
		return "RestartHost"
	case *hostdv1.Command_StartAgent:
		return "StartAgent"
	case *hostdv1.Command_UpdateConnectors:
		return "UpdateConnectors"
	case *hostdv1.Command_SetUpdateHold:
		return "SetUpdateHold"
	case *hostdv1.Command_SetWorkspaceBinary:
		return "SetWorkspaceBinary"
	case *hostdv1.Command_SetLayer:
		return "SetLayer"
	case *hostdv1.Command_SetAgentPacks:
		return "SetAgentPacks"
	case *hostdv1.Command_PrefetchBase:
		return "PrefetchBase"
	case *hostdv1.Command_FreezeGuest:
		return "FreezeGuest"
	case *hostdv1.Command_SetHostFreeze:
		return "SetHostFreeze"
	case *hostdv1.Command_SetHostVoice:
		return "SetHostVoice"
	case *hostdv1.Command_VoiceWarm:
		return "VoiceWarm"
	case *hostdv1.Command_VoiceTranscribe:
		return "VoiceTranscribe"
	case *hostdv1.Command_SyncLocalEdge:
		return "SyncLocalEdge"
	}
	return "unknown"
}

// Sweep marks hosts unreachable after UnreachableAfter of silence, flags
// their projects, and refreshes the hosts-by-state gauge. It returns the
// hosts newly marked.
func (s *Server) Sweep(ctx context.Context) ([]uuid.UUID, error) {
	rows, err := s.pool.Query(ctx, "update hosts set state = 'unreachable' where state in ('ready','draining') and (last_heartbeat_at is null or last_heartbeat_at < now() - $1::interval) returning id", UnreachableAfter.String())
	if err != nil {
		return nil, err
	}
	var marked []uuid.UUID
	for rows.Next() {
		var id uuid.UUID
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return nil, err
		}
		marked = append(marked, id)
	}
	rows.Close()
	for _, id := range marked {
		s.log.Warn("host unreachable", "event", "host_unreachable", "host_id", id.String())
	}
	if _, err := s.pool.Exec(ctx, "update projects set host_unreachable = (select state = 'unreachable' from hosts h where h.id = projects.host_id) where host_id is not null and destroyed_at is null"); err != nil {
		return marked, err
	}
	if _, err := s.pool.Exec(ctx, "delete from host_sessions where host_id in (select id from hosts where state = 'unreachable')"); err != nil {
		return marked, err
	}
	s.refreshGauges(ctx)
	return marked, nil
}

// hostStates is the state check of the hosts table (migration 0001), in the
// order a host moves through it. Every one is published for every host, so a
// state a host is not in reads 0 rather than going absent.
var hostStates = []string{"registering", "ready", "draining", "unreachable", "retired", "lost"}

// refreshGauges publishes the host tables.
//
// The hosts users own are counted apart from the hosts repose runs
// (DECISIONS I-1366). `repose_api_hosts` and `repose_api_host_state`
// describe the fleet an operator is on call for, and every host alert
// reads them: HostUnreachable, HostUnregistered and HostNotInTargets
// would page the owner because a stranger's Mac mini was switched off or
// was never copied into the Prometheus targets, which is not an
// incident and not something the owner can fix. The owner still gets a
// number for them, `repose_api_owned_hosts{state}`, with no alert on it;
// what a user needs to know about their own machine is the dashboard's
// Hosts page and `repose ls`.
func (s *Server) refreshGauges(ctx context.Context) {
	rows, err := s.pool.Query(ctx, "select state, owner_account_id is not null as owned, count(*) from hosts group by state, owned")
	if err != nil {
		return
	}
	counts := map[string]float64{}
	owned := map[string]float64{}
	for rows.Next() {
		var st string
		var isOwned bool
		var n int64
		if err := rows.Scan(&st, &isOwned, &n); err == nil {
			if isOwned {
				owned[st] += float64(n)
			} else {
				counts[st] += float64(n)
			}
		}
	}
	rows.Close()
	for _, st := range hostStates {
		s.m.Hosts.WithLabelValues(st).Set(counts[st])
		s.m.OwnedHosts.WithLabelValues(st).Set(owned[st])
	}
	// Owned hosts by hostd version (DECISIONS I-2065): the rollout's
	// progress. Reset first, so a version nobody runs any more drops out.
	if vrows, err := s.pool.Query(ctx, "select coalesce(hostd_version, 'unknown'), count(*) from hosts where owner_account_id is not null and state in ('ready','draining','unreachable') group by 1"); err == nil {
		s.m.OwnedHostsByHostdVersion.Reset()
		for vrows.Next() {
			var v string
			var n int64
			if vrows.Scan(&v, &n) == nil {
				s.m.OwnedHostsByHostdVersion.WithLabelValues(v).Set(float64(n))
			}
		}
		vrows.Close()
	}
	// The same rows by identity (I-786). A count says two hosts are ready
	// and names neither, so an alert on it cannot name the host that is
	// gone, cannot be compared with the Prometheus targets a human copies
	// to the monitoring server, and cannot be held back per host by an
	// inhibition. The host's own exporters are no answer: a host that was
	// created and never registered has no exporter to scrape.
	byHost, err := s.pool.Query(ctx, "select name, state from hosts where owner_account_id is null")
	if err != nil {
		return
	}
	states := map[string]string{}
	for byHost.Next() {
		var name, st string
		if err := byHost.Scan(&name, &st); err == nil {
			states[name] = st
		}
	}
	byHost.Close()
	for name, cur := range states {
		for _, st := range hostStates {
			v := 0.0
			if st == cur {
				v = 1
			}
			s.m.HostState.WithLabelValues(name, st).Set(v)
		}
	}
}
