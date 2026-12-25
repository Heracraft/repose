package guestd

import (
	"bytes"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// TestConsoleNobodyReadsIsNotWaitedFor: a console that takes nothing more
// costs its own lines only; every line still reaches the journal, and
// lines reach the console again once somebody reads (I-2715).
func TestConsoleNobodyReadsIsNotWaitedFor(t *testing.T) {
	master, err := os.OpenFile("/dev/ptmx", os.O_RDWR|unix.O_NOCTTY, 0)
	if err != nil {
		t.Skipf("no pseudo terminals here: %v", err)
	}
	defer func() { _ = master.Close() }() // nothing to flush
	fd := int(master.Fd())
	if err := unix.IoctlSetPointerInt(fd, unix.TIOCSPTLCK, 0); err != nil {
		t.Fatal(err)
	}
	n, err := unix.IoctlGetInt(fd, unix.TIOCGPTN)
	if err != nil {
		t.Fatal(err)
	}
	var journal bytes.Buffer
	w := ConsoleTee(&journal, fmt.Sprintf("/dev/pts/%d", n))
	line := strings.Repeat("x", 199) + "\n"
	done := make(chan struct{})
	go func() {
		defer close(done)
		for range 2000 { // 400 KB, far over what a terminal holds
			_, _ = w.Write([]byte(line))
		}
	}()
	select {
	case <-done:
	case <-time.After(20 * time.Second):
		t.Fatal("guestd waits on its console")
	}
	if journal.Len() != 2000*len(line) {
		t.Fatalf("the journal has %d bytes", journal.Len())
	}
	seen := make(chan struct{})
	go func() {
		var got bytes.Buffer
		b := make([]byte, 32<<10)
		for !strings.Contains(got.String(), "\nguestd[") || !strings.Contains(got.String(), "read again") {
			n, err := master.Read(b)
			if err != nil {
				return
			}
			got.Write(b[:n])
		}
		close(seen)
	}()
	for range 100 {
		_, _ = w.Write([]byte("read again\n"))
		select {
		case <-seen:
			return
		case <-time.After(50 * time.Millisecond):
		}
	}
	t.Fatal("no line after the console was read again")
}
