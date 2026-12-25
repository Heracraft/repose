// Package updater is repose-layer inside a machine: it takes a signed core
// layer in while the machine runs and goes back by itself when the layer is
// bad (DECISIONS I-2686). docs/interfaces/guest-layer.md is the contract.
//
// The way back is what the rest is built around. Three rules hold it:
// everything it needs is on the disk before the first file moves; it asks
// nothing of the release it leaves, of guestd or of the host; and a step
// that was cut short is done again from the start, with the same result.
package updater

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"hash/crc32"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/heracraft/repose/internal/layer"
)

// slotSize is one state slot: a whole block, written over in place. An
// overwrite of a block the file has needs no free space, so a full disk
// cannot stop the updater from knowing where it is.
const slotSize = 4096

// State is the one record of where this machine is. It names the outcome of
// every crash: what a new process does follows from it and from nothing else.
type State struct {
	N int64 `json:"n"` // grows with each write; the higher whole slot counts

	Good     string `json:"good"` // the version the host confirmed last
	Previous string `json:"previous,omitempty"`

	Phase   string `json:"phase,omitempty"`
	To      string `json:"to,omitempty"` // trying, daemon: the release on trial; back: the step being tried
	Attempt string `json:"attempt,omitempty"`
	// ForceAfterS is the attempt's, kept over a restart of the updater.
	ForceAfterS int `json:"force_after_s,omitempty"`

	// Broken lists units that did not work before the release on trial, or the
	// last one, came: it is not judged by them.
	Broken []string `json:"broken,omitempty"`

	// Way back: what it leaves, why, and the steps that did not hold.
	From   string   `json:"from,omitempty"`
	Reason string   `json:"reason,omitempty"`
	Failed []string `json:"failed,omitempty"`

	// Starts counts starts of the machine that ended before the updater
	// could look at them. At startsMax the next start goes a step back.
	Starts int `json:"starts,omitempty"`

	Last *layer.Outcome `json:"last,omitempty"`
}

const startsMax = 3

func (u *Updater) slots() [2]string {
	return [2]string{filepath.Join(u.RW, "state.a"), filepath.Join(u.RW, "state.b")}
}

func readSlot(p string) (State, bool) {
	var s State
	b, err := os.ReadFile(p)
	if err != nil {
		return s, false
	}
	sum, body, ok := strings.Cut(string(bytes.TrimRight(b, "\x00")), " ")
	if !ok {
		return s, false
	}
	want, err := strconv.ParseUint(sum, 16, 32)
	if err != nil || uint32(want) != crc32.ChecksumIEEE([]byte(body)) {
		return s, false
	}
	return s, json.Unmarshal([]byte(body), &s) == nil
}

// errNoState is a machine without a layer.
var errNoState = errors.New("no state")

func (u *Updater) load() (State, error) {
	p := u.slots()
	a, oka := readSlot(p[0])
	b, okb := readSlot(p[1])
	switch {
	case oka && (!okb || a.N >= b.N):
		return a, nil
	case okb:
		return b, nil
	}
	return State{}, errNoState
}

// save writes the slot that does not hold the newest record, so a write
// that is cut short leaves the one before it.
func (u *Updater) save(s *State) error {
	s.N++
	body, err := json.Marshal(s)
	if err != nil {
		return err
	}
	rec := fmt.Appendf(nil, "%08x %s", crc32.ChecksumIEEE(body), body)
	if len(rec) > slotSize {
		return fmt.Errorf("state is %d bytes", len(rec))
	}
	rec = append(rec, make([]byte, slotSize-len(rec))...)
	f, err := os.OpenFile(u.slots()[s.N%2], os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	_, err = f.WriteAt(rec, 0)
	return errors.Join(err, f.Sync(), f.Close())
}

// makeSlots gives both slots their block while there is room.
func (u *Updater) makeSlots(s State) error {
	if err := os.MkdirAll(u.RW, 0o755); err != nil {
		return err
	}
	return errors.Join(u.save(&s), u.save(&s), syncDir(u.RW))
}

func syncDir(d string) error {
	f, err := os.Open(d)
	if err != nil {
		return err
	}
	return errors.Join(f.Sync(), f.Close())
}
