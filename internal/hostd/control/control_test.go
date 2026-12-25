package control

import (
	"context"
	"io"
	"net"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/heracraft/repose/internal/hostd/guest"
)

type fakeBackend struct{ logins []OperatorLoginReport }

func (f *fakeBackend) Status(context.Context) (*StatusReply, error) {
	return &StatusReply{HostID: "h"}, nil
}
func (f *fakeBackend) Guests(context.Context) ([]guest.Status, error) { return nil, nil }
func (f *fakeBackend) SnapshotAll(string) ([]string, error)           { return nil, nil }
func (f *fakeBackend) Drain(bool) error                               { return nil }
func (f *fakeBackend) Reconcile(context.Context, bool) ([]string, error) {
	return nil, nil
}
func (f *fakeBackend) ExportState(io.Writer) error { return nil }
func (f *fakeBackend) OperatorLogin(r OperatorLoginReport) error {
	f.logins = append(f.logins, r)
	return nil
}

// `hostd audit-login` hands an SSH login to the daemon over the control
// socket; the daemon turns it into the host Event the api audits (I-140).
func TestOperatorLoginRoundTrip(t *testing.T) {
	sock := filepath.Join(t.TempDir(), "hostd.sock")
	b := &fakeBackend{}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() { _ = Serve(ctx, sock, b) }()
	c := NewClient(sock)
	deadline := time.Now().Add(5 * time.Second)
	for {
		if _, err := c.Status(ctx); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("control socket never answered")
		}
		time.Sleep(20 * time.Millisecond)
	}
	rep := OperatorLoginReport{PAMType: "open_session", UserPresent: true, KeyID: "operator:alice", Serial: 7, KeyFingerprint: "SHA256:abc"}
	if err := c.OperatorLogin(ctx, rep); err != nil {
		t.Fatal(err)
	}
	if len(b.logins) != 1 || b.logins[0] != rep {
		t.Fatalf("backend saw %+v", b.logins)
	}
	// Without a daemon the hook must fail fast and quietly; the journal
	// line is the record then.
	if err := NewClient(filepath.Join(t.TempDir(), "absent.sock")).OperatorLogin(ctx, rep); err != ErrNotRunning {
		t.Fatalf("absent socket: %v", err)
	}
}

// TestNotRunningDoesNotClaimHostdIsDown holds the one thing the client
// cannot know. hostd creates the control socket after Reconcile and
// UnparkAll, so an absent socket is equally consistent with a dead hostd
// and with a healthy one minutes into a post-reboot unpark. On 2026-11-02
// the old wording -- "hostd is not running (no control socket)" -- was
// read as a diagnosis and repeated as one while the unit was `active`
// and one minute into startup (DECISIONS I-990).
func TestNotRunningDoesNotClaimHostdIsDown(t *testing.T) {
	msg := ErrNotRunning.Error()
	if strings.Contains(msg, "hostd is not running") {
		t.Errorf("the message states as fact the one thing it cannot know:\n%s", msg)
	}
	for _, want := range []string{"still starting", "systemctl is-active hostd"} {
		if !strings.Contains(msg, want) {
			t.Errorf("the message should name %q so the reader can tell the two apart:\n%s", want, msg)
		}
	}
}

// A hostd that hangs accepts and never answers (I-2684): the question
// ends, so the updater that asks it can take the release back.
func TestAHungHostdEndsTheQuestion(t *testing.T) {
	sock := filepath.Join(t.TempDir(), "hostd.sock")
	l, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = l.Close() }()
	StatusLimit, GuestsLimit = 100*time.Millisecond, 100*time.Millisecond
	defer func() { StatusLimit, GuestsLimit = 10*time.Second, 30*time.Second }()
	c := NewClient(sock)
	done := make(chan [2]error, 1)
	go func() {
		_, serr := c.Status(context.Background())
		_, gerr := c.Guests(context.Background())
		done <- [2]error{serr, gerr}
	}()
	select {
	case errs := <-done:
		if errs[0] == nil || errs[1] == nil {
			t.Fatalf("answers from a hostd that gave none: %v", errs)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("still waiting")
	}
}
