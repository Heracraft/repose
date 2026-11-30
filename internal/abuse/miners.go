// Package abuse holds what the platform treats as abuse by name alone
// (DECISIONS I-239): the cryptocurrency miners whose process name, as
// guestd samples it, gets a guest stopped, and the names worth keeping in
// a sample. The api acts on it; guestd uses it to keep a miner in a sample
// even below the top of the CPU list. Both read the process name only,
// never arguments, which is the boundary the privacy policy promises
// (docs/ops/OBSERVABILITY.md).
//
// The source holds only Default, the miners every scanner already knows.
// Everything else is the operator's, read at run time from ABUSE_LIST on
// the api (DECISIONS I-1826), so a name added there is not published in
// this repository for an abuser to rename around.
package abuse

import (
	"fmt"
	"sort"
	"strings"
)

// defaultSpec is the shipped list, in ABUSE_LIST's syntax: the best-known
// mining programs, each as a prefix, since a miner's forks and builds keep
// the name and add a suffix (xmrig-notls, cpuminer-opt, xmr-stak-rx,
// lolMiner). Each is long enough that no common developer tool starts
// with it. Keep it to names any public list already carries.
const defaultSpec = `xmrig* xmr-stak* cpuminer* minerd* ccminer* cgminer* bfgminer*
ethminer* t-rex* nbminer* lolminer* phoenixminer*`

// Default is the shipped list.
var Default = mustParse(defaultSpec)

// List is a set of names: miners to stop a guest for, as exact names or
// prefixes, and names only to keep in a sample (watch).
type List struct {
	prefixes []string
	names    map[string]bool
	watch    map[string]bool
}

// maxName is the longest process name /proc/<pid>/stat gives.
const maxName = 15

// minPrefix keeps a prefix from matching most of a guest ("x*").
const minPrefix = 4

// Parse reads a list. Entries are separated by spaces, commas or new
// lines, and a "#" starts a comment to the end of its line:
//
//	name      a miner, matched exactly
//	name*     a miner, matched as a prefix (at least 4 characters)
//	watch:name  kept in a sample below the top by CPU; nothing is stopped
//
// Names are compared in lower case and are at most 15 characters, the
// most a process name can carry.
func Parse(spec string) (*List, error) {
	l := &List{names: map[string]bool{}, watch: map[string]bool{}}
	for _, line := range strings.Split(spec, "\n") {
		line, _, _ = strings.Cut(line, "#")
		for _, tok := range strings.FieldsFunc(line, func(r rune) bool { return r == ',' || r == ' ' || r == '\t' || r == '\r' }) {
			if err := l.add(strings.ToLower(tok)); err != nil {
				return nil, err
			}
		}
	}
	sort.Strings(l.prefixes)
	return l, nil
}

func (l *List) add(tok string) error {
	watch := false
	if rest, ok := strings.CutPrefix(tok, "watch:"); ok {
		watch, tok = true, rest
	}
	prefix := false
	if rest, ok := strings.CutSuffix(tok, "*"); ok && !watch {
		prefix, tok = true, rest
	}
	if tok == "" || len(tok) > maxName {
		return fmt.Errorf("abuse list: %q must be 1 to %d characters", tok, maxName)
	}
	for _, r := range tok {
		if !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || strings.ContainsRune("-_.+", r)) {
			return fmt.Errorf("abuse list: %q may hold only letters, digits and - _ . +", tok)
		}
	}
	switch {
	case watch:
		l.watch[tok] = true
	case prefix:
		if len(tok) < minPrefix {
			return fmt.Errorf("abuse list: prefix %q* is shorter than %d characters", tok, minPrefix)
		}
		l.prefixes = append(l.prefixes, tok)
	default:
		l.names[tok] = true
	}
	return nil
}

func mustParse(spec string) *List {
	l, err := Parse(spec)
	if err != nil {
		panic(err)
	}
	return l
}

// With is l and extra together; a nil extra is l.
func (l *List) With(extra *List) *List {
	if extra == nil {
		return l
	}
	out := &List{names: map[string]bool{}, watch: map[string]bool{}}
	for _, src := range []*List{l, extra} {
		out.prefixes = append(out.prefixes, src.prefixes...)
		for n := range src.names {
			out.names[n] = true
		}
		for n := range src.watch {
			out.watch[n] = true
		}
	}
	sort.Strings(out.prefixes)
	return out
}

// Counts is how many miner names, prefixes and watch names l holds, for
// the api's start log (counts only, never the names).
func (l *List) Counts() (names, prefixes, watch int) {
	return len(l.names), len(l.prefixes), len(l.watch)
}

// MinerName reports whether comm, a process name as /proc/<pid>/stat gives
// it (at most 15 bytes), names a miner on l, and the lower-case name to
// show for it.
func (l *List) MinerName(comm string) (string, bool) {
	c := strings.ToLower(strings.TrimSpace(comm))
	if c == "" {
		return "", false
	}
	if l.names[c] {
		return c, true
	}
	for _, p := range l.prefixes {
		if strings.HasPrefix(c, p) {
			return c, true
		}
	}
	return "", false
}

// Watched reports whether comm is a miner or a watch name on l.
func (l *List) Watched(comm string) bool {
	if l.watch[strings.ToLower(strings.TrimSpace(comm))] {
		return true
	}
	_, ok := l.MinerName(comm)
	return ok
}

// Entries is every entry of l in ABUSE_LIST's syntax, sorted, for the
// docs cross-check.
func (l *List) Entries() []string {
	out := make([]string, 0, len(l.prefixes)+len(l.names)+len(l.watch))
	for _, p := range l.prefixes {
		out = append(out, p+"*")
	}
	for n := range l.names {
		out = append(out, n)
	}
	for n := range l.watch {
		out = append(out, "watch:"+n)
	}
	sort.Strings(out)
	return out
}

// MinerName is Default.MinerName.
func MinerName(comm string) (string, bool) { return Default.MinerName(comm) }
