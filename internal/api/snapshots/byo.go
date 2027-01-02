package snapshots

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/google/uuid"

	"github.com/heracraft/repose/internal/api/secrets"
	"github.com/heracraft/repose/internal/db"
	hostdv1 "github.com/heracraft/repose/internal/gen/hostd/v1"
	"github.com/heracraft/repose/internal/obs"
)

const (
	// BackendBYOS3 names an account-owned S3-compatible snapshot bucket
	// attached to owned hosts (DECISIONS I-3048).
	BackendBYOS3 = "byo_s3"

	byoAccessKeyAADName = "byo_s3_access_key"
	byoSecretKeyAADName = "byo_s3_secret_key"

	defaultBYOMaxCacheEntries = 512
	defaultBYOProbeTimeout    = 30 * time.Second
)

var (
	// ErrBYOInvalid reports invalid BYO S3 configuration or endpoint input.
	ErrBYOInvalid = errors.New("invalid remote snapshot storage configuration")
	// ErrBYONonPublicAddress reports an SSRF-blocked endpoint or resolved IP.
	ErrBYONonPublicAddress = errors.New("storage endpoint must resolve to a public address")
	// ErrBYORedirect reports an HTTP redirect refused by the SSRF-safe client.
	ErrBYORedirect = errors.New("storage endpoint redirect refused")
	// ErrBYOProbeFailed reports that the live bucket read/write/delete probe failed.
	ErrBYOProbeFailed = errors.New("storage bucket probe failed")
)

var (
	byoBucketRE = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._-]{1,61}[a-zA-Z0-9]$`)
	byoRegionRE = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._-]{0,63}$`)
)

// byoBlockedPrefixes lists reserved ranges that netip does not classify via
// standard predicates: "this network", CGNAT/tailnets, documentation/benchmark
// ranges, NAT64, and Azure wireserver (168.63.129.16).
var byoBlockedPrefixes = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"),
	netip.MustParsePrefix("100.64.0.0/10"),
	netip.MustParsePrefix("192.0.0.0/24"),
	netip.MustParsePrefix("198.18.0.0/15"),
	netip.MustParsePrefix("240.0.0.0/4"),
	netip.MustParsePrefix("168.63.129.16/32"),
	netip.MustParsePrefix("64:ff9b::/96"),
	netip.MustParsePrefix("64:ff9b:1::/48"),
	netip.MustParsePrefix("2001:db8::/32"),
}

// isPublicBYOAddr reports whether ip is safe for the API server to dial when
// connecting to a user-supplied S3-compatible endpoint.
func isPublicBYOAddr(ip netip.Addr) bool {
	ip = ip.Unmap()
	if !ip.IsValid() ||
		ip.IsLoopback() ||
		ip.IsPrivate() ||
		ip.IsLinkLocalUnicast() ||
		ip.IsLinkLocalMulticast() ||
		ip.IsInterfaceLocalMulticast() ||
		ip.IsMulticast() ||
		ip.IsUnspecified() {
		return false
	}
	for _, p := range byoBlockedPrefixes {
		if p.Contains(ip) {
			return false
		}
	}
	return true
}

func checkPublicBYOControl(_, address string, _ syscall.RawConn) error {
	host, _, err := net.SplitHostPort(address)
	if err != nil {
		return err
	}
	ip, err := netip.ParseAddr(host)
	if err != nil {
		return err
	}
	if !isPublicBYOAddr(ip) {
		return ErrBYONonPublicAddress
	}
	return nil
}

// ValidateBYOEndpoint validates a user-supplied custom S3-compatible endpoint
// URL (empty string is allowed and uses AWS S3's default regional endpoint).
// Unless allowPrivateForTest is true, the scheme MUST be https:// and literal
// loopback/private/link-local/CGNAT/reserved hosts are rejected immediately.
func ValidateBYOEndpoint(endpoint string, allowPrivateForTest bool) (string, error) {
	ep := strings.TrimSpace(endpoint)
	if ep == "" {
		return "", nil
	}
	u, err := url.Parse(ep)
	if err != nil {
		return "", fmt.Errorf("%w: invalid endpoint URL", ErrBYOInvalid)
	}
	if u.User != nil {
		return "", fmt.Errorf("%w: endpoint URL must not include credentials", ErrBYOInvalid)
	}
	if u.RawQuery != "" || u.Fragment != "" {
		return "", fmt.Errorf("%w: endpoint URL must not include query parameters or fragments", ErrBYOInvalid)
	}
	scheme := strings.ToLower(u.Scheme)
	if allowPrivateForTest {
		if scheme != "https" && scheme != "http" {
			return "", fmt.Errorf("%w: endpoint scheme must be https", ErrBYOInvalid)
		}
	} else if scheme != "https" {
		return "", fmt.Errorf("%w: endpoint must use https://", ErrBYOInvalid)
	}
	host := u.Hostname()
	if host == "" {
		return "", fmt.Errorf("%w: endpoint host is required", ErrBYOInvalid)
	}
	if !allowPrivateForTest {
		lower := strings.ToLower(strings.TrimSuffix(host, "."))
		if lower == "localhost" || strings.HasSuffix(lower, ".localhost") {
			return "", fmt.Errorf("%w: %w", ErrBYOInvalid, ErrBYONonPublicAddress)
		}
		if ip, perr := netip.ParseAddr(host); perr == nil {
			if !isPublicBYOAddr(ip) {
				return "", fmt.Errorf("%w: %w", ErrBYOInvalid, ErrBYONonPublicAddress)
			}
		}
	}
	return strings.TrimRight(u.String(), "/"), nil
}

// AccessKeyHint returns a masked key hint (last 4 characters prefixed with
// "..."). Keys shorter than 5 characters return "..." so the full key is never
// exposed.
func AccessKeyHint(key string) string {
	k := strings.TrimSpace(key)
	if len(k) <= 4 {
		return "..."
	}
	return "..." + k[len(k)-4:]
}

// BYOStoreConfig is the non-secret view of an account's BYO S3 snapshot store.
type BYOStoreConfig struct {
	ID            uuid.UUID `json:"id"`
	AccountID     uuid.UUID `json:"-"`
	Bucket        string    `json:"bucket"`
	Region        string    `json:"region"`
	Endpoint      string    `json:"endpoint"`
	Prefix        string    `json:"prefix"`
	DisableSSE    bool      `json:"disable_sse"`
	AccessKeyHint string    `json:"access_key_hint"`
	CreatedAt     time.Time `json:"created_at"`
	UpdatedAt     time.Time `json:"updated_at"`
}

// BYOStoreInput is the caller payload for creating or updating a BYO S3 store.
type BYOStoreInput struct {
	Bucket          string
	Region          string
	Endpoint        string
	Prefix          string
	AccessKeyID     string
	SecretAccessKey string
	DisableSSE      bool
}

// ValidateBYOStoreInput trims and validates a BYO S3 store input.
func ValidateBYOStoreInput(in BYOStoreInput, requireCreds, allowPrivateForTest bool) (BYOStoreInput, error) {
	out := BYOStoreInput{
		Bucket:          strings.TrimSpace(in.Bucket),
		Region:          strings.TrimSpace(in.Region),
		Prefix:          strings.Trim(strings.TrimSpace(in.Prefix), "/"),
		AccessKeyID:     strings.TrimSpace(in.AccessKeyID),
		SecretAccessKey: strings.TrimSpace(in.SecretAccessKey),
		DisableSSE:      in.DisableSSE,
	}
	if !byoBucketRE.MatchString(out.Bucket) || strings.Contains(out.Bucket, "..") {
		return BYOStoreInput{}, fmt.Errorf("%w: bucket must be 3 to 63 letters, digits, dots, underscores, or hyphens", ErrBYOInvalid)
	}
	if !byoRegionRE.MatchString(out.Region) {
		return BYOStoreInput{}, fmt.Errorf("%w: region is required", ErrBYOInvalid)
	}
	ep, err := ValidateBYOEndpoint(in.Endpoint, allowPrivateForTest)
	if err != nil {
		return BYOStoreInput{}, err
	}
	out.Endpoint = ep
	if len(out.Prefix) > 256 || strings.Contains(out.Prefix, "..") || strings.ContainsAny(out.Prefix, "\\ \t\r\n") {
		return BYOStoreInput{}, fmt.Errorf("%w: prefix must not contain whitespace, backslashes, or '..'", ErrBYOInvalid)
	}
	hasAK := out.AccessKeyID != ""
	hasSK := out.SecretAccessKey != ""
	if requireCreds && (!hasAK || !hasSK) {
		return BYOStoreInput{}, fmt.Errorf("%w: access_key_id and secret_access_key are required", ErrBYOInvalid)
	}
	if hasAK != hasSK {
		return BYOStoreInput{}, fmt.Errorf("%w: access_key_id and secret_access_key must both be provided", ErrBYOInvalid)
	}
	return out, nil
}

func newBYOHTTPClient(allowPrivateForTest bool) *http.Client {
	baseDialer := &net.Dialer{
		Timeout:   10 * time.Second,
		KeepAlive: 30 * time.Second,
	}
	if !allowPrivateForTest {
		baseDialer.Control = checkPublicBYOControl
	}
	dialCtx := func(ctx context.Context, network, addr string) (net.Conn, error) {
		if allowPrivateForTest {
			return baseDialer.DialContext(ctx, network, addr)
		}
		host, port, err := net.SplitHostPort(addr)
		if err != nil {
			return nil, err
		}
		if ip, perr := netip.ParseAddr(host); perr == nil {
			if !isPublicBYOAddr(ip) {
				return nil, ErrBYONonPublicAddress
			}
			return baseDialer.DialContext(ctx, network, net.JoinHostPort(ip.String(), port))
		}
		ips, err := net.DefaultResolver.LookupIPAddr(ctx, host)
		if err != nil {
			return nil, err
		}
		if len(ips) == 0 {
			return nil, ErrBYONonPublicAddress
		}
		var verified []netip.Addr
		for _, ipa := range ips {
			addrIP, ok := netip.AddrFromSlice(ipa.IP)
			if !ok || !isPublicBYOAddr(addrIP) {
				return nil, ErrBYONonPublicAddress
			}
			verified = append(verified, addrIP.Unmap())
		}
		var lastErr error
		for _, ip := range verified {
			conn, derr := baseDialer.DialContext(ctx, network, net.JoinHostPort(ip.String(), port))
			if derr == nil {
				return conn, nil
			}
			lastErr = derr
		}
		return nil, lastErr
	}
	return &http.Client{
		Timeout: 30 * time.Second,
		Transport: &http.Transport{
			Proxy:               nil,
			DialContext:         dialCtx,
			ForceAttemptHTTP2:   true,
			TLSHandshakeTimeout: 10 * time.Second,
			MaxIdleConns:        16,
			IdleConnTimeout:     90 * time.Second,
		},
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return ErrBYORedirect
		},
	}
}

type byoCacheKey struct {
	storeID       uuid.UUID
	updatedAtNano int64
}

type byoStoreRow struct {
	ID            uuid.UUID
	AccountID     uuid.UUID
	Bucket        string
	Region        string
	Endpoint      string
	Prefix        string
	DisableSSE    bool
	AccessKeyCT   []byte
	SecretKeyCT   []byte
	WrappedDEK    []byte
	DEKVersion    string
	AccessKeyHint string
	CreatedAt     time.Time
	UpdatedAt     time.Time
}

func (r *byoStoreRow) config() *BYOStoreConfig {
	return &BYOStoreConfig{
		ID:            r.ID,
		AccountID:     r.AccountID,
		Bucket:        r.Bucket,
		Region:        r.Region,
		Endpoint:      r.Endpoint,
		Prefix:        r.Prefix,
		DisableSSE:    r.DisableSSE,
		AccessKeyHint: r.AccessKeyHint,
		CreatedAt:     r.CreatedAt,
		UpdatedAt:     r.UpdatedAt,
	}
}

// BYOManager manages account-scoped BYO S3-compatible snapshot stores, seals
// credentials with secrets.Store, probes bucket permissions, and caches opened
// S3BlobStore clients keyed by (storeID, updatedAt) (DECISIONS I-3048).
type BYOManager struct {
	pool *db.Pool
	sec  *secrets.Store
	log  *slog.Logger

	// AllowPrivateEndpointsForTest allows http:// and loopback/private
	// endpoints in Go unit tests ONLY. Never set from environment variables.
	AllowPrivateEndpointsForTest bool
	// MaxCacheEntries bounds the in-memory S3BlobStore cache. Zero uses
	// defaultBYOMaxCacheEntries.
	MaxCacheEntries int

	mu    sync.Mutex
	cache map[byoCacheKey]*S3BlobStore
	order []byoCacheKey
}

// NewBYOManager constructs a BYOManager backed by Postgres and secrets.Store.
func NewBYOManager(pool *db.Pool, sec *secrets.Store, log *slog.Logger) *BYOManager {
	if log == nil {
		log = obs.NewLogger(obs.LogOptions{Component: obs.ComponentAPI, Writer: io.Discard})
	}
	return &BYOManager{
		pool:  pool,
		sec:   sec,
		log:   log.With("component", "api"),
		cache: make(map[byoCacheKey]*S3BlobStore),
	}
}

// Get returns the account's configured BYO S3 store metadata (without secrets),
// or db.ErrNotFound when none is configured.
func (m *BYOManager) Get(ctx context.Context, accountID uuid.UUID) (*BYOStoreConfig, error) {
	row, err := m.loadByAccount(ctx, accountID)
	if err != nil {
		return nil, err
	}
	return row.config(), nil
}

// Upsert validates the store configuration, runs a live multipart write, stat,
// presigned download, and delete probe against the bucket, seals credentials
// with the account's DEK envelope, upserts snapshot_stores, and attaches all
// non-removed owned hosts belonging to accountID.
//
// When updating an existing store, omitting both access_key_id and
// secret_access_key reuses the existing stored credentials.
func (m *BYOManager) Upsert(ctx context.Context, accountID uuid.UUID, in BYOStoreInput) (*BYOStoreConfig, error) {
	if m == nil || m.pool == nil || m.sec == nil {
		return nil, errors.New("byo snapshot storage unavailable")
	}
	existing, err := m.loadByAccount(ctx, accountID)
	if err != nil && !errors.Is(err, db.ErrNotFound) {
		return nil, err
	}
	if errors.Is(err, db.ErrNotFound) {
		existing = nil
	}
	clean, err := ValidateBYOStoreInput(in, existing == nil, m.AllowPrivateEndpointsForTest)
	if err != nil {
		return nil, err
	}
	accessKey := clean.AccessKeyID
	secretKey := clean.SecretAccessKey
	if accessKey == "" && secretKey == "" && existing != nil {
		ak, sk, oerr := m.openCreds(ctx, existing)
		if oerr != nil {
			return nil, fmt.Errorf("open existing storage credentials: %w", oerr)
		}
		accessKey, secretKey = ak, sk
	}
	candidate, err := m.buildStore(ctx, S3Config{
		Bucket:     clean.Bucket,
		Region:     clean.Region,
		Endpoint:   clean.Endpoint,
		Prefix:     clean.Prefix,
		DisableSSE: clean.DisableSSE,
	}, accessKey, secretKey)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrBYOInvalid, err)
	}
	if err := m.Probe(ctx, candidate); err != nil {
		return nil, err
	}
	hint := AccessKeyHint(accessKey)
	var cfg *BYOStoreConfig
	err = db.InTx(ctx, m.pool, func(tx db.Tx) error {
		cts, wrapped, ver, serr := m.sec.SealValues(ctx, tx, accountID.String(), accountID.String(), map[string][]byte{
			byoAccessKeyAADName: []byte(accessKey),
			byoSecretKeyAADName: []byte(secretKey),
		})
		if serr != nil {
			return serr
		}
		var out BYOStoreConfig
		out.AccountID = accountID
		out.Bucket = clean.Bucket
		out.Region = clean.Region
		out.Endpoint = clean.Endpoint
		out.Prefix = clean.Prefix
		out.DisableSSE = clean.DisableSSE
		out.AccessKeyHint = hint
		if qerr := tx.QueryRow(ctx, `
			insert into snapshot_stores (
				account_id, bucket, region, endpoint, prefix, disable_sse,
				access_key_ciphertext, secret_key_ciphertext, wrapped_dek, dek_version, access_key_hint
			) values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11)
			on conflict (account_id) do update
			  set bucket = excluded.bucket,
			      region = excluded.region,
			      endpoint = excluded.endpoint,
			      prefix = excluded.prefix,
			      disable_sse = excluded.disable_sse,
			      access_key_ciphertext = excluded.access_key_ciphertext,
			      secret_key_ciphertext = excluded.secret_key_ciphertext,
			      wrapped_dek = excluded.wrapped_dek,
			      dek_version = excluded.dek_version,
			      access_key_hint = excluded.access_key_hint,
			      updated_at = now()
			returning id, created_at, updated_at`,
			accountID, clean.Bucket, clean.Region, clean.Endpoint, clean.Prefix, clean.DisableSSE,
			cts[byoAccessKeyAADName], cts[byoSecretKeyAADName], wrapped, ver, hint,
		).Scan(&out.ID, &out.CreatedAt, &out.UpdatedAt); qerr != nil {
			return qerr
		}
		if _, uerr := tx.Exec(ctx, `
			update hosts
			   set snapshot_store_id = $1
			 where owner_account_id = $2
			   and state not in ('retired', 'lost')`, out.ID, accountID); uerr != nil {
			return uerr
		}
		cfg = &out
		return nil
	})
	if err != nil {
		return nil, err
	}
	m.evictStore(cfg.ID)
	m.putCache(byoCacheKey{storeID: cfg.ID, updatedAtNano: cfg.UpdatedAt.UTC().UnixNano()}, candidate)
	return cfg, nil
}

// Test loads the account's configured BYO S3 store and runs a live probe
// against the bucket. Returns db.ErrNotFound when unconfigured.
func (m *BYOManager) Test(ctx context.Context, accountID uuid.UUID) error {
	row, err := m.loadByAccount(ctx, accountID)
	if err != nil {
		return err
	}
	st, err := m.openRow(ctx, row)
	if err != nil {
		return err
	}
	return m.Probe(ctx, st)
}

// Delete detaches owned hosts from the account's BYO S3 store and deletes the
// snapshot_stores row. It never deletes objects in the user's bucket.
func (m *BYOManager) Delete(ctx context.Context, accountID uuid.UUID) error {
	var deletedID uuid.UUID
	err := db.InTx(ctx, m.pool, func(tx db.Tx) error {
		var id uuid.UUID
		if err := tx.QueryRow(ctx, `select id from snapshot_stores where account_id = $1 for update`, accountID).Scan(&id); err != nil {
			if db.IsNoRows(err) {
				return nil
			}
			return err
		}
		if _, err := tx.Exec(ctx, `update hosts set snapshot_store_id = null where owner_account_id = $1 and snapshot_store_id = $2`, accountID, id); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `delete from snapshot_stores where id = $1`, id); err != nil {
			return err
		}
		deletedID = id
		return nil
	})
	if err != nil {
		return err
	}
	if deletedID != uuid.Nil {
		m.evictStore(deletedID)
	}
	return nil
}

// OpenBlobStore loads and caches an *S3BlobStore for storeID keyed by
// (storeID, updatedAt) so repeated presign calls avoid repeated KMS unwraps.
func (m *BYOManager) OpenBlobStore(ctx context.Context, storeID uuid.UUID) (*S3BlobStore, error) {
	row, err := m.loadByID(ctx, storeID)
	if err != nil {
		return nil, err
	}
	return m.openRow(ctx, row)
}

// PresignForStore implements hostmgr.BYOPresigner.
func (m *BYOManager) PresignForStore(ctx context.Context, storeID uuid.UUID, req *hostdv1.PresignSnapshotRequest) (*hostdv1.PresignSnapshotResponse, error) {
	st, err := m.OpenBlobStore(ctx, storeID)
	if err != nil {
		if errors.Is(err, db.ErrNotFound) {
			return nil, fmt.Errorf("%w: remote snapshot store not found", ErrBackendUnavailable)
		}
		return nil, err
	}
	return st.Presign(ctx, req)
}

// DeleteInStore implements BYOStoreDeleter.
func (m *BYOManager) DeleteInStore(ctx context.Context, storeID uuid.UUID, blobPath string) error {
	st, err := m.OpenBlobStore(ctx, storeID)
	if err != nil {
		return err
	}
	return st.Delete(ctx, blobPath)
}

// Probe exercises the exact S3 operations used by hostd snapshot upload, stat,
// download, and expiry (multipart UploadInit -> presigned UploadPart PUT ->
// UploadComplete -> HeadObject Stat -> presigned GetObject -> DeleteObject) on
// a temporary `.repose-probe-<uuid>` object and cleans it up.
func (m *BYOManager) Probe(ctx context.Context, st *S3BlobStore) error {
	if st == nil {
		return fmt.Errorf("%w: store is nil", ErrBYOProbeFailed)
	}
	probeCtx, cancel := context.WithTimeout(ctx, defaultBYOProbeTimeout)
	defer cancel()

	probePath := ".repose-probe-" + uuid.NewString()
	payload := []byte("repose-byo-s3-probe\n")
	httpClient := newBYOHTTPClient(m.AllowPrivateEndpointsForTest)

	initResp, err := st.UploadInit(probeCtx, probePath, map[string]string{"repose-probe": "1"})
	if err != nil {
		return wrapProbeErr("create multipart upload", err)
	}
	if len(initResp.PartUrls) == 0 {
		_, _ = st.UploadAbort(context.Background(), probePath, initResp.UploadId)
		return fmt.Errorf("%w: no presigned upload URL returned", ErrBYOProbeFailed)
	}

	putReq, err := http.NewRequestWithContext(probeCtx, http.MethodPut, initResp.PartUrls[0].Url, bytes.NewReader(payload))
	if err != nil {
		_, _ = st.UploadAbort(context.Background(), probePath, initResp.UploadId)
		return wrapProbeErr("build upload request", err)
	}
	putReq.ContentLength = int64(len(payload))
	putResp, err := httpClient.Do(putReq)
	if err != nil {
		_, _ = st.UploadAbort(context.Background(), probePath, initResp.UploadId)
		return wrapProbeErr("upload probe part", err)
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(putResp.Body, 4096))
	_ = putResp.Body.Close()
	if putResp.StatusCode < 200 || putResp.StatusCode >= 300 {
		_, _ = st.UploadAbort(context.Background(), probePath, initResp.UploadId)
		return fmt.Errorf("%w: upload probe part returned HTTP %d", ErrBYOProbeFailed, putResp.StatusCode)
	}
	etag := strings.TrimSpace(putResp.Header.Get("ETag"))
	if etag == "" {
		_, _ = st.UploadAbort(context.Background(), probePath, initResp.UploadId)
		return fmt.Errorf("%w: upload probe part returned empty ETag", ErrBYOProbeFailed)
	}

	if _, err := st.UploadComplete(probeCtx, probePath, initResp.UploadId, []*hostdv1.CompletedPart{
		{PartNumber: 1, Etag: etag},
	}); err != nil {
		_, _ = st.UploadAbort(context.Background(), probePath, initResp.UploadId)
		return wrapProbeErr("complete multipart upload", err)
	}
	deleted := false
	defer func() {
		if !deleted {
			cleanCtx, cleanCancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cleanCancel()
			_ = st.Delete(cleanCtx, probePath)
		}
	}()

	statRes, err := st.Stat(probeCtx, probePath)
	if err != nil {
		return wrapProbeErr("stat probe object", err)
	}
	if !statRes.Exists || statRes.SizeBytes != int64(len(payload)) {
		return fmt.Errorf("%w: stat probe object returned unexpected size %d (exists=%v)", ErrBYOProbeFailed, statRes.SizeBytes, statRes.Exists)
	}

	dlURL, _, _, err := st.PresignDownload(probeCtx, probePath, "")
	if err != nil {
		return wrapProbeErr("presign download", err)
	}
	getReq, err := http.NewRequestWithContext(probeCtx, http.MethodGet, dlURL, nil)
	if err != nil {
		return wrapProbeErr("build download request", err)
	}
	getResp, err := httpClient.Do(getReq)
	if err != nil {
		return wrapProbeErr("download probe object", err)
	}
	gotBody, readErr := io.ReadAll(io.LimitReader(getResp.Body, int64(len(payload)+64)))
	_ = getResp.Body.Close()
	if getResp.StatusCode < 200 || getResp.StatusCode >= 300 {
		return fmt.Errorf("%w: download probe object returned HTTP %d", ErrBYOProbeFailed, getResp.StatusCode)
	}
	if readErr != nil || !bytes.Equal(gotBody, payload) {
		return fmt.Errorf("%w: probe object contents did not match", ErrBYOProbeFailed)
	}

	if err := st.Delete(probeCtx, probePath); err != nil {
		return wrapProbeErr("delete probe object", err)
	}
	deleted = true
	return nil
}

func wrapProbeErr(step string, err error) error {
	if errors.Is(err, ErrBYONonPublicAddress) {
		return fmt.Errorf("%w: %s: %w", ErrBYOProbeFailed, step, ErrBYONonPublicAddress)
	}
	if errors.Is(err, ErrBYORedirect) {
		return fmt.Errorf("%w: %s: %w", ErrBYOProbeFailed, step, ErrBYORedirect)
	}
	return fmt.Errorf("%w: %s failed: %v", ErrBYOProbeFailed, step, err)
}

func (m *BYOManager) openRow(ctx context.Context, row *byoStoreRow) (*S3BlobStore, error) {
	key := byoCacheKey{storeID: row.ID, updatedAtNano: row.UpdatedAt.UTC().UnixNano()}
	if cached := m.getCache(key); cached != nil {
		return cached, nil
	}
	if _, err := ValidateBYOEndpoint(row.Endpoint, m.AllowPrivateEndpointsForTest); err != nil {
		return nil, err
	}
	ak, sk, err := m.openCreds(ctx, row)
	if err != nil {
		return nil, err
	}
	st, err := m.buildStore(ctx, S3Config{
		Bucket:     row.Bucket,
		Region:     row.Region,
		Endpoint:   row.Endpoint,
		Prefix:     row.Prefix,
		DisableSSE: row.DisableSSE,
	}, ak, sk)
	if err != nil {
		return nil, err
	}
	m.putCache(key, st)
	return st, nil
}

func (m *BYOManager) openCreds(ctx context.Context, row *byoStoreRow) (accessKey, secretKey string, err error) {
	akBytes, err := m.sec.OpenValue(ctx, row.WrappedDEK, row.DEKVersion, row.AccountID.String(), byoAccessKeyAADName, row.AccessKeyCT)
	if err != nil {
		return "", "", err
	}
	skBytes, err := m.sec.OpenValue(ctx, row.WrappedDEK, row.DEKVersion, row.AccountID.String(), byoSecretKeyAADName, row.SecretKeyCT)
	if err != nil {
		return "", "", err
	}
	return string(akBytes), string(skBytes), nil
}

func (m *BYOManager) buildStore(ctx context.Context, cfg S3Config, accessKey, secretKey string) (*S3BlobStore, error) {
	return NewS3BlobStoreWithStaticCreds(ctx, cfg, accessKey, secretKey, newBYOHTTPClient(m.AllowPrivateEndpointsForTest))
}

func (m *BYOManager) loadByID(ctx context.Context, storeID uuid.UUID) (*byoStoreRow, error) {
	return m.scanRow(ctx, `select id, account_id, bucket, region, endpoint, prefix, disable_sse,
		access_key_ciphertext, secret_key_ciphertext, wrapped_dek, dek_version, access_key_hint, created_at, updated_at
		from snapshot_stores where id = $1`, storeID)
}

func (m *BYOManager) loadByAccount(ctx context.Context, accountID uuid.UUID) (*byoStoreRow, error) {
	return m.scanRow(ctx, `select id, account_id, bucket, region, endpoint, prefix, disable_sse,
		access_key_ciphertext, secret_key_ciphertext, wrapped_dek, dek_version, access_key_hint, created_at, updated_at
		from snapshot_stores where account_id = $1`, accountID)
}

func (m *BYOManager) scanRow(ctx context.Context, query string, arg any) (*byoStoreRow, error) {
	var r byoStoreRow
	err := m.pool.QueryRow(ctx, query, arg).Scan(
		&r.ID, &r.AccountID, &r.Bucket, &r.Region, &r.Endpoint, &r.Prefix, &r.DisableSSE,
		&r.AccessKeyCT, &r.SecretKeyCT, &r.WrappedDEK, &r.DEKVersion, &r.AccessKeyHint, &r.CreatedAt, &r.UpdatedAt,
	)
	if err != nil {
		if db.IsNoRows(err) {
			return nil, db.ErrNotFound
		}
		return nil, err
	}
	return &r, nil
}

func (m *BYOManager) getCache(k byoCacheKey) *S3BlobStore {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.cache[k]
}

func (m *BYOManager) putCache(k byoCacheKey, st *S3BlobStore) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.cache == nil {
		m.cache = make(map[byoCacheKey]*S3BlobStore)
	}
	if _, exists := m.cache[k]; exists {
		m.cache[k] = st
		return
	}
	capEntries := m.MaxCacheEntries
	if capEntries <= 0 {
		capEntries = defaultBYOMaxCacheEntries
	}
	for len(m.cache) >= capEntries && len(m.order) > 0 {
		oldest := m.order[0]
		m.order = m.order[1:]
		delete(m.cache, oldest)
	}
	m.cache[k] = st
	m.order = append(m.order, k)
}

func (m *BYOManager) evictStore(storeID uuid.UUID) {
	m.mu.Lock()
	defer m.mu.Unlock()
	kept := m.order[:0]
	for _, k := range m.order {
		if k.storeID == storeID {
			delete(m.cache, k)
			continue
		}
		kept = append(kept, k)
	}
	m.order = kept
}
