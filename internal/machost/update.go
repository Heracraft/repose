package machost

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/heracraft/repose/internal/hostrollout"
)

// ReleasesURL is where the updater finds the newest hostd-<version>
// release, anonymously, as the Linux updater does (I-1496).
const ReleasesURL = "https://api.github.com/repos/Heracraft/repose/releases?per_page=100"

// ReleaseDownload is where a release's assets are.
const ReleaseDownload = "https://github.com/Heracraft/repose/releases/download"

// ManifestURL is the darwin manifest of one hostd release.
func ManifestURL(version string) string {
	return ReleaseDownload + "/hostd-" + version + "/" + ManifestFile
}

// ChannelURL is the rollout channel the api serves (DECISIONS I-2064).
const ChannelURL = "https://api.repose.run/v1/public/hostd-channel"

// Updater is repose-hostd-update on a Mac (DECISIONS I-1496, I-1686,
// I-2063, I-2064): the version the rollout channel names for this host
// (or, with no channel, the newest signed release) is unpacked beside the
// running one, checked, selftested, and made current by one rename of a
// symlink; hostd restarts and every machine keeps running, since each VM
// is its own launchd job. A launcher that changed reaches a running
// machine by a park and a restore, and only in an unlocked session
// (I-1662); otherwise at the machine's next start. A hostd that does not
// answer with the new version within HealthWait, or that was connected to
// the api before and is not again, is rolled back and its version marked
// bad. The rules are internal/hostrollout's; the state files are the
// Linux updater's (seq, floor, bad, hold, last-result.json, channel.json).
type Updater struct {
	Paths       Paths
	ReleasesURL string // "" is ReleasesURL
	ManifestURL string // a manifest to use instead of the channel or the releases lookup (a lab's)
	// ManifestBase is where hostd-<version>/manifest-darwin.json is found
	// for the version the channel names; "" is ReleaseDownload.
	ManifestBase string
	PubKeyPEM    string // "" is ReleasePubKeyPEM
	// ChannelURL and ChannelPubKeyPEM are the rollout channel; "" is
	// ChannelURL and hostrollout.ChannelPubKeyPEM. With no channel key the
	// updater takes the newest release, as before I-2064.
	ChannelURL       string
	ChannelPubKeyPEM string
	Force            bool // install even when not newer, a bad version, or under a hold
	HTTP             *http.Client
	// Exec runs a command and returns its combined output and error.
	Exec func(ctx context.Context, name string, args ...string) ([]byte, error)
	// Status is the running hostd's answer: its version, whether it holds
	// its stream to the api, and its host id. An error is no answer.
	Status func(ctx context.Context) (StatusAnswer, error)
	// CycleLaunchers parks and restores every running machine, so each
	// runs the new repose-vm; it returns false with a reason when the
	// session cannot restore (locked, nobody logged in).
	CycleLaunchers func(ctx context.Context) (bool, string, error)
	HealthWait     time.Duration // 0 is 5 minutes
	HealthStable   time.Duration // sustained healthy re-check delay; 0 defaults to 5s when HealthWait >= 15s (or 0)
	Now            func() time.Time
	Log            func(event string, kv ...any)
}

// StatusAnswer is what the update reads from `hostd status`.
type StatusAnswer struct {
	Version   string
	Connected bool
	HostID    string
}

// ErrRolledBack is an update whose hostd did not come up; the previous
// version is current again.
var ErrRolledBack = errors.New("the new hostd did not answer or did not reconnect; the previous version is current again")

func (u *Updater) log(event string, kv ...any) {
	if u.Log != nil {
		u.Log(event, kv...)
	}
}

// CurrentVersion is the running bundle's VERSION, "" when none is current.
func (p Paths) CurrentVersion() string {
	b, err := os.ReadFile(filepath.Join(p.Current(), "VERSION"))
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}

// currentDir is the versions/ directory current points at.
func (p Paths) currentDir() string {
	t, err := os.Readlink(p.Current())
	if err != nil {
		return ""
	}
	return filepath.Base(t)
}

// Run is one update pass. nil when the Mac is current, was updated, or
// the channel says to wait.
func (u *Updater) Run(ctx context.Context) error {
	if err := os.MkdirAll(u.Paths.UpdateState(), 0o700); err != nil {
		return err
	}
	lockFile, err := os.OpenFile(filepath.Join(u.Paths.UpdateState(), "lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return err
	}
	defer func() { _ = lockFile.Close() }()
	if err := syscall.Flock(int(lockFile.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		if errors.Is(err, syscall.EWOULDBLOCK) || errors.Is(err, syscall.EAGAIN) {
			u.log("locked")
			return nil
		}
		return err
	}
	defer func() { _ = syscall.Flock(int(lockFile.Fd()), syscall.LOCK_UN) }()

	cur := u.Paths.CurrentVersion()
	if !u.Force && u.joining() {
		u.log("joining", "version", cur)
		return nil
	}
	m, down, err := u.pick(ctx, cur)
	if err != nil || m == nil {
		return err
	}
	if !u.Force && u.bad()[m.Version] {
		u.log("bad_version", "version", m.Version)
		return nil
	}
	if err := os.MkdirAll(u.Paths.Versions(), 0o755); err != nil {
		return err
	}
	// Repair modes on root and versions/ so a Mac installed under a
	// strict umask recovers on its next update (DECISIONS I-2735).
	if err := os.Chmod(u.Paths.Root, 0o755); err != nil {
		return err
	}
	if err := os.Chmod(u.Paths.Versions(), 0o755); err != nil {
		return err
	}
	tmp := filepath.Join(u.Paths.UpdateState(), "bundle.tmp")
	if err := u.fetch(ctx, m.Darwin.ARM64, tmp); err != nil {
		return err
	}
	defer func() { _ = os.Remove(tmp) }()
	staged := u.Paths.Version(m.Version) + ".new"
	_ = os.RemoveAll(staged)
	f, err := os.Open(tmp)
	if err != nil {
		return err
	}
	v, err := ExtractBundle(f, staged)
	_ = f.Close()
	if err != nil {
		_ = os.RemoveAll(staged)
		u.markBad(m.Version)
		u.result("selftest_failed", m.Version, cur)
		return err
	}
	if v != m.Version {
		_ = os.RemoveAll(staged)
		u.markBad(m.Version)
		u.result("selftest_failed", m.Version, cur)
		return fmt.Errorf("the bundle says %s, the manifest %s", v, m.Version)
	}
	newHostd := filepath.Join(staged, "bin", "hostd")
	out, err := u.Exec(ctx, newHostd, "version")
	if got := strings.TrimSpace(string(out)); err != nil || got != "hostd "+m.Version {
		_ = os.RemoveAll(staged)
		u.markBad(m.Version)
		u.result("selftest_failed", m.Version, cur)
		return fmt.Errorf("the bundle's hostd answers %q, not hostd %s", got, m.Version)
	}
	// The new hostd checks what it needs from this Mac before it replaces
	// the running one (I-2063). Exit 2 is a hostd older than selftest.
	if out, err := u.Exec(ctx, newHostd, "selftest"); err != nil {
		var ee interface{ ExitCode() int }
		if errors.As(err, &ee) && ee.ExitCode() == 2 {
			u.log("selftest_absent", "version", m.Version)
		} else {
			_ = os.RemoveAll(staged)
			u.markBad(m.Version)
			u.result("selftest_failed", m.Version, cur)
			return fmt.Errorf("the bundle's hostd selftest failed: %s", strings.TrimSpace(string(out)))
		}
	}
	dest := u.Paths.Version(m.Version)
	if _, err := os.Stat(dest); err == nil {
		if m.Version == cur {
			// A forced reinstall of the running version: the running
			// files stay until the swap is done.
			dest = dest + ".r" + fmt.Sprint(time.Now().Unix())
		} else {
			_ = os.RemoveAll(dest)
		}
	}
	if err := os.Rename(staged, dest); err != nil {
		return err
	}
	wasConnected := u.connected(ctx)
	prev := u.Paths.currentDir()
	prevLauncher, _ := FileSHA256(u.Paths.Bin("repose-vm"))
	if err := u.swap(filepath.Base(dest)); err != nil {
		return err
	}
	u.log("swapped", "from", prev, "to", m.Version)
	restartErr := u.restartHostd(ctx)
	if restartErr == nil {
		restartErr = u.waitHealthy(ctx, m.Version, wasConnected)
	}
	if restartErr != nil {
		u.markBad(m.Version)
		u.result("rolled_back", m.Version, cur)
		if prev == "" {
			_ = os.RemoveAll(dest)
			return fmt.Errorf("the new hostd did not answer: %w", restartErr)
		}
		_ = u.swap(prev)
		_ = u.restartHostd(ctx)
		if filepath.Base(dest) != prev {
			_ = os.RemoveAll(dest)
		}
		u.log("rolled_back", "to", prev, "from", m.Version, "connected_before", wasConnected)
		return ErrRolledBack
	}
	newLauncher, _ := FileSHA256(u.Paths.Bin("repose-vm"))
	if prevLauncher != "" && newLauncher != prevLauncher && u.CycleLaunchers != nil {
		ok, why, err := u.CycleLaunchers(ctx)
		switch {
		case err != nil:
			u.log("launcher_cycle_failed", "err", err.Error())
		case !ok:
			u.log("launcher_waits", "reason", why)
		default:
			u.log("launcher_cycled")
		}
	}
	u.prune(filepath.Base(dest), prev)
	u.result("updated", m.Version, cur)
	dir := "up"
	if down {
		dir = "down"
	}
	u.log("updated", "version", m.Version, "direction", dir)
	return nil
}

// joining is a Mac whose first hostd has yet to register: its join token
// works once, and a hostd replaced between using it and writing host.json
// would leave a Mac that can never join. After joinGrace the update goes
// ahead, since a hostd that cannot join may need it.
func (u *Updater) joining() bool {
	if _, err := os.Stat(filepath.Join(u.Paths.State(), "host.json")); err == nil {
		return false
	}
	st, err := os.Stat(u.Paths.JoinToken())
	return err == nil && time.Since(st.ModTime()) < joinGrace
}

const joinGrace = 10 * time.Minute

// ForNewHost is the signed manifest of the hostd a Mac with none should
// install: what the rollout channel names for hostID ("" is a host whose
// id is not known here), or the newest release while there is no channel.
// It keeps the updater's files under u.Paths, which the CLI points at a
// directory of the user's.
func (u *Updater) ForNewHost(ctx context.Context, hostID string) (Manifest, error) {
	u.Status = func(context.Context) (StatusAnswer, error) { return StatusAnswer{HostID: hostID}, nil }
	m, _, err := u.pick(ctx, "")
	if err != nil {
		return Manifest{}, err
	}
	if m == nil {
		return Manifest{}, errors.New("the rollout channel names no version for a new host")
	}
	return *m, nil
}

// pick is the manifest to install, nil for nothing to do, and whether it
// moves the Mac back: the lab's manifest, the channel's word, or the
// newest release.
func (u *Updater) pick(ctx context.Context, cur string) (*Manifest, bool, error) {
	if u.ManifestURL != "" {
		m, err := u.manifestAt(ctx, u.ManifestURL)
		if err != nil {
			return nil, false, err
		}
		return u.forward(m, cur), false, nil
	}
	if pub := u.channelPub(); pub != "" {
		c, raw, ok, err := u.channel(ctx, pub)
		if errors.Is(err, errNothing) {
			return nil, false, nil
		}
		if err != nil {
			return nil, false, err
		}
		if ok {
			return u.fromChannel(ctx, c, raw, cur)
		}
	}
	if !u.Force && cur != "" {
		now := time.Now()
		if u.Now != nil {
			now = u.Now()
		}
		if h := u.hold(); !h.IsZero() && now.Before(h) {
			u.log("held", "version", cur, "until", h.Unix())
			return nil, false, nil
		}
	}
	m, err := u.manifest(ctx)
	if err != nil {
		return nil, false, err
	}
	return u.forward(m, cur), false, nil
}

// forward is m when it is newer than cur (or forced), else nil.
func (u *Updater) forward(m Manifest, cur string) *Manifest {
	if !u.Force && cur != "" && CompareVersions(m.Version, cur) <= 0 {
		u.log("current", "version", cur, "newest", m.Version)
		return nil
	}
	return &m
}

func (u *Updater) channelPub() string {
	if u.ChannelPubKeyPEM != "" {
		return u.ChannelPubKeyPEM
	}
	return hostrollout.ChannelPubKeyPEM
}

// channel fetches and verifies the channel. ok is false when the api
// serves none (404) and none is kept: the newest release is used, as
// before I-2064. A channel that cannot be fetched uses the kept one, or
// waits for the next run. The kept file is persisted only after seq
// checks pass in fromChannel so a replayed older channel never clobbers
// the kept newer one.
func (u *Updater) channel(ctx context.Context, pub string) (hostrollout.Channel, []byte, bool, error) {
	kept := filepath.Join(u.Paths.UpdateState(), "channel.json")
	url := u.ChannelURL
	if url == "" {
		url = ChannelURL
	}
	b, code, err := u.get(ctx, url, 64<<10)
	if err != nil {
		k, kerr := os.ReadFile(kept)
		switch {
		case kerr == nil:
			u.log("channel_fetch_failed", "status", code, "using", "kept")
			b = k
		case code == http.StatusNotFound:
			u.log("no_channel", "status", code)
			return hostrollout.Channel{}, nil, false, nil
		default:
			u.log("channel_fetch_failed", "status", code)
			return hostrollout.Channel{}, nil, false, errNothing
		}
	}
	c, err := hostrollout.Parse(b, pub)
	if err != nil {
		return hostrollout.Channel{}, nil, false, err
	}
	return c, b, true, nil
}

// errNothing ends a run that has nothing to act on without failing it.
var errNothing = errors.New("nothing to do")

func (u *Updater) hostID(ctx context.Context) string {
	if b, err := os.ReadFile(filepath.Join(u.Paths.State(), "host.json")); err == nil {
		var h struct {
			HostID string `json:"host_id"`
		}
		if json.Unmarshal(b, &h) == nil && h.HostID != "" {
			return h.HostID
		}
	}
	if u.Status != nil {
		if st, err := u.Status(ctx); err == nil && st.HostID != "" {
			return st.HostID
		}
	}
	return ""
}

func (u *Updater) fromChannel(ctx context.Context, c hostrollout.Channel, raw []byte, cur string) (*Manifest, bool, error) {
	l := hostrollout.Local{Bad: u.bad(), HoldUntil: u.hold()}
	l.Seq, _ = strconv.ParseInt(u.readState("seq"), 10, 64)
	if f := u.readState("floor"); hostrollout.ValidVersion(f) {
		l.Floor = f
	}
	hostID := u.hostID(ctx)
	now := time.Now()
	if u.Now != nil {
		now = u.Now()
	}
	d := hostrollout.Decide(c, hostID, cur, l, now, u.Force)
	if d.Event != "stale_seq" {
		if len(raw) > 0 {
			u.writeStateBytes("channel.json", raw)
		}
		u.writeState("seq", strconv.FormatInt(d.Seq, 10))
		u.writeState("floor", d.Floor)
	}
	u.log("channel_verified", "seq", c.Seq, "target", c.Target, "percent", c.Percent, "previous", c.Previous)
	if d.Want == "" {
		loggedVer := cur
		if d.Event == "bad_version" || d.Event == "held" || d.Event == "below_floor" {
			want := c.Previous
			if !c.Halt && hostrollout.Bucket(hostID) < c.Percent {
				want = c.Target
			}
			loggedVer = want
		}
		u.log(d.Event, "version", loggedVer, "bucket", hostrollout.Bucket(hostID))
		return nil, false, nil
	}
	base := u.ManifestBase
	if base == "" {
		base = ReleaseDownload
	}
	m, err := u.manifestAt(ctx, base+"/hostd-"+d.Want+"/"+ManifestFile)
	if err != nil {
		return nil, false, err
	}
	if m.Version != d.Want {
		return nil, false, fmt.Errorf("the manifest for %s says %s", d.Want, m.Version)
	}
	u.log("channel_names", "version", d.Want, "bucket", hostrollout.Bucket(hostID))
	return &m, d.Downgrade, nil
}

func (u *Updater) readState(name string) string {
	b, err := os.ReadFile(filepath.Join(u.Paths.UpdateState(), name))
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}

func (u *Updater) writeState(name, v string) {
	u.writeStateBytes(name, []byte(v+"\n"))
}

func (u *Updater) writeStateBytes(name string, b []byte) {
	if err := os.MkdirAll(u.Paths.UpdateState(), 0o700); err != nil {
		u.log("state_write_failed", "file", name, "err", err.Error())
		return
	}
	if err := writeFile(filepath.Join(u.Paths.UpdateState(), name), b); err != nil {
		u.log("state_write_failed", "file", name, "err", err.Error())
	}
}

func writeFile(p string, b []byte) error {
	if err := os.WriteFile(p+".tmp", b, 0o600); err != nil {
		return err
	}
	return os.Rename(p+".tmp", p)
}

// bad is the versions this Mac rolled back from.
func (u *Updater) bad() map[string]bool {
	m := map[string]bool{}
	for _, l := range strings.Split(u.readState("bad"), "\n") {
		if l = strings.TrimSpace(l); l != "" {
			m[l] = true
		}
	}
	return m
}

func (u *Updater) markBad(v string) {
	b := u.bad()
	b[v] = true
	var vs []string
	for k := range b {
		vs = append(vs, k)
	}
	u.writeState("bad", strings.Join(vs, "\n"))
}

// hold is the owner's hold hostd wrote (DECISIONS I-2066).
func (u *Updater) hold() time.Time {
	n, err := strconv.ParseInt(u.readState("hold"), 10, 64)
	if err != nil || n <= 0 {
		return time.Time{}
	}
	return time.Unix(n, 0)
}

// result writes last-result.json, which hostd reports in its Hello.
func (u *Updater) result(outcome, version, from string) {
	b, _ := json.Marshal(map[string]any{"outcome": outcome, "version": version, "from": from, "at": time.Now().Unix()})
	u.writeState("last-result.json", string(b))
}

// swap points current at versions/<dir> with one rename.
func (u *Updater) swap(dir string) error {
	return SwapCurrent(u.Paths, dir)
}

// SwapCurrent makes versions/<dir> current: a new symlink renamed over
// the old one, so a reader sees one version or the other, never none.
func SwapCurrent(p Paths, dir string) error {
	tmp := p.Current() + ".new"
	_ = os.Remove(tmp)
	if err := os.Symlink(filepath.Join("versions", dir), tmp); err != nil {
		return err
	}
	if err := os.Rename(tmp, p.Current()); err != nil {
		return err
	}
	AllowFirewall(filepath.Join(p.Version(dir), "hostd"))
	return nil
}

func (u *Updater) restartHostd(ctx context.Context) error {
	_, err := u.Exec(ctx, "/bin/launchctl", "kickstart", "-k", "system/"+HostdLabel)
	return err
}

// connected is whether the running hostd holds its stream to the api, the
// thing the new one must do too or be rolled back. launchd starts the
// updater and hostd together when the Mac boots, so a hostd that is not
// connected yet gets up to two minutes before the answer is no.
func (u *Updater) connected(ctx context.Context) bool {
	if u.Status == nil {
		return false
	}
	deadline := time.Now().Add(min(u.healthWait(), 2*time.Minute))
	for {
		if st, err := u.Status(ctx); err == nil && st.Connected {
			return true
		}
		if time.Now().After(deadline) {
			return false
		}
		select {
		case <-ctx.Done():
			return false
		case <-time.After(time.Second):
		}
	}
}

func (u *Updater) healthWait() time.Duration {
	if u.HealthWait == 0 {
		return 5 * time.Minute
	}
	return u.HealthWait
}

// waitHealthy waits for the restarted hostd to answer with version and,
// when the old one held its stream to the api, to hold it again stably.
func (u *Updater) waitHealthy(ctx context.Context, version string, connected bool) error {
	if u.Status == nil {
		return nil
	}
	wait := u.healthWait()
	stable := u.HealthStable
	if stable == 0 && wait >= 15*time.Second {
		stable = 5 * time.Second
	}
	deadline := time.Now().Add(wait)
	var firstOK time.Time
	for {
		st, err := u.Status(ctx)
		if err == nil && st.Version != version {
			err = fmt.Errorf("hostd answers %s", st.Version)
		}
		if err == nil && connected && !st.Connected {
			err = errors.New("hostd is not connected to the api")
		}
		if err == nil {
			if stable <= 0 {
				return nil
			}
			if firstOK.IsZero() {
				firstOK = time.Now()
			} else if time.Since(firstOK) >= stable {
				return nil
			}
		} else {
			firstOK = time.Time{}
		}
		if time.Now().After(deadline) {
			if err == nil {
				err = errors.New("hostd did not stay healthy long enough")
			}
			u.log("health_failed", "version", version, "connected_before", connected, "err", err.Error())
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Second):
		}
	}
}

// prune keeps the current version and the one before it.
func (u *Updater) prune(keep ...string) {
	ents, err := os.ReadDir(u.Paths.Versions())
	if err != nil {
		return
	}
	for _, e := range ents {
		name := e.Name()
		kept := false
		for _, k := range keep {
			if k != "" && name == k {
				kept = true
			}
		}
		if !kept {
			_ = os.RemoveAll(filepath.Join(u.Paths.Versions(), name))
		}
	}
}

func (u *Updater) client() *http.Client {
	if u.HTTP != nil {
		return u.HTTP
	}
	return &http.Client{Timeout: 10 * time.Minute}
}

func (u *Updater) get(ctx context.Context, url string, limit int64) ([]byte, int, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, 0, err
	}
	req.Header.Set("User-Agent", "repose-hostd-update")
	resp, err := u.client().Do(req)
	if err != nil {
		return nil, 0, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, resp.StatusCode, fmt.Errorf("%s answered %d", url, resp.StatusCode)
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, limit))
	return b, resp.StatusCode, err
}

func (u *Updater) pub() string {
	if u.PubKeyPEM != "" {
		return u.PubKeyPEM
	}
	return ReleasePubKeyPEM
}

// manifest finds and verifies the newest manifest, and keeps it; a
// lookup GitHub refuses (403, 429: its anonymous limit is 60 an hour per
// address) uses the one kept, as on Linux.
func (u *Updater) manifest(ctx context.Context) (Manifest, error) {
	kept := filepath.Join(u.Paths.UpdateState(), ManifestFile)
	url := u.ManifestURL
	if url == "" {
		rel := u.ReleasesURL
		if rel == "" {
			rel = ReleasesURL
		}
		body, code, err := u.get(ctx, rel, 8<<20)
		if err != nil {
			if code == http.StatusForbidden || code == http.StatusTooManyRequests {
				b, kerr := os.ReadFile(kept)
				if kerr != nil {
					return Manifest{}, fmt.Errorf("the releases lookup was refused (%d) and no manifest is kept", code)
				}
				u.log("lookup_refused_using_kept", "status", code)
				return ParseManifest(b, u.pub())
			}
			return Manifest{}, err
		}
		url, err = NewestManifestURL(body)
		if err != nil {
			return Manifest{}, err
		}
	}
	b, _, err := u.get(ctx, url, 1<<20)
	if err != nil {
		return Manifest{}, err
	}
	m, err := ParseManifest(b, u.pub())
	if err != nil {
		return Manifest{}, err
	}
	if err := os.MkdirAll(u.Paths.UpdateState(), 0o700); err == nil && u.ManifestURL == "" {
		_ = os.WriteFile(kept+".tmp", b, 0o600)
		_ = os.Rename(kept+".tmp", kept)
	}
	return m, nil
}

// manifestAt fetches and verifies the manifest at url.
func (u *Updater) manifestAt(ctx context.Context, url string) (Manifest, error) {
	b, _, err := u.get(ctx, url, 1<<20)
	if err != nil {
		return Manifest{}, err
	}
	return ParseManifest(b, u.pub())
}

// NewestManifestURL picks, from GitHub's releases list, the newest
// non-draft hostd-<version> carrying a manifest-darwin.json, in version
// order, and returns that asset's URL.
func NewestManifestURL(releases []byte) (string, error) {
	var rs []struct {
		Tag    string `json:"tag_name"`
		Draft  bool   `json:"draft"`
		Assets []struct {
			Name string `json:"name"`
			URL  string `json:"browser_download_url"`
		} `json:"assets"`
	}
	if err := json.Unmarshal(releases, &rs); err != nil {
		return "", fmt.Errorf("releases: %w", err)
	}
	best, url := "", ""
	for _, r := range rs {
		v, ok := strings.CutPrefix(r.Tag, "hostd-")
		if r.Draft || !ok || !ValidVersion(v) {
			continue
		}
		for _, a := range r.Assets {
			if a.Name == ManifestFile && (best == "" || CompareVersions(v, best) > 0) {
				best, url = v, a.URL
			}
		}
	}
	if url == "" {
		return "", errors.New("no hostd release carries a " + ManifestFile)
	}
	return url, nil
}

// fetch streams a to dest and checks its SHA-256 without buffering the
// whole bundle in memory.
func (u *Updater) fetch(ctx context.Context, a Asset, dest string) error {
	if err := os.MkdirAll(filepath.Dir(dest), 0o700); err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, a.URL, nil)
	if err != nil {
		return err
	}
	req.Header.Set("User-Agent", "repose-hostd-update")
	resp, err := u.client().Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("%s answered %d", a.URL, resp.StatusCode)
	}
	f, err := os.OpenFile(dest, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	h := sha256.New()
	_, copyErr := io.Copy(io.MultiWriter(f, h), io.LimitReader(resp.Body, 1<<30))
	closeErr := f.Close()
	if copyErr != nil {
		_ = os.Remove(dest)
		return copyErr
	}
	if closeErr != nil {
		_ = os.Remove(dest)
		return closeErr
	}
	if got := hex.EncodeToString(h.Sum(nil)); got != a.SHA256 {
		_ = os.Remove(dest)
		return fmt.Errorf("the bundle's checksum is %s, the manifest's %s", got, a.SHA256)
	}
	return nil
}
