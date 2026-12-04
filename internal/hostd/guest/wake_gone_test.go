package guest

import (
	"fmt"
	"syscall"
	"testing"

	"github.com/heracraft/repose/internal/hostd/vsockclient"
)

// openSession is a session whose read loop has not yet seen its peer go:
// Done is still open.
type openSession struct {
	vsockclient.Session
	done chan struct{}
}

func (s openSession) Done() <-chan struct{} { return s.done }

// A write to a connection whose peer closed fails with EPIPE (or
// ECONNRESET) before the read loop's EOF closes Done; the wake treats it
// as the connection gone and takes the next session, as it does an EOF
// (ENG-277: "write: broken pipe" failed a wake from a rest save).
func TestConnectionGoneOnABrokenWrite(t *testing.T) {
	s := openSession{done: make(chan struct{})}
	for _, err := range []error{
		fmt.Errorf("vsockrpc: write: %w", syscall.EPIPE),
		fmt.Errorf("vsockrpc: read: %w", syscall.ECONNRESET),
	} {
		if !connectionGone(s, err) {
			t.Errorf("connectionGone(%v) = false", err)
		}
	}
	if connectionGone(s, fmt.Errorf("guestd: %w", syscall.EINVAL)) {
		t.Error("an answer from a live guestd read as a gone connection")
	}
}
