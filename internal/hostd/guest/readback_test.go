package guest

import (
	"context"
	"strings"
	"testing"

	guestdv1 "github.com/heracraft/repose/internal/gen/guestd/v1"
)

// What a restarted hostd reads back joins what the api sent since, and
// does not replace it (DECISIONS I-2682).
func TestSecretsReadBackFromTheMachine(t *testing.T) {
	h := newHarness(t, nil)
	files := map[string]string{SecretHostKey: "hk", SecretHostCert: "hc", SecretUserCA: "ca", "secrets/OLD": "old", "secrets/BIG": strings.Repeat("x", maxSecretBytes+1)}
	h.gopts.OnExec = func(argv []string) *guestdv1.ExecResult {
		if argv[0] == "ls" {
			return &guestdv1.ExecResult{Stdout: []byte("BIG\nOLD\nlower\n")}
		}
		if argv[0] == "head" {
			return &guestdv1.ExecResult{Stdout: []byte(files[strings.TrimPrefix(argv[len(argv)-1], runRepose)])}
		}
		return nil
	}
	h.create(gid1)
	names := func() string {
		var out []string
		for _, s := range h.m.cachedSecrets(gid1) {
			out = append(out, s.Name+"="+string(s.Value))
		}
		return strings.Join(out, " ")
	}
	identity := " " + SecretHostKey + "=hk " + SecretHostCert + "=hc " + SecretUserCA + "=ca"
	for _, c := range []struct {
		since []*guestdv1.Secret // what an UpdateSecrets left, nil for none
		want  string
	}{{nil, "OLD=old" + identity}, {[]*guestdv1.Secret{{Name: "NEW", Value: []byte("new")}}, "NEW=new" + identity}} {
		h.m.mu.Lock()
		delete(h.m.secrets, gid1)
		if c.since != nil {
			h.m.secrets[gid1] = c.since
		}
		h.m.mu.Unlock()
		sess, err := h.m.session(gid1)
		if err != nil {
			t.Fatal(err)
		}
		h.m.readBack(context.Background(), gid1, sess)
		if got := names(); got != c.want {
			t.Errorf("got %q, want %q", got, c.want)
		}
	}
}
