//go:build !desktopd

package cli

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"golang.org/x/term"

	"github.com/heracraft/repose/internal/basefetch"
	"github.com/heracraft/repose/internal/hostd/control"
	"github.com/heracraft/repose/internal/machost"
)

// `repose host add` on a Mac with Apple silicon installs design 2
// (DECISIONS I-1662, I-1664, I-1684): hostd as a root LaunchDaemon that
// starts when the Mac boots, each machine its own Virtualization.framework
// VM in a launchd job of its own, the tools hostd runs beside it, and the
// updater (I-1686), all from one bundle in the release hostd-<version>:
// manifest-darwin.json, signed with the release key, names the bundle and
// its SHA-256. Everything is root's, under /Library (internal/machost has
// the layout and why). One step takes sudo, the copy into /Library and
// the two launchd jobs; the download and every check run as the user
// first. Then hostd registers with the join bundle over the edge tunnel,
// and the command returns when it has joined the account.

// macHostVersion is the oldest hostd-<version> `repose host add` installs
// on a Mac, and the one it installs when it cannot learn the newest
// (DECISIONS I-2674). The release must be published before a CLI that
// names it (TestReleaseAssetsAnswerAnonymously checks it answers).
const macHostVersion = "2026.12.22.1"

// The Mac's lab knobs: a manifest to install from and the key it is
// signed with, for the Mac days before a release exists. No Mac owner
// sets them (docs_test lists them as internal).
const (
	envMacHostManifestURL = "REPOSE_MAC_HOST_MANIFEST_URL"
	envMacHostPubKey      = "REPOSE_MAC_HOST_PUBKEY"
)

// macHostPaths is the layout; tests move its root.
var macHostPaths = machost.Default

// macFS maps an absolute path on the Mac to where it is; a test points
// it into a temporary directory, so the same code reads the files the
// fake sudo wrote.
var macFS = func(p string) string { return p }

// macJoinWait is how long `repose host add` waits for hostd to join.
var macJoinWait = 3 * time.Minute

// macRecord is this Mac's install record, nil when repose is not
// installed here.
func macRecord() *machost.Record {
	b, err := os.ReadFile(macFS(macHostPaths.Record()))
	if err != nil {
		return nil
	}
	var r machost.Record
	if json.Unmarshal(b, &r) != nil {
		return nil
	}
	return &r
}

// macHostPresent is whether anything of design 2 is on this Mac to
// remove, finished or not: the record, the launchd job, or the root.
func macHostPresent() bool {
	if !onAppleSilicon() {
		return false
	}
	for _, p := range []string{macHostPaths.Record(), machost.HostdPlist(), macHostPaths.Root} {
		if _, err := os.Stat(macFS(p)); err == nil {
			return true
		}
	}
	return false
}

// checkMacForHost is the refusal a Mac that cannot run repose reads.
// macOS 14 is repose-vm's target and the first with Virtualization's
// save and restore; memory is macOS's 4 GiB plus one 2 GiB machine and
// room (I-1666's floors).
func checkMacForHost(f macFacts) error {
	major, _, _ := strings.Cut(f.OS, ".")
	if n, err := strconv.Atoi(major); err != nil || n < 14 {
		return exitf(ExitGeneric, "macOS %s is older than 14; repose needs macOS 14 or later.", f.OS)
	}
	if !f.HV {
		return exitf(ExitGeneric, "This Mac reports no virtualization support (kern.hv_support).")
	}
	if f.MemBytes < 7_500_000_000 {
		return exitf(ExitGeneric, "This Mac has %d GB of memory; repose needs 8 GB or more.", f.MemBytes>>30)
	}
	return nil
}

// lowMemoryBytes is where a host's machines turn slow: under 16 GB, the
// system and two agents with their tools use all of it (owner,
// 2026-12-07, I-2062). A 16 GB Mac reports 16 GiB and a 16 GB Linux box
// about 15.5 GiB, so the line starts below 14 GiB.
const lowMemoryBytes = 14 << 30

// lowMemoryLine is the warning `repose host add` ends with on a Mac under
// 16 GB, or "". It warns and installs: the Mac is its owner's to judge.
func lowMemoryLine(memBytes int64) string {
	if memBytes <= 0 || memBytes >= lowMemoryBytes {
		return ""
	}
	return fmt.Sprintf("Warning: this Mac has %d GB of memory. Your machines will be slow; repose needs 16 GB.", (memBytes+1<<29)>>30)
}

// macHostCanInstall is every refusal that needs no host, run before one
// is minted (the mint is not free to undo, I-1422).
func macHostCanInstall() error {
	if os.Geteuid() == 0 {
		return exitf(ExitUsage, "Run `repose host add` as yourself, not as root; it asks for your password when it needs it.")
	}
	facts, err := readMacFacts()
	if err != nil {
		return exitf(ExitGeneric, "Could not read this Mac's facts: %v", err)
	}
	if err := checkMacForHost(facts); err != nil {
		return err
	}
	if r := macRecord(); r != nil {
		return exitf(ExitGeneric, "This Mac is %s already; `repose host rm %s` takes it off first.", r.Host, r.Host)
	}
	if free := freeGBOf(macFS("/Library")); free > 0 && free < macHostMinFreeGB {
		return exitf(ExitGeneric, "This Mac has %d GB free; repose needs %d GB for itself and a machine's base image.", free, macHostMinFreeGB)
	}
	return nil
}

// macHostMinFreeGB is the bundle (about 50 MB), the guest base a first
// machine fetches (about 3 GB) and that machine's first writes.
const macHostMinFreeGB = 10

// macJoin is the install argument split as hostd reads it: the one-shot
// token and the bundle's place on the hub (hub.json).
type macJoin struct {
	Token string
	Hub   json.RawMessage
}

func decodeMacJoin(s string) (macJoin, error) {
	if _, err := decodeJoinBundle(s); err != nil {
		return macJoin{}, err
	}
	raw, _ := base64.RawURLEncoding.DecodeString(strings.TrimSpace(s))
	var b struct {
		Token string          `json:"token"`
		WG    json.RawMessage `json:"wg"`
	}
	if err := json.Unmarshal(raw, &b); err != nil {
		return macJoin{}, errors.New("the argument is not what `repose host add` printed")
	}
	var wg map[string]any
	if json.Unmarshal(b.WG, &wg) != nil || wg["private_key"] == nil || wg["address"] == nil || wg["edge_pubkey"] == nil || wg["edge_endpoint"] == nil {
		// Without its place on the hub a Mac cannot reach the api: it has
		// no WireGuard but the one hostd brings up from this (I-1670).
		return macJoin{}, errors.New("the argument carries no place on repose's network; it is from an older repose. Run `repose host rm` and `repose host add` again")
	}
	return macJoin{Token: b.Token, Hub: b.WG}, nil
}

// macHostInstall installs repose on this Mac with the argument and waits
// for hostd to join. h is the host the api just made, or nil on the
// --join path; argumentPath is where the argument is kept for a retry.
func macHostInstall(ctx context.Context, e *Env, argument string, h *Host, argumentPath string) error {
	hostName, hostID := "", ""
	if h != nil {
		hostName, hostID = h.Name, h.ID
	}
	if !onAppleSilicon() {
		return exitf(ExitGeneric, "repose installs on a Mac with Apple silicon; `repose host add` elsewhere prints the step for the machine being added.")
	}
	join, err := decodeMacJoin(argument)
	if err != nil {
		return exitf(ExitUsage, "%s", err.Error())
	}
	if hostName == "" {
		// The --join path has had no checks yet.
		if err := macHostCanInstall(); err != nil {
			return err
		}
	}
	// No repose on this Mac yet: any machine job loaded now is one a
	// removal left running, its files gone (ENG-407).
	leftovers := !macHostPresent()
	user, err := macUser()
	if err != nil {
		return err
	}
	uid := os.Getuid()
	e.startMacBase(ctx)

	cache, err := os.UserCacheDir()
	if err != nil {
		return err
	}
	stage := filepath.Join(cache, "repose", "host")
	if err := os.MkdirAll(stage, 0o700); err != nil {
		return err
	}
	_ = os.Chmod(stage, 0o700)
	failed := func(what string, err error) error {
		return exitf(ExitGeneric, "%s", macInstallFailed(what, err, argumentPath, hostName))
	}

	m, err := macHostManifest(ctx, e, stage, hostID)
	if err != nil {
		return failed("Repose for this Mac", err)
	}
	_, _ = fmt.Fprintf(e.ErrOut, "Downloading repose %s\n", m.Version)
	bundle := filepath.Join(stage, machost.Bundle)
	resume := e.macBase.pause()
	_, err = fetchTo(ctx, e.downloadHTTP(), e.ErrOut, m.Darwin.ARM64.URL, bundle, m.Darwin.ARM64.SHA256)
	resume()
	if err != nil {
		return failed("Repose for this Mac", err)
	}
	unpacked := filepath.Join(stage, m.Version)
	_ = os.RemoveAll(unpacked)
	f, err := os.Open(bundle)
	if err != nil {
		return err
	}
	v, err := machost.ExtractBundle(f, unpacked)
	_ = f.Close()
	if err != nil || v != m.Version {
		return exitf(ExitGeneric, "The bundle for this Mac is not the one its manifest names (%v); nothing was installed.", err)
	}
	if out, err := macExec(filepath.Join(unpacked, "bin", "hostd"), "version"); err != nil || strings.TrimSpace(string(out)) != "hostd "+m.Version {
		return exitf(ExitGeneric, "hostd %s does not run on this Mac (%v); nothing was installed.", m.Version, err)
	}

	p := macHostPaths
	rec, _ := json.Marshal(machost.Record{Host: hostName, User: user, UID: uid, Version: m.Version})
	var updArgs []string
	if u := os.Getenv(envMacHostManifestURL); u != "" {
		updArgs = append(updArgs, "--manifest-url", u)
	}
	if k := os.Getenv(envMacHostPubKey); k != "" {
		updArgs = append(updArgs, "--pubkey", filepath.Join(p.Root, "update.pub"))
	}
	files := map[string]struct {
		body []byte
		mode string
		dest string
	}{
		"hostd.plist":    {[]byte(machost.HostdPlistText(p, user, machost.DefaultAPI)), "0644", machost.HostdPlist()},
		"update.plist":   {[]byte(machost.UpdatePlistText(p, updArgs)), "0644", machost.UpdatePlist()},
		"newsyslog.conf": {[]byte(machost.NewsyslogText()), "0644", machost.NewsyslogConf},
		"api-ca.pem":     {[]byte(machost.HostCAPEM + "\n"), "0644", p.APICA()},
		"install.json":   {append(rec, '\n'), "0644", p.Record()},
		"join-token":     {[]byte(join.Token + "\n"), "0600", p.JoinToken()},
		"hub.json":       {append([]byte(join.Hub), '\n'), "0600", p.HubJSON()},
	}
	if b := e.macBase.info(); b != nil {
		files[basefetch.SeedFile] = struct {
			body []byte
			mode string
			dest string
		}{b, "0600", filepath.Join(p.State(), basefetch.SeedFile)}
	}
	if k := os.Getenv(envMacHostPubKey); k != "" {
		b, err := os.ReadFile(k)
		if err != nil {
			return err
		}
		files["update.pub"] = struct {
			body []byte
			mode string
			dest string
		}{b, "0644", filepath.Join(p.Root, "update.pub")}
	}
	order := []string{"api-ca.pem", "install.json", "join-token", "hub.json", basefetch.SeedFile, "newsyslog.conf", "update.pub", "hostd.plist", "update.plist"}
	for _, name := range order {
		fl, ok := files[name]
		if !ok {
			continue
		}
		if err := os.WriteFile(filepath.Join(stage, name), fl.body, 0o600); err != nil {
			return err
		}
	}
	// The token and the key are the user's for no longer than the copy.
	defer func() {
		for _, n := range []string{"join-token", "hub.json"} {
			_ = os.Remove(filepath.Join(stage, n))
		}
	}()

	if term.IsTerminal(int(os.Stdin.Fd())) && macSudoAsks() {
		if err := macSudoAsk("Enter your Mac password to install repose: "); err != nil {
			return exitf(ExitGeneric, "%s", macInstallFailed("Repose", errMacPassword, argumentPath, hostName))
		}
	}
	ver := p.Version(m.Version)
	steps := [][]string{
		{"/bin/mkdir", "-p", p.Versions(), p.State(), machost.LogDir, filepath.Dir(machost.NewsyslogConf)},
		// Set modes explicitly so a shell's strict umask (such as 077)
		// never leaves versions/, the log directory, or repose-vm
		// unreadable to the non-root Mac user (DECISIONS I-2735).
		{"/bin/chmod", "0755", p.Root, p.Versions(), machost.LogDir, filepath.Dir(machost.NewsyslogConf)},
		{"/bin/chmod", "0700", p.State()},
		{"/bin/rm", "-rf", ver},
		{"/usr/bin/ditto", unpacked, ver},
		{"/usr/sbin/chown", "-R", "root:wheel", ver},
		{"/bin/chmod", "-R", "a+rX,go-w", ver},
		{"/bin/ln", "-sfhn", filepath.Join("versions", m.Version), p.Current()},
	}
	for _, name := range order {
		fl, ok := files[name]
		if !ok {
			continue
		}
		steps = append(steps, []string{"/usr/bin/install", "-m", fl.mode, "-o", "root", "-g", "wheel", filepath.Join(stage, name), fl.dest})
	}
	for _, s := range steps {
		if err := macSudo(s...); err != nil {
			return exitf(ExitGeneric, "%s", macInstallFailed("Repose", fmt.Errorf("%s: %v", filepath.Base(s[0]), err), argumentPath, hostName))
		}
	}
	// Best-effort macOS Application Firewall allowlist so headless Macs accept
	// direct LAN/VPN SSH on :22220 without a GUI prompt (DECISIONS I-3041).
	hostdBin := filepath.Join(ver, "hostd")
	_ = macSudo("/usr/libexec/ApplicationFirewall/socketfilterfw", "--add", hostdBin)
	_ = macSudo("/usr/libexec/ApplicationFirewall/socketfilterfw", "--unblockapp", hostdBin)
	if leftovers {
		// hostd's Reconcile stops no guest on a state that lists none (the
		// day-2 review of I-2010), so the install stops them here.
		for _, j := range append(macGuestJobs(p, []string{"gui/" + strconv.Itoa(os.Getuid()), "system"}), macBaseJobs(p)...) {
			_ = macSudo("/bin/launchctl", "kill", "SIGKILL", j)
			_ = macSudo("/bin/launchctl", "bootout", j)
		}
	}
	e.macBase.handOver() // hostd goes on from here
	for _, job := range []struct{ label, plist string }{{machost.HostdLabel, machost.HostdPlist()}, {machost.UpdateLabel, machost.UpdatePlist()}} {
		if err := macSudo("/bin/launchctl", "bootstrap", "system", job.plist); err != nil {
			// Loaded already: a retry. kickstart -k runs the new files.
			if err := macSudo("/bin/launchctl", "kickstart", "-k", "system/"+job.label); err != nil && job.label == machost.HostdLabel {
				return exitf(ExitGeneric, "launchd took no job for hostd: %v. `repose host rm --local` removes what was installed.", err)
			}
		}
	}
	macFileVaultLine(e)

	// The live line and its clock say that this works and that nothing is
	// left to do on the dashboard: a line that stood still for 40 s read
	// as stuck (I-2659).
	pr := e.newProgress()
	pr.Phase("Connecting this Mac to your account. You don't need to do anything.", "")
	if _, err := macWaitJoined(ctx, p.ControlSock()); err != nil {
		pr.Fail()
		return exitf(ExitGeneric, "This Mac hasn't connected to your account after %d minutes: %v. repose keeps trying; its log is %s.", int(macJoinWait.Minutes()), err, machost.HostdLog())
	}
	pr.End()
	_ = os.RemoveAll(unpacked)
	_ = os.Remove(bundle)
	// hostd opened the files when it started; their space is free once it
	// has read them.
	_ = os.RemoveAll(macBaseDir())
	if argumentPath != "" && hostName != "" {
		// The argument is spent: the registration used its token.
		_ = os.Remove(argumentPath)
	}
	_, _ = fmt.Fprintln(e.ErrOut, "Connected.")
	if facts, err := readMacFacts(); err == nil {
		if line := lowMemoryLine(facts.MemBytes); line != "" {
			_, _ = fmt.Fprintln(e.ErrOut, line)
		}
	}
	// Asked once, here: what decides whether resting machines give their
	// memory back on this Mac (DECISIONS I-1738, amending I-1726).
	macAskLock(ctx, e, user)
	// The last line: where new projects go from now on (I-1740).
	_, _ = fmt.Fprintln(e.ErrOut, newProjectsLine(ctx, e, "", "this Mac"))
	return nil
}

// macHostManifest is the manifest of the hostd this Mac gets, checked
// against the release key: the one the updater would choose for it, so
// nothing replaces hostd in the user's first half hour, and never one
// older than macHostVersion (DECISIONS I-2674). A lab names its own with
// envMacHostManifestURL and its key.
func macHostManifest(ctx context.Context, e *Env, stage, hostID string) (machost.Manifest, error) {
	pub := machost.ReleasePubKeyPEM
	if k := os.Getenv(envMacHostPubKey); k != "" {
		b, err := os.ReadFile(k)
		if err != nil {
			return machost.Manifest{}, err
		}
		pub = string(b)
	}
	at := func(url string) (machost.Manifest, error) {
		body, err := fetchText(ctx, e.downloadHTTP(), url)
		if err != nil {
			return machost.Manifest{}, err
		}
		return machost.ParseManifest([]byte(body), pub)
	}
	if u := os.Getenv(envMacHostManifestURL); u != "" {
		return at(u)
	}
	if m, err := macNewestHostd(ctx, e, stage, hostID); err == nil && machost.CompareVersions(m.Version, macHostVersion) >= 0 {
		return m, nil
	}
	m, err := at(machost.ManifestURL(macHostVersion))
	if err == nil && m.Version != macHostVersion {
		err = fmt.Errorf("the release names %s, not %s", m.Version, macHostVersion)
	}
	return m, err
}

// macNewestHostd asks what the updater asks: the rollout channel, or the
// newest release. GitHub answers 60 such questions an hour to an address,
// so a refusal is normal and macHostVersion stands in.
var macNewestHostd = func(ctx context.Context, e *Env, stage, hostID string) (machost.Manifest, error) {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	dir := filepath.Join(stage, "pick")
	defer func() { _ = os.RemoveAll(dir) }()
	u := &machost.Updater{Paths: machost.Paths{Root: dir}, HTTP: e.downloadHTTP()}
	return u.ForNewHost(ctx, hostID)
}

// macWaitJoined waits for hostd's control socket to say it is registered
// and connected to the api, and returns the host's id.
var macWaitJoined = func(ctx context.Context, sock string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, macJoinWait)
	defer cancel()
	c := control.NewClient(macFS(sock))
	last := errors.New("hostd has not started")
	for {
		s, err := c.Status(ctx)
		switch {
		case err == nil && s.HostID != "" && s.Connected:
			return s.HostID, nil
		case err == nil:
			last = errors.New("hostd runs and has not reached repose yet")
		case ctx.Err() == nil:
			last = errors.New("hostd does not answer yet")
		}
		select {
		case <-ctx.Done():
			return "", last
		case <-time.After(time.Second):
		}
	}
}

// macInstallFailed is what a customer reads when the install stopped
// before hostd ran. The host is on the account already, so a plain
// second `repose host add` is refused by the one-host limit; the install
// alone, with the same argument, is the way on (ENG-117's rule).
func macInstallFailed(what string, err error, argumentPath, hostName string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "%s did not install: %v.\n", what, err)
	if hostName != "" {
		fmt.Fprintf(&b, "%s is in your account already. ", hostName)
	}
	if argumentPath == "" {
		b.WriteString("Run the same `repose host add --join-file` again when the cause is fixed.")
		return b.String()
	}
	fmt.Fprintf(&b, "Run this on the Mac when the cause is fixed; it continues from what is already here:\n"+
		"  repose host add --join-file %s\n"+
		"That file holds the argument. It carries a key, so it is not passed on the command line.", argumentPath)
	return b.String()
}

// macHostRemove takes repose off this Mac: the two daemons, every
// machine's VM (killed: its disk goes with it), the login shares'
// images, and everything under the root and the logs, so the memory and
// the disk are the Mac's again. Progress is reported per phase and per
// machine disk/snapshot so large installs never look hung (I-2773). A
// sudo refusal leaves it as it was and says so.
func macHostRemove(e *Env) error {
	p := macHostPaths
	if term.IsTerminal(int(os.Stdin.Fd())) && macSudoAsks() {
		if err := macSudoAsk("Enter your Mac password to remove repose: "); err != nil {
			return fmt.Errorf("%w, so repose is still on it", errMacPassword)
		}
	}
	if err := macSudo("/usr/bin/true"); err != nil {
		return fmt.Errorf("removing repose takes sudo, which refused: %v", err)
	}
	var pr *progress
	if e != nil && e.ErrOut != nil {
		pr = e.newProgress()
	}

	pr.Phase("Stopping hostd", "Stopped hostd")
	// Not loaded is done already; every step below is best effort but the
	// last, which says whether the files went.
	_ = macSudo("/bin/launchctl", "bootout", "system/"+machost.UpdateLabel)
	_ = macSudo("/bin/launchctl", "bootout", "system/"+machost.HostdLabel)
	uid := os.Getuid()
	if r := macRecord(); r != nil && r.UID > 0 {
		uid = r.UID
	}
	// Each machine's job, in whichever domain it runs (an agent in the
	// user's session, or a system job started with nobody logged in).
	// The labels come from launchd itself: the plist directory is
	// root's, mode 0700, so a listing of it as the user found nothing,
	// and every VM ran on with its files deleted (review-mac 2026-12-06,
	// ENG-407, DECISIONS I-2010).
	doms := []string{"gui/" + strconv.Itoa(uid), "system"}
	jobs := macGuestJobs(p, doms)
	if len(jobs) > 0 {
		label := machinesOn(len(jobs))
		pr.Phase("Stopping "+label, "Stopped "+label)
		for i, j := range jobs {
			if len(jobs) > 1 {
				pr.Relabel(fmt.Sprintf("Stopping %s (%d/%d)", label, i+1, len(jobs)), "Stopped "+label)
			}
			_ = macSudo("/bin/launchctl", "kill", "SIGKILL", j)
			_ = macSudo("/bin/launchctl", "bootout", j)
		}
	}
	// Stop any base-image NBD servers after the machines that read from them.
	for _, j := range macBaseJobs(p) {
		_ = macSudo("/bin/launchctl", "kill", "SIGKILL", j)
		_ = macSudo("/bin/launchctl", "bootout", j)
	}
	// The login shares are disk images attached under the root.
	mounts := macMountsUnder(p.Root)
	if len(mounts) > 0 {
		shareWord := "login share"
		if len(mounts) > 1 {
			shareWord = fmt.Sprintf("%d login shares", len(mounts))
		}
		pr.Phase("Detaching "+shareWord, "Detached "+shareWord)
		for _, mp := range mounts {
			_ = macSudo("/usr/bin/hdiutil", "detach", "-quiet", "-force", mp)
		}
	}
	// Remove machine disks and snapshots entry by entry with live progress
	// so Macs with many large VMs and snapshots never sit silently on a
	// single `rm -rf` (I-2773).
	if guests := macDirEntries(macFS(p.Guests())); len(guests) > 0 {
		noun := "machine disk"
		if len(guests) > 1 {
			noun = fmt.Sprintf("%d machine disks", len(guests))
		}
		pr.Phase("Removing "+noun, "Removed "+noun)
		for i, name := range guests {
			if len(guests) > 1 {
				pr.Relabel(fmt.Sprintf("Removing %s (%d/%d)", noun, i+1, len(guests)), "Removed "+noun)
			}
			_ = macSudo("/bin/rm", "-rf", filepath.Join(p.Guests(), name))
		}
	}
	if snaps := macDirEntries(macFS(p.Snapshots())); len(snaps) > 0 {
		noun := "snapshot"
		if len(snaps) > 1 {
			noun = fmt.Sprintf("%d snapshots", len(snaps))
		}
		pr.Phase("Removing "+noun, "Removed "+noun)
		for i, name := range snaps {
			if len(snaps) > 1 {
				pr.Relabel(fmt.Sprintf("Removing %s (%d/%d)", noun, i+1, len(snaps)), "Removed "+noun)
			}
			_ = macSudo("/bin/rm", "-rf", filepath.Join(p.Snapshots(), name))
		}
	}
	if macPathExists(macFS(p.Base())) || macPathExists(macBaseDir()) {
		pr.Phase("Removing Ubuntu base image", "Removed Ubuntu base image")
		_ = os.RemoveAll(macBaseDir())
		_ = macSudo("/bin/rm", "-rf", p.Base())
	} else {
		_ = os.RemoveAll(macBaseDir())
	}

	pr.Phase("Removing repose files", "Removed repose files")
	for _, f := range []string{machost.HostdPlist(), machost.UpdatePlist(), machost.NewsyslogConf} {
		_ = macSudo("/bin/rm", "-f", f)
	}
	if err := macSudo("/bin/rm", "-rf", p.Root, machost.LogDir); err != nil {
		pr.Fail()
		return fmt.Errorf("%s was not removed: %v", p.Root, err)
	}
	pr.End()
	// A machine still running holds its memory with its files gone: say
	// so, with the one command that frees it, rather than nothing.
	if left := macGuestJobs(p, doms); len(left) > 0 {
		if len(left) == 1 {
			return errors.New("repose is off this Mac, but 1 machine is still running. Restart this Mac to stop it and free its memory")
		}
		return fmt.Errorf("repose is off this Mac, but %d machines are still running. Restart this Mac to stop them and free their memory", len(left))
	}
	return nil
}

// macDirEntries returns the sorted entry names inside dir, or nil when dir
// does not exist or cannot be read.
func macDirEntries(dir string) []string {
	ents, err := os.ReadDir(dir)
	if err != nil || len(ents) == 0 {
		return nil
	}
	names := make([]string, 0, len(ents))
	for _, ent := range ents {
		names = append(names, ent.Name())
	}
	return names
}

func macPathExists(path string) bool {
	if path == "" {
		return false
	}
	_, err := os.Stat(path)
	return err == nil
}

// macGuestJobs are the machines' launchd jobs ("<domain>/<label>"), from
// `launchctl print` of each domain, loaded or running, and from the plist
// directory where the user can read it.
func macGuestJobs(p machost.Paths, doms []string) []string {
	seen := map[string]bool{}
	var jobs []string
	add := func(j string) {
		if !seen[j] {
			seen[j] = true
			jobs = append(jobs, j)
		}
	}
	for _, dom := range doms {
		out, err := macExec("/bin/launchctl", "print", dom)
		if err != nil {
			continue
		}
		for _, label := range launchdLabels(out, machost.GuestPrefix) {
			add(dom + "/" + label)
		}
	}
	ents, _ := os.ReadDir(macFS(p.Launchd()))
	for _, ent := range ents {
		label, ok := strings.CutSuffix(ent.Name(), ".plist")
		if !ok || !strings.HasPrefix(label, machost.GuestPrefix) {
			continue
		}
		// A plist names no domain; only the user's is tried without one
		// in launchd's own list.
		if !slices.ContainsFunc(jobs, func(j string) bool { return strings.HasSuffix(j, "/"+label) }) {
			add(doms[0] + "/" + label)
		}
	}
	return jobs
}

// macBaseJobs are the system launchd jobs ("system/<label>") serving Ubuntu
// images that are still arriving (internal/hostd/basedisk).
func macBaseJobs(p machost.Paths) []string {
	seen := map[string]bool{}
	var jobs []string
	add := func(label string) {
		j := "system/" + label
		if !seen[j] {
			seen[j] = true
			jobs = append(jobs, j)
		}
	}
	if out, err := macExec("/bin/launchctl", "print", "system"); err == nil {
		for _, label := range launchdLabels(out, machost.BasePrefix) {
			add(label)
		}
	}
	ents, _ := os.ReadDir(macFS(p.Launchd()))
	for _, ent := range ents {
		label, ok := strings.CutSuffix(ent.Name(), ".plist")
		if !ok || !strings.HasPrefix(label, machost.BasePrefix) {
			continue
		}
		add(label)
	}
	return jobs
}

// launchdLabels are the labels under "services = {" in `launchctl print
// <domain>` ("PID LASTEXIT LABEL" rows) that start with prefix, whether
// the job runs (a PID) or is only loaded ("-").
func launchdLabels(out []byte, prefix string) []string {
	var labels []string
	in := false
	for _, line := range strings.Split(string(out), "\n") {
		t := strings.TrimSpace(line)
		if !in {
			in = t == "services = {"
			continue
		}
		if t == "}" {
			break
		}
		if f := strings.Fields(t); len(f) == 3 && strings.HasPrefix(f[2], prefix) {
			labels = append(labels, f[2])
		}
	}
	return labels
}

// macMountsUnder lists mount points under dir, deepest first.
func macMountsUnder(dir string) []string {
	out, err := macExec("/sbin/mount")
	if err != nil {
		return nil
	}
	var mps []string
	for _, line := range strings.Split(string(out), "\n") {
		_, rest, ok := strings.Cut(line, " on ")
		if !ok {
			continue
		}
		i := strings.LastIndex(rest, " (")
		if i < 0 {
			continue
		}
		if mp := rest[:i]; strings.HasPrefix(mp, dir+"/") {
			mps = append(mps, mp)
		}
	}
	// Deepest first, so a mount inside another is detached before it.
	for i := 0; i < len(mps); i++ {
		for j := i + 1; j < len(mps); j++ {
			if len(mps[j]) > len(mps[i]) {
				mps[i], mps[j] = mps[j], mps[i]
			}
		}
	}
	return mps
}
