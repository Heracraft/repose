package keys

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

const (
	fileRSAWrapBits = 3072
	fileRSASignBits = 2048
	initLockName    = ".init.lock"
	currentLinkName = "current"
	initLockTimeout = 10 * time.Second
	initLockStale   = 60 * time.Second
)

// FileOptions configures the local per-purpose PEM file key backend.
type FileOptions struct {
	// Primary optionally selects the primary key by basename (e.g.
	// "20261217T120000Z-a1b2c3d4.pem"), canonical version ("file:a1b2c3d4"),
	// or bare 8-hex key id. When empty, a "current" symlink in the purpose
	// directory wins; otherwise the lexicographically newest .pem file wins.
	Primary string
	// AutoInit defaults to false (fail closed on an empty or missing key
	// directory). When true, an empty directory initializes one RSA key
	// atomically using O_CREAT|O_EXCL to prevent multi-container key-split races.
	AutoInit bool
}

// InitResult reports what InitDir did for one key purpose directory.
type InitResult struct {
	Purpose string
	Dir     string
	File    string
	Version string
	Created bool
}

type loadedPEMKey struct {
	file    string
	id      string // 8 lowercase hex chars of SHA-256(SPKI DER)
	version string // "file:" + id
	priv    *rsa.PrivateKey
}

// InitDir initializes per-purpose subdirectories under baseDir (all four
// purposes when purposes is empty). Any directory that already holds a .pem
// key is left untouched. Safe across concurrent containers via O_CREAT|O_EXCL.
func InitDir(baseDir string, purposes ...string) ([]InitResult, error) {
	if strings.TrimSpace(baseDir) == "" {
		return nil, errors.New("keys: key directory is required")
	}
	if len(purposes) == 0 {
		purposes = AllPurposes
	}
	if err := os.MkdirAll(baseDir, 0o700); err != nil {
		return nil, fmt.Errorf("keys: create %s: %w", baseDir, err)
	}
	out := make([]InitResult, 0, len(purposes))
	for _, p := range purposes {
		dir, err := PurposeDir(baseDir, p)
		if err != nil {
			return nil, err
		}
		bits := fileRSAWrapBits
		if p == PurposeOIDC {
			bits = fileRSASignBits
		}
		res, err := InitPurposeDir(dir, bits)
		if err != nil {
			return nil, fmt.Errorf("keys: init %s: %w", p, err)
		}
		res.Purpose = p
		out = append(out, res)
	}
	return out, nil
}

// InitPurposeDir initializes one purpose directory if it has no .pem files.
// Uses an O_CREAT|O_EXCL lock file plus O_CREAT|O_EXCL 0600 key creation so
// racing containers on a shared Docker volume converge on a single key.
func InitPurposeDir(dir string, bits int) (InitResult, error) {
	if strings.TrimSpace(dir) == "" {
		return InitResult{}, errors.New("keys: purpose directory is empty")
	}
	if bits < 2048 {
		bits = fileRSAWrapBits
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return InitResult{}, fmt.Errorf("create %s: %w", dir, err)
	}
	// Fast path: already initialized.
	if existing, err := listPEMFiles(dir); err == nil && len(existing) > 0 {
		k, err := loadPrimaryKey(dir, "")
		if err != nil {
			return InitResult{}, err
		}
		return InitResult{Dir: dir, File: k.file, Version: k.version, Created: false}, nil
	}

	lockPath := filepath.Join(dir, initLockName)
	deadline := time.Now().Add(initLockTimeout)
	for {
		lf, err := os.OpenFile(lockPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if err == nil {
			_ = lf.Close()
			defer func() { _ = os.Remove(lockPath) }()
			// Re-check inside the critical section.
			if existing, lerr := listPEMFiles(dir); lerr == nil && len(existing) > 0 {
				k, kerr := loadPrimaryKey(dir, "")
				if kerr != nil {
					return InitResult{}, kerr
				}
				return InitResult{Dir: dir, File: k.file, Version: k.version, Created: false}, nil
			}
			k, cerr := createPEMKeyFile(dir, bits)
			if cerr != nil {
				return InitResult{}, cerr
			}
			return InitResult{Dir: dir, File: k.file, Version: k.version, Created: true}, nil
		}
		if !errors.Is(err, os.ErrExist) {
			return InitResult{}, fmt.Errorf("lock %s: %w", lockPath, err)
		}
		if info, serr := os.Stat(lockPath); serr == nil && time.Since(info.ModTime()) > initLockStale {
			return InitResult{}, fmt.Errorf("stale init lock %s (older than %s); inspect and remove manually", lockPath, initLockStale)
		}
		if existing, lerr := listPEMFiles(dir); lerr == nil && len(existing) > 0 {
			k, kerr := loadPrimaryKey(dir, "")
			if kerr == nil {
				return InitResult{Dir: dir, File: k.file, Version: k.version, Created: false}, nil
			}
		}
		if time.Now().After(deadline) {
			return InitResult{}, fmt.Errorf("timed out waiting for concurrent key initialization in %s", dir)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func createPEMKeyFile(dir string, bits int) (*loadedPEMKey, error) {
	priv, err := rsa.GenerateKey(rand.Reader, bits)
	if err != nil {
		return nil, fmt.Errorf("generate rsa key: %w", err)
	}
	id, err := rsaPublicKeyID(&priv.PublicKey)
	if err != nil {
		return nil, err
	}
	der, err := x509.MarshalPKCS8PrivateKey(priv)
	if err != nil {
		return nil, fmt.Errorf("marshal pkcs8 key: %w", err)
	}
	pemBytes := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})
	Wipe(der)

	name := fmt.Sprintf("%s-%s.pem", time.Now().UTC().Format("20060102T150405Z"), id)
	fullPath := filepath.Join(dir, name)
	f, err := os.OpenFile(fullPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		Wipe(pemBytes)
		return nil, fmt.Errorf("create key file %s: %w", fullPath, err)
	}
	_, werr := f.Write(pemBytes)
	Wipe(pemBytes)
	serr := f.Sync()
	cerr := f.Close()
	if werr != nil {
		_ = os.Remove(fullPath)
		return nil, fmt.Errorf("write key file %s: %w", fullPath, werr)
	}
	if serr != nil {
		return nil, fmt.Errorf("sync key file %s: %w", fullPath, serr)
	}
	if cerr != nil {
		return nil, fmt.Errorf("close key file %s: %w", fullPath, cerr)
	}
	return &loadedPEMKey{
		file:    name,
		id:      id,
		version: PrefixFile + id,
		priv:    priv,
	}, nil
}

func rsaPublicKeyID(pub *rsa.PublicKey) (string, error) {
	spki, err := x509.MarshalPKIXPublicKey(pub)
	if err != nil {
		return "", fmt.Errorf("marshal public key: %w", err)
	}
	sum := sha256.Sum256(spki)
	return hex.EncodeToString(sum[:4]), nil
}

func listPEMFiles(dir string) ([]string, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var names []string
	for _, e := range entries {
		name := e.Name()
		if strings.HasPrefix(name, ".") || name == currentLinkName {
			continue
		}
		if e.IsDir() || !strings.HasSuffix(name, ".pem") {
			continue
		}
		names = append(names, name)
	}
	sort.Strings(names)
	return names, nil
}

func readPEMPrivateKey(path string) (*loadedPEMKey, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	defer Wipe(raw)
	blk, _ := pem.Decode(raw)
	if blk == nil {
		return nil, fmt.Errorf("%s: no PEM block", path)
	}
	defer Wipe(blk.Bytes)
	var priv *rsa.PrivateKey
	if k, err := x509.ParsePKCS8PrivateKey(blk.Bytes); err == nil {
		rk, ok := k.(*rsa.PrivateKey)
		if !ok {
			return nil, fmt.Errorf("%s: key is not RSA", path)
		}
		priv = rk
	} else if rk, err2 := x509.ParsePKCS1PrivateKey(blk.Bytes); err2 == nil {
		priv = rk
	} else {
		return nil, fmt.Errorf("%s: parse private key: %w", path, err)
	}
	if priv.N.BitLen() < 2048 {
		return nil, fmt.Errorf("%s: RSA key too small (%d bits)", path, priv.N.BitLen())
	}
	id, err := rsaPublicKeyID(&priv.PublicKey)
	if err != nil {
		return nil, err
	}
	return &loadedPEMKey{
		file:    filepath.Base(path),
		id:      id,
		version: PrefixFile + id,
		priv:    priv,
	}, nil
}

func loadKeyDir(dir, primaryHint string) (primary *loadedPEMKey, all []*loadedPEMKey, byID map[string]*loadedPEMKey, err error) {
	names, err := listPEMFiles(dir)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, nil, nil, fmt.Errorf("keys: key directory %s does not exist (run `repose-admin keys init --dir <KEY_FILE_DIR>` or set KEY_FILE_AUTO_INIT=1)", dir)
		}
		return nil, nil, nil, fmt.Errorf("keys: read %s: %w", dir, err)
	}
	if len(names) == 0 {
		return nil, nil, nil, fmt.Errorf("keys: no .pem keys in %s (run `repose-admin keys init --dir <KEY_FILE_DIR>` or set KEY_FILE_AUTO_INIT=1)", dir)
	}
	byID = make(map[string]*loadedPEMKey, len(names))
	byFile := make(map[string]*loadedPEMKey, len(names))
	for _, name := range names {
		k, err := readPEMPrivateKey(filepath.Join(dir, name))
		if err != nil {
			return nil, nil, nil, err
		}
		if prev, dup := byID[k.id]; dup {
			return nil, nil, nil, fmt.Errorf("keys: duplicate key id %s in %s (%s and %s)", k.id, dir, prev.file, k.file)
		}
		all = append(all, k)
		byID[k.id] = k
		byFile[k.file] = k
	}

	// Deterministic primary selection:
	// 1. Explicit KEY_FILE_PRIMARY (basename, "file:<id>", or bare "<id>").
	if hint := strings.TrimSpace(primaryHint); hint != "" {
		if k, ok := byFile[hint]; ok {
			return k, all, byID, nil
		}
		norm := strings.TrimPrefix(hint, PrefixFile)
		if k, ok := byID[norm]; ok {
			return k, all, byID, nil
		}
		return nil, nil, nil, fmt.Errorf("keys: configured primary key %q not found in %s", hint, dir)
	}

	// 2. "current" symlink inside dir (must stay inside dir).
	linkPath := filepath.Join(dir, currentLinkName)
	if fi, serr := os.Lstat(linkPath); serr == nil {
		if fi.Mode()&os.ModeSymlink == 0 {
			return nil, nil, nil, fmt.Errorf("keys: %s must be a symlink to a .pem file", linkPath)
		}
		target, rerr := os.Readlink(linkPath)
		if rerr != nil {
			return nil, nil, nil, fmt.Errorf("keys: readlink %s: %w", linkPath, rerr)
		}
		absDir, _ := filepath.Abs(dir)
		resolved := target
		if !filepath.IsAbs(resolved) {
			resolved = filepath.Join(absDir, target)
		}
		resolved = filepath.Clean(resolved)
		if filepath.Dir(resolved) != absDir {
			return nil, nil, nil, fmt.Errorf("keys: symlink %s target escapes %s", linkPath, dir)
		}
		k, ok := byFile[filepath.Base(resolved)]
		if !ok {
			return nil, nil, nil, fmt.Errorf("keys: symlink %s points to missing or non-.pem file %q", linkPath, filepath.Base(resolved))
		}
		return k, all, byID, nil
	} else if !errors.Is(serr, fs.ErrNotExist) {
		return nil, nil, nil, fmt.Errorf("keys: stat %s: %w", linkPath, serr)
	}

	// 3. Lexicographically newest .pem filename.
	return all[len(all)-1], all, byID, nil
}

func loadPrimaryKey(dir, primaryHint string) (*loadedPEMKey, error) {
	p, _, _, err := loadKeyDir(dir, primaryHint)
	return p, err
}

// FileWrapper implements Wrapper and PublicWrapper backed by RSA PEM files in
// one isolated purpose directory (e.g. <KEY_FILE_DIR>/dek, /park, /connector).
// All older .pem files in the directory remain readable for Unwrap.
type FileWrapper struct {
	dir     string
	primary *loadedPEMKey
	byID    map[string]*loadedPEMKey
	mu      sync.RWMutex
}

// NewFileWrapper loads RSA wrapping keys from purposeDir. When opts.AutoInit
// is false (the default), an empty or missing directory fails closed.
func NewFileWrapper(purposeDir string, opts FileOptions) (*FileWrapper, error) {
	if strings.TrimSpace(purposeDir) == "" {
		return nil, errors.New("keys: file key directory is required")
	}
	if opts.AutoInit {
		if _, err := InitPurposeDir(purposeDir, fileRSAWrapBits); err != nil {
			return nil, err
		}
	}
	primary, _, byID, err := loadKeyDir(purposeDir, opts.Primary)
	if err != nil {
		return nil, err
	}
	return &FileWrapper{dir: purposeDir, primary: primary, byID: byID}, nil
}

// CurrentVersion returns the primary key's canonical "file:<sha256-8hex>" version.
func (f *FileWrapper) CurrentVersion(context.Context) (string, error) {
	f.mu.RLock()
	defer f.mu.RUnlock()
	return f.primary.version, nil
}

// PublicKey returns the primary RSA public key and canonical version.
func (f *FileWrapper) PublicKey(context.Context) (*rsa.PublicKey, string, error) {
	f.mu.RLock()
	defer f.mu.RUnlock()
	return &f.primary.priv.PublicKey, f.primary.version, nil
}

// Wrap encrypts plaintext with RSA-OAEP-SHA256 under the primary key.
func (f *FileWrapper) Wrap(_ context.Context, plaintext []byte) ([]byte, string, error) {
	f.mu.RLock()
	p := f.primary
	f.mu.RUnlock()
	wrapped, err := rsa.EncryptOAEP(sha256.New(), rand.Reader, &p.priv.PublicKey, plaintext, nil)
	if err != nil {
		return nil, "", fmt.Errorf("keys: file wrap: %w", err)
	}
	return wrapped, p.version, nil
}

// Unwrap decrypts ciphertext wrapped under any loaded "file:<sha256-8hex>" key
// in this purpose directory.
func (f *FileWrapper) Unwrap(_ context.Context, wrapped []byte, version string) ([]byte, error) {
	prefix, id := SplitVersion(version)
	if prefix != BackendFile || id == "" {
		return nil, fmt.Errorf("keys: file backend cannot unwrap version %q", version)
	}
	f.mu.RLock()
	k, ok := f.byID[id]
	f.mu.RUnlock()
	if !ok {
		return nil, fmt.Errorf("keys: file key %q not found in %s", version, f.dir)
	}
	plain, err := rsa.DecryptOAEP(sha256.New(), nil, k.priv, wrapped, nil)
	if err != nil {
		return nil, fmt.Errorf("keys: file unwrap (%s): %w", version, err)
	}
	return plain, nil
}

// FileSigner implements Signer backed by RSA PEM files in <KEY_FILE_DIR>/oidc.
// Every .pem key in the directory is published in PublicKeys for zero-downtime
// rotation; Sign always uses the deterministic primary key.
type FileSigner struct {
	dir     string
	primary *loadedPEMKey
	all     []*loadedPEMKey
	mu      sync.RWMutex
}

// NewFileSigner loads OIDC RSA signing keys from purposeDir.
func NewFileSigner(purposeDir string, opts FileOptions) (*FileSigner, error) {
	if strings.TrimSpace(purposeDir) == "" {
		return nil, errors.New("keys: file oidc key directory is required")
	}
	if opts.AutoInit {
		if _, err := InitPurposeDir(purposeDir, fileRSASignBits); err != nil {
			return nil, err
		}
	}
	primary, all, _, err := loadKeyDir(purposeDir, opts.Primary)
	if err != nil {
		return nil, err
	}
	return &FileSigner{dir: purposeDir, primary: primary, all: all}, nil
}

// PublicKeys returns every RSA public key in the oidc directory, primary first.
func (s *FileSigner) PublicKeys(context.Context) ([]PublicSignKey, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]PublicSignKey, 0, len(s.all))
	out = append(out, PublicSignKey{KID: s.primary.version, Pub: &s.primary.priv.PublicKey})
	for _, k := range s.all {
		if k.id == s.primary.id {
			continue
		}
		out = append(out, PublicSignKey{KID: k.version, Pub: &k.priv.PublicKey})
	}
	return out, nil
}

// CurrentKID returns the primary signing key's canonical "file:<sha256-8hex>" kid.
func (s *FileSigner) CurrentKID(context.Context) (string, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.primary.version, nil
}

// Sign signs a 32-byte SHA-256 digest with the primary RSA key (RS256).
func (s *FileSigner) Sign(_ context.Context, digest []byte) (string, []byte, error) {
	if len(digest) != sha256.Size {
		return "", nil, fmt.Errorf("keys: expected %d-byte sha256 digest, got %d", sha256.Size, len(digest))
	}
	s.mu.RLock()
	p := s.primary
	s.mu.RUnlock()
	sig, err := rsa.SignPKCS1v15(rand.Reader, p.priv, crypto.SHA256, digest)
	if err != nil {
		return "", nil, fmt.Errorf("keys: file sign: %w", err)
	}
	return p.version, sig, nil
}
