package park

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// HostKey is the Sealer of an x86 host its user owns: one 256-bit wrapping
// key that never leaves the machine, so a frozen machine wakes with no
// network and with repose's service down (DECISIONS I-2721). The key is
// kept as a systemd credential. On a host with a TPM 2.0 it is sealed to
// that chip as well as to systemd's own key, so a disk taken out of the
// server does not open it. Without one, systemd's key on the same disk is
// all there is, and whoever has the disk has the key: Kind says which.
//
// No PCR is bound: a firmware or Secure Boot update must not cost a
// machine its memory.
type HostKey struct {
	Path string
	// InUse reports whether a save on this host was wrapped by key id. A
	// key in use is never replaced.
	InUse func(id string) bool
	// Run runs systemd-creds with in on its stdin; nil runs it (tests).
	Run func(ctx context.Context, in []byte, args ...string) ([]byte, error)
	// HasTPM reports a TPM 2.0 the kernel drives; nil asks the kernel.
	// HasTPMTools reports the library systemd-creds reaches it with; nil
	// looks for it.
	HasTPM, HasTPMTools func() bool

	mu   sync.Mutex
	key  []byte
	file keyFile
	kind atomic.Pointer[string] // read while a slow TPM holds mu
	// refused is a TPM that was reached and did not take a key.
	refused atomic.Bool
	// wrapped is a key this hostd has used. A save's record is written
	// after its key was wrapped, so InUse cannot speak for the last one:
	// the key then stays until the next start.
	wrapped bool
}

// Where a host's key is kept.
const (
	KindTPM  = "tpm"
	KindDisk = "disk"
)

type keyFile struct {
	Kind       string `json:"kind"`
	ID         string `json:"id"`
	Credential []byte `json:"credential"`
}

// ErrKeyReplaced is an unwrap under a key this host no longer has. The
// save can never be read.
var ErrKeyReplaced = errors.New("wrapped under a key this host no longer has")

const (
	hostKeyName    = "repose-park-wrap"
	hostKeyTimeout = 30 * time.Second
)

func (h *HostKey) creds(ctx context.Context, in []byte, args ...string) ([]byte, error) {
	if h.Run != nil {
		return h.Run(ctx, in, args...)
	}
	ctx, cancel := context.WithTimeout(ctx, hostKeyTimeout)
	defer cancel()
	c := exec.CommandContext(ctx, "systemd-creds", args...)
	c.Stdin = bytes.NewReader(in)
	var errb bytes.Buffer
	c.Stderr = &errb
	out, err := c.Output()
	if err != nil {
		msg := strings.TrimSpace(errb.String())
		return nil, fmt.Errorf("systemd-creds %s: %w: %s", args[0], err, msg[:min(len(msg), 200)])
	}
	return out, nil
}

func (h *HostKey) hasTPM() bool {
	if h.HasTPM != nil {
		return h.HasTPM()
	}
	b, err := os.ReadFile("/sys/class/tpm/tpm0/tpm_version_major")
	return err == nil && strings.TrimSpace(string(b)) == "2"
}

func (h *HostKey) hasTPMTools() bool {
	if h.HasTPMTools != nil {
		return h.HasTPMTools()
	}
	// Ubuntu's server image has some of them: systemd-creds needs all.
	for _, part := range []string{"esys", "rc", "mu", "tcti-device"} {
		if m, _ := filepath.Glob("/usr/lib/*/libtss2-" + part + ".so*"); len(m) == 0 { // a constant pattern
			return false
		}
	}
	return true
}

func (h *HostKey) inUse(id string) bool { return h.InUse == nil || h.InUse(id) }

// load reads the key, or makes it. A key that no save needs is made anew
// when it cannot be read any more (a TPM that was cleared).
func (h *HostKey) load(ctx context.Context) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.key != nil {
		return h.move(ctx)
	}
	b, err := os.ReadFile(h.Path)
	if errors.Is(err, os.ErrNotExist) {
		return h.make(ctx)
	}
	if err != nil {
		return err
	}
	var f keyFile
	if err := json.Unmarshal(b, &f); err != nil || f.ID == "" {
		// Half a file cannot be: it is renamed into place. Whose saves it
		// opened is unknown, so it stays for somebody to look at.
		return errors.New("the host's key file is not one repose wrote")
	}
	key, err := h.creds(ctx, f.Credential, "decrypt", "--name="+hostKeyName, "-", "-")
	if err == nil && idOf(f.Kind, key) != f.ID {
		err = errors.New("the host's key does not match its file")
	}
	switch {
	case err != nil && h.inUse(f.ID):
		return err
	case err != nil:
		return h.make(ctx)
	}
	h.set(key, f)
	return h.move(ctx)
}

// move makes a new key in the TPM for a host whose key is on the disk,
// once the TPM can be reached and while no save needs the old one. mu is
// held. A TPM that does not take it leaves the old key in place.
func (h *HostKey) move(ctx context.Context) error {
	if !h.movable() || h.wrapped || h.inUse(h.file.ID) {
		return nil
	}
	old, oldFile := h.key, h.file
	err := h.make(ctx)
	if err != nil {
		h.set(old, oldFile)
	}
	return err
}

func (h *HostKey) movable() bool {
	return h.Kind() == KindDisk && h.hasTPM() && h.hasTPMTools() && !h.refused.Load()
}

// Waits reports a key on the disk of a host with a TPM that repose has not
// been able to try: its library is missing, or came a moment ago.
func (h *HostKey) Waits() bool {
	return h.Kind() == KindDisk && h.hasTPM() && !h.refused.Load()
}

// tpmPCRs are the registers a key is bound to, tried in turn. None is
// right: any other changes with the firmware. systemd 252 (Debian 12) seals
// to none and cannot open it again, so register 23 is the second try: the
// boot writes nothing to it.
var tpmPCRs = []string{"", "23"}

// seal encrypts key where kind says.
func (h *HostKey) seal(ctx context.Context, kind string, key []byte) (cred []byte, err error) {
	if kind == KindDisk {
		return h.sealWith(ctx, key, "--with-key=host")
	}
	for _, pcrs := range tpmPCRs {
		if cred, err = h.sealWith(ctx, key, "--with-key=host+tpm2", "--tpm2-pcrs="+pcrs); err == nil {
			return cred, nil
		}
	}
	return nil, err
}

// sealWith encrypts key and reads it back: a TPM that seals and cannot
// unseal would cost every machine its memory.
func (h *HostKey) sealWith(ctx context.Context, key []byte, opts ...string) ([]byte, error) {
	cred, err := h.creds(ctx, key, append(append([]string{"encrypt", "--name=" + hostKeyName}, opts...), "-", "-")...)
	if err != nil {
		return nil, err
	}
	back, err := h.creds(ctx, cred, "decrypt", "--name="+hostKeyName, "-", "-")
	if err != nil {
		return nil, err
	}
	if !bytes.Equal(back, key) {
		return nil, errors.New("the host's key does not read back")
	}
	return cred, nil
}

func (h *HostKey) make(ctx context.Context) error {
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		return err
	}
	kind := KindDisk
	var cred []byte
	var err error
	if h.hasTPM() && h.hasTPMTools() {
		cred, err = h.seal(ctx, KindTPM, key)
		if err == nil {
			kind = KindTPM
		} else if ctx.Err() == nil {
			h.refused.Store(true)
		}
	}
	if kind == KindDisk {
		if cred, err = h.seal(ctx, KindDisk, key); err != nil {
			return err
		}
	}
	f := keyFile{Kind: kind, ID: idOf(kind, key), Credential: cred}
	b, err := json.Marshal(f)
	if err != nil {
		return err
	}
	if err := writeKeyFile(h.Path, b); err != nil {
		return err
	}
	h.set(key, f)
	return nil
}

func (h *HostKey) set(key []byte, f keyFile) {
	h.key, h.file = key, f
	h.kind.Store(&f.Kind)
}

func writeKeyFile(path string, b []byte) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".park-key-*") // 0600
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(f.Name()) }() // gone after the rename
	if _, err := f.Write(b); err != nil {
		_ = f.Close() // the write error is the one reported
		return err
	}
	if err := errors.Join(f.Sync(), f.Close()); err != nil {
		return err
	}
	if err := os.Rename(f.Name(), path); err != nil {
		return err
	}
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer func() { _ = d.Close() }() // read-only handle for the fsync
	return d.Sync()
}

func idOf(kind string, key []byte) string {
	s := sha256.Sum256(append([]byte("repose-park-host-key-id\x00"), key...))
	return kind + "-" + hex.EncodeToString(s[:8])
}

// Kind is where the key is kept, "" while it is not loaded.
func (h *HostKey) Kind() string {
	if k := h.kind.Load(); k != nil {
		return *k
	}
	return ""
}

// Ready implements Sealer.
func (h *HostKey) Ready() error { return h.load(context.Background()) }

// Refresh implements Sealer.
func (h *HostKey) Refresh(ctx context.Context) error { return h.load(ctx) }

func (h *HostKey) gcm(ctx context.Context, wrap bool) (cipher.AEAD, string, error) {
	if err := h.load(ctx); err != nil {
		return nil, "", err // a key that is there and did not open is tried again
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.wrapped = h.wrapped || wrap
	blk, err := aes.NewCipher(h.key)
	if err != nil {
		return nil, "", err
	}
	g, err := cipher.NewGCM(blk)
	return g, h.file.ID, err
}

// Wrap implements Sealer.
func (h *HostKey) Wrap(key []byte) ([]byte, string, error) {
	g, id, err := h.gcm(context.Background(), true)
	if err != nil {
		return nil, "", err
	}
	nonce := make([]byte, g.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return nil, "", err
	}
	return g.Seal(nonce, nonce, key, []byte(id)), id, nil
}

// Unwrap implements Sealer.
func (h *HostKey) Unwrap(ctx context.Context, wrapped []byte, keyID string) ([]byte, error) {
	g, id, err := h.gcm(ctx, false)
	if err != nil {
		return nil, err
	}
	if id != keyID {
		return nil, ErrKeyReplaced
	}
	if len(wrapped) < g.NonceSize() {
		return nil, errors.New("the wrapped key is too short")
	}
	return g.Open(nil, wrapped[:g.NonceSize()], wrapped[g.NonceSize():], []byte(id))
}
