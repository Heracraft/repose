package park

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// fakeCreds stands in for systemd-creds: a credential is the plaintext
// behind the name of the chip, or the disk, that sealed it.
type fakeCreds struct {
	chip    string // the TPM in the machine, "" for none
	refuses bool   // there, and does not seal (its library is missing)
	old     bool   // systemd 252: what it seals to no register it cannot open
}

func (f *fakeCreds) run(_ context.Context, in []byte, args ...string) ([]byte, error) {
	if args[0] == "decrypt" {
		by, key, _ := bytes.Cut(in, []byte("|"))
		if s := string(by); s != "disk" && (s != f.chip || f.refuses) {
			return nil, errors.New("sealed to another TPM")
		}
		return key, nil
	}
	if strings.Contains(strings.Join(args, " "), "tpm2") {
		if f.chip == "" || f.refuses {
			return nil, errors.New("no TPM support")
		}
		if f.old && slices.Contains(args, "--tpm2-pcrs=") {
			return []byte("nobody|"), nil
		}
		return append([]byte(f.chip+"|"), in...), nil
	}
	return append([]byte("disk|"), in...), nil
}

type keyHost struct {
	t     *testing.T
	path  string
	creds fakeCreds
	inUse bool
	// noTools is a host whose installer did not bring the TPM's library.
	noTools bool
}

// start is a hostd that starts on this host.
func (k *keyHost) start() *HostKey {
	return &HostKey{Path: k.path, InUse: func(string) bool { return k.inUse }, Run: k.creds.run,
		HasTPM: func() bool { return k.creds.chip != "" }, HasTPMTools: func() bool { return !k.noTools }}
}

func newKeyHost(t *testing.T, chip string) *keyHost {
	return &keyHost{t: t, path: filepath.Join(t.TempDir(), "state", "park-key.json"), creds: fakeCreds{chip: chip}}
}

func (k *keyHost) save() (unwrap func(*HostKey) error) {
	k.t.Helper()
	img, _ := NewKey()
	w, id, err := k.start().Wrap(img)
	if err != nil {
		k.t.Fatal(err)
	}
	return func(h *HostKey) error {
		got, err := h.Unwrap(context.Background(), w, id)
		if err == nil && !bytes.Equal(got, img) {
			return errors.New("another key came back")
		}
		return err
	}
}

func kindOf(t *testing.T, h *HostKey) string {
	t.Helper()
	if err := h.Ready(); err != nil {
		t.Fatal(err)
	}
	return h.Kind()
}

func TestHostKeyOutlivesHostd(t *testing.T) {
	for chip, want := range map[string]string{"": KindDisk, "chip-1": KindTPM} {
		k := newKeyHost(t, chip)
		unwrap := k.save()
		if err := unwrap(k.start()); err != nil {
			t.Fatalf("%q: %v", want, err)
		}
		if got := kindOf(t, k.start()); got != want {
			t.Fatalf("kept in %q, want %q", got, want)
		}
		if st, _ := os.Stat(k.path); st.Mode().Perm() != 0o600 {
			t.Fatalf("mode %v", st.Mode())
		}
	}
}

func TestHostKeyOnSystemd252(t *testing.T) {
	k := newKeyHost(t, "chip-1")
	k.creds.old = true
	if got := kindOf(t, k.start()); got != KindTPM {
		t.Fatalf("kept in %q", got)
	}
}

// Another TPM, a cleared one, or the disk in another server: the key does
// not open. While a save needs it the key stays, the save with it; once
// none does, the host makes a key it can use.
func TestHostKeyAnotherTPM(t *testing.T) {
	k := newKeyHost(t, "chip-1")
	unwrap := k.save()
	k.inUse, k.creds.chip = true, "chip-2"
	if err := unwrap(k.start()); err == nil || KeyGone(err) {
		t.Fatalf("a save under another TPM: %v", err)
	}
	k.creds.chip = "chip-1"
	if err := unwrap(k.start()); err != nil {
		t.Fatalf("the TPM is back: %v", err)
	}
	k.inUse, k.creds.chip = false, "chip-2"
	if got := kindOf(t, k.start()); got != KindTPM {
		t.Fatalf("a new key: %q", got)
	}
	if err := unwrap(k.start()); !KeyGone(err) {
		t.Fatalf("a save under a key that was replaced: %v", err)
	}
}

// The TPM's library comes with the installer's next run: the running hostd
// moves its key into the TPM by making a new one, and never while a save
// needs the one on the disk.
func TestHostKeyMovesIntoATPM(t *testing.T) {
	k := newKeyHost(t, "chip-1")
	k.noTools = true
	unwrap := k.save()
	h := k.start()
	if got := kindOf(t, h); got != KindDisk || !h.Waits() {
		t.Fatalf("kept in %q, waits %v", got, h.Waits())
	}
	k.noTools, k.inUse = false, true
	if got := kindOf(t, h); got != KindDisk || unwrap(h) != nil {
		t.Fatalf("with a save it went to %q", got)
	}
	k.inUse = false
	if got := kindOf(t, h); got != KindTPM || h.Waits() {
		t.Fatalf("without one: %q", got)
	}
	if got := kindOf(t, k.start()); got != KindTPM {
		t.Fatalf("after a restart: %q", got)
	}
}

// A save's record is written after its key was wrapped. A key moved in
// between would leave a save nobody can open.
func TestHostKeyThatWrappedStaysUntilTheNextStart(t *testing.T) {
	k := newKeyHost(t, "chip-1")
	k.noTools = true
	h := k.start()
	img, _ := NewKey()
	w, id, err := h.Wrap(img)
	if err != nil {
		t.Fatal(err)
	}
	k.noTools = false // InUse says no: the record is not there yet
	if got := kindOf(t, h); got != KindDisk {
		t.Fatalf("it went to %q", got)
	}
	if got, err := h.Unwrap(context.Background(), w, id); err != nil || !bytes.Equal(got, img) {
		t.Fatalf("the save: %v", err)
	}
}

// A TPM that is reached and takes no key is asked once in a hostd's life.
func TestHostKeyATPMThatRefuses(t *testing.T) {
	k := newKeyHost(t, "chip-1")
	k.creds.refuses = true
	h := k.start()
	if got := kindOf(t, h); got != KindDisk || h.Waits() {
		t.Fatalf("kept in %q, waits %v", got, h.Waits())
	}
	id := h.file.ID
	if err := h.Ready(); err != nil || h.file.ID != id {
		t.Fatalf("made again: %v", err)
	}
}
