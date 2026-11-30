package app

import (
	"fmt"
	"testing"
)

func minimalEnv(t *testing.T) {
	t.Setenv("DATABASE_URL", "postgres://x")
	t.Setenv("REPOSE_DEV", "1")
}

// ABUSE_LIST adds the operator's names to the shipped list at run time
// (DECISIONS I-1826); a bad line is left out and never stops the start.
func TestAbuseListFromEnv(t *testing.T) {
	minimalEnv(t)
	t.Setenv("ABUSE_LIST", "foominer*\nbarbaz\nwatch:scanthing")
	c, err := FromEnv()
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := c.AbuseList.MinerName("foominer-x"); !ok {
		t.Error("operator prefix not matched")
	}
	if _, ok := c.AbuseList.MinerName("xmrig"); !ok {
		t.Error("the shipped list was dropped")
	}
	if !c.AbuseList.Watched("scanthing") {
		t.Error("operator watch name not watched")
	}

	t.Setenv("ABUSE_LIST", "")
	if c, err = FromEnv(); err != nil || c.AbuseList == nil {
		t.Fatalf("empty ABUSE_LIST: %v", err)
	}
	if _, ok := c.AbuseList.MinerName("foominer"); ok {
		t.Error("an unset ABUSE_LIST still matches operator names")
	}

	// cr-sec P1-1: a bad line never stops the api; the good lines hold
	// and the bad one is numbered.
	t.Setenv("ABUSE_LIST", "ab*\nkinsing")
	c, err = FromEnv()
	if err != nil {
		t.Fatalf("a bad line stopped the start: %v", err)
	}
	if fmt.Sprint(c.AbuseListBad) != "[1]" {
		t.Fatalf("bad lines %v, want [1]", c.AbuseListBad)
	}
	if _, ok := c.AbuseList.MinerName("kinsing"); !ok {
		t.Fatal("the good line beside a bad one was dropped")
	}
}
