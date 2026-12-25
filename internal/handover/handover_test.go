package handover

import (
	"bufio"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// The test binary is the next program too.
func TestMain(m *testing.M) {
	mode := os.Getenv("LAB_NEXT")
	if mode == "" {
		os.Exit(m.Run())
	}
	if mode == "hangs" {
		time.Sleep(time.Minute)
	}
	in, err := FromParent()
	if err != nil || in == nil {
		os.Exit(3)
	}
	if in.Await() != nil || mode == "dies" {
		os.Exit(4)
	}
	in.Serving()
	c, err := in.Listeners["door"].Accept()
	if err != nil {
		os.Exit(5)
	}
	_, _ = fmt.Fprintf(c, "next %d %s%s\n", os.Getpid(), os.Getenv(envNames), os.Getenv(envPipes))
	_ = c.Close()
	os.Exit(0)
}

func door(t *testing.T) (*net.TCPListener, []Socket) {
	ln, err := net.ListenTCP("tcp", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	sock, err := Pass("door", ln)
	if err != nil {
		t.Fatal(err)
	}
	return ln, []Socket{sock}
}

func TestTheNextServesOnTheSameSocket(t *testing.T) {
	t.Setenv("LAB_NEXT", "serves")
	ln, socks := door(t)
	path := filepath.Join(t.TempDir(), "c")
	ctl, err := ListenControl(path)
	if err != nil {
		t.Fatal(err)
	}
	var waiting net.Conn
	go ctl.Serve(func(exe string) (int, error) {
		next, err := Start(exe, nil, socks)
		if err != nil {
			return 0, err
		}
		_ = ln.Close()
		// Between the two nobody accepts, and nobody is refused.
		if waiting, err = net.Dial("tcp", ln.Addr().String()); err != nil {
			return 0, err
		}
		return next.PID(), next.Go()
	})
	pid, err := Ask(path, os.Args[0])
	if err != nil {
		t.Fatal(err)
	}
	got, err := bufio.NewReader(waiting).ReadString('\n')
	if err != nil || strings.TrimSpace(got) != fmt.Sprintf("next %d", pid) {
		t.Fatalf("%q %v", got, err)
	}
	if _, err := Ask(path, os.Args[0]); err == nil {
		t.Fatal("a program that has handed over took another request")
	}
}

func TestANextThatDoesNotRunCostsNothing(t *testing.T) {
	defer func(d time.Duration) { RunLimit = d }(RunLimit)
	for mode, exe := range map[string]string{"hangs": os.Args[0], "serves": "/bin/false"} {
		// One that dies is noticed at once, whatever the limit is.
		RunLimit = time.Minute
		if mode == "hangs" {
			RunLimit = 300 * time.Millisecond
		}
		t.Setenv("LAB_NEXT", mode)
		ln, socks := door(t)
		began := time.Now()
		if next, err := Start(exe, nil, socks); err == nil {
			t.Fatal(mode, next.PID())
		}
		if time.Since(began) > 10*time.Second {
			t.Fatal(mode, "was waited for")
		}
		accepted, closed := make(chan struct{}, 1), make(chan struct{})
		go func() {
			for {
				if _, err := ln.Accept(); err != nil {
					return
				}
				accepted <- struct{}{}
			}
		}()
		if _, err := net.Dial("tcp", ln.Addr().String()); err != nil {
			t.Fatal(err)
		}
		<-accepted
		go func() { _ = ln.Close(); close(closed) }()
		select {
		case <-closed:
		case <-time.After(10 * time.Second):
			t.Fatal(mode, "left the old one's socket in blocking mode")
		}
	}
	t.Setenv("LAB_NEXT", "dies")
	_, socks := door(t)
	next, err := Start(os.Args[0], nil, socks)
	if err != nil {
		t.Fatal(err)
	}
	if next.Go() == nil {
		t.Fatal("it says that it serves")
	}
	path := filepath.Join(t.TempDir(), "c")
	select {
	case <-next.Gone(path):
	case <-time.After(10 * time.Second):
		t.Fatal("nobody heard that it ended")
	}
	// The same end, and somebody has taken over from it.
	ctl, err := ListenControl(path)
	if err != nil {
		t.Fatal(err)
	}
	defer ctl.Close()
	select {
	case <-next.Gone(path):
		t.Fatal("one that handed over counts as gone")
	case <-time.After(300 * time.Millisecond):
	}
}
