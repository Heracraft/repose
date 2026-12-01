package main

import (
	"bytes"
	"strings"
	"testing"
)

// cr-sec P1-1: an operator checks an ABUSE_LIST value before saving it;
// the check prints counts and line numbers and never an entry.
func TestCheckAbuseList(t *testing.T) {
	var out bytes.Buffer
	if code := checkAbuseList(strings.NewReader("kinsing\nfoominer*\nwatch:kworker/0:0\n"), &out); code != 0 {
		t.Fatalf("a good value: exit %d, %q", code, out.String())
	}
	if out.String() != "1 names, 1 prefixes, 1 watch\n" {
		t.Fatalf("output %q", out.String())
	}
	out.Reset()
	if code := checkAbuseList(strings.NewReader("kinsing\nab*\nsecretname-too-long\n"), &out); code != 1 {
		t.Fatalf("a bad value: exit %d", code)
	}
	if !strings.Contains(out.String(), "lines left out: [2 3]") || strings.Contains(out.String(), "secretname") {
		t.Fatalf("output %q", out.String())
	}
}
