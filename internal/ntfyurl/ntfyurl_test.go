package ntfyurl

import "testing"

func TestCheck(t *testing.T) {
	for raw, want := range map[string]Fault{
		"https://ntfy.sh/repose-4f9c2a7e1b":   OK,
		"https://ntfy.example/t":              OK,
		"http://ntfy.sh/repose-4f9c2a7e1b":    Plain,
		"http://ntfy.example/topic":           Plain,
		"https://ntfy.sh/x":                   ShortTopic,
		"https://ntfy.sh/a/b-long-enough-xyz": ShortTopic,
	} {
		if got := CheckString(raw); got != want {
			t.Errorf("CheckString(%q) = %q, want %q", raw, got, want)
		}
	}
}

func TestSendableMovesOnlyNtfyShToHTTPS(t *testing.T) {
	for raw, want := range map[string]string{
		"http://ntfy.sh/x":                  "https://ntfy.sh/x",
		"http://u:p@ntfy.sh/topic":          "https://u:p@ntfy.sh/topic",
		"http://ntfy.example/topic":         "http://ntfy.example/topic",
		"https://ntfy.sh/repose-4f9c2a7e1b": "https://ntfy.sh/repose-4f9c2a7e1b",
	} {
		if got := Sendable(raw); got != want {
			t.Errorf("Sendable(%q) = %q, want %q", raw, got, want)
		}
	}
}
