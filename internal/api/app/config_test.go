package app

import (
	"strings"
	"testing"
)

func minimalEnv(t *testing.T) {
	t.Setenv("DATABASE_URL", "postgres://x")
	t.Setenv("REPOSE_DEV", "1")
}

// ABUSE_LIST adds the operator's names to the shipped list at run time
// (DECISIONS I-1826); a bad entry refuses the start rather than running
// with a list the operator did not mean.
func TestAbuseListFromEnv(t *testing.T) {
	minimalEnv(t)
	t.Setenv("ABUSE_LIST", "foominer*, barbaz watch:scanthing")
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

	t.Setenv("ABUSE_LIST", "ab*")
	if _, err := FromEnv(); err == nil || !strings.Contains(err.Error(), "ABUSE_LIST") {
		t.Fatalf("a two-letter prefix was accepted: %v", err)
	}
}
