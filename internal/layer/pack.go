package layer

import (
	"archive/tar"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/klauspost/compress/zstd"
)

// A pack is a zstd tar: manifest.json, manifest.sig, then blobs/<sha> for
// each content the machine does not have yet.

// WritePack writes the pack of a signed manifest, without the blobs in
// have. open returns the content with that SHA-256.
func WritePack(w io.Writer, raw []byte, sig string, m *Manifest, have map[string]bool, open func(sha string) (io.ReadCloser, error)) error {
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
	if err := put("manifest.json", int64(len(raw)), bytes.NewReader(raw)); err != nil {
		return err
	}
	if err := put("manifest.sig", int64(len(sig)), strings.NewReader(sig)); err != nil {
		return err
	}
	done := map[string]bool{}
	for _, f := range m.Files {
		if f.SHA == "" || have[f.SHA] || done[f.SHA] {
			continue
		}
		done[f.SHA] = true
		r, err := open(f.SHA)
		if err != nil {
			return fmt.Errorf("blob for %s: %w", f.Path, err)
		}
		err = errors.Join(put("blobs/"+f.SHA, f.Size, r), r.Close())
		if err != nil {
			return fmt.Errorf("blob for %s: %w", f.Path, err)
		}
	}
	return errors.Join(t.Close(), z.Close())
}

// ErrPack is a stream that is not a whole pack of ours.
var ErrPack = errors.New("not a layer pack")

// PackReader reads a pack in order: the verified manifest, then blobs.
type PackReader struct {
	Raw      []byte
	Sig      string
	Manifest *Manifest

	z    *zstd.Decoder
	t    *tar.Reader
	want map[string]int64
}

// OpenPack verifies the manifest before anything after it is read.
func OpenPack(r io.Reader, keys []string) (*PackReader, error) {
	z, err := zstd.NewReader(r, zstd.WithDecoderMaxWindow(16<<20), zstd.WithDecoderConcurrency(1))
	if err != nil {
		return nil, err
	}
	p := &PackReader{z: z, t: tar.NewReader(z), want: map[string]int64{}}
	head := func(name string, max int64) ([]byte, error) {
		h, err := p.t.Next()
		if err != nil || h.Name != name || h.Size > max {
			return nil, ErrPack
		}
		return io.ReadAll(p.t)
	}
	if p.Raw, err = head("manifest.json", MaxManifestBytes); err != nil {
		z.Close()
		return nil, err
	}
	sig, err := head("manifest.sig", 4096)
	if err != nil {
		z.Close()
		return nil, err
	}
	p.Sig = string(sig)
	if p.Manifest, err = Verify(p.Raw, p.Sig, keys); err != nil {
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

// Next copies the next blob the manifest names into the writer that dst
// returns for it, checks its hash, and returns its name; io.EOF ends it.
// dst may return nil to skip a blob the caller has.
func (p *PackReader) Next(dst func(sha string) (io.Writer, error)) (string, error) {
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

// Close frees the decoder.
func (p *PackReader) Close() { p.z.Close() }
