// Package hold keeps an agent CLI alive while the daemon that talks to it is
// replaced or crashes. A holder process owns the CLI's pipes and keeps a
// journal of what crosses them, in memory only. A daemon attaches over a
// socket, reads the journal from where a turn began, and goes on live.
//
// The holder knows bytes, sequence numbers and the daemon's own notes, and
// nothing of any agent (docs/interfaces/agent-holder.md, DECISIONS I-2707).
package hold

import (
	"bufio"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
)

// Proto is the version of the frames and of the journal's records. A holder
// is never replaced under its CLI, so a daemon reads every version it ever
// had, and both sides skip a kind they do not know.
const Proto = 1

// Records of the journal, which the holder also sends to a daemon.
const (
	KindOut  = 'O' // bytes the CLI wrote to stdout
	KindErr  = 'E' // bytes the CLI wrote to stderr
	KindNote = 'N' // the daemon's own line, opaque here
	KindGap  = 'G' // what crossed the pipes before this record is not all here
	KindExit = 'X' // the CLI ended: Exit
)

// Frames from the holder that are in no journal.
const (
	KindHello = 'H' // the first frame: Hello
	KindEnd   = 'L' // everything a read asked for has been sent
	KindLossy = 'F' // the journal takes nothing more; a KindGap says when it does again
)

// Frames from the daemon.
const (
	KindAttach = 'A' // the first frame: AttachAsk
	KindRead   = 'R' // Read
	KindWrite  = 'W' // 4 bytes: length of a note, the note, bytes for stdin. Both or neither
	KindPin    = 'P' // a value that outlives every trim
	KindTrim   = 'T' // 8 bytes: records below this number are not needed
	KindClose  = 'C' // close the CLI's stdin
	KindBye    = 'Q' // the exit has been read: remove everything
)

// Rec is one record or frame.
type Rec struct {
	Kind byte
	Seq  uint64
	At   int64 // unix ms
	Data []byte
}

const (
	headLen = 1 + 8 + 8 + 4
	maxRec  = 128 << 20
)

func appendRec(b []byte, r Rec) []byte {
	b = append(b, r.Kind)
	b = binary.BigEndian.AppendUint64(b, r.Seq)
	b = binary.BigEndian.AppendUint64(b, uint64(r.At))
	b = binary.BigEndian.AppendUint32(b, uint32(len(r.Data)))
	return append(b, r.Data...)
}

func readRec(br *bufio.Reader) (Rec, error) {
	var h [headLen]byte
	if _, err := io.ReadFull(br, h[:]); err != nil {
		return Rec{}, err
	}
	n := binary.BigEndian.Uint32(h[17:])
	if n > maxRec {
		return Rec{}, errors.New("hold: record too long")
	}
	r := Rec{Kind: h[0], Seq: binary.BigEndian.Uint64(h[1:]), At: int64(binary.BigEndian.Uint64(h[9:])), Data: make([]byte, n)}
	_, err := io.ReadFull(br, r.Data)
	return r, err
}

// AttachAsk makes this daemon the one attached. With After, only if no other
// has attached since the Hello that carried this number.
type AttachAsk struct {
	Proto  int    `json:"proto"`
	Daemon string `json:"daemon"`
	After  uint64 `json:"after,omitempty"`
}

// Hello says what a daemon attached to.
type Hello struct {
	Proto     int    `json:"proto"`
	Holder    int    `json:"holder"`     // pid
	PID       int    `json:"pid"`        // the CLI's, which leads its process group
	StartTick string `json:"start_tick"` // when the CLI started, as /proc has it
	Agent     string `json:"agent"`
	Head      uint64 `json:"head"`   // the number the next record gets
	Attach    uint64 `json:"attach"` // how many daemons have attached, this one included
	Lossy     bool   `json:"lossy"`  // the journal takes nothing now
	Pin       []byte `json:"pin,omitempty"`
}

// Read asks for the records from From on. Kinds limits them; Live goes on with
// what comes after KindEnd.
type Read struct {
	From  uint64 `json:"from"`
	Kinds string `json:"kinds,omitempty"`
	Live  bool   `json:"live,omitempty"`
}

// Exit is how the CLI ended.
type Exit struct {
	Code   int `json:"code"`
	Signal int `json:"signal"`
}

func mustJSON(v any) []byte {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err) // plain structs of strings and numbers
	}
	return b
}
