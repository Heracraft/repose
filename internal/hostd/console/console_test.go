package console

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"syscall"
	"testing"
	"testing/synctest"
	"time"
)

func TestRotation(t *testing.T) {
	dir := t.TempDir()
	tl := New(filepath.Join(dir, "console.sock"), filepath.Join(dir, "console.log"))
	tl.Rotate = 100
	tl.Keep = 3
	chunk := bytes.Repeat([]byte("x"), 60)
	for i := 0; i < 8; i++ {
		if _, err := tl.Write(chunk); err != nil {
			t.Fatal(err)
		}
	}
	_ = tl.Close()
	for _, name := range []string{"console.log", "console.log.1", "console.log.2", "console.log.3"} {
		if _, err := os.Stat(filepath.Join(dir, name)); err != nil {
			t.Fatalf("%s missing after rotation", name)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "console.log.4")); err == nil {
		t.Fatal("more than Keep old files")
	}
}

func TestRunCopiesSocket(t *testing.T) {
	dir := t.TempDir()
	sock := filepath.Join(dir, "console.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ln.Close() }()
	tl := New(sock, filepath.Join(dir, "console.log"))
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- tl.Run(ctx) }()
	c, err := ln.Accept()
	if err != nil {
		t.Fatal(err)
	}
	_, _ = c.Write([]byte("[    0.000000] Linux version 6.12\n"))
	_ = c.Close()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		b, _ := os.ReadFile(filepath.Join(dir, "console.log"))
		if bytes.Contains(b, []byte("Linux version")) {
			cancel()
			<-done
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	cancel()
	t.Fatal("console line never written")
}

// TestCloseWithUnreadBytesResetsThePeer records the kernel behaviour behind
// I-186: a unix stream socket closed with bytes still in its receive queue
// hands its peer ECONNRESET instead of EOF. Cloud Hypervisor 53's serial
// thread exits on that error without detaching the socket, after which the
// guest's console output stalls for good.
func TestCloseWithUnreadBytesResetsThePeer(t *testing.T) {
	if runtime.GOOS != "linux" {
		// Linux's behaviour, and Cloud Hypervisor's bug; macOS hands the
		// peer EOF, and a Mac's launcher is not Cloud Hypervisor.
		t.Skip("a Linux kernel behaviour")
	}
	dir := t.TempDir()
	sock := filepath.Join(dir, "s")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ln.Close() }()
	client, err := net.Dial("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	server, err := ln.Accept()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := server.Write([]byte("guest console output\n")); err != nil {
		t.Fatal(err)
	}
	time.Sleep(20 * time.Millisecond)
	_ = client.Close() // what capture did on a stop: close without reading what had arrived
	_, err = server.Read(make([]byte, 64))
	if !errors.Is(err, syscall.ECONNRESET) {
		t.Fatalf("read after the peer closed with unread bytes: %v, want ECONNRESET", err)
	}
}

// TestRunDrainsBeforeClosing: capture that is told to stop while the guest
// is mid-burst reads everything the hypervisor sent before it closes, so
// the hypervisor's side sees EOF, never ECONNRESET (I-186).
func TestRunDrainsBeforeClosing(t *testing.T) {
	// The peer here never closes, as a hypervisor without its thread.
	defer func(d time.Duration) { DetachMax = d }(DetachMax)
	DetachMax = 300 * time.Millisecond
	dir := t.TempDir()
	sock := filepath.Join(dir, "console.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ln.Close() }()
	tl := New(sock, filepath.Join(dir, "console.log"))
	tl.Rate = 0 // every byte reaches the log, so the count below proves the drain
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- tl.Run(ctx) }()
	c, err := ln.Accept()
	if err != nil {
		t.Fatal(err)
	}
	// 4 MB is far more than a unix socket buffers, so the writes are still
	// going on when capture is told to stop.
	line := bytes.Repeat([]byte("x"), 1023)
	line = append(line, '\n')
	wrote := make(chan error, 1)
	go func() {
		for i := 0; i < 4096; i++ {
			if _, err := c.Write(line); err != nil {
				wrote <- err
				return
			}
		}
		wrote <- nil
	}()
	for {
		if st, err := os.Stat(filepath.Join(dir, "console.log")); err == nil && st.Size() > 0 {
			break
		}
		time.Sleep(time.Millisecond)
	}
	cancel()
	if err := <-wrote; err != nil {
		t.Fatalf("the hypervisor's writes failed while capture stopped: %v", err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	n, err := c.Read(make([]byte, 64))
	if n != 0 || !errors.Is(err, io.EOF) {
		t.Fatalf("hypervisor side after capture ended: n=%d err=%v, want EOF", n, err)
	}
	st, _ := os.Stat(filepath.Join(dir, "console.log"))
	if st.Size() != 4096*1024 {
		t.Fatalf("console.log has %d bytes, want every byte written (%d)", st.Size(), 4096*1024)
	}
}

// TestDetachReadsUpToThePeersClose: the hypervisor sees the end while it
// may still write, sends what it has and closes; all of it is in the log
// and Run waits for exactly that (I-2713).
func TestDetachReadsUpToThePeersClose(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("a Mac's launcher drops a reader that is gone; capture there just closes")
	}
	dir := t.TempDir()
	sock := filepath.Join(dir, "console.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ln.Close() }()
	tl := New(sock, filepath.Join(dir, "console.log"))
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- tl.Run(ctx) }()
	c, err := ln.Accept()
	if err != nil {
		t.Fatal(err)
	}
	cancel()
	if n, err := c.Read(make([]byte, 64)); n != 0 || !errors.Is(err, io.EOF) {
		t.Fatalf("the hypervisor's side: n=%d err=%v, want EOF", n, err)
	}
	time.Sleep(200 * time.Millisecond) // longer than any quiet a reader might wait for
	if _, err := c.Write([]byte("the last line\n")); err != nil {
		t.Fatalf("a write after the end was announced: %v", err)
	}
	_ = c.Close()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(tl.Log); !bytes.HasSuffix(b, []byte("the last line\n")) {
		t.Fatalf("log: %q", b)
	}
}

// TestAFailedReleaseIsToldOnceAndLate (I-2714): hostd starts before it can
// reach a machine, so the first failures say nothing; one that lasts is
// told once, and a release that works later is told too.
func TestAFailedReleaseIsToldOnceAndLate(t *testing.T) {
	defer func(f func(int) bool) { threadGone = f }(threadGone)
	threadGone = func(int) bool { return true }
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		var tries int
		var told []time.Duration
		var works bool
		tl := &Tailer{
			Release: func(context.Context) error {
				tries++
				if works {
					return nil
				}
				return errors.New("no answer")
			},
			Released: func(error) { told = append(told, time.Since(start)) },
		}
		var g goneReader
		for time.Since(start) < 30*time.Minute {
			time.Sleep(g.look(context.Background(), tl, 1))
		}
		if len(told) != 1 || told[0] < 5*time.Minute || told[0] > 7*time.Minute {
			t.Fatalf("told at %v", told)
		}
		if tries < 50 || tries > 70 {
			t.Fatalf("%d tries in 30 minutes", tries)
		}
		works = true
		for range 5 {
			time.Sleep(g.look(context.Background(), tl, 1))
		}
		if len(told) != 2 {
			t.Fatalf("after it worked: told at %v", told)
		}
	})
}

// A guest printing without pause gets Burst bytes, then Rate a second; the
// rest is dropped with one line saying how much (DECISIONS I-452).
func TestRateLimit(t *testing.T) {
	dir := t.TempDir()
	log := filepath.Join(dir, "console.log")
	tl := New(filepath.Join(dir, "console.sock"), log)
	now := time.Unix(1_700_000_000, 0)
	tl.Now = func() time.Time { return now }
	tl.Rate, tl.Burst = 100, 1000
	chunk := bytes.Repeat([]byte("x"), 100)
	for i := 0; i < 30; i++ { // 3000 bytes at once: 1000 fit
		if n, err := tl.Write(chunk); err != nil || n != len(chunk) {
			t.Fatalf("write %d: n=%d err=%v; over the limit must still report written", i, n, err)
		}
	}
	now = now.Add(time.Second) // 100 bytes of tokens
	if _, err := tl.Write([]byte("after\n")); err != nil {
		t.Fatal(err)
	}
	_ = tl.Close()
	b, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	want := string(bytes.Repeat([]byte("x"), 1000)) + "\n[repose: 2000 bytes of console output dropped, over the limit of 100 bytes a second]\nafter\n"
	if string(b) != want {
		t.Fatalf("log %q", b)
	}
}
