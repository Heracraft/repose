//go:build !desktopd

package cli

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"golang.org/x/sys/unix"
	"golang.org/x/term"
)

// The helpers `repose host add` and `repose host rm` use on a Mac
// (machost.go): the Mac's facts, the join argument, the resumable
// downloads, sudo. Design 1's appliance, which these once served too, is
// gone with everything that only it used (DECISIONS I-1776).

// ---- the Mac ----------------------------------------------------------

// macFacts is what the Mac says about itself.
type macFacts struct {
	OS       string // 15.8.2
	Chip     string // Apple M4
	MemBytes int64
	CPUs     int
	HV       bool
}

// macExec runs a command on the Mac and returns its output; tests
// replace it.
var macExec = func(name string, args ...string) ([]byte, error) {
	return exec.Command(name, args...).Output()
}

func readMacFacts() (macFacts, error) {
	var f macFacts
	get := func(name string, args ...string) (string, error) {
		out, err := macExec(name, args...)
		if err != nil {
			return "", fmt.Errorf("%s: %w", name, err)
		}
		return strings.TrimSpace(string(out)), nil
	}
	var err error
	if f.OS, err = get("sw_vers", "-productVersion"); err != nil {
		return f, err
	}
	if f.Chip, err = get("sysctl", "-n", "machdep.cpu.brand_string"); err != nil {
		return f, err
	}
	mem, err := get("sysctl", "-n", "hw.memsize")
	if err != nil {
		return f, err
	}
	f.MemBytes, _ = strconv.ParseInt(mem, 10, 64)
	cpus, err := get("sysctl", "-n", "hw.ncpu")
	if err != nil {
		return f, err
	}
	f.CPUs, _ = strconv.Atoi(cpus)
	hv, err := get("sysctl", "-n", "kern.hv_support")
	if err != nil {
		return f, err
	}
	f.HV = hv == "1"
	return f, nil
}

// onAppleSilicon is whether this binary runs where a Mac host can.
// A var, as macExec is, so a test on another box can drive the install.
var onAppleSilicon = func() bool { return runtime.GOOS == "darwin" && runtime.GOARCH == "arm64" }

// ---- the join bundle --------------------------------------------------

// joinBundle is the install step's argument as the api mints it
// (docs/interfaces/api.md `install.argument`): the token and the
// machine's place on the hub. The CLI validates it and hands it to
// hostd whole; hostd splits it.
type joinBundle struct {
	Version int    `json:"v"`
	Token   string `json:"token"`
}

func decodeJoinBundle(s string) (joinBundle, error) {
	raw, err := base64.RawURLEncoding.DecodeString(strings.TrimSpace(s))
	if err != nil {
		return joinBundle{}, errors.New("the argument is not what `repose host add` printed")
	}
	var b joinBundle
	if err := json.Unmarshal(raw, &b); err != nil || b.Version != 1 || b.Token == "" {
		return joinBundle{}, errors.New("the argument is not what `repose host add` printed")
	}
	return b, nil
}

// encodeTokenBundle wraps a bare token the way the api wraps its
// argument, for an api that answered a token and no argument.
func encodeTokenBundle(token string) string {
	raw, _ := json.Marshal(joinBundle{Version: 1, Token: token})
	return base64.RawURLEncoding.EncodeToString(raw)
}

// downloadStallWindow is how long a download may make no progress
// before it is given up. There is no whole-request deadline on a
// download (ENG-117, I-1414), so this is what ends a connection that died:
// TCP alone can hold a dead one open for a quarter of an hour. It covers
// the wait for the response headers too, because the watchdog starts
// before the request and counts from zero. A var so a test can shorten
// it; detection takes between one and two windows, since the watchdog
// ticks at the window.
var downloadStallWindow = 60 * time.Second

// downloadFetchTries is how many times a download is attempted. A fetch
// over a home connection fails for real, and every attempt after the
// first continues from the bytes already on disk, so a retry does not
// start from nothing.
const downloadFetchTries = 3

// stallError is a download that stopped making progress, told apart from
// the context cancellation that the watchdog actually raises so the
// retry and the sentence can both name it.
type stallError struct {
	after  int64
	window time.Duration
}

func (e *stallError) Error() string {
	return fmt.Sprintf("no data for %s after %s", e.window, humanBytes(e.after))
}

// stallReader counts the bytes read through it, for the watchdog.
type stallReader struct {
	r io.Reader
	n atomic.Int64
}

func (s *stallReader) Read(p []byte) (int, error) {
	n, err := s.r.Read(p)
	s.n.Add(int64(n))
	return n, err
}

// watchProgress cancels the request when a whole window passes with no
// bytes read, and reports through fired so the error says so rather than
// blaming the context. It returns when done is closed.
func watchProgress(s *stallReader, window time.Duration, cancel context.CancelFunc, fired *atomic.Bool, done <-chan struct{}) {
	t := time.NewTicker(window)
	defer t.Stop()
	last := s.n.Load()
	for {
		select {
		case <-done:
			return
		case <-t.C:
			now := s.n.Load()
			if now == last {
				fired.Store(true)
				cancel()
				return
			}
			last = now
		}
	}
}

// retryableFetch is whether another attempt is worth making: a network
// or read failure, a stall, or a server that is busy. A refusal, a
// missing asset or a checksum mismatch is not retried, so a wrong
// published checksum does not cost three downloads.
func retryableFetch(err error) bool {
	var st *fetchStatusError
	if errors.As(err, &st) {
		return st.status == http.StatusTooManyRequests || st.status >= 500
	}
	var stall *stallError
	if errors.As(err, &stall) {
		return true
	}
	var sum *checksumError
	if errors.As(err, &sum) {
		return sum.resumed
	}
	return true
}

// fetchStatusError is a response that was not 200 or 206.
type fetchStatusError struct {
	url    string
	status int
}

func (e *fetchStatusError) Error() string {
	return fmt.Sprintf("%s: the server answered %d", e.url, e.status)
}

// checksumError is a complete download that is not the file we wanted.
// resumed says the attempt continued from a part file, which is the one
// way this is worth retrying: the part may be a prefix of an older
// file, left by an install the customer gave up on before the CLI was
// upgraded. The part file is gone by then, so the retry starts fresh.
type checksumError struct {
	name, got, want string
	resumed         bool
}

func (e *checksumError) Error() string {
	return fmt.Sprintf("%s: checksum %s, not %s; nothing was installed", e.name, e.got, e.want)
}

// openRange is the body at url from byte off, and the offset the body
// actually starts at: off when the server honoured the range, 0 when it
// sent the whole file instead.
func openRange(ctx context.Context, c *http.Client, url string, off int64) (io.ReadCloser, int64, error) {
	if path, ok := strings.CutPrefix(url, "file://"); ok {
		f, err := os.Open(path)
		if err != nil {
			return nil, 0, err
		}
		if off > 0 {
			if _, err := f.Seek(off, io.SeekStart); err != nil {
				_ = f.Close()
				return nil, 0, err
			}
		}
		return f, off, nil
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, 0, err
	}
	if off > 0 {
		req.Header.Set("Range", fmt.Sprintf("bytes=%d-", off))
	}
	resp, err := c.Do(req)
	if err != nil {
		return nil, 0, err
	}
	switch resp.StatusCode {
	case http.StatusOK:
		return resp.Body, 0, nil
	case http.StatusPartialContent:
		return resp.Body, off, nil
	}
	_ = resp.Body.Close()
	return nil, 0, &fetchStatusError{url: url, status: resp.StatusCode}
}

// hashFile is the SHA-256 of what is in the part file and how many bytes
// that was, so a continued download still reports the digest of the
// whole file.
func hashFile(h hash.Hash, path string) (int64, error) {
	f, err := os.Open(path)
	if err != nil {
		return 0, err
	}
	defer func() { _ = f.Close() }()
	return io.Copy(h, f)
}

// fetchTo downloads url to dest, verifying its SHA-256 when want is set,
// and reports the hex digest. A failed attempt leaves what it got in
// dest.part and the next one continues from there; out, when it is not
// nil, gets a line per retry, because a fetch that starts again in
// silence reads as a hang.
func fetchTo(ctx context.Context, c *http.Client, out io.Writer, url, dest, want string) (string, error) {
	var got string
	var err error
	for try := 1; ; try++ {
		got, err = fetchOnce(ctx, c, url, dest, want)
		if err == nil || try == downloadFetchTries || ctx.Err() != nil || !retryableFetch(err) {
			return got, err
		}
		if out != nil {
			from := ""
			if st, serr := os.Stat(dest + ".part"); serr == nil && st.Size() > 0 {
				from = fmt.Sprintf(", continuing from %s", humanBytes(st.Size()))
			}
			_, _ = fmt.Fprintf(out, "%v; trying again (%d of %d)%s\n", err, try+1, downloadFetchTries, from)
		}
		select {
		case <-ctx.Done():
			return got, err
		case <-time.After(2 * time.Second):
		}
	}
}

// fetchOnce is one attempt at url into dest.part, continuing from what
// an earlier attempt left there, and renames it onto dest when it has
// the whole file.
func fetchOnce(ctx context.Context, c *http.Client, url, dest, want string) (string, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	part := dest + ".part"
	h := sha256.New()
	var off int64
	if st, err := os.Stat(part); err == nil && st.Size() > 0 {
		if n, err := hashFile(h, part); err == nil {
			off = n
		} else {
			h.Reset()
		}
	}

	sr := &stallReader{}
	var fired atomic.Bool
	done := make(chan struct{})
	go watchProgress(sr, downloadStallWindow, cancel, &fired, done)
	defer close(done)

	body, start, err := openRange(ctx, c, url, off)
	if err != nil {
		return "", fetchErr(err, &fired, sr, 0)
	}
	defer func() { _ = body.Close() }()
	if start != off {
		// The server ignored the range and sent the whole file: start
		// over rather than append to what is already there.
		h.Reset()
		off = 0
	}
	flags := os.O_CREATE | os.O_WRONLY
	if off == 0 {
		flags |= os.O_TRUNC
	} else {
		flags |= os.O_APPEND
	}
	f, err := os.OpenFile(part, flags, 0o644)
	if err != nil {
		return "", err
	}
	sr.r = body
	_, err = io.Copy(io.MultiWriter(f, h), sr)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		// What arrived stays in the part file: the next attempt, in this
		// process or the next run, continues from it.
		return "", fetchErr(err, &fired, sr, off)
	}
	gotSum := hex.EncodeToString(h.Sum(nil))
	if want != "" && gotSum != want {
		_ = os.Remove(part)
		return gotSum, &checksumError{name: filepath.Base(dest), got: gotSum, want: want, resumed: off > 0}
	}
	return gotSum, os.Rename(part, dest)
}

// fetchErr names a stall as a stall: the watchdog cancels the request, so
// what the copy returns is a context cancellation that says nothing
// about what happened.
func fetchErr(err error, fired *atomic.Bool, sr *stallReader, had int64) error {
	if fired.Load() {
		return &stallError{after: had + sr.n.Load(), window: downloadStallWindow}
	}
	return err
}

// fetchText is a small file (a checksum) as a string. The download
// client has no whole-request deadline, because a bundle can take
// minutes (ENG-117); 64 bytes get one of their own, so a server that accepts the
// connection and says nothing does not hold the install.
func fetchText(ctx context.Context, c *http.Client, url string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	body, _, err := openRange(ctx, c, url, 0)
	if err != nil {
		return "", err
	}
	defer func() { _ = body.Close() }()
	b, err := io.ReadAll(io.LimitReader(body, 4096))
	return strings.TrimSpace(string(b)), err
}

var freeGBOf = func(dir string) int {
	var st unix.Statfs_t
	if err := unix.Statfs(dir, &st); err != nil {
		return 0
	}
	return gbOf(uint64(st.Bavail) * uint64(st.Bsize))
}

// gbOf is bytes in whole GB of 10^9 bytes, rounded down: the unit Finder
// and `df -H` show, so the figure a refusal states is the one a user
// checks (ENG-87). It was GiB under the word GB, 7 percent apart.
func gbOf(b uint64) int { return int(b / 1_000_000_000) }

// ---- install ----------------------------------------------------------

// readJoinArgument is the install argument, from wherever the customer
// put it: `--join -` reads standard input, `--join-file PATH` reads a
// file, and `--join VALUE` still works for the lab. The argument is
// base64url JSON carrying a live WireGuard private key (I-1380), so as
// a flag value it sits in argv for the whole install, about 97 seconds
// on the AWS Mac, where any process on that Mac can read it from `ps`
// (ENG-42). The key dies at Register, so the window is the install, and
// the window is the whole of it. `repose secrets set` already answers
// this for a secret's value and this follows it rather than inventing a
// second shape.
func readJoinArgument(join, file string, stdin io.Reader) (string, error) {
	switch {
	case join != "" && file != "":
		return "", cobraUsageError{errors.New("--join and --join-file are two ways to give one argument; pass one")}
	case file != "":
		b, err := os.ReadFile(file)
		if err != nil {
			return "", exitf(ExitUsage, "Could not read the install argument from %s: %v", file, err)
		}
		return trimArgument(string(b), file)
	case join == "-":
		if stdin == nil {
			stdin = os.Stdin
		}
		b, err := io.ReadAll(io.LimitReader(stdin, maxJoinBytes+1))
		if err != nil {
			return "", exitf(ExitUsage, "Could not read the install argument from standard input: %v", err)
		}
		return trimArgument(string(b), "standard input")
	}
	return join, nil
}

// maxJoinBytes bounds what is read; the bundle is a few hundred bytes
// and a pipe that never ends must not fill memory.
const maxJoinBytes = 64 << 10

func trimArgument(s, from string) (string, error) {
	s = strings.TrimRight(s, "\r\n")
	s = strings.TrimSpace(s)
	if s == "" {
		return "", exitf(ExitUsage, "No install argument on %s.", from)
	}
	return s, nil
}

// downloadHTTP is the client the downloads use: the Env's transport, so
// -v and --timing still log, on a client with no whole-request deadline,
// since a bundle can take minutes. The Env's own client carries a 30 s Timeout
// for the api's calls and http.Client.Timeout covers reading the body,
// so taking that client whole capped design 1's image download at 30
// seconds and failed the first `repose host add` about half the time (ENG-117,
// I-1414). What ends a dead connection instead is the stall window in
// fetchOnce. A test's client is still the one used; only its deadline
// goes.
func (e *Env) downloadHTTP() *http.Client {
	if e.httpClient == nil {
		return &http.Client{}
	}
	c := *e.httpClient
	c.Timeout = 0
	return &c
}

func envOr(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

// macSudo runs `sudo` with the terminal, so it can ask for the password
// once, and with -n when there is no terminal to ask on, so it fails
// rather than hangs; tests replace it.
var macSudo = func(args ...string) error {
	if !term.IsTerminal(int(os.Stdin.Fd())) {
		return exec.Command("sudo", append([]string{"-n"}, args...)...).Run()
	}
	cmd := exec.Command("sudo", args...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stderr, os.Stderr
	return cmd.Run()
}

// macSudoAsk has sudo ask for the password in repose's words, in place of
// its bare "Password:"; sudo then holds it for the steps that follow.
// Tests replace it.
var macSudoAsk = func(prompt string) error {
	cmd := exec.Command("sudo", "-p", prompt, "/usr/bin/true")
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stderr, os.Stderr
	return cmd.Run()
}

// errMacPassword is a password sudo did not take, or none given.
var errMacPassword = errors.New("the Mac did not accept the password")

// macSudoAsks reports whether sudo would ask for a password now: not on
// a Mac whose sudo needs none (every EC2 Mac) or whose sudo still holds
// the last one, where the line saying it asks was false (review-mac,
// 2026-12-06). Tests replace it.
var macSudoAsks = func() bool {
	return exec.Command("sudo", "-n", "/usr/bin/true").Run() != nil
}

// macUser is the Mac user's login name, whose session runs the machines.
// The darwin build has no cgo, so os/user cannot read the directory
// service.
func macUser() (string, error) {
	out, err := macExec("id", "-un")
	u := strings.TrimSpace(string(out))
	if err != nil || u == "" {
		return "", fmt.Errorf("id -un: %v", err)
	}
	return u, nil
}

// macFileVaultLine says the one thing a LaunchDaemon cannot do:
// with FileVault on, macOS itself waits at its unlock screen after a
// power cut, before any job of anyone's runs.
func macFileVaultLine(e *Env) {
	out, err := macExec("fdesetup", "status")
	if err == nil && strings.Contains(string(out), "FileVault is On") {
		_, _ = fmt.Fprintln(e.ErrOut, "FileVault is on: after a power cut or a restart this Mac waits at its unlock screen, and repose starts once someone unlocks it")
	}
}
