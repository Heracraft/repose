package eventverbs

import "testing"

func TestVerb(t *testing.T) {
	for kind, want := range map[string]string{"completed": "finished", "agent_done": "is done", "personal_failed": "machine.nix did not apply", "snapshot.created": "snapshot created", "host_moved": "host moved", "oom_killed": "out of memory"} {
		if got := Verb(kind); got != want {
			t.Errorf("%s: %q, want %q", kind, got, want)
		}
	}
}
