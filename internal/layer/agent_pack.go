package layer

import (
	"archive/tar"
	"bytes"
	"crypto/ecdsa"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/klauspost/compress/zstd"
)

const (
	// AgentPackFormat is the manifest format this build's updater understands
	// for per-agent packs (DECISIONS I-2777).
	AgentPackFormat = 1

	// MaxAgentPackBytes bounds the total unpacked bytes of one signed agent pack.
	MaxAgentPackBytes = 1 << 30
	maxAgentPackFiles = 8192

	agentSigningContext = "repose-agent-pack v1\n"
)

var (
	agentVersionRe = regexp.MustCompile(`^[0-9][0-9A-Za-z.+-]{0,63}$`)
	agentEnvKeyRe  = regexp.MustCompile(`^[A-Z][A-Z0-9_]{0,63}$`)
)

// CanonicalAgents lists the six agent CLIs that can be updated independently
// via signed per-agent packs (DECISIONS I-2777).
var CanonicalAgents = []string{"claude", "codex", "agy", "gemini", "opencode", "pi"}

// ValidAgentName reports whether name is one of the six canonical agent CLIs.
func ValidAgentName(name string) bool { return slices.Contains(CanonicalAgents, name) }

// ValidAgentVersion reports whether v is a safe upstream agent version string
// (e.g. "2.1.358", "0.180.0", "1.6.5-rc1").
func ValidAgentVersion(v string) bool { return len(v) <= 64 && agentVersionRe.MatchString(v) }

// AgentFile is one entry relative to an agent pack's version directory.
type AgentFile struct {
	Path string `json:"path"`
	SHA  string `json:"sha,omitempty"`
	Link string `json:"link,omitempty"`
	Mode uint32 `json:"mode"`
	Size int64  `json:"size,omitempty"`
}

// AgentManifest is agent-manifest.json inside a signed per-agent pack.
// Its signature covers the raw bytes with agentSigningContext so a core-layer
// signature cannot be replayed as an agent pack or vice versa.
type AgentManifest struct {
	Format     int               `json:"format"`
	Agent      string            `json:"agent"`
	Version    string            `json:"version"`
	Arch       string            `json:"arch"` // amd64 or arm64
	Entrypoint string            `json:"entrypoint"`
	Runtime    string            `json:"runtime,omitempty"` // "" (native) or "node"
	Env        map[string]string `json:"env,omitempty"`
	Selfcheck  []string          `json:"selfcheck,omitempty"`
	Files      []AgentFile       `json:"files"`
}

// Check validates every field of an AgentManifest before signing or applying.
func (m *AgentManifest) Check() error {
	if m.Format < 1 {
		return errors.New("agent manifest: no format")
	}
	if !ValidAgentName(m.Agent) {
		return fmt.Errorf("agent manifest: agent %q", m.Agent)
	}
	if !ValidAgentVersion(m.Version) {
		return fmt.Errorf("agent manifest: version %q", m.Version)
	}
	if m.Arch != "amd64" && m.Arch != "arm64" {
		return fmt.Errorf("agent manifest: arch %q", m.Arch)
	}
	if err := checkAgentRelPath(m.Entrypoint); err != nil {
		return fmt.Errorf("agent manifest: entrypoint: %w", err)
	}
	if m.Runtime != "" && m.Runtime != "node" {
		return fmt.Errorf("agent manifest: runtime %q", m.Runtime)
	}
	for k, v := range m.Env {
		if !agentEnvKeyRe.MatchString(k) || strings.ContainsAny(v, "\x00\r\n") {
			return fmt.Errorf("agent manifest: env %q", k)
		}
	}
	for _, arg := range m.Selfcheck {
		if strings.ContainsAny(arg, "\x00\r\n") {
			return fmt.Errorf("agent manifest: selfcheck arg %q", arg)
		}
	}
	if len(m.Files) == 0 || len(m.Files) > maxAgentPackFiles {
		return fmt.Errorf("agent manifest: %d files", len(m.Files))
	}
	var total int64
	seen := map[string]bool{}
	for _, f := range m.Files {
		if err := checkAgentRelPath(f.Path); err != nil {
			return fmt.Errorf("agent manifest: %w", err)
		}
		if seen[f.Path] {
			return fmt.Errorf("agent manifest: %s is listed twice", f.Path)
		}
		seen[f.Path] = true
		if (f.SHA == "") == (f.Link == "") {
			return fmt.Errorf("agent manifest: %s needs a sha or a link", f.Path)
		}
		if f.SHA != "" && !ValidSHA(f.SHA) {
			return fmt.Errorf("agent manifest: %s has a bad sha", f.Path)
		}
		if f.Link != "" {
			if strings.HasPrefix(f.Link, "/") || strings.ContainsAny(f.Link, "\x00\n") {
				return fmt.Errorf("agent manifest: %s has unsafe link %q", f.Path, f.Link)
			}
			resolved := path.Clean(path.Join(path.Dir(f.Path), f.Link))
			if resolved == "." || resolved == ".." || strings.HasPrefix(resolved, "../") {
				return fmt.Errorf("agent manifest: %s link %q escapes pack", f.Path, f.Link)
			}
		}
		if f.Mode&^0o777 != 0 || f.Size < 0 {
			return fmt.Errorf("agent manifest: %s has a bad mode or size", f.Path)
		}
		total += f.Size
	}
	if !seen[m.Entrypoint] {
		return fmt.Errorf("agent manifest: entrypoint %s is not among files", m.Entrypoint)
	}
	if total > MaxAgentPackBytes {
		return fmt.Errorf("agent manifest: %d bytes in all", total)
	}
	return nil
}

func checkAgentRelPath(p string) error {
	if p == "" || strings.HasPrefix(p, "/") || strings.ContainsAny(p, "\x00\n\\") {
		return fmt.Errorf("path %q", p)
	}
	c := path.Clean(p)
	if c != p || c == "." || c == ".." || strings.HasPrefix(c, "../") {
		return fmt.Errorf("path %q", p)
	}
	return nil
}

func signedAgentSum(raw []byte) [32]byte {
	return sha256.Sum256(append([]byte(agentSigningContext), raw...))
}

// SignAgent signs an AgentManifest's JSON bytes with key.
func SignAgent(raw []byte, key *ecdsa.PrivateKey) (string, error) {
	if _, err := parseAgentManifest(raw); err != nil {
		return "", err
	}
	sum := signedAgentSum(raw)
	sig, err := ecdsa.SignASN1(rand.Reader, key, sum[:])
	if err != nil {
		return "", err
	}
	return base64.StdEncoding.EncodeToString(sig), nil
}

// VerifyAgent checks that one of keys signed raw under agentSigningContext.
func VerifyAgent(raw []byte, sig string, keys []string) (*AgentManifest, error) {
	if len(raw) > MaxManifestBytes {
		return nil, errors.New("agent manifest: too large")
	}
	der, err := base64.StdEncoding.DecodeString(strings.TrimSpace(sig))
	if err != nil {
		return nil, ErrSignature
	}
	sum := signedAgentSum(raw)
	for _, k := range keys {
		pub, err := parsePub(k)
		if err != nil {
			return nil, err
		}
		if ecdsa.VerifyASN1(pub, sum[:], der) {
			return parseAgentManifest(raw)
		}
	}
	return nil, ErrSignature
}

func parseAgentManifest(raw []byte) (*AgentManifest, error) {
	m := &AgentManifest{}
	if err := json.Unmarshal(raw, m); err != nil {
		return nil, fmt.Errorf("agent manifest: %w", err)
	}
	if m.Format > AgentPackFormat {
		return nil, fmt.Errorf("%w %d", ErrFormat, m.Format)
	}
	return m, m.Check()
}

// AgentRelease is a verified agent pack directory on disk: agent-manifest.json,
// agent-manifest.sig, and blobs/<sha256>.
type AgentRelease struct {
	Dir      string
	Raw      []byte
	Sig      string
	Manifest *AgentManifest
}

// BuildAgentRelease creates a signed per-agent release directory from dir.
func BuildAgentRelease(dir, out string, m AgentManifest, key *ecdsa.PrivateKey) (*AgentRelease, error) {
	if err := os.MkdirAll(filepath.Join(out, "blobs"), 0o755); err != nil {
		return nil, err
	}
	var rels []string
	err := filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		rel, err := filepath.Rel(dir, p)
		if err != nil {
			return err
		}
		rels = append(rels, filepath.ToSlash(rel))
		return nil
	})
	if err != nil {
		return nil, err
	}
	slices.Sort(rels)
	m.Format = AgentPackFormat
	m.Files = nil
	for _, rel := range rels {
		f, err := addAgentFile(dir, out, rel)
		if err != nil {
			return nil, err
		}
		m.Files = append(m.Files, f)
	}
	if err := m.Check(); err != nil {
		return nil, err
	}
	raw, err := json.MarshalIndent(&m, "", " ")
	if err != nil {
		return nil, err
	}
	sig, err := SignAgent(raw, key)
	if err != nil {
		return nil, err
	}
	if err := errors.Join(
		os.WriteFile(filepath.Join(out, "agent-manifest.sig"), []byte(sig), 0o644),
		os.WriteFile(filepath.Join(out, "agent-manifest.json"), raw, 0o644),
	); err != nil {
		return nil, err
	}
	return &AgentRelease{Dir: out, Raw: raw, Sig: sig, Manifest: &m}, nil
}

func addAgentFile(dir, out, rel string) (AgentFile, error) {
	at := filepath.Join(dir, filepath.FromSlash(rel))
	f := AgentFile{Path: rel}
	st, err := os.Lstat(at)
	if err != nil {
		return f, err
	}
	if st.Mode()&os.ModeSymlink != 0 {
		f.Mode = 0o777
		f.Link, err = os.Readlink(at)
		return f, err
	}
	if !st.Mode().IsRegular() {
		return f, fmt.Errorf("%s is neither a file nor a link", rel)
	}
	f.Mode, f.Size = uint32(st.Mode().Perm()), st.Size()
	in, err := os.Open(at)
	if err != nil {
		return f, err
	}
	defer func() { _ = in.Close() }()
	tmp, err := os.CreateTemp(filepath.Join(out, "blobs"), ".new-")
	if err != nil {
		return f, err
	}
	h := sha256.New()
	_, err = io.Copy(io.MultiWriter(tmp, h), in)
	if err = errors.Join(err, tmp.Chmod(0o644), tmp.Close()); err != nil {
		_ = os.Remove(tmp.Name())
		return f, err
	}
	f.SHA = hex.EncodeToString(h.Sum(nil))
	return f, os.Rename(tmp.Name(), filepath.Join(out, "blobs", f.SHA))
}

// OpenAgentRelease reads an agent release from disk and verifies its signature.
func OpenAgentRelease(dir string, keys []string) (*AgentRelease, error) {
	raw, err := os.ReadFile(filepath.Join(dir, "agent-manifest.json"))
	if err != nil {
		return nil, err
	}
	sig, err := os.ReadFile(filepath.Join(dir, "agent-manifest.sig"))
	if err != nil {
		return nil, err
	}
	m, err := VerifyAgent(raw, string(sig), keys)
	if err != nil {
		return nil, err
	}
	return &AgentRelease{Dir: dir, Raw: raw, Sig: string(sig), Manifest: m}, nil
}

// Open returns a checked reader for a blob in this agent release.
func (r *AgentRelease) Open(sha string) (io.ReadCloser, error) {
	if !ValidSHA(sha) {
		return nil, fmt.Errorf("sha %q", sha)
	}
	f, err := os.Open(filepath.Join(r.Dir, "blobs", sha))
	if err != nil {
		return nil, err
	}
	return &checked{f: f, sum: sha256.New(), name: sha}, nil
}

// WritePack streams the agent release as a zstd tar to w, omitting blobs in have.
func (r *AgentRelease) WritePack(w io.Writer, have map[string]bool) error {
	return WriteAgentPack(w, r.Raw, r.Sig, r.Manifest, have, r.Open)
}

// WriteAgentPack writes a signed agent pack stream, omitting blobs in have.
func WriteAgentPack(w io.Writer, raw []byte, sig string, m *AgentManifest, have map[string]bool, open func(sha string) (io.ReadCloser, error)) error {
	z, err := zstd.NewWriter(w, zstd.WithEncoderLevel(zstd.SpeedDefault), zstd.WithWindowSize(8<<20))
	if err != nil {
		return err
	}
	t := tar.NewWriter(z)
	put := func(name string, size int64, r io.Reader) error {
		if err := t.WriteHeader(&tar.Header{Name: name, Size: size, Mode: 0o644, Format: tar.FormatPAX}); err != nil {
			return err
		}
		_, err := io.Copy(t, r)
		return err
	}
	if err := put("agent-manifest.json", int64(len(raw)), bytes.NewReader(raw)); err != nil {
		return err
	}
	if err := put("agent-manifest.sig", int64(len(sig)), strings.NewReader(sig)); err != nil {
		return err
	}
	done := map[string]bool{}
	for _, f := range m.Files {
		if f.SHA == "" || have[f.SHA] || done[f.SHA] {
			continue
		}
		done[f.SHA] = true
		rc, err := open(f.SHA)
		if err != nil {
			return fmt.Errorf("blob for %s: %w", f.Path, err)
		}
		err = errors.Join(put("blobs/"+f.SHA, f.Size, rc), rc.Close())
		if err != nil {
			return fmt.Errorf("blob for %s: %w", f.Path, err)
		}
	}
	return errors.Join(t.Close(), z.Close())
}

// AgentPackReader reads a verified agent pack stream: manifest first, then blobs.
type AgentPackReader struct {
	Raw      []byte
	Sig      string
	Manifest *AgentManifest

	z    *zstd.Decoder
	t    *tar.Reader
	want map[string]int64
}

// OpenAgentPack verifies the manifest signature before any blob is read.
func OpenAgentPack(r io.Reader, keys []string) (*AgentPackReader, error) {
	z, err := zstd.NewReader(r, zstd.WithDecoderMaxWindow(16<<20), zstd.WithDecoderConcurrency(1))
	if err != nil {
		return nil, err
	}
	p := &AgentPackReader{z: z, t: tar.NewReader(z), want: map[string]int64{}}
	head := func(name string, max int64) ([]byte, error) {
		h, err := p.t.Next()
		if err != nil || h.Name != name || h.Size > max {
			return nil, ErrPack
		}
		return io.ReadAll(p.t)
	}
	if p.Raw, err = head("agent-manifest.json", MaxManifestBytes); err != nil {
		z.Close()
		return nil, err
	}
	sig, err := head("agent-manifest.sig", 4096)
	if err != nil {
		z.Close()
		return nil, err
	}
	p.Sig = string(sig)
	if p.Manifest, err = VerifyAgent(p.Raw, p.Sig, keys); err != nil {
		z.Close()
		return nil, err
	}
	for _, f := range p.Manifest.Files {
		if f.SHA != "" {
			p.want[f.SHA] = f.Size
		}
	}
	return p, nil
}

// Next copies the next blob into dst(sha), checks its SHA-256, and returns sha.
// dst may return nil to skip a blob already present on disk.
func (p *AgentPackReader) Next(dst func(sha string) (io.Writer, error)) (string, error) {
	h, err := p.t.Next()
	if errors.Is(err, io.EOF) {
		return "", io.EOF
	}
	if err != nil {
		return "", fmt.Errorf("%w: %w", ErrPack, err)
	}
	sha, ok := strings.CutPrefix(h.Name, "blobs/")
	size, known := p.want[sha]
	if !ok || !known || size != h.Size {
		return "", ErrPack
	}
	w, err := dst(sha)
	if err != nil {
		return "", err
	}
	if w == nil {
		if _, err := io.Copy(io.Discard, p.t); err != nil {
			return "", err
		}
		return sha, nil
	}
	sum := sha256.New()
	if _, err := io.Copy(io.MultiWriter(w, sum), p.t); err != nil {
		return "", err
	}
	if hex.EncodeToString(sum.Sum(nil)) != sha {
		return "", fmt.Errorf("%w: a blob does not match its name", ErrPack)
	}
	return sha, nil
}

// Close releases decoder resources.
func (p *AgentPackReader) Close() { p.z.Close() }
