package layer

import (
	"crypto/ecdsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"hash"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// Spec says what of a guest root is the core layer (images/guest/layer.json).
type Spec struct {
	Paths []string `json:"paths"` // globs from the root
	Keep  []string `json:"keep"`  // a user's edit wins
	Units []Unit   `json:"units"`
	// BaseOnly are globs of files of ours that running machines do not get,
	// each with the reason.
	BaseOnly map[string]string `json:"base_only,omitempty"`
	// Holder: this version's Workspace daemon can take agents over.
	Holder   bool     `json:"holder,omitempty"`
	Features []string `json:"features,omitempty"`
}

// Release is a layer on a disk: manifest.json, manifest.sig and blobs/.
type Release struct {
	Dir      string
	Raw      []byte
	Sig      string
	Manifest *Manifest
}

// Build writes the layer of a guest root to out. The same root and version
// give the same bytes, but for the signature.
func Build(root, out string, s Spec, m Manifest, key *ecdsa.PrivateKey) (*Release, error) {
	seen := map[string]bool{}
	for _, g := range s.Paths {
		ps, err := filepath.Glob(filepath.Join(root, g))
		if err != nil {
			return nil, err
		}
		if len(ps) == 0 {
			return nil, fmt.Errorf("nothing in the root matches %s", g)
		}
		for _, p := range ps {
			// A directory is a unit's drop-ins or a hook folder: all of it.
			err := filepath.WalkDir(p, func(p string, d os.DirEntry, err error) error {
				if err != nil || d.IsDir() {
					return err
				}
				rel := strings.TrimPrefix(p, strings.TrimSuffix(root, "/"))
				if strings.HasSuffix(filepath.Dir(rel), ".wants") {
					return nil // what is enabled is the units' part
				}
				seen[rel] = true
				return nil
			})
			if err != nil {
				return nil, err
			}
		}
	}
	if err := errors.Join(checkUnits(root, s, seen), checkRest(root, s, seen)); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(filepath.Join(out, "blobs"), 0o755); err != nil {
		return nil, err
	}
	m.Format, m.Units, m.Holder, m.Features, m.Files = Format, s.Units, s.Holder, s.Features, nil
	paths := make([]string, 0, len(seen))
	for p := range seen {
		paths = append(paths, p)
	}
	slices.Sort(paths)
	for _, p := range paths {
		f, err := addFile(root, out, p)
		if err != nil {
			return nil, err
		}
		if f.Link != "" {
			// A link out of the layer names a file of one base image, and
			// the layer lands on others too.
			to := f.Link
			if !filepath.IsAbs(to) {
				to = filepath.Join(filepath.Dir(p), to)
			}
			if !seen[to] {
				return nil, fmt.Errorf("%s links to %s, which is not in the layer", p, f.Link)
			}
		}
		f.Keep = slices.Contains(s.Keep, p)
		m.Files = append(m.Files, f)
	}
	raw, err := json.MarshalIndent(&m, "", " ")
	if err != nil {
		return nil, err
	}
	sig, err := Sign(raw, key)
	if err != nil {
		return nil, err
	}
	if err := errors.Join(
		os.WriteFile(filepath.Join(out, "manifest.sig"), []byte(sig), 0o644),
		os.WriteFile(filepath.Join(out, "manifest.json"), raw, 0o644)); err != nil {
		return nil, err
	}
	return &Release{Dir: out, Raw: raw, Sig: sig, Manifest: &m}, nil
}

// checkUnits fails for a unit that wants to be enabled and that the spec does
// not list. A base enables its units when it is built; a running machine
// enables only what the manifest names, so such a unit would arrive and never
// run.
func checkUnits(root string, s Spec, paths map[string]bool) error {
	listed := map[string]bool{}
	for _, u := range s.Units {
		listed[u.Name] = true
	}
	for p := range paths {
		name := filepath.Base(p)
		if filepath.Dir(p) != "/etc/systemd/system" || listed[name] {
			continue
		}
		b, err := os.ReadFile(filepath.Join(root, p))
		if err != nil {
			return err
		}
		if strings.Contains(string(b), "\n[Install]") {
			return fmt.Errorf("%s has an [Install] section and is not among the layer's units", name)
		}
	}
	return nil
}

// checkRest fails for a file in the root that is neither in the layer nor left
// out on purpose: new machines would have it, and running ones not.
func checkRest(root string, s Spec, paths map[string]bool) error {
	var errs []error
	err := filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		rel := strings.TrimPrefix(p, strings.TrimSuffix(root, "/"))
		if paths[rel] || strings.HasSuffix(filepath.Dir(rel), ".wants") {
			return nil
		}
		for g := range s.BaseOnly {
			if ok, err := filepath.Match(g, rel); ok || err != nil {
				return err
			}
		}
		errs = append(errs, fmt.Errorf("%s is neither in the layer's paths nor in base_only", rel))
		return nil
	})
	return errors.Join(append(errs, err)...)
}

func addFile(root, out, p string) (File, error) {
	at := filepath.Join(root, p)
	f := File{Path: p}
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
		return f, fmt.Errorf("%s is neither a file nor a link", p)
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

// OpenRelease reads a layer from a disk and checks its signature. The blobs
// are checked where they are used: each has its hash for a name.
func OpenRelease(dir string, keys []string) (*Release, error) {
	raw, err := os.ReadFile(filepath.Join(dir, "manifest.json"))
	if err != nil {
		return nil, err
	}
	sig, err := os.ReadFile(filepath.Join(dir, "manifest.sig"))
	if err != nil {
		return nil, err
	}
	m, err := Verify(raw, string(sig), keys)
	if err != nil {
		return nil, err
	}
	return &Release{Dir: dir, Raw: raw, Sig: string(sig), Manifest: m}, nil
}

// ErrDamaged is a copy on this disk that is not what its name says. A machine
// that got it would blame the release.
var ErrDamaged = errors.New("the copy on this disk is damaged")

// checked has no WriteTo: io.Copy would go around Read with the file's own.
type checked struct {
	f    *os.File
	sum  hash.Hash
	name string
}

func (c *checked) Close() error { return c.f.Close() }

func (c *checked) Read(b []byte) (int, error) {
	n, err := c.f.Read(b)
	c.sum.Write(b[:n])
	if errors.Is(err, io.EOF) && hex.EncodeToString(c.sum.Sum(nil)) != c.name {
		return n, ErrDamaged
	}
	return n, err
}

// Open returns the content with that hash. Who reads it to its end gets
// ErrDamaged when it is another.
func (r *Release) Open(sha string) (io.ReadCloser, error) {
	if !ValidSHA(sha) {
		return nil, fmt.Errorf("sha %q", sha)
	}
	f, err := os.Open(filepath.Join(r.Dir, "blobs", sha))
	if err != nil {
		return nil, err
	}
	return &checked{f, sha256.New(), sha}, nil
}

// WritePack writes the pack for a machine that has these blobs.
func (r *Release) WritePack(w io.Writer, have map[string]bool) error {
	return WritePack(w, r.Raw, r.Sig, r.Manifest, have, r.Open)
}

// ParsePrivateKey reads an ECDSA key in PEM, SEC1 or PKCS #8.
func ParsePrivateKey(b []byte) (*ecdsa.PrivateKey, error) {
	blk, _ := pem.Decode(b)
	if blk == nil {
		return nil, errors.New("signing key: no PEM block")
	}
	if k, err := x509.ParseECPrivateKey(blk.Bytes); err == nil {
		return k, nil
	}
	k, err := x509.ParsePKCS8PrivateKey(blk.Bytes)
	if err != nil {
		return nil, fmt.Errorf("signing key: %w", err)
	}
	ec, ok := k.(*ecdsa.PrivateKey)
	if !ok {
		return nil, errors.New("signing key: not ECDSA")
	}
	return ec, nil
}
