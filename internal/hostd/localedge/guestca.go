package localedge

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/pem"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/heracraft/repose/internal/ca/sshca"
)

// keyPair holds an Ed25519 private key persisted in hostd's state directory.
type keyPair struct {
	signer ssh.Signer
	pub    string
}

func loadOrCreateKey(path string) (*keyPair, error) {
	if raw, err := os.ReadFile(path); err == nil {
		s, err := ssh.ParsePrivateKey(raw)
		if err == nil {
			return &keyPair{signer: s, pub: strings.TrimSpace(string(ssh.MarshalAuthorizedKey(s.PublicKey())))}, nil
		}
	}
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return nil, fmt.Errorf("generate ed25519 key: %w", err)
	}
	block, err := ssh.MarshalPrivateKey(priv, "")
	if err != nil {
		return nil, fmt.Errorf("marshal openssh key: %w", err)
	}
	pemBytes := pem.EncodeToMemory(block)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, pemBytes, 0o600); err != nil {
		return nil, err
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return nil, err
	}
	s, err := ssh.NewSignerFromKey(priv)
	if err != nil {
		return nil, err
	}
	return &keyPair{signer: s, pub: strings.TrimSpace(string(ssh.MarshalAuthorizedKey(s.PublicKey())))}, nil
}

// localGuestCA is the host-local Ed25519 SSH User CA that only this owned
// host's guests trust (appended as a second line in /run/repose/user_ca.pub).
// It never holds global User CA privilege and is never trusted by fleet hosts
// or any other owned host (DECISIONS I-3041).
type localGuestCA struct {
	ca     *sshca.Key
	client ssh.Signer
	serial atomic.Uint64
}

func loadOrCreateGuestCA(stateDir string) (*localGuestCA, error) {
	caPath := filepath.Join(stateDir, "local_guest_ca")
	kp, err := loadOrCreateKey(caPath)
	if err != nil {
		return nil, fmt.Errorf("local guest CA: %w", err)
	}
	raw, err := os.ReadFile(caPath)
	if err != nil {
		return nil, err
	}
	caKey, err := sshca.Load(raw)
	if err != nil {
		return nil, fmt.Errorf("load local guest CA: %w", err)
	}
	// Ephemeral per-process client key certified for 5 minutes per guest dial.
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return nil, err
	}
	clientSigner, err := ssh.NewSignerFromKey(priv)
	if err != nil {
		return nil, err
	}
	_ = kp
	return &localGuestCA{ca: caKey, client: clientSigner}, nil
}

func (c *localGuestCA) PublicLine() string {
	if c == nil || c.ca == nil {
		return ""
	}
	return strings.TrimSpace(c.ca.PublicLine())
}

// SignGuestSigner mints a 5-minute SSH user certificate signed by this host's
// local Guest CA for one project, preserving the guest sshd's independent
// AuthorizedPrincipalsFile check on projectID.
func (c *localGuestCA) SignGuestSigner(projectID, ownerID, handle string, now time.Time) (ssh.Signer, error) {
	cert, err := c.ca.SignUser(sshca.UserCert{
		PublicKey:   c.client.PublicKey(),
		KeyID:       ownerID + ":" + handle + ":via-local-edge",
		Principals:  []string{projectID},
		Serial:      c.serial.Add(1),
		ValidAfter:  now.Add(-time.Minute),
		ValidBefore: now.Add(sshca.GatewayCertTTL),
	})
	if err != nil {
		return nil, err
	}
	return ssh.NewCertSigner(cert, c.client)
}

// AppendUserCA appends localCAPub as a second line to baseUserCAPub when not
// already present. OpenSSH TrustedUserCAKeys reads one key per line.
func AppendUserCA(baseUserCAPub, localCAPub string) string {
	base := strings.TrimSpace(baseUserCAPub)
	local := strings.TrimSpace(localCAPub)
	if local == "" {
		return baseUserCAPub
	}
	if base == "" {
		return local + "\n"
	}
	for _, line := range strings.Split(base, "\n") {
		if strings.TrimSpace(line) == local {
			return base + "\n"
		}
	}
	return base + "\n" + local + "\n"
}
