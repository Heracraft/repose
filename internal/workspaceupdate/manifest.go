// Package workspaceupdate parses, validates, signs, and compares signed
// manifest-workspace.json files used for zero-restart repose-workspace
// binary hot-swaps across cloud Linux, owned Linux, and Mac mini hosts
// (DECISIONS I-2096).
package workspaceupdate

import (
	"crypto/ecdsa"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"regexp"
	"strings"

	"github.com/heracraft/repose/internal/machost"
)

const (
	// ManifestFile is the signed manifest published alongside
	// repose-workspace-linux-{amd64,arm64} in workspace-<version> releases.
	ManifestFile = "manifest-workspace.json"

	// FeatureWorkspaceSwap is advertised in hostd Hello.features and
	// guestd PingResult.features when zero-restart workspace hot-swap is supported.
	FeatureWorkspaceSwap = "workspace_swap"

	// MaxChunkBytes is the hard per-frame data cap for StageWorkspaceBinary
	// (4x below guestd's 1 MiB MaxFrameBytes).
	MaxChunkBytes = 256 * 1024

	// MaxBinaryBytes bounds the staged repose-workspace binary size.
	MaxBinaryBytes = 64 << 20
)

// ReleasePubKeyPEM reuses the single repo-pinned ECDSA release public key
// enforced by test/supplychain.
const ReleasePubKeyPEM = machost.ReleasePubKeyPEM

// Asset is one architecture's downloadable Linux binary and its hex SHA-256.
type Asset struct {
	URL    string `json:"url"`
	SHA256 string `json:"sha256"`
}

// Manifest is manifest-workspace.json carrying both Linux guest architectures
// (amd64 for x86_64 hosts, arm64 for aarch64 Linux and Apple Silicon Mac mini
// hosts) signed by the release key over SignedText.
type Manifest struct {
	Version string `json:"version"`
	Arches  struct {
		AMD64 Asset `json:"amd64"`
		ARM64 Asset `json:"arm64"`
	} `json:"arches"`
	Signature string `json:"signature"`
}

var (
	hexSHARe  = regexp.MustCompile(`^[0-9a-f]{64}$`)
	versionRe = regexp.MustCompile(`^[0-9]+(\.[0-9]+)*$`)
)

// ValidVersion reports whether v is a dotted numeric release version.
func ValidVersion(v string) bool {
	return versionRe.MatchString(v)
}

// ValidSHA256 reports whether s is a 64-char lower-case hex SHA-256 digest.
func ValidSHA256(s string) bool {
	return hexSHARe.MatchString(s)
}

// CompareVersions compares two dotted numeric versions (-1, 0, 1).
func CompareVersions(a, b string) int {
	return machost.CompareVersions(a, b)
}

// SignedText returns the exact canonical text covered by Signature.
func (m Manifest) SignedText() string {
	return fmt.Sprintf(
		"repose-workspace-manifest v1\nversion %s\namd64 %s %s\narm64 %s %s\n",
		m.Version,
		m.Arches.AMD64.SHA256, m.Arches.AMD64.URL,
		m.Arches.ARM64.SHA256, m.Arches.ARM64.URL,
	)
}

// AssetForHostArch resolves the Linux guest binary for hostinfo.Arch()
// ("x86_64" -> amd64, "aarch64" -> arm64, covering both Linux arm64 and
// Mac mini darwin/arm64 hosts whose guests are always linux/arm64).
func (m Manifest) AssetForHostArch(hostArch string) (arch string, asset Asset, err error) {
	switch strings.ToLower(strings.TrimSpace(hostArch)) {
	case "x86_64", "amd64":
		return "amd64", m.Arches.AMD64, nil
	case "aarch64", "arm64":
		return "arm64", m.Arches.ARM64, nil
	default:
		return "", Asset{}, fmt.Errorf("workspace manifest: unsupported host arch %q", hostArch)
	}
}

// Sign signs m with an ECDSA private key and populates m.Signature.
func Sign(m Manifest, priv *ecdsa.PrivateKey) (Manifest, error) {
	if err := validateUnsigned(m); err != nil {
		return Manifest{}, err
	}
	if priv == nil {
		return Manifest{}, errors.New("workspace manifest: nil signing key")
	}
	sum := sha256.Sum256([]byte(m.SignedText()))
	sig, err := ecdsa.SignASN1(rand.Reader, priv, sum[:])
	if err != nil {
		return Manifest{}, fmt.Errorf("workspace manifest: sign: %w", err)
	}
	m.Signature = base64.StdEncoding.EncodeToString(sig)
	return m, nil
}

// ParseManifest unmarshals b and verifies its ECDSA signature against pubPEM
// (defaulting to ReleasePubKeyPEM when pubPEM is empty).
func ParseManifest(b []byte, pubPEM string) (Manifest, error) {
	var m Manifest
	if err := json.Unmarshal(b, &m); err != nil {
		return Manifest{}, fmt.Errorf("workspace manifest: %w", err)
	}
	if err := validateUnsigned(m); err != nil {
		return Manifest{}, err
	}
	if strings.TrimSpace(pubPEM) == "" {
		pubPEM = ReleasePubKeyPEM
	}
	sig, err := base64.StdEncoding.DecodeString(m.Signature)
	if err != nil {
		return Manifest{}, errors.New("workspace manifest: bad signature encoding")
	}
	pub, err := parsePub(pubPEM)
	if err != nil {
		return Manifest{}, err
	}
	sum := sha256.Sum256([]byte(m.SignedText()))
	if !ecdsa.VerifyASN1(pub, sum[:], sig) {
		return Manifest{}, errors.New("workspace manifest: signature verification failed")
	}
	return m, nil
}

func validateUnsigned(m Manifest) error {
	if !ValidVersion(m.Version) {
		return fmt.Errorf("workspace manifest: invalid version %q", m.Version)
	}
	for name, a := range map[string]Asset{"amd64": m.Arches.AMD64, "arm64": m.Arches.ARM64} {
		if !ValidSHA256(a.SHA256) {
			return fmt.Errorf("workspace manifest: invalid %s sha256", name)
		}
		if (!strings.HasPrefix(a.URL, "https://") && !strings.HasPrefix(a.URL, "http://")) || strings.ContainsAny(a.URL, " \t\r\n") {
			return fmt.Errorf("workspace manifest: invalid %s url", name)
		}
	}
	return nil
}

func parsePub(s string) (*ecdsa.PublicKey, error) {
	blk, _ := pem.Decode([]byte(s))
	if blk == nil {
		return nil, errors.New("workspace release key: no PEM block")
	}
	k, err := x509.ParsePKIXPublicKey(blk.Bytes)
	if err != nil {
		return nil, fmt.Errorf("workspace release key: %w", err)
	}
	pub, ok := k.(*ecdsa.PublicKey)
	if !ok {
		return nil, errors.New("workspace release key: not ECDSA")
	}
	return pub, nil
}
