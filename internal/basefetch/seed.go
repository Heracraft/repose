package basefetch

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"time"
)

// The first base of a new host starts before the host has joined
// (DECISIONS I-2676). `repose host add` on a Mac, and the x86 installer,
// ask the api over the ordinary internet which base that is and download it
// into a directory of their own, each file named by its digest: a seed.
// hostd asks the same question and copies what the seed has into its own
// files, hashing the bytes it writes, and gets the rest from the network.
// So a seed is one more source nobody trusts: whoever can write it can cost
// the host a download and nothing else.

// PublicAPI is the api over the ordinary internet.
const PublicAPI = "https://api.repose.run/v1"

// Base is GET /v1/public/base (docs/interfaces/api.md).
type Base struct {
	Version         string `json:"version"`
	KernelVersion   string `json:"kernel_version"`
	URL             string `json:"url"`
	SHA256          string `json:"sha256"`
	KernelURL       string `json:"kernel_url"`
	KernelSHA256    string `json:"kernel_sha256"`
	InitramfsURL    string `json:"initramfs_url"`
	InitramfsSHA256 string `json:"initramfs_sha256"`
	// The image's block list; empty on a base without one.
	BlocksURL    string `json:"blocks_url,omitempty"`
	BlocksSHA256 string `json:"blocks_sha256,omitempty"`
}

var digestRE = regexp.MustCompile(`^[0-9a-f]{64}$`)

// Public asks the api at base which image a new host of arch boots.
func Public(ctx context.Context, hc *http.Client, api, arch string) (Base, error) {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	resp, err := (&Fetcher{HTTP: hc}).get(ctx, strings.TrimSuffix(api, "/")+"/public/base?arch="+url.QueryEscape(arch), 0, 0)
	if err != nil {
		return Base{}, err
	}
	defer func() { _ = resp.Body.Close() }() // read below
	var b Base
	if err := json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&b); err != nil {
		return Base{}, fmt.Errorf("public base: %w", err)
	}
	for _, d := range []string{b.SHA256, b.KernelSHA256, b.InitramfsSHA256} {
		if !digestRE.MatchString(d) {
			return Base{}, errors.New("public base: a digest is missing")
		}
	}
	return b, nil
}

// SeedInfo says where a seed is and whose: base-seed.json in hostd's state
// directory, which root writes.
type SeedInfo struct {
	Dir string `json:"dir"`
	UID int    `json:"uid"`
}

// SeedFile is SeedInfo's name in hostd's state directory.
const SeedFile = "base-seed.json"

// packs are the files of a base's block list that hold what a boot reads,
// then what each agent does. Only their names are read here: hostd reads the
// list (internal/hostd/basedisk).
func (f *Fetcher) packs(ctx context.Context, b Base, dir string) []Source {
	if b.BlocksURL == "" || !digestRE.MatchString(b.BlocksSHA256) {
		return nil
	}
	list := filepath.Join(dir, b.BlocksSHA256)
	if size(list) == 0 {
		lay, err := f.Layout(ctx, b.BlocksURL)
		if err != nil || lay.Size > 64<<20 || f.File(ctx, lay, list, b.BlocksSHA256) != nil {
			return nil // the image comes front to back, as without a list
		}
	}
	raw, err := os.ReadFile(list)
	if err != nil {
		return nil
	}
	head, _, _ := bytes.Cut(raw, []byte("\n"))
	var ix struct {
		Packs []struct{ File, SHA256 string }
	}
	if json.Unmarshal(head, &ix) != nil {
		return nil
	}
	var out []Source
	for _, p := range ix.Packs {
		if digestRE.MatchString(p.SHA256) && !strings.ContainsAny(p.File, "/?#") && len(out) < 8 {
			out = append(out, Source{b.BlocksURL[:strings.LastIndex(b.BlocksURL, listFile)] + p.File, p.SHA256})
		}
	}
	return out
}

// listFile ends a block list's URL; what stands before it starts the URLs of
// its packs.
const listFile = "rootfs.blocks"

// Seed downloads b's files into dir, which holds nothing else afterwards:
// what a machine reads first comes first. room is asked once, with the bytes
// still to come.
func (f *Fetcher) Seed(ctx context.Context, b Base, dir string, room func(int64) bool) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return &DiskError{err}
	}
	files := []Source{{b.KernelURL, b.KernelSHA256}, {b.InitramfsURL, b.InitramfsSHA256}}
	if strings.HasSuffix(b.BlocksURL, listFile) {
		files = append(files, f.packs(ctx, b, dir)...)
	}
	files = append(files, Source{b.URL, b.SHA256})
	ents, _ := os.ReadDir(dir)
	for _, e := range ents {
		n := strings.TrimSuffix(e.Name(), Suffix)
		if n != b.BlocksSHA256 && !slices.ContainsFunc(files, func(s Source) bool { return s.SHA256 == n }) {
			_ = os.RemoveAll(filepath.Join(dir, e.Name())) // an older base's
		}
	}
	urls := make([]string, len(files))
	for i, s := range files {
		urls[i] = s.URL
	}
	lays, err := f.Layouts(ctx, urls...)
	if err != nil {
		return err
	}
	var missing int64
	for i, l := range lays {
		missing += max(l.Size, 0) - size(filepath.Join(dir, files[i].SHA256)) - size(filepath.Join(dir, files[i].SHA256+Suffix))
	}
	if room != nil && !room(missing) {
		return &DiskError{errors.New("no room")}
	}
	for i, file := range files {
		dest := filepath.Join(dir, file.SHA256)
		if size(dest) > 0 {
			continue // hostd checks it
		}
		if err := f.File(ctx, lays[i], dest, file.SHA256); err != nil {
			return err
		}
	}
	return nil
}

// Source is one file: where it is and its lower-case hex SHA-256.
type Source struct{ URL, SHA256 string }

func size(p string) int64 {
	st, err := os.Lstat(p)
	if err != nil || !st.Mode().IsRegular() {
		return 0
	}
	return st.Size()
}

func readSeedInfo(stateDir string) (in SeedInfo, ok bool) {
	raw, err := os.ReadFile(filepath.Join(stateDir, SeedFile))
	return in, err == nil && json.Unmarshal(raw, &in) == nil && filepath.IsAbs(in.Dir) && filepath.Clean(in.Dir) != "/"
}

// DropSeed forgets the seed stateDir names, and deletes one that is root's
// own (the x86 installer's). A user's is the user's to delete: hostd
// removes nothing in a directory someone else can point elsewhere.
func DropSeed(stateDir string) {
	if in, ok := readSeedInfo(stateDir); ok && in.UID == 0 && os.Getuid() == 0 && os.RemoveAll(in.Dir) != nil {
		return // tried again at the next start
	}
	_ = os.Remove(filepath.Join(stateDir, SeedFile))
}

// OpenSeed opens the files of the seed that stateDir's SeedFile names, by
// digest; nil when there is none. hostd is root and the seed a user's, so a
// file counts only when it is a plain file of that user's: neither a link
// nor a second name of someone else's file gets a byte of theirs copied.
// The files stay readable after their directory is gone.
func OpenSeed(stateDir string) map[string]*os.File {
	in, ok := readSeedInfo(stateDir)
	if !ok {
		return nil
	}
	ents, err := os.ReadDir(in.Dir)
	if err != nil || len(ents) > 16 {
		return nil
	}
	out := map[string]*os.File{}
	for _, e := range ents {
		d := strings.TrimSuffix(e.Name(), Suffix)
		if !digestRE.MatchString(d) || out[d] != nil {
			continue
		}
		f, err := os.OpenFile(filepath.Join(in.Dir, e.Name()), os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
		if err != nil {
			continue
		}
		st, err := f.Stat()
		if sys, ok := sysStat(st, err); !ok || !st.Mode().IsRegular() || int(sys.Uid) != in.UID {
			_ = f.Close() // not the user's plain file
			continue
		}
		out[d] = f
	}
	return out
}

func sysStat(st os.FileInfo, err error) (*syscall.Stat_t, bool) {
	if err != nil {
		return nil, false
	}
	s, ok := st.Sys().(*syscall.Stat_t)
	return s, ok
}
