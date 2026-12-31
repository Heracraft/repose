package tokens

import (
	"strings"
	"testing"
)

func TestValidName(t *testing.T) {
	valid := []string{
		"ci",
		"NEON-FOUNDER",
		"NEON_FOUNDER",
		"01_deploy-Prod",
		"a",
		strings.Repeat("A", 32),
	}
	for _, name := range valid {
		if !ValidName(name) {
			t.Errorf("ValidName(%q) = false, want true", name)
		}
	}

	invalid := []string{
		"",
		"-leading",
		"_leading",
		"Bad Name",
		"bad/name",
		"bad.name",
		strings.Repeat("A", 33),
	}
	for _, name := range invalid {
		if ValidName(name) {
			t.Errorf("ValidName(%q) = true, want false", name)
		}
	}
}
