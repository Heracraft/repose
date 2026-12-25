// Package layer is the signed core layer: everything repose ships into a
// machine as one version, replaced while the machine runs (DECISIONS
// I-2686). It holds what the host, the guest and the release pipeline
// share: the manifest and its signature, the pack a host sends, and the
// words on the updater's port. The updater itself is
// internal/layer/updater. docs/interfaces/guest-layer.md is the contract.
package layer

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
	"path"
	"regexp"
	"strings"

	"github.com/heracraft/repose/internal/machost"
)

const (
	// Format is what this build's updater can carry out. A manifest that
	// asks for more is refused with updater_too_old, never half understood.
	Format = 1

	// MaxManifestBytes and MaxLayerBytes bound what a signed file may ask
	// of a machine: a mistake in the pipeline must not fill a disk.
	MaxManifestBytes = 4 << 20
	MaxLayerBytes    = 1 << 30
	maxFiles         = 8192

	signingContext = "repose-layer-manifest v1\n"
)

// nextPubKeyPEM is the second trusted key, made offline by the owner and
// kept off every machine: with two keys in every updater and host from the
// first release, a lost or leaked key is replaced by signing with the
// other (DECISIONS I-2686; docs/ops/RELEASE.md, "The release signing key").
// `layer-release -trusted` fails without it.
const nextPubKeyPEM = `-----BEGIN PUBLIC KEY-----
MFkwEwYHKoZIzj0CAQYIKoZIzj0DAQcDQgAETXGXWZ0LMHF4VrtKlNgqDMf+U1pN
Hbum4q15gN42i/ErIzVgyOYciGOYHN9FjZ7mDAvVtxDCV3y1takzXfNYug==
-----END PUBLIC KEY-----`

// labKeyB64 is a third key, set with -ldflags -X in lab builds alone.
// test/supplychain refuses a workflow or script of ours that sets it.
var labKeyB64 string

// TrustedKeys is the key set this build accepts a manifest from.
func TrustedKeys() []string {
	keys := []string{machost.ReleasePubKeyPEM}
	if nextPubKeyPEM != "" {
		keys = append(keys, nextPubKeyPEM)
	}
	if labKeyB64 != "" {
		keys = append(keys, "-----BEGIN PUBLIC KEY-----\n"+labKeyB64+"\n-----END PUBLIC KEY-----")
	}
	return keys
}

// ReleaseReady says whether both release keys are in this build.
func ReleaseReady() error {
	if nextPubKeyPEM == "" {
		return errors.New("the second release key is not in internal/layer/manifest.go")
	}
	return nil
}

// File is one path the layer owns. Paths under /etc become plain files in
// the machine, since units must survive `systemctl disable` and containers
// mount /etc; all others become links into the layer.
type File struct {
	Path string `json:"path"`
	SHA  string `json:"sha,omitempty"`
	Link string `json:"link,omitempty"`
	Mode uint32 `json:"mode"`
	Size int64  `json:"size,omitempty"`
	// Keep marks a file whose user edit wins over ours.
	Keep bool `json:"keep,omitempty"`
}

// Plain reports whether the file is copied into place.
func (f File) Plain() bool { return strings.HasPrefix(f.Path, "/etc/") }

// Same reports whether two files have the same content, whatever the path.
func (f File) Same(g File) bool { return f.SHA == g.SHA && f.Link == g.Link && f.Mode == g.Mode }

// How a unit takes a new version in.
const (
	// HowRestart: a restart loses nothing a person would miss.
	HowRestart = "restart"
	// HowDaemon: the Workspace daemon. It is replaced only when it says
	// that nothing is lost (guest-layer.md, "Busy").
	HowDaemon = "daemon"
	// HowHandover: `systemctl reload` puts the new process in place of the old
	// one, which ends what it has open. Where that fails, a restart.
	HowHandover = "handover"
	// HowReload: `systemctl reload`; no process is replaced.
	HowReload = "reload"
	// HowNone: only enabled or disabled; a change waits for its next start.
	HowNone = "none"
)

// Unit is a systemd unit the layer acts on.
type Unit struct {
	Name string `json:"name"`
	How  string `json:"how"`
	// Exe is the path of the unit's program. What the unit runs is read
	// from the process, so an update that was cut short is seen.
	Exe string `json:"exe,omitempty"`
	// Watch lists the paths whose change needs the action.
	Watch  []string `json:"watch,omitempty"`
	Enable bool     `json:"enable,omitempty"`
	// Check is a program that must agree before the unit is touched, as
	// `sshd -t`: some daemons end when they reload a file they cannot read.
	Check []string `json:"check,omitempty"`
}

// Manifest is manifest.json of a layer. The signature covers its bytes.
type Manifest struct {
	Format  int    `json:"format"`
	Version string `json:"version"`
	Arch    string `json:"arch"` // amd64 or arm64
	// Holder is true when this version's Workspace daemon can take over
	// agents that run under a holder. Going back to a version without it
	// ends them first (guest-layer.md, "Agents on the way back").
	Holder bool `json:"holder,omitempty"`
	// Features are the words of what a machine on this version can do, for
	// the api and the web to ask before they use it (DECISIONS I-2686). They
	// are read from the signed file, never from a machine.
	Features []string `json:"features,omitempty"`
	Files    []File   `json:"files"`
	Units    []Unit   `json:"units"`
}

// ByPath indexes the files.
func (m *Manifest) ByPath() map[string]File {
	o := make(map[string]File, len(m.Files))
	for _, f := range m.Files {
		o[f.Path] = f
	}
	return o
}

var (
	versionRe = regexp.MustCompile(`^[0-9]+(\.[0-9]+)*$`)
	featureRe = regexp.MustCompile(`^[a-z][a-z0-9_]{1,39}$`)
	shaRe     = regexp.MustCompile(`^[0-9a-f]{64}$`)
	unitRe    = regexp.MustCompile(`^[A-Za-z0-9@_.-]+\.(service|socket|timer|path)$`)
)

// ValidVersion is a dotted numeric version of at most 64 bytes.
func ValidVersion(v string) bool { return len(v) <= 64 && versionRe.MatchString(v) }

// ValidSHA is a lower-case hex SHA-256.
func ValidSHA(s string) bool { return shaRe.MatchString(s) }

// Check is the shape every manifest has before it is signed or used.
func (m *Manifest) Check() error {
	if m.Format < 1 {
		return errors.New("layer manifest: no format")
	}
	if !ValidVersion(m.Version) {
		return fmt.Errorf("layer manifest: version %q", m.Version)
	}
	if m.Arch != "amd64" && m.Arch != "arm64" {
		return fmt.Errorf("layer manifest: arch %q", m.Arch)
	}
	if len(m.Files) == 0 || len(m.Files) > maxFiles {
		return fmt.Errorf("layer manifest: %d files", len(m.Files))
	}
	for _, w := range m.Features {
		if !featureRe.MatchString(w) || len(m.Features) > 64 {
			return fmt.Errorf("layer manifest: feature %q", w)
		}
	}
	var total int64
	seen := map[string]bool{}
	for _, f := range m.Files {
		if err := checkPath(f.Path); err != nil {
			return err
		}
		if seen[f.Path] {
			return fmt.Errorf("layer manifest: %s is listed twice", f.Path)
		}
		seen[f.Path] = true
		if (f.SHA == "") == (f.Link == "") {
			return fmt.Errorf("layer manifest: %s needs a sha or a link", f.Path)
		}
		if f.SHA != "" && !ValidSHA(f.SHA) {
			return fmt.Errorf("layer manifest: %s has a bad sha", f.Path)
		}
		if f.Mode&^0o777 != 0 || f.Size < 0 || (f.Keep && !f.Plain()) {
			return fmt.Errorf("layer manifest: %s has a bad mode, size or keep", f.Path)
		}
		total += f.Size
	}
	if total > MaxLayerBytes {
		return fmt.Errorf("layer manifest: %d bytes in all", total)
	}
	for _, u := range m.Units {
		if !unitRe.MatchString(u.Name) || strings.HasPrefix(u.Name, OwnPrefix) {
			return fmt.Errorf("layer manifest: unit %q", u.Name)
		}
		switch u.How {
		case HowRestart, HowDaemon, HowHandover:
			if !seen[u.Exe] {
				return fmt.Errorf("layer manifest: %s has no program in the layer", u.Name)
			}
		case HowReload, HowNone:
		default:
			return fmt.Errorf("layer manifest: %s: how %q", u.Name, u.How)
		}
		if len(u.Check) > 0 && !path.IsAbs(u.Check[0]) {
			return fmt.Errorf("layer manifest: %s: check %q", u.Name, u.Check[0])
		}
		for _, w := range u.Watch {
			if !seen[w] {
				return fmt.Errorf("layer manifest: %s watches %s, which is not in the layer", u.Name, w)
			}
		}
	}
	return nil
}

// OwnPrefix is how the updater's own units start. They are never part of
// a release: each updater carries its own (DECISIONS I-2686).
const OwnPrefix = "repose-layer"

func checkPath(p string) error {
	ok := path.Clean(p) == p && !strings.ContainsAny(p, "\x00\n") &&
		(strings.HasPrefix(p, "/usr/local/") || strings.HasPrefix(p, "/etc/"))
	if !ok || strings.HasPrefix(path.Base(p), OwnPrefix) && strings.HasPrefix(p, "/etc/") {
		return fmt.Errorf("layer manifest: path %q", p)
	}
	return nil
}

func signedSum(raw []byte) [32]byte {
	return sha256.Sum256(append([]byte(signingContext), raw...))
}

// Sign returns the detached signature of a manifest's bytes.
func Sign(raw []byte, key *ecdsa.PrivateKey) (string, error) {
	if _, err := parse(raw); err != nil {
		return "", err
	}
	sum := signedSum(raw)
	sig, err := ecdsa.SignASN1(rand.Reader, key, sum[:])
	if err != nil {
		return "", err
	}
	return base64.StdEncoding.EncodeToString(sig), nil
}

// ErrSignature is a manifest no trusted key signed.
var ErrSignature = errors.New("layer manifest: no trusted key signed it")

// Verify reads a manifest whose signature one of keys made. Nothing in a
// manifest that fails is used.
func Verify(raw []byte, sig string, keys []string) (*Manifest, error) {
	if len(raw) > MaxManifestBytes {
		return nil, errors.New("layer manifest: too large")
	}
	der, err := base64.StdEncoding.DecodeString(strings.TrimSpace(sig))
	if err != nil {
		return nil, ErrSignature
	}
	sum := signedSum(raw)
	for _, k := range keys {
		pub, err := parsePub(k)
		if err != nil {
			return nil, err
		}
		if ecdsa.VerifyASN1(pub, sum[:], der) {
			return parse(raw)
		}
	}
	return nil, ErrSignature
}

// ErrFormat is a manifest made for a newer program than this one.
var ErrFormat = errors.New("layer manifest: format")

func parse(raw []byte) (*Manifest, error) {
	m := &Manifest{}
	if err := json.Unmarshal(raw, m); err != nil {
		return nil, fmt.Errorf("layer manifest: %w", err)
	}
	// Before anything else: a newer format may use words this program lacks, and
	// "too new for me" is another answer than "broken".
	if m.Format > Format {
		return nil, fmt.Errorf("%w %d", ErrFormat, m.Format)
	}
	return m, m.Check()
}

func parsePub(s string) (*ecdsa.PublicKey, error) {
	blk, _ := pem.Decode([]byte(s))
	if blk == nil {
		return nil, errors.New("layer key: no PEM block")
	}
	k, err := x509.ParsePKIXPublicKey(blk.Bytes)
	if err != nil {
		return nil, fmt.Errorf("layer key: %w", err)
	}
	pub, ok := k.(*ecdsa.PublicKey)
	if !ok {
		return nil, errors.New("layer key: not ECDSA")
	}
	return pub, nil
}

// ValidFeature is a feature word's shape.
func ValidFeature(w string) bool { return featureRe.MatchString(w) }
