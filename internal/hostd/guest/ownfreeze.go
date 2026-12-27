package guest

import (
	"context"
	"errors"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	hostdv1 "github.com/heracraft/repose/internal/gen/hostd/v1"
	"github.com/heracraft/repose/internal/hostd/park"
)

// Whether a server of the account's own saves machines' memory to its disk,
// or why it does not (Hello.freeze_state, DECISIONS I-2722). Beside
// HeldNoKey, which is a key that does not open, these are also the words of
// a refused freeze.
const (
	OwnFreezeOn = "on"
	// HeldOff is its owner's choice.
	HeldOff = "off"
	// HeldNoTPM is a server without a TPM 2.0, where whoever has the disk
	// can read a save. It waits for its owner's word.
	HeldNoTPM = "no_tpm"
	// HeldNoTools is a server set up before these packages were part of the
	// installer; running it again brings them.
	HeldNoTools = "no_tools"
)

// FeatureHostFreeze is the Hello feature of a hostd that takes
// SetHostFreeze.
const FeatureHostFreeze = "host_freeze"

// OwnFreeze decides that for an x86 server of the account's own: with a key
// in a TPM it saves, without one it asks first, and its owner's word goes
// before both.
type OwnFreeze struct {
	Key *park.HostKey
	// Path keeps the owner's choice, "on" or "off"; absent is none.
	Path string
	// Tools reports the programs a save needs; nil looks for them (tests).
	Tools func() bool

	mu     sync.Mutex
	read   bool
	choice string
}

// Choice is the owner's word, "" for none.
func (o *OwnFreeze) Choice() string {
	o.mu.Lock()
	defer o.mu.Unlock()
	if !o.read {
		b, err := os.ReadFile(o.Path)
		if err != nil && !os.IsNotExist(err) {
			return HeldOff // it may say off; read again the next time
		}
		o.choice, o.read = strings.TrimSpace(string(b)), true
	}
	return o.choice
}

func (o *OwnFreeze) set(choice string) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	if err := writeDurableFile(o.Path, []byte(choice+"\n")); err != nil {
		return err
	}
	o.choice, o.read = choice, true
	return nil
}

// writeDurableFile writes b to path atomically with file and directory fsync
// so a power cut cannot leave an empty or torn freeze-choice file.
func writeDurableFile(path string, b []byte) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".freeze-choice-*") // 0600
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(f.Name()) }()
	if _, err := f.Write(b); err != nil {
		_ = f.Close()
		return err
	}
	if err := errors.Join(f.Sync(), f.Close()); err != nil {
		return err
	}
	if err := os.Rename(f.Name(), path); err != nil {
		return err
	}
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer func() { _ = d.Close() }()
	return d.Sync()
}

// TPM reports whether this server's wrapping key is sealed to a TPM 2.0.
func (o *OwnFreeze) TPM() bool {
	return o.Key != nil && o.Key.Kind() == park.KindTPM
}

// State is OwnFreezeOn or why this server saves nothing.
func (o *OwnFreeze) State() string {
	choice := o.Choice()
	tools := o.Tools
	if tools == nil {
		tools = haveSaveTools
	}
	switch kind := o.Key.Kind(); {
	case choice == HeldOff:
		return HeldOff
	case !tools():
		return HeldNoTools
	case kind == "":
		return HeldNoKey
	case kind == park.KindTPM:
		return OwnFreezeOn
	case o.Key.Waits():
		return HeldNoTools
	case choice == OwnFreezeOn:
		return OwnFreezeOn
	}
	return HeldNoTPM
}

func haveSaveTools() bool {
	for _, t := range []string{"cryptsetup", "mkfs.btrfs"} {
		if _, err := exec.LookPath(t); err != nil {
			return false
		}
	}
	return true
}

// savesHeld is why this host saves no guest's memory now, "" when it does.
// It says nothing about a host with no freeze at all (canFreeze).
func (m *Manager) savesHeld() string {
	if o := m.d.Park.Own; o != nil {
		if s := o.State(); s != OwnFreezeOn {
			return s
		}
	}
	return ""
}

func (m *Manager) setHostFreeze(_ context.Context, c *hostdv1.SetHostFreeze) *Error {
	o := m.d.Park.Own
	if o == nil {
		return errf(CodeInvalidArgument, "this host takes no freeze setting")
	}
	if c.GetFreeze() != OwnFreezeOn && c.GetFreeze() != HeldOff {
		return errf(CodeInvalidArgument, "freeze is on or off")
	}
	if err := o.set(c.GetFreeze()); err != nil {
		return errf(CodeInternal, "write the freeze setting: %v", err)
	}
	if m.d.HeartbeatKick != nil {
		m.d.HeartbeatKick()
	}
	m.d.Log.Info("freeze setting", "event", "host_freeze", "setting", c.GetFreeze(), "state", o.State(), "tpm", o.TPM())
	return nil
}

// hostFreeze is the state, choice and TPM-sealed flag for Hello and Heartbeat.
func (m *Manager) hostFreeze() (state, choice string, tpm bool) {
	if o := m.d.Park.Own; o != nil {
		return o.State(), o.Choice(), o.TPM()
	}
	return "", "", false
}

// underRoom is how much the disk under the pool may still take, when the
// pool is a file that holds less than it promises: a save that fills that
// disk turns every machine's disk read-only. It is bounded by nothing on a
// pool with a device of its own, or a file that has all its blocks.
func (m *Manager) underRoom() int64 {
	if m.d.PoolFile == nil {
		return math.MaxInt64
	}
	free, unwritten, ok := m.d.PoolFile()
	if !ok {
		return 0
	}
	if unwritten == 0 {
		return math.MaxInt64
	}
	return int64(free) - UnderPoolFree
}

// UnderPoolFree stays free on the disk under a pool file.
const UnderPoolFree = 10 << 30

// saveRate remembers how fast this host wrote a guest's memory, for the two
// questions that need it before a save: does it fit the minute a wake may
// have to wait, and does a shutdown have time for it. A fleet host's rate is
// measured and configured; nobody measures a customer's server.
type saveRate struct {
	mu   sync.Mutex
	path string
	read bool
	bps  uint64
}

const (
	// ownRateUnmeasured is taken until the first save: a plain SATA SSD
	// writes twice that, and the save is compressed on top.
	ownRateUnmeasured = 200_000_000
	// rateSample is the smallest save worth measuring.
	rateSample = 256 << 20
)

func (r *saveRate) get() uint64 {
	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.read {
		b, _ := os.ReadFile(r.path) // absent until the first save
		r.bps, _ = strconv.ParseUint(strings.TrimSpace(string(b)), 10, 64)
		r.read = true
	}
	return r.bps
}

func (r *saveRate) saw(n uint64, d time.Duration) {
	if n < rateSample || d <= 0 {
		return
	}
	now := uint64(float64(n) / d.Seconds())
	if old := r.get(); old > 0 {
		now = (old + now) / 2
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.bps = now
	if err := os.WriteFile(r.path+".tmp", []byte(strconv.FormatUint(now, 10)+"\n"), 0o600); err == nil {
		_ = os.Rename(r.path+".tmp", r.path) // lost, it is measured again
	}
}
