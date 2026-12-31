package updater

import (
	"bufio"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/unix"

	"github.com/heracraft/repose/internal/layer"
)

const judgeUnit = "repose-layer-judge.service"

var attemptRe = regexp.MustCompile(`^[A-Za-z0-9-]{1,64}$`)

// FromHost reports whether the vsock peer on fd is the host. A program in
// the machine can reach the port as well.
func FromHost(fd int) bool {
	sa, err := unix.Getpeername(fd)
	if err != nil {
		return false
	}
	vm, ok := sa.(*unix.SockaddrVM)
	return ok && vm.CID == unix.VMADDR_CID_HOST
}

// Answer says where the machine is.
func (u *Updater) Answer(version string) (layer.Answer, error) {
	a := layer.Answer{OK: true, Updater: version, Current: u.current()}
	if b, err := os.ReadFile(filepath.Join(u.Proc, "sys/kernel/random/boot_id")); err == nil {
		a.BootID = strings.TrimSpace(string(b))
	}
	// The queue is read before the record: an attempt that moves from one to
	// the other between two reads is seen in both, never in none.
	var j job
	if readJSON(u.jobPath(), &j) {
		a.Queued = j.Attempt
	}
	s, err := u.load()
	if err != nil {
		return a, err
	}
	a.Good, a.Phase, a.To, a.Attempt, a.Last = s.Good, s.Phase, s.To, s.Attempt, s.Last
	var p layer.Proving
	if readJSON(u.run("proving"), &p) {
		a.Proving = &p
	}
	return a, nil
}

// Serve answers one call of the host.
func (u *Updater) Serve(version string, in io.Reader, out io.Writer) error {
	r := bufio.NewReaderSize(in, 1<<16)
	line, err := r.ReadSlice('\n')
	if err != nil {
		return err
	}
	var q layer.Request
	if err := json.Unmarshal(line, &q); err != nil {
		return err
	}
	if err := os.MkdirAll(u.Run, 0o755); err != nil {
		return err
	}
	body := &io.LimitedReader{R: r, N: 0}
	if q.Op == layer.OpApply && q.Size > 0 && q.Size <= layer.MaxLayerBytes {
		body.N = q.Size
	} else if q.Op == layer.OpAgentApply && q.Size > 0 && q.Size <= layer.MaxAgentPackBytes {
		body.N = q.Size
	}
	err = u.op(q, body)
	// The host sends all of a pack before it listens: one that is refused is
	// read to its end, or the host never hears why.
	_, _ = io.Copy(io.Discard, body)
	a, serr := u.Answer(version)
	isAgentOp := q.Op == layer.OpAgentStatus || q.Op == layer.OpAgentApply || q.Op == layer.OpAgentBack
	if isAgentOp && errors.Is(serr, errNoState) {
		serr = nil
	}
	if err = errors.Join(err, serr); err != nil {
		a.OK, a.Err = false, word(err, layer.ReasonInternal)
		u.say("call", "op", q.Op, "err", err)
	}
	if q.Op == layer.OpHave || q.Op == layer.OpAgentStatus {
		a.Blobs = u.blobs()
	}
	if isAgentOp {
		a.Agents = u.AgentStatuses()
	}
	if a.Phase != layer.PhaseSettled {
		_ = u.startJudge() // one that was stopped by hand; no effect on one that runs
	}
	return json.NewEncoder(out).Encode(a)
}

func (u *Updater) op(q layer.Request, in io.Reader) error {
	switch q.Op {
	case layer.OpStatus, layer.OpHave, layer.OpAgentStatus:
		return nil
	case layer.OpConfirm, layer.OpDoubt:
		if len(q.Nonce) != 32 {
			return refuse(layer.ReasonInternal, "bad nonce")
		}
		return writeAtomic(u.run(q.Op), []byte(q.Nonce), 0o600)
	case layer.OpRestartGuestd:
		if s, err := u.load(); err != nil || s.Phase == layer.PhaseTrying || s.Phase == layer.PhaseBack {
			return errors.Join(err, refuse(layer.ReasonBusy, "phase %q", s.Phase))
		}
		return u.restart(guestdUnit)
	case layer.OpBack, layer.OpApply:
		return u.take(q, in)
	case layer.OpAgentApply:
		return u.ApplyAgent(q, in)
	case layer.OpAgentBack:
		return u.BackAgent(q)
	}
	return refuse(layer.ReasonInternal, "unknown op")
}

// take hands a job to the judge. It answers before the judge has begun:
// what became of it is the result with the attempt's name.
func (u *Updater) take(q layer.Request, in io.Reader) error {
	if !attemptRe.MatchString(q.Attempt) || q.WindowS < 0 || q.ForceAfterS < 0 {
		return refuse(layer.ReasonInternal, "bad request")
	}
	l, err := os.OpenFile(filepath.Join(u.RW, "port.lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return err
	}
	defer func() { _ = l.Close() }()
	if err := syscall.Flock(int(l.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		return refuse(layer.ReasonBusy, "another call")
	}
	s, err := u.load()
	if err != nil {
		return err
	}
	_, jerr := os.Stat(u.jobPath())
	if s.Phase == layer.PhaseTrying || s.Phase == layer.PhaseBack || jerr == nil {
		return errors.Join(refuse(layer.ReasonBusy, "phase %q", s.Phase), u.startJudge())
	}
	j := job{Op: q.Op, Attempt: q.Attempt, Version: q.Version, Reason: q.Reason, WindowS: q.WindowS, ForceAfterS: q.ForceAfterS}
	if q.Op == layer.OpApply {
		f, err := u.receive(q, in)
		if err != nil {
			return err
		}
		defer func() { _ = f.Close() }()
		j.Pack = f.Name()
	}
	if err := writeJSON(u.jobPath(), j); err != nil {
		if j.Pack != "" {
			_ = os.Remove(j.Pack)
		}
		return err
	}
	return u.startJudge()
}

// receive writes the pack to the store. The lock on the open file keeps a
// judge that tidies up from taking it for a leftover.
func (u *Updater) receive(q layer.Request, in io.Reader) (*os.File, error) {
	if !layer.ValidSHA(q.SHA) || q.Size <= 0 || q.Size > layer.MaxLayerBytes || !layer.ValidVersion(q.Version) {
		return nil, refuse(layer.ReasonPack, "bad size, sha or version")
	}
	if free := u.Free(); free < q.Size+margin {
		return nil, refuse(layer.ReasonNoSpace, "%d MB free", free>>20)
	}
	f, err := os.OpenFile(filepath.Join(u.RW, "inbox-"+q.Attempt), os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return nil, err
	}
	h := sha256.New()
	err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
	if err == nil {
		_, err = io.CopyN(io.MultiWriter(f, h), in, q.Size)
	}
	if err == nil && hex.EncodeToString(h.Sum(nil)) != q.SHA {
		err = refuse(layer.ReasonPack, "checksum")
	}
	if err = errors.Join(err, f.Sync()); err != nil {
		_ = os.Remove(f.Name())
		_ = f.Close()
		return nil, err
	}
	return f, nil
}

func (u *Updater) startJudge() error {
	return u.Sys.Ctl(10*time.Second, "start", "--no-block", judgeUnit)
}
