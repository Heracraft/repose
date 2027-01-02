//go:build !desktopd

package cli

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/heracraft/repose/internal/basefetch"
	fakeapi "github.com/heracraft/repose/internal/fakes/api"
	"github.com/heracraft/repose/internal/machost"
)

// The Mac's install of design 2 (DECISIONS I-1684), the part a Linux box
// can hold: the order of the checks, the files and their owners, the
// launchd jobs, the wait for the join and the removal. The fake sudo applies each step
// to a directory standing in for the Mac's /, so the reads that follow
// (the record, the jobs) see what the install wrote. The Mac itself holds
// the rest (docs/reports/, ENG-268's evidence).

const d2TestVersion = "2026.11.28.1"

type d2Mac struct {
	t       *testing.T
	root    string // the Mac's / in this test
	sudo    []string
	refuse  bool
	joinErr error
	mounts  string
	jobs    map[string]bool // "<domain>/<label>" launchd has loaded
	srv     *httptest.Server
	served  int
	base    *basefetch.Base // what /public/base names; nil is 404
}

// mapped puts an absolute path of the Mac's under the test's root.
func (m *d2Mac) mapped(p string) string {
	for _, pre := range []string{"/Library/", "/etc/"} {
		if strings.HasPrefix(p, pre) {
			return filepath.Join(m.root, p)
		}
	}
	return p
}

func newD2Mac(t *testing.T) (*Env, *bytes.Buffer, *d2Mac) {
	t.Helper()
	m := &d2Mac{t: t, root: t.TempDir()}
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CACHE_HOME", filepath.Join(home, "Library", "Caches"))
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))

	onAppleSilicon = func() bool { return true }
	freeGBOf = func(string) int { return 200 }
	macFS = m.mapped
	macExec = func(name string, args ...string) ([]byte, error) {
		switch {
		case name == "sw_vers":
			return []byte("15.8.3\n"), nil
		case name == "sysctl" && len(args) > 1 && args[1] == "machdep.cpu.brand_string":
			return []byte("Apple M1\n"), nil
		case name == "sysctl" && len(args) > 1 && args[1] == "hw.memsize":
			return []byte("25769803776\n"), nil
		case name == "sysctl" && len(args) > 1 && args[1] == "hw.ncpu":
			return []byte("10\n"), nil
		case name == "sysctl" && len(args) > 1 && args[1] == "kern.hv_support":
			return []byte("1\n"), nil
		case name == "id":
			return []byte("dev\n"), nil
		case name == "fdesetup":
			return []byte("FileVault is Off.\n"), nil
		case name == "/sbin/mount":
			return []byte(m.mounts), nil
		case name == "/bin/launchctl" && len(args) == 2 && args[0] == "print":
			return m.printDomain(args[1]), nil
		case strings.HasSuffix(name, "/bin/hostd") && len(args) == 1 && args[0] == "version":
			return os.ReadFile(name) // the fake hostd's body is its answer
		}
		return nil, nil
	}
	macSudo = m.doSudo
	macFreeBytes = func(string) int64 { return 0 } // no early download
	// The lock as a Mac at its defaults has it, and nobody at a
	// terminal (I-1738); maclock_test.go answers otherwise.
	oldLock, oldCan, oldNoLogin := macScreenLockState, macCanAsk, macNobodyLoggedIn
	t.Cleanup(func() { macScreenLockState, macCanAsk, macNobodyLoggedIn = oldLock, oldCan, oldNoLogin })
	macNobodyLoggedIn = func(context.Context) bool { return false }
	macScreenLockState = func(string) macLock { return macLockOn }
	macCanAsk = func() bool { return false }
	macWaitJoined = func(context.Context, string) (string, error) {
		if m.joinErr != nil {
			return "", m.joinErr
		}
		return "h-1", nil
	}
	t.Cleanup(func() {
		onAppleSilicon = func() bool { return false }
		freeGBOf = func(string) int { return 0 }
		macFS = func(p string) string { return p }
		macExec = func(string, ...string) ([]byte, error) { return nil, nil }
		macSudo = func(...string) error { return errors.New("sudo in a test") }
		macFreeBytes = func(string) int64 { return 0 }
	})

	// A release: the bundle and its manifest, signed by a key of the
	// test's that the lab knobs point at.
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	der, _ := x509.MarshalPKIXPublicKey(&key.PublicKey)
	pubPath := filepath.Join(t.TempDir(), "pub.pem")
	if err := os.WriteFile(pubPath, pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der}), 0o644); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	_ = os.MkdirAll(filepath.Join(dir, "bin"), 0o755)
	for _, n := range machost.BundleFiles {
		body := n
		if n == "hostd" {
			body = "hostd " + d2TestVersion + "\n"
		}
		_ = os.WriteFile(filepath.Join(dir, "bin", n), []byte(body), 0o755)
	}
	var bundle bytes.Buffer
	if err := machost.WriteBundle(&bundle, dir, d2TestVersion); err != nil {
		t.Fatal(err)
	}
	m.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/manifest":
			var man machost.Manifest
			man.Version = d2TestVersion
			sum := sha256.Sum256(bundle.Bytes())
			man.Darwin.ARM64 = machost.Asset{URL: m.srv.URL + "/bundle", SHA256: hex.EncodeToString(sum[:])}
			d := sha256.Sum256([]byte(man.SignedText()))
			sig, _ := ecdsa.SignASN1(rand.Reader, key, d[:])
			man.Signature = base64.StdEncoding.EncodeToString(sig)
			_ = json.NewEncoder(w).Encode(man)
		case "/public/base":
			if m.base == nil {
				http.NotFound(w, r)
				return
			}
			_ = json.NewEncoder(w).Encode(m.base)
		case "/rootfs", "/kernel", "/initramfs":
			http.ServeContent(w, r, "", time.Time{}, strings.NewReader("the "+r.URL.Path))
		case "/bundle":
			m.served++
			_, _ = w.Write(bundle.Bytes())
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(m.srv.Close)
	t.Setenv(envMacHostManifestURL, m.srv.URL+"/manifest")
	t.Setenv(envMacHostPubKey, pubPath)

	e := &Env{HomeDir: home, Cfg: Config{APIURL: m.srv.URL}} // not production's public base
	errOut := &bytes.Buffer{}
	e.Out, e.ErrOut = &bytes.Buffer{}, errOut
	return e, errOut, m
}

// doSudo applies the commands the install and the removal run as root.
func (m *d2Mac) doSudo(args ...string) error {
	m.sudo = append(m.sudo, strings.Join(args, " "))
	if m.refuse {
		return errors.New("exit status 1")
	}
	a := make([]string, len(args))
	for i, s := range args {
		a[i] = m.mapped(s)
	}
	switch filepath.Base(a[0]) {
	case "mkdir":
		for _, d := range a[2:] {
			if err := os.MkdirAll(d, 0o755); err != nil {
				return err
			}
		}
	case "rm":
		for _, f := range a[2:] {
			if err := os.RemoveAll(f); err != nil {
				return err
			}
		}
	case "ditto":
		return copyMacTree(a[1], a[2])
	case "ln":
		_ = os.Remove(a[3])
		return os.Symlink(args[2], a[3])
	case "install":
		b, err := os.ReadFile(a[len(a)-2])
		if err != nil {
			return err
		}
		mode := os.FileMode(0o644)
		if a[2] == "0600" {
			mode = 0o600
		}
		if err := os.MkdirAll(filepath.Dir(a[len(a)-1]), 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(a[len(a)-1], b, mode); err != nil {
			return err
		}
		return os.Chmod(a[len(a)-1], mode)
	case "chmod":
		return applyFakeChmod(a[1:])
	case "launchctl":
		if len(a) == 3 && a[1] == "bootout" {
			delete(m.jobs, a[2])
		}
	}
	return nil // chown, hdiutil, true
}

func applyFakeChmod(args []string) error {
	recursive := false
	if len(args) > 0 && args[0] == "-R" {
		recursive = true
		args = args[1:]
	}
	if len(args) < 2 {
		return nil
	}
	spec, targets := args[0], args[1:]
	applyOne := func(p string, info os.FileInfo) error {
		cur := info.Mode().Perm()
		switch spec {
		case "0755":
			return os.Chmod(p, 0o755)
		case "0700":
			return os.Chmod(p, 0o700)
		case "go-w":
			return os.Chmod(p, cur&^0o022)
		case "a+rX,go-w":
			next := (cur | 0o444) &^ 0o022
			if info.IsDir() || cur&0o111 != 0 {
				next |= 0o111
			}
			return os.Chmod(p, next)
		default:
			return fmt.Errorf("fake chmod: unsupported mode %q", spec)
		}
	}
	for _, t := range targets {
		if !recursive {
			st, err := os.Stat(t)
			if err != nil {
				return err
			}
			if err := applyOne(t, st); err != nil {
				return err
			}
			continue
		}
		if err := filepath.Walk(t, func(p string, info os.FileInfo, err error) error {
			if err != nil {
				return err
			}
			return applyOne(p, info)
		}); err != nil {
			return err
		}
	}
	return nil
}

// printDomain is `launchctl print <domain>`: its services block, one
// "PID LASTEXIT LABEL" row per job loaded there.
func (m *d2Mac) printDomain(dom string) []byte {
	var b strings.Builder
	b.WriteString(dom + " = {\n\tservices = {\n")
	for j := range m.jobs {
		for _, prefix := range []string{machost.GuestPrefix, machost.BasePrefix} {
			if d, label, ok := strings.Cut(j, "/"+prefix); ok && d == dom {
				fmt.Fprintf(&b, "\t\t%d\t0\t%s\n", 4242, prefix+label)
			}
		}
	}
	b.WriteString("\t}\n}\n")
	return []byte(b.String())
}

func copyMacTree(src, dst string) error {
	return filepath.Walk(src, func(p string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(src, p)
		to := filepath.Join(dst, rel)
		if info.IsDir() {
			return os.MkdirAll(to, 0o755)
		}
		in, err := os.Open(p)
		if err != nil {
			return err
		}
		defer func() { _ = in.Close() }()
		out, err := os.OpenFile(to, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, info.Mode())
		if err != nil {
			return err
		}
		_, err = io.Copy(out, in)
		if cerr := out.Close(); err == nil {
			err = cerr
		}
		return err
	})
}

func (m *d2Mac) sudoed(prefix string) bool {
	for _, s := range m.sudo {
		if strings.HasPrefix(s, prefix) {
			return true
		}
	}
	return false
}

func addOnD2Mac(t *testing.T, e *Env) (*fakeapi.Fake, error) {
	t.Helper()
	fake := fakeapi.New(fakeapi.Options{})
	t.Cleanup(fake.Close)
	e.Client = newLifecycleEnv(t, fake).Client
	return fake, HostAddCmd(context.Background(), e, "mac-mini")
}

func TestMacHostAddInstallsDesign2(t *testing.T) {
	e, errOut, m := newD2Mac(t)
	if _, err := addOnD2Mac(t, e); err != nil {
		t.Fatalf("host add: %v\n%s", err, errOut)
	}
	p := macHostPaths
	// The bundle is current, hostd and the updater are LaunchDaemons.
	if v := (machost.Paths{Root: m.mapped(p.Root)}).CurrentVersion(); v != d2TestVersion {
		t.Errorf("current version %q", v)
	}
	for _, f := range []string{machost.HostdPlist(), machost.UpdatePlist(), machost.NewsyslogConf, p.APICA(), p.Record()} {
		if _, err := os.Stat(m.mapped(f)); err != nil {
			t.Errorf("%s was not installed: %v", f, err)
		}
	}
	plist, _ := os.ReadFile(m.mapped(machost.HostdPlist()))
	if !strings.Contains(string(plist), "<string>--mac-user</string>\n    <string>dev</string>") {
		t.Errorf("hostd does not run the VMs as the Mac's user:\n%s", plist)
	}
	// The token and the key: root's alone, and gone from the user's cache.
	for _, f := range []string{p.JoinToken(), p.HubJSON()} {
		st, err := os.Stat(m.mapped(f))
		if err != nil || st.Mode().Perm() != 0o600 {
			t.Errorf("%s: %v %v", f, st, err)
		}
	}
	hub, _ := os.ReadFile(m.mapped(p.HubJSON()))
	if !strings.Contains(string(hub), `"edge_endpoint"`) {
		t.Errorf("hub.json is not the bundle's wg: %s", hub)
	}
	cache, _ := os.UserCacheDir()
	for _, n := range []string{"join-token", "hub.json"} {
		if _, err := os.Stat(filepath.Join(cache, "repose", "host", n)); err == nil {
			t.Errorf("the user's copy of %s outlived the install", n)
		}
	}
	var rec machost.Record
	b, _ := os.ReadFile(m.mapped(p.Record()))
	if json.Unmarshal(b, &rec) != nil || rec.Host != "mac-mini" || rec.User != "dev" || rec.Version != d2TestVersion {
		t.Errorf("install record %s", b)
	}
	if !m.sudoed("/bin/launchctl bootstrap system " + machost.HostdPlist()) {
		t.Errorf("hostd was not bootstrapped: %v", m.sudo)
	}
	// Every root step went through sudo, and the binaries became root's.
	if !m.sudoed("/usr/sbin/chown -R root:wheel " + p.Version(d2TestVersion)) {
		t.Errorf("the binaries are not root's: %v", m.sudo)
	}
	said := errOut.String()
	for _, w := range []string{"mac-mini: installing repose on this Mac.", "Downloading repose " + d2TestVersion, "Connecting this Mac to your account", "Connected.\n", macLockNotice + "\nYour new projects run on this Mac.\n"} {
		if !strings.Contains(said, w) {
			t.Errorf("progress does not say %q:\n%s", w, said)
		}
	}
	for _, not := range []string{"appliance", "vfkit"} {
		if strings.Contains(said, not) {
			t.Errorf("design 2's install talks of %q:\n%s", not, said)
		}
	}
}

// The first base starts with the command and is there for hostd, which
// launchd starts after it; the user's copy goes once the Mac has joined.
func TestMacHostAddStartsTheFirstBase(t *testing.T) {
	e, errOut, m := newD2Mac(t)
	macFreeBytes = func(string) int64 { return 100e9 }
	d := func(p string) string { s := sha256.Sum256([]byte("the " + p)); return hex.EncodeToString(s[:]) }
	m.base = &basefetch.Base{Version: "2026.12.22.1", URL: m.srv.URL + "/rootfs", SHA256: d("/rootfs"), KernelURL: m.srv.URL + "/kernel", KernelSHA256: d("/kernel"),
		InitramfsURL: m.srv.URL + "/initramfs", InitramfsSHA256: d("/initramfs")}
	var seed map[string]*os.File
	sudo := macSudo
	macSudo = func(args ...string) error {
		<-e.macBase.done // a password takes longer than three small files
		if len(args) > 1 && args[1] == "bootstrap" && seed == nil {
			seed = basefetch.OpenSeed(m.mapped(macHostPaths.State())) // hostd's start
		}
		return sudo(args...)
	}
	if _, err := addOnD2Mac(t, e); err != nil {
		t.Fatalf("host add: %v\n%s", err, errOut)
	}
	for _, p := range []string{"/kernel", "/initramfs", "/rootfs"} {
		f := seed[d(p)]
		if f == nil {
			t.Fatalf("hostd finds %d files and not %s", len(seed), p)
		}
		if b, _ := io.ReadAll(f); string(b) != "the "+p {
			t.Errorf("%s holds %q", p, b)
		}
	}
	if _, err := os.Stat(macBaseDir()); err == nil {
		t.Error("the user's copy outlived the join")
	}
}

func TestMacHostAddRefusesBeforeTheMint(t *testing.T) {
	for _, c := range []struct {
		name  string
		setup func(*Env, *d2Mac)
		want  string
	}{
		{"repose is here already", func(_ *Env, m *d2Mac) {
			_ = os.MkdirAll(m.mapped(machost.Root), 0o755)
			_ = os.WriteFile(m.mapped(macHostPaths.Record()), []byte(`{"host":"mac-old"}`), 0o644)
		}, "This Mac is mac-old already"},
		{"macOS 13", func(*Env, *d2Mac) {
			inner := macExec
			macExec = func(n string, a ...string) ([]byte, error) {
				if n == "sw_vers" {
					return []byte("13.6\n"), nil
				}
				return inner(n, a...)
			}
		}, "repose needs macOS 14 or later"},
	} {
		t.Run(c.name, func(t *testing.T) {
			e, _, m := newD2Mac(t)
			c.setup(e, m)
			_, err := addOnD2Mac(t, e)
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("host add = %v, want %q", err, c.want)
			}
			if hs, err := e.Client.ListHosts(context.Background()); err != nil || len(hs) != 0 {
				t.Errorf("a refused install minted hosts: %v %v", hs, err)
			}
			if m.served != 0 || len(m.sudo) != 0 {
				t.Errorf("a refused install fetched (%d) or ran sudo (%v)", m.served, m.sudo)
			}
		})
	}
}

func TestMacHostAddSudoRefusedSaysTheWayOn(t *testing.T) {
	e, _, m := newD2Mac(t)
	m.refuse = true
	_, err := addOnD2Mac(t, e)
	if err == nil {
		t.Fatal("an install whose sudo refused succeeded")
	}
	for _, w := range []string{"mac-mini is in your account already", "repose host add --join-file", "join-mac-mini"} {
		if !strings.Contains(err.Error(), w) {
			t.Errorf("the refusal does not say %q:\n%v", w, err)
		}
	}
	if _, serr := os.Stat(m.mapped(machost.HostdPlist())); serr == nil {
		t.Error("a job was installed although sudo refused")
	}
}

func TestMacHostAddSaysWhenTheMacDoesNotJoin(t *testing.T) {
	e, _, m := newD2Mac(t)
	m.joinErr = errors.New("hostd runs and has not reached repose yet")
	_, err := addOnD2Mac(t, e)
	if err == nil || !strings.Contains(err.Error(), "hasn't connected to your account") || !strings.Contains(err.Error(), machost.HostdLog()) {
		t.Fatalf("host add = %v", err)
	}
}

func TestMacHostAddRefusesATamperedBundle(t *testing.T) {
	e, _, m := newD2Mac(t)
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/manifest" {
			resp, err := http.Get(m.srv.URL + "/manifest")
			if err == nil {
				_, _ = io.Copy(w, resp.Body)
				_ = resp.Body.Close()
			}
			return
		}
		http.NotFound(w, r)
	}))
	defer other.Close()
	// A different key: the manifest's signature does not verify.
	k, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	der, _ := x509.MarshalPKIXPublicKey(&k.PublicKey)
	wrong := filepath.Join(t.TempDir(), "wrong.pem")
	_ = os.WriteFile(wrong, pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der}), 0o644)
	t.Setenv(envMacHostPubKey, wrong)
	_, err := addOnD2Mac(t, e)
	if err == nil || !strings.Contains(err.Error(), "signature does not verify") {
		t.Fatalf("host add = %v", err)
	}
	if m.served != 0 || len(m.sudo) != 0 {
		t.Errorf("an unverified manifest was acted on: served %d, sudo %v", m.served, m.sudo)
	}
}

func TestMacHostRmTakesItAllOff(t *testing.T) {
	e, errOut, m := newD2Mac(t)
	if _, err := addOnD2Mac(t, e); err != nil {
		t.Fatal(err)
	}
	p := macHostPaths
	// A machine's job, a base-image NBD server job, its volume, and a login share attached under the root.
	_ = os.MkdirAll(m.mapped(p.Launchd()), 0o755)
	_ = os.WriteFile(m.mapped(filepath.Join(p.Launchd(), machost.GuestPrefix+"g1.plist")), []byte("x"), 0o644)
	baseLabel := machost.BasePrefix + "2026.12.24.1-arm64"
	_ = os.WriteFile(m.mapped(filepath.Join(p.Launchd(), baseLabel+".plist")), []byte("x"), 0o644)
	if m.jobs == nil {
		m.jobs = map[string]bool{}
	}
	m.jobs["system/"+baseLabel] = true
	_ = os.MkdirAll(m.mapped(p.Volumes()), 0o755)
	_ = os.WriteFile(m.mapped(filepath.Join(p.Volumes(), "g1.raw")), []byte("a disk"), 0o644)
	share := filepath.Join(p.Root, "users", "dev", "claude-auth")
	m.mounts = "/dev/disk3s1s1 on / (apfs, sealed)\n/dev/disk5s1 on " + share + " (apfs, local, nodev, nosuid, journaled)\n"
	m.sudo = nil
	if err := HostRmCmd(context.Background(), e, "mac-mini", true, nil); err != nil {
		t.Fatalf("host rm: %v\n%s", err, errOut)
	}
	for _, w := range []string{
		"/bin/launchctl bootout system/" + machost.HostdLabel,
		"/bin/launchctl bootout system/" + machost.UpdateLabel,
		"/bin/launchctl kill SIGKILL gui/" + fmt.Sprint(os.Getuid()) + "/" + machost.GuestPrefix + "g1",
		"/bin/launchctl kill SIGKILL system/" + baseLabel,
		"/bin/launchctl bootout system/" + baseLabel,
		"/usr/bin/hdiutil detach -quiet -force " + share,
	} {
		if !m.sudoed(w) {
			t.Errorf("removal did not run %q: %v", w, m.sudo)
		}
	}
	if strings.Contains(errOut.String(), "2 machines") {
		t.Errorf("base-disk server was counted as a machine: %s", errOut)
	}
	for _, f := range []string{p.Root, machost.HostdPlist(), machost.UpdatePlist(), machost.NewsyslogConf, machost.LogDir} {
		if _, err := os.Stat(m.mapped(f)); err == nil {
			t.Errorf("%s is still on the Mac", f)
		}
	}
	// Reinstall works after.
	m.sudo = nil
	e2 := *e
	fake := fakeapi.New(fakeapi.Options{})
	defer fake.Close()
	e2.Client = newLifecycleEnv(t, fake).Client
	if err := HostAddCmd(context.Background(), &e2, "mac-mini2"); err != nil {
		t.Fatalf("reinstall: %v", err)
	}
	if r := macRecord(); r == nil || r.Host != "mac-mini2" {
		t.Errorf("record after the reinstall: %+v", r)
	}
}

func TestMacHostRmOfAnotherHostKeepsThisMac(t *testing.T) {
	e, errOut, m := newD2Mac(t)
	if _, err := addOnD2Mac(t, e); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(m.mapped(macHostPaths.Record()), []byte(`{"host":"mac-other"}`), 0o644)
	m.sudo = nil
	if err := HostRmCmd(context.Background(), e, "mac-mini", true, nil); err != nil {
		t.Fatal(err)
	}
	if len(m.sudo) != 0 {
		t.Errorf("removing another host touched this Mac: %v", m.sudo)
	}
	if !strings.Contains(errOut.String(), "This Mac runs mac-other, not mac-mini; repose stays on it.") {
		t.Errorf("said: %s", errOut)
	}
}

// hostRunSteps is I-1776's removal of the appliance, step by step; the
// line `host run` prints must carry every one of them.
var hostRunSteps = []string{
	"launchctl bootout gui/$(id -u)/run.repose.appliance",
	"sudo launchctl bootout system/run.repose.appliance",
	"pkill -x vfkit",
	"sudo rm -f /Library/LaunchDaemons/run.repose.appliance.plist",
	"rm -f ~/Library/LaunchAgents/run.repose.appliance.plist",
	"rm -rf ~/Library/Application\\ Support/repose ~/Library/Logs/repose",
}

func runHostRun(t *testing.T, ctx context.Context) (string, error) {
	t.Helper()
	var out bytes.Buffer
	cmd := newHostCmd(func() (*Env, error) { return &Env{}, nil }, &globalFlags{})
	cmd.SetErr(&out)
	cmd.SetArgs([]string{"run"})
	err := cmd.ExecuteContext(ctx)
	return out.String(), err
}

func TestHostRunOnAD1MacSaysHowToRemoveIt(t *testing.T) {
	old := onAppleSilicon
	t.Cleanup(func() { onAppleSilicon = old })
	onAppleSilicon = func() bool { return true }
	ctx, cancel := context.WithCancel(context.Background())
	cancel() // launchd's SIGTERM, already sent
	said, err := runHostRun(t, ctx)
	if err != nil {
		t.Fatalf("host run exited with %v; launchd would start it again every ten seconds", err)
	}
	for _, step := range hostRunSteps {
		if !strings.Contains(said, step) {
			t.Errorf("host run does not say %q:\n%s", step, said)
		}
	}
}

// Off a Mac there is no launchd job to wait for: `host run` says its
// line and exits at once (rv-cli P3-8: it waited forever on Linux).
func TestHostRunOffAMacExitsAtOnce(t *testing.T) {
	old := onAppleSilicon
	t.Cleanup(func() { onAppleSilicon = old })
	onAppleSilicon = func() bool { return false }
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	said, _ := runHostRun(t, ctx)
	if ctx.Err() != nil {
		t.Fatal("host run off a Mac waited for a signal that never comes")
	}
	if !strings.Contains(said, "no longer runs") {
		t.Errorf("host run said %q", said)
	}
}

func TestHostRunHelpNamesNoInternalNoun(t *testing.T) {
	cmd := newHostCmd(func() (*Env, error) { return &Env{}, nil }, &globalFlags{})
	run, _, err := cmd.Find([]string{"run"})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(run.Short, "design 1") || !strings.Contains(run.Short, "the Mac appliance an earlier repose installed") {
		t.Errorf("host run's help says %q", run.Short)
	}
}

// TestFreeDiskIsInTheGBFinderShows is ENG-87: the free disk the Mac's
// check states is in the GB that Finder and `df -H` show (10^9 bytes),
// not GiB under the word GB. The council's volume: 48,937,352 KiB free,
// which Finder calls 50 GB and the CLI called 46.
func TestFreeDiskIsInTheGBFinderShows(t *testing.T) {
	if got := gbOf(48937352 * 1024); got != 50 {
		t.Fatalf("gbOf = %d, want 50", got)
	}
	if got := gbOf(9_999_999_999); got != 9 {
		t.Fatalf("gbOf just under 10 GB = %d, want 9", got)
	}
}

// TestLowMemoryLine: a Mac under 16 GB gets a warning, a 16 GB one and an
// unread figure none (I-2062).
func TestLowMemoryLine(t *testing.T) {
	for _, c := range []struct {
		mem  int64
		warn bool
	}{{8 << 30, true}, {12 << 30, true}, {16 << 30, false}, {15<<30 + 1<<29, false}, {0, false}} {
		got := lowMemoryLine(c.mem)
		if (got != "") != c.warn {
			t.Errorf("lowMemoryLine(%d GiB) = %q, want a warning: %v", c.mem>>30, got, c.warn)
		}
		if c.warn && !strings.Contains(got, fmt.Sprintf("%d GB", c.mem>>30)) {
			t.Errorf("lowMemoryLine(%d GiB) = %q names no figure", c.mem>>30, got)
		}
	}
}
