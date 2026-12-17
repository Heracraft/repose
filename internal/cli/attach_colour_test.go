//go:build !desktopd

package cli

import "testing"

// The guest's PAM environment says truecolor on every ssh session, so tmux
// gave every client 24-bit colour; the attach unsets it unless the
// laptop's terminal said so itself (I-515) or uses a known RGB TERM so a
// terminfo fallback to xterm-256color on an older guest keeps 24-bit colour
// (I-2102).
func TestAttachColour(t *testing.T) {
	cases := []struct {
		colorterm string
		term      string
		want      string
	}{
		{"truecolor", "xterm-256color", ""},
		{"24bit", "xterm-256color", ""},
		{"TrueColor", "xterm-256color", ""},
		{"", "xterm-256color", "unset COLORTERM; "},
		{"256", "xterm-256color", "unset COLORTERM; "},
		{"", "", "unset COLORTERM; "},
		{"", "xterm-ghostty", ""},
		{"", "ghostty", ""},
		{"", "xterm-kitty", ""},
		{"", "alacritty", ""},
		{"", "wezterm", ""},
		{"", "foot", ""},
		{"", "foot-extra", ""},
		{"", "xterm-direct", ""},
		{"truecolor", "xterm-ghostty", ""},
	}
	for _, tc := range cases {
		if got := attachColour(tc.colorterm, tc.term); got != tc.want {
			t.Errorf("attachColour(%q, %q) = %q, want %q", tc.colorterm, tc.term, got, tc.want)
		}
	}
}
