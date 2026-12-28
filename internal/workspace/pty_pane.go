package workspace

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/heracraft/repose/internal/wsframe"
)

// A page's terminal is a tmux client in control mode (tmux -C): tmux hands over
// what the program in the pane wrote, byte for byte, and the page's own terminal
// draws it. A plain `tmux attach` draws only the last screen of a long output, so
// the page's scrollback would miss most of it, and its wheel, selection and
// search would work on tmux's screen instead of the text (DECISIONS I-2757).
//
// tmux answers the program's questions about the terminal (cursor position,
// device attributes), so the page must not answer them too: the first message on
// the socket is {"type":"pane"} and says so.

const (
	// paneHistoryLines is how much of the pane's past a page gets when it opens.
	paneHistoryLines = 5000
	// paneInputChunk bounds the bytes in one send-keys command.
	paneInputChunk = 256
	// A page that draws slower than the program writes gets no more after this
	// many bytes, and the pane as it is then once it has drawn most of them. The
	// program never waits for a page.
	paneUnackedStop   = 2 << 20
	paneUnackedResume = 256 << 10
	paneAttachTimeout = 4 * time.Second
)

const paneStateFormat = "#{alternate_on} #{cursor_x} #{cursor_y} #{pane_width} #{pane_height} #{history_size} " +
	"#{scroll_region_upper} #{scroll_region_lower} #{cursor_flag} #{keypad_cursor_flag} #{keypad_flag} " +
	"#{mouse_standard_flag} #{mouse_button_flag} #{mouse_any_flag} #{mouse_sgr_flag} #{bracket_paste_flag} #{pane_in_mode}"

type paneServerMsg struct {
	Type string `json:"type"` // "pane": this protocol; "size": the pane has another size than asked
	Cols int    `json:"cols,omitempty"`
	Rows int    `json:"rows,omitempty"`
}

type paneReply func(lines [][]byte, ok bool)

// paneStream is one page's view of one pane.
type paneStream struct {
	term *termTmux
	view string
	pane string
	send func(op byte, payload []byte) error

	cmd *exec.Cmd
	in  io.WriteCloser
	out *bufio.Reader

	mu         sync.Mutex // the command pipe and what waits for an answer
	replies    []paneReply
	cols, rows int

	flowMu  sync.Mutex
	acks    bool // the page counts what it drew
	unacked int
	behind  bool // output is dropped until the page has drawn more
	syncing bool // output is dropped until the snapshot is in, which has it
}

// openPane attaches a view of win, or returns an error before anything went to
// the page, and the caller attaches the plain way.
func (t *termTmux) openPane(ctx context.Context, win string, cols, rows int, send func(op byte, payload []byte) error) (*paneStream, error) {
	ctx, cancel := context.WithTimeout(ctx, paneAttachTimeout)
	defer cancel()
	out, err := t.output(ctx, "display-message", "-p", "-t", win, "#{window_panes} #{pane_id}")
	if err != nil {
		return nil, err
	}
	panes, pane, _ := strings.Cut(out, " ")
	if panes != "1" {
		return nil, errors.New("terminals: a split window")
	}
	var b [6]byte
	_, _ = rand.Read(b[:])
	view := wsViewSessionPrefix + hex.EncodeToString(b[:])
	// The view holds this one window, so the output of the others stays out. Its
	// own first window only lives until the link takes its place.
	//
	// destroy-unattached stays off, whatever the user's tmux.conf says: with it on,
	// tmux 3.7c crashes, and every window of the machine with it, when a control
	// client leaves while another tmux command runs (13 to 20 of 72 closes
	// in each of six tries, none without it). close and ReapOrphanViews end the view.
	if err := t.run(ctx, "new-session", "-d", "-s", view, "exec sleep 30", ";",
		"set-option", "-t", view, wsViewTagOption, "1", ";",
		"set-option", "-t", view, "destroy-unattached", "off", ";",
		"set-option", "-t", view, "status", "off", ";",
		"link-window", "-k", "-s", win, "-t", view+":^"); err != nil {
		t.endView(view)
		return nil, err
	}

	p := &paneStream{term: t, view: view, pane: pane, send: send, cols: cols, rows: rows}
	p.cmd = t.command(context.Background(), "-C", "attach-session", "-t", "="+view)
	in, err1 := p.cmd.StdinPipe()
	stdout, err2 := p.cmd.StdoutPipe()
	if err := errors.Join(err1, err2); err != nil {
		t.endView(view)
		return nil, err
	}
	p.in, p.out = in, bufio.NewReaderSize(stdout, 64<<10)
	if err := p.cmd.Start(); err != nil {
		t.endView(view)
		return nil, err
	}
	return p, nil
}

func (t *termTmux) endView(view string) {
	ctx, cancel := context.WithTimeout(context.Background(), termCommandTimeout)
	defer cancel()
	_ = t.run(ctx, "kill-session", "-t", "="+view)
}

// close ends the view. The window and what runs in it stay.
func (p *paneStream) close() {
	p.mu.Lock()
	_ = p.in.Close()
	p.mu.Unlock()
	kill := time.AfterFunc(2*time.Second, func() { _ = p.cmd.Process.Kill() })
	_ = p.cmd.Wait()
	kill.Stop()
	p.term.endView(p.view)
}

// ask writes one line of commands. Each command on it answers once, in order.
func (p *paneStream) ask(line string, replies ...paneReply) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.replies = append(p.replies, replies...)
	_, _ = io.WriteString(p.in, line+"\n")
}

func ignoreReply([][]byte, bool) {}

// run reads tmux until the window closes or the view ends.
func (p *paneStream) run() error {
	hello, _ := json.Marshal(paneServerMsg{Type: "pane"})
	if err := p.send(wsframe.OpText, hello); err != nil {
		return err
	}
	p.mu.Lock()
	cols, rows := p.cols, p.rows
	p.mu.Unlock()
	p.ask(fmt.Sprintf("refresh-client -C %dx%d", cols, rows), ignoreReply)
	p.snapshot()

	var (
		inReply bool
		tail    []byte // the time and number of the open answer
		mine    bool
		lines   [][]byte
	)
	for {
		line, err := p.out.ReadBytes('\n')
		if err != nil {
			return err
		}
		line = bytes.TrimSuffix(line, []byte("\n"))
		if inReply {
			end, okEnd := bytes.CutPrefix(line, []byte("%end "))
			bad, isErr := bytes.CutPrefix(line, []byte("%error "))
			if (okEnd && bytes.Equal(end, tail)) || (isErr && bytes.Equal(bad, tail)) {
				inReply = false
				if mine {
					p.answer(lines, okEnd)
				}
				lines = nil
				continue
			}
			if mine {
				lines = append(lines, line)
			}
			continue
		}
		switch {
		case bytes.HasPrefix(line, []byte("%begin ")):
			inReply, tail = true, append([]byte(nil), line[len("%begin "):]...)
			mine = bytes.HasSuffix(tail, []byte(" 1")) // 0: the attach itself
		case bytes.HasPrefix(line, []byte("%output ")):
			_, data, _ := bytes.Cut(line[len("%output "):], []byte(" "))
			if err := p.write(data); err != nil {
				return err
			}
		case bytes.HasPrefix(line, []byte("%layout-change ")):
			p.checkSize()
		case bytes.HasPrefix(line, []byte("%exit")):
			return io.EOF
		}
	}
}

func quoteTmux(s string) string { return "'" + s + "'" }

func (p *paneStream) answer(lines [][]byte, ok bool) {
	p.mu.Lock()
	var fn paneReply
	if len(p.replies) > 0 {
		fn, p.replies = p.replies[0], p.replies[1:]
	}
	p.mu.Unlock()
	if fn != nil {
		fn(lines, ok)
	}
}

// write sends what the program wrote, unless a snapshot that has it is due.
func (p *paneStream) write(escaped []byte) error {
	p.flowMu.Lock()
	if p.acks && p.unacked > paneUnackedStop {
		p.behind = true
	}
	drop := p.behind || p.syncing
	p.flowMu.Unlock()
	if drop {
		return nil
	}
	return p.sendOutput(unescapePaneOutput(escaped))
}

func (p *paneStream) sendOutput(data []byte) error {
	if len(data) == 0 {
		return nil
	}
	p.flowMu.Lock()
	p.unacked += len(data)
	p.flowMu.Unlock()
	return p.send(wsframe.OpBinary, data)
}

// acked is the page saying it drew n more bytes.
func (p *paneStream) acked(n int) {
	if n <= 0 {
		return
	}
	p.flowMu.Lock()
	p.acks = true
	p.unacked = max(0, p.unacked-n)
	caughtUp := p.behind && p.unacked <= paneUnackedResume
	if caughtUp {
		p.behind = false
	}
	p.flowMu.Unlock()
	if caughtUp {
		p.snapshot()
	}
}

// snapshot sends the pane as it is now. The commands run in one go inside tmux,
// so what the program writes later comes after their answers.
func (p *paneStream) snapshot() {
	p.flowMu.Lock()
	p.syncing = true
	p.flowMu.Unlock()
	var state []string
	var past, saved [][]byte
	target := quoteTmux(p.pane)
	p.ask(fmt.Sprintf("display-message -p -t %[1]s %[2]s ; capture-pane -peqJ -S -%[3]d -E -1 -t %[1]s ; capture-pane -peqJ -a -t %[1]s ; capture-pane -peqJ -t %[1]s",
		target, quoteTmux(paneStateFormat), paneHistoryLines),
		func(lines [][]byte, _ bool) {
			if len(lines) > 0 {
				state = strings.Split(string(lines[0]), " ")
			}
		},
		func(lines [][]byte, _ bool) { past = lines },
		func(lines [][]byte, _ bool) { saved = lines },
		func(lines [][]byte, ok bool) {
			p.flowMu.Lock()
			p.syncing = false
			p.flowMu.Unlock()
			if !ok || len(state) < 17 {
				return
			}
			_ = p.sendOutput(drawPane(state, past, saved, lines))
			if state[16] == "1" {
				// The laptop scrolled back in this window, and keys would move that view.
				p.ask("send-keys -X -t "+target+" cancel", ignoreReply)
			}
			p.tellSize(state[3], state[4])
		})
}

// drawPane writes the escapes that bring an empty terminal of the pane's size to
// the pane's state: its past above the screen, the screen, the modes a program
// turned on, the cursor.
func drawPane(state []string, past, saved, screen [][]byte) []byte {
	on := func(i int) bool { return state[i] == "1" }
	num := func(i int) int { n, _ := strconv.Atoi(state[i]); return n }
	var b bytes.Buffer
	b.WriteString("\x1bc")
	if num(5) > 0 { // tmux answers with the screen's first line when there is no past
		for _, l := range past {
			b.Write(l)
			b.WriteString("\x1b[m\r\n")
		}
	}
	put := func(lines [][]byte) {
		b.Write(bytes.Join(lines, []byte("\r\n")))
		b.WriteString("\x1b[m")
	}
	if on(0) {
		put(saved)
		b.WriteString("\x1b[?1049h\x1b[H")
	}
	put(screen)
	if upper, lower := num(6), num(7); upper != 0 || (lower > 0 && lower != num(4)-1) {
		fmt.Fprintf(&b, "\x1b[%d;%dr", upper+1, lower+1)
	}
	for _, m := range []struct {
		i   int
		set string
	}{{9, "\x1b[?1h"}, {10, "\x1b="}, {11, "\x1b[?1000h"}, {12, "\x1b[?1002h"}, {13, "\x1b[?1003h"}, {14, "\x1b[?1006h"}, {15, "\x1b[?2004h"}} {
		if on(m.i) {
			b.WriteString(m.set)
		}
	}
	fmt.Fprintf(&b, "\x1b[%d;%dH", num(2)+1, num(1)+1)
	if !on(8) {
		b.WriteString("\x1b[?25l")
	}
	return b.Bytes()
}

// unescapePaneOutput undoes control mode's escaping: \ooo for a control
// character and for the backslash.
func unescapePaneOutput(in []byte) []byte {
	if bytes.IndexByte(in, '\\') < 0 {
		return in
	}
	out := make([]byte, 0, len(in))
	for i := 0; i < len(in); i++ {
		if in[i] == '\\' && i+3 < len(in) && isOctal(in[i+1]) && isOctal(in[i+2]) && isOctal(in[i+3]) {
			out = append(out, (in[i+1]-'0')<<6|(in[i+2]-'0')<<3|(in[i+3]-'0'))
			i += 3
			continue
		}
		out = append(out, in[i])
	}
	return out
}

func isOctal(c byte) bool { return c >= '0' && c <= '7' }

// input types bytes into the pane.
func (p *paneStream) input(data []byte) {
	for len(data) > 0 {
		n := min(len(data), paneInputChunk)
		var b strings.Builder
		b.Grow(32 + 3*n)
		b.WriteString("send-keys -t " + quoteTmux(p.pane) + " -H")
		for _, c := range data[:n] {
			fmt.Fprintf(&b, " %02x", c)
		}
		p.ask(b.String(), ignoreReply)
		data = data[n:]
	}
}

func (p *paneStream) resize(cols, rows int) {
	p.mu.Lock()
	same := p.cols == cols && p.rows == rows
	p.cols, p.rows = cols, rows
	p.mu.Unlock()
	if same {
		return
	}
	p.ask(fmt.Sprintf("refresh-client -C %dx%d", cols, rows), ignoreReply)
	p.checkSize()
}

// checkSize tells the page the pane's size when it is not the one the page asked
// for: a laptop attached to the same window has a say in it.
func (p *paneStream) checkSize() {
	p.ask("display-message -p -t "+quoteTmux(p.pane)+" '#{pane_width} #{pane_height}'", func(lines [][]byte, ok bool) {
		if ok && len(lines) == 1 {
			w, h, _ := strings.Cut(string(lines[0]), " ")
			p.tellSize(w, h)
		}
	})
}

func (p *paneStream) tellSize(width, height string) {
	w, err1 := strconv.Atoi(width)
	h, err2 := strconv.Atoi(height)
	p.mu.Lock()
	differs := w != p.cols || h != p.rows
	p.mu.Unlock()
	if err1 != nil || err2 != nil || !differs {
		return
	}
	msg, _ := json.Marshal(paneServerMsg{Type: "size", Cols: w, Rows: h})
	_ = p.send(wsframe.OpText, msg)
}
