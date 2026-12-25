package hold

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

var bin string

func TestMain(m *testing.M) {
	d, err := os.MkdirTemp("", "hold")
	if err != nil {
		panic(err)
	}
	bin = filepath.Join(d, "repose-hold")
	if out, err := exec.Command("go", "build", "-o", bin, "../../cmd/repose-hold").CombinedOutput(); err != nil {
		panic(string(out))
	}
	code := m.Run()
	_ = os.RemoveAll(d)
	os.Exit(code)
}

type limits struct{ own, all int64 }

func start(t *testing.T, l limits, script string) (*Proc, string) {
	t.Helper()
	base, err := os.MkdirTemp("", "h") // a socket's path is short
	if err != nil {
		t.Fatal(err)
	}
	if l.own == 0 {
		l = limits{64 << 20, 256 << 20}
	}
	p, err := Start(StartOptions{Bin: bin, Base: base, ID: "a", Agent: "sh", CapOwn: l.own, CapAll: l.all, Daemon: "test"},
		exec.Command("/bin/bash", "-c", script))
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(base, "a")
	t.Cleanup(func() { Kill(dir); _ = os.RemoveAll(base) })
	if err := p.Follow(); err != nil {
		t.Fatal(err)
	}
	return p, dir
}

func attach(t *testing.T, dir string) (*Proc, string) {
	t.Helper()
	p, err := Attach(dir, "test", nil)
	if errors.Is(err, ErrLeft) {
		p, err = OpenLeft(dir, nil)
	}
	if err != nil {
		t.Fatal(err)
	}
	return p, history(t, p, 0)
}

func history(t *testing.T, p *Proc, seq uint64) string {
	t.Helper()
	var b strings.Builder
	if err := p.Replay(seq, func(i Item) { fmt.Fprintf(&b, "%c%s;", i.Kind, i.Line) }); err != nil {
		t.Fatal(err)
	}
	return b.String()
}

func line(t *testing.T, p *Proc) string {
	t.Helper()
	got := make(chan string, 1)
	go func() { s, _ := bufio.NewReaderSize(p.Stdout(), 16).ReadString('\n'); got <- s }()
	select {
	case s := <-got:
		return strings.TrimSpace(s)
	case <-time.After(10 * time.Second):
		t.Fatal("nothing came")
		return ""
	}
}

func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for end := time.Now().Add(10 * time.Second); !ok(); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal(what)
		}
	}
}

func TestTheNextDaemonReadsItAllAndGoesOn(t *testing.T) {
	p, dir := start(t, limits{}, `while read l; do echo "got $l"; printf half; read; echo "-$l"; done`)
	if err := p.WriteNoted([]byte("n1"), []byte("one\n")); err != nil {
		t.Fatal(err)
	}
	if got := line(t, p); got != "got one" {
		t.Fatal(got)
	}
	p.Leave()
	p2, got := attach(t, dir) // in the middle of a line
	if got != "Nn1;Ogot one;" {
		t.Fatal(got)
	}
	_, _ = p2.Write([]byte("\n"))
	if got := line(t, p2); got != "half-one" {
		t.Fatal(got)
	}
	p3, got := attach(t, dir) // p2 is still attached and is put out
	if got != "Nn1;Ogot one;Ohalf-one;" {
		t.Fatal(got)
	}
	if err := p2.Wait(); !errors.Is(err, ErrLost) { // it leaves the CLI to p3
		t.Fatal(err)
	}
	_ = p3.Close()
	if err := p3.Wait(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(dir); err != nil {
		t.Fatal("the journal went before the daemon was done with it")
	}
	p3.Forget()
	eventually(t, "the journal stayed after the daemon was done", func() bool { _, err := os.Stat(dir); return err != nil })
}

func TestACLIThatEndsWithNobodyThere(t *testing.T) {
	p, dir := start(t, limits{}, `read; echo last; exit 3`)
	_, _ = p.Write([]byte("\n"))
	p.Leave()
	eventually(t, "the holder stayed", func() bool { return !alive(dir) })
	p2, got := attach(t, dir)
	if got != "Olast;" {
		t.Fatal(got)
	}
	if err := p2.Wait(); err == nil || err.Error() != "exit status 3" {
		t.Fatal(err)
	}
	p2.Forget()
	if _, err := os.Stat(dir); err == nil {
		t.Fatal("the journal stayed")
	}
}

func TestAHolderThatIsKilledLeavesItsJournalAndNoCLI(t *testing.T) {
	p, dir := start(t, limits{}, `echo one; trap '' PIPE; while sleep 0.05; do echo x; done`)
	line(t, p)
	pid := p.Hello.PID
	_ = syscall.Kill(p.Hello.Holder, syscall.SIGKILL)
	if err := p.Wait(); !errors.Is(err, ErrLost) {
		t.Fatal(err)
	}
	eventually(t, "the CLI runs on with nobody to hear it", func() bool { return syscall.Kill(pid, 0) != nil })
	p2, got := attach(t, dir)
	if !strings.HasPrefix(got, "Oone;") || !errors.Is(p2.Wait(), ErrLost) {
		t.Fatal(got)
	}
}

func TestAHolderThatDoesNotAnswer(t *testing.T) {
	p, dir := start(t, limits{}, `echo one; read; echo two`)
	line(t, p)
	p.Leave()
	_ = syscall.Kill(p.Hello.Holder, syscall.SIGSTOP)
	eventually(t, "the holder does not stop", func() bool {
		b, _ := os.ReadFile(fmt.Sprintf("/proc/%d/stat", p.Hello.Holder))
		return bytes.Contains(b, []byte(") T "))
	})
	t0 := time.Now()
	if _, err := Attach(dir, "test", nil); !errors.Is(err, ErrSilent) || time.Since(t0) > 2*attachLimit {
		t.Fatal(err, time.Since(t0))
	}
	_ = syscall.Kill(p.Hello.Holder, syscall.SIGCONT)
	p2, got := attach(t, dir)
	if got != "Oone;" {
		t.Fatal(got)
	}
	_, _ = p2.Write([]byte("\n"))
	if got := line(t, p2); got != "two" {
		t.Fatal(got)
	}
}

// A daemon that loses the connection ends the turn, so the CLI must not work on.
func TestABrokenConnectionEndsTheCLI(t *testing.T) {
	p, _ := start(t, limits{}, `echo one; read; echo two`)
	line(t, p)
	_ = p.conn.Close()
	if err := p.Wait(); !errors.Is(err, ErrLost) {
		t.Fatal(err)
	}
	eventually(t, "the CLI works on unseen", func() bool { return syscall.Kill(p.Hello.PID, 0) != nil })
}

func TestAStrangerDoesNotPutTheDaemonOut(t *testing.T) {
	p, dir := start(t, limits{}, `read; echo two`)
	for range 3 {
		c, err := exec.Command("bash", "-c", "exec 3<>/dev/null; timeout 1 python3 -c 'import socket,sys; s=socket.socket(socket.AF_UNIX); s.connect(sys.argv[1]); s.send(b\"GET / HTTP/1.1\\r\\n\\r\\n\"*8)' "+dir+"/s").CombinedOutput()
		if err != nil {
			t.Fatal(string(c))
		}
	}
	_, _ = p.Write([]byte("\n"))
	if got := line(t, p); got != "two" {
		t.Fatal(got)
	}
}

// What repeats packs small, and what a trim keeps is still whole.
func TestALongTurn(t *testing.T) {
	p, dir := start(t, limits{}, `blob=$(head -c 40000 /dev/urandom | base64 -w0); read; for i in $(seq 400); do echo "$i $blob"; done; echo end; read; echo bye`)
	go func() { _, _ = bufio.NewReader(p.Stdout()).Discard(1 << 30) }()
	seqs := make(chan uint64, 2)
	p.OnNote = func(r Rec) { seqs <- r.Seq }
	_ = p.WriteNoted([]byte("a"), []byte("\n"))
	first := <-seqs
	eventually(t, "never packed", func() bool { z, _ := filepath.Glob(dir + "/j.*.z"); return len(z) >= 9 })
	var size int64
	eventually(t, "not all packed", func() bool { f, _ := filepath.Glob(dir + "/j.*"); return len(f) == 11 || len(f) == 10 })
	files, _ := filepath.Glob(dir + "/j.*")
	for _, f := range files {
		if st, err := os.Stat(f); err == nil { // the packer renames the last one
			size += st.Size()
		}
	}
	if size > 4<<20 {
		t.Fatalf("21 MB take %d", size)
	}
	p2, err := Attach(dir, "test", nil)
	if err != nil {
		t.Fatal(err)
	}
	notes, err := p2.Notes()
	if err != nil || len(notes) != 1 || notes[0].Seq != first || string(notes[0].Line) != "a" {
		t.Fatal(notes, err)
	}
	n, last := 0, ""
	if err := p2.Replay(notes[0].Seq, func(i Item) {
		if i.Kind == KindOut {
			n++
			last = string(i.Line)
			if num, _, _ := strings.Cut(last, " "); n <= 400 && num != fmt.Sprint(n) {
				t.Fatalf("line %d is %q", n, num)
			}
		}
	}); err != nil {
		t.Fatal(err)
	}
	if n != 401 || last != "end" {
		t.Fatal(n, last)
	}
	_ = p2.Trim(1 << 60)
	eventually(t, "the trimmed journal stayed", func() bool { f, _ := filepath.Glob(dir + "/j.*"); return len(f) == 0 })
	_, _ = p2.Write([]byte("\n"))
	if got := line(t, p2); got != "bye" {
		t.Fatal(got)
	}
}

func TestATrimKeepsWhatIsNeeded(t *testing.T) {
	p, dir := start(t, limits{}, `while read n; do head -c "$n" /dev/zero | tr '\0' x; echo; done`)
	seqs := make(chan uint64, 9)
	p.OnNote = func(r Rec) { seqs <- r.Seq }
	var at []uint64
	for i := range 3 {
		_ = p.WriteNoted([]byte{byte('a' + i)}, []byte("3000000\n"))
		at = append(at, <-seqs)
		if got := line(t, p); len(got) != 3000000 {
			t.Fatal(len(got))
		}
	}
	p2, err := Attach(dir, "test", nil)
	if err != nil {
		t.Fatal(err)
	}
	_ = p2.Trim(at[2])
	if got := history(t, p2, at[2]); got != "Nc;O"+strings.Repeat("x", 3000000)+";" {
		t.Fatal(len(got))
	}
	if files, _ := filepath.Glob(dir + "/j.*"); len(files) > 3 {
		t.Fatal(files)
	}
}

// At the limit the CLI works on. What an attached daemon has seen is gone from
// the journal, and the hole is marked; with nobody there the CLI waits and
// nothing is lost.
func TestTheLimit(t *testing.T) {
	script := `while read n; do head -c "$n" /dev/urandom | base64 -w 4000; echo done; done`
	small := limits{1 << 20, 1 << 20}

	t.Run("attached", func(t *testing.T) {
		p, dir := start(t, small, script)
		lossy := make(chan bool, 9)
		p.OnLossy = func(v bool) { lossy <- v }
		_ = p.WriteNoted([]byte("a"), []byte("9000000\n"))
		n := waitDone(t, p)
		if n < 12000000 {
			t.Fatal("the daemon missed some", n)
		}
		if !<-lossy {
			t.Fatal("nobody said it")
		}
		p2, err := Attach(dir, "test", nil)
		if err != nil || !p2.Hello.Lossy {
			t.Fatal(err, "the next daemon is not told")
		}
		p2.OnLossy = func(v bool) { lossy <- v }
		history(t, p2, 0)
		_ = p2.Trim(1 << 60)
		if <-lossy {
			t.Fatal("still full after the trim")
		}
		_ = p2.WriteNoted([]byte("b"), []byte("9\n"))
		waitDone(t, p2)
		if _, got := attach(t, dir); !strings.HasPrefix(got, "Nb;O") || !strings.HasSuffix(got, "Odone;") {
			t.Fatal(got)
		}
	})
	t.Run("a hole is marked", func(t *testing.T) {
		p, dir := start(t, small, script)
		// Another agent's journal takes all the room, until its turn ends.
		other := filepath.Join(filepath.Dir(dir), "b", "j.1")
		_ = os.Mkdir(filepath.Dir(other), 0o700)
		if err := os.WriteFile(other, make([]byte, 1<<20), 0o600); err != nil {
			t.Fatal(err)
		}
		_ = p.WriteNoted([]byte("a"), []byte("9\n"))
		waitDone(t, p)
		_ = os.Remove(other)
		time.Sleep(lossyRetry + lossyRetry/2)
		_ = p.WriteNoted([]byte("b"), []byte("9\n"))
		waitDone(t, p)
		p2, err := Attach(dir, "test", nil)
		if err != nil || p2.Hello.Lossy {
			t.Fatal(err, "still full")
		}
		notes, err := p2.Notes()
		if err != nil || len(notes) != 2 || notes[0].Kind != KindGap || string(notes[1].Line) != "b" {
			t.Fatal(notes, err)
		}
	})
	t.Run("nobody attached", func(t *testing.T) {
		p, dir := start(t, small, script)
		_ = p.WriteNoted([]byte("a"), []byte("30000000\n"))
		p.Leave()
		time.Sleep(time.Second)
		p2, err := Attach(dir, "test", nil)
		if err != nil {
			t.Fatal(err)
		}
		n := 0
		if err := p2.Replay(0, func(i Item) { n += len(i.Line) + 1 }); err != nil {
			t.Fatal(err)
		}
		if n += waitDone(t, p2); n < 40000000 {
			t.Fatal("lost some", n)
		}
	})
}

// A daemon was there when the journal was full, then none, and then the CLI
// ended: the next daemon must hear of the hole, before what came after it.
func TestAHoleIsMarkedThoughTheCLIEnds(t *testing.T) {
	for _, after := range []string{"exit 0", "sleep 0.5; echo last; sleep 0.5"} {
		p, dir := start(t, limits{1 << 20, 1 << 20}, `read n; head -c 9000000 /dev/urandom | base64 -w 4000; echo done; read n; `+after)
		_ = p.WriteNoted([]byte("a"), []byte("go\n"))
		waitDone(t, p)
		_ = p.WriteNoted(nil, []byte("go\n"))
		p.Leave()
		eventually(t, "the holder's end", func() bool { return !alive(dir) })
		left, err := OpenLeft(dir, nil)
		if err != nil {
			t.Fatal(err)
		}
		var kinds []byte
		seq := uint64(0)
		_ = left.Replay(0, func(i Item) {
			if i.Seq < seq {
				t.Fatal("out of order")
			}
			seq = i.Seq
			if i.Kind != KindOut || string(i.Line) == "last" {
				kinds = append(kinds, i.Kind)
			}
		})
		want := "NG"
		if strings.Contains(after, "last") {
			want = "NGO"
		}
		if string(kinds) != want || left.Wait() != nil {
			t.Fatalf("%q %v", kinds, left.Wait())
		}
	}
}

// What a daemon said just before it died is there for the next, however soon that
// one comes.
func TestTheLastWordsCount(t *testing.T) {
	p, dir := start(t, limits{}, "cat")
	for i := range 50 {
		var want []byte
		for j := range 40 {
			want = fmt.Appendf(nil, "n%d.%d", i, j)
			if err := p.WriteNoted(want, bytes.Repeat([]byte("x"), 3000)); err != nil {
				t.Fatal(err)
			}
		}
		_ = p.Pin(want)
		p.Leave()
		next, err := Attach(dir, "test", nil)
		for tries := 0; errors.Is(err, ErrSilent) && tries < 5; tries++ { // a machine under load
			next, err = Attach(dir, "test", nil)
		}
		if err != nil {
			t.Fatal(err)
		}
		notes, err := next.Notes()
		if err != nil || len(notes) != (i+1)*40 || !bytes.Equal(notes[len(notes)-1].Line, want) || !bytes.Equal(next.Hello.Pin, want) {
			t.Fatal(i, len(notes), string(next.Hello.Pin), err)
		}
		if err := next.Replay(1<<60, func(Item) {}); err != nil {
			t.Fatal(err)
		}
		go func() { _, _ = io.Copy(io.Discard, next.Stdout()) }()
		p = next
	}
}

func TestTheCLIIgnoresNoSignal(t *testing.T) {
	p, dir := start(t, limits{}, `trap a=hup HUP; trap b=int INT; echo ready; while read l; do kill -HUP $$; kill -INT $$; echo "got $a$b"; done`)
	if got := line(t, p); got != "ready" {
		t.Fatal(got)
	}
	// The holder itself does not end on them.
	for _, s := range []syscall.Signal{syscall.SIGHUP, syscall.SIGINT} {
		if err := syscall.Kill(p.Hello.Holder, s); err != nil {
			t.Fatal(err)
		}
	}
	_, _ = p.Write([]byte("go\n"))
	if got := line(t, p); got != "got hupint" || !alive(dir) {
		t.Fatal(got, alive(dir))
	}
}

func TestACLIThatEndsAtOnceIsHeard(t *testing.T) {
	for range 40 {
		p, _ := start(t, limits{}, "echo please log in; exit 7")
		if got := line(t, p); got != "please log in" {
			t.Fatal(got)
		}
		if err := p.Wait(); err == nil || err.Error() != "exit status 7" {
			t.Fatal(err)
		}
		p.Forget()
	}
	if _, err := Start(StartOptions{Bin: bin, Base: t.TempDir(), ID: "a", CapOwn: 1 << 20, CapAll: 1 << 20}, &exec.Cmd{Path: "/dev/null", Args: []string{"x"}}); err == nil {
		t.Fatal("a file that is no program was started")
	}
}

// A holder killed at any moment of its start leaves no CLI that nobody knows of.
func TestAHolderKilledInItsStart(t *testing.T) {
	for i := range 40 {
		base, mark := t.TempDir(), fmt.Sprintf("61.%05d%03d", os.Getpid()%100000, i)
		dir := filepath.Join(base, "a")
		cmd := exec.Command(bin, "--dir", dir, "--", "/bin/sleep", mark)
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		time.Sleep(time.Duration(i) * 400 * time.Microsecond)
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		if p, err := OpenLeft(dir, nil); err == nil {
			p.Forget()
		}
		eventually(t, "the CLI's end", func() bool { return exec.Command("pgrep", "-f", "sleep "+mark).Run() != nil })
	}
}

func waitDone(t *testing.T, p *Proc) int {
	t.Helper()
	got := make(chan int, 1)
	go func() {
		br, n := bufio.NewReaderSize(p.Stdout(), 1<<20), 0
		for {
			l, err := br.ReadBytes('\n')
			n += len(l)
			if err != nil || bytes.Equal(l, []byte("done\n")) {
				got <- n
				return
			}
		}
	}()
	select {
	case n := <-got:
		return n
	case <-time.After(30 * time.Second):
		t.Fatal("never done")
		return 0
	}
}
