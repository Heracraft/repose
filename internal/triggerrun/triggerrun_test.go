package triggerrun

import "testing"

// A paused trigger's skip keeps the reason word `off`, because rows, log
// lines and older clients hold it; only its sentence followed the rename
// to paused. So the word must still be in the table, with a sentence of
// its own rather than itself echoed back, which is what Sentence does
// with a word it does not know. The sentence's words are copy, and no
// test holds them.
func TestPausedTriggerKeepsTheReasonOff(t *testing.T) {
	if ReasonOff != "off" {
		t.Fatalf("ReasonOff = %q; the reason word is a contract enum", ReasonOff)
	}
	if !Reason(ReasonOff) {
		t.Fatalf("%q is not in the reason table", ReasonOff)
	}
	if s := Sentence(ReasonOff); s == "" || s == ReasonOff {
		t.Fatalf("Sentence(%q) = %q, want a sentence", ReasonOff, s)
	}
}
