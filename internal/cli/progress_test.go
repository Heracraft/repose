package cli

import "testing"

// A label wider than the window is cut, so each frame clears the last
// (DECISIONS I-2659).
func TestClipLabel(t *testing.T) {
	for _, c := range []struct {
		label        string
		cols, beside int
		want         string
	}{
		{"Booting todo-app", 40, 0, "Booting todo-app"},
		{"Booting todo-app", 20, 8, "Booting tod…"},
		{"Booting todo-app", 12, 8, "Boo…"},
		{"Booting todo-app", 8, 8, ""},
		{"Booting todo-app", 0, 8, "Booting todo-app"}, // no width known
	} {
		if got := clipLabel(c.label, c.cols, c.beside); got != c.want {
			t.Errorf("clipLabel(%q, %d, %d) = %q, want %q", c.label, c.cols, c.beside, got, c.want)
		}
	}
}
