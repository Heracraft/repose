package hostdbundle

import (
	"encoding/base64"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// repose-launcher-join splits the join bundle into the token and the hub
// file, and its output names events only: neither the token nor the
// WireGuard key reaches a log line (docs/SECURITY.md, "A host you do not
// own"; DECISIONS I-1380, I-1498). The x86 installer runs this script;
// the check of it was design 1's `host-mac` VM test, gone with I-1776.
func TestLauncherJoinLogsNoSecret(t *testing.T) {
	for _, tool := range []string{"bash", "jq", "basenc"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("%s is not on PATH", tool)
		}
	}
	const token, key = "jt_SECRETTOKEN0123456789", "SECRETKEYwgPrivate0123456789abcdefghijklmnop="
	bundle := `{"v":1,"token":"` + token + `","wg":{"private_key":"` + key + `","address":"10.255.0.9/32","edge_pubkey":"edgepub=","edge_endpoint":"edge.example:51820"}}`
	dir := t.TempDir()
	join := filepath.Join(dir, "join")
	if err := os.WriteFile(join, []byte(base64.RawURLEncoding.EncodeToString([]byte(bundle))+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	run := filepath.Join(dir, "run")
	cmd := exec.Command("bash", "host/bin/repose-launcher-join")
	cmd.Env = append(os.Environ(), "REPOSE_JOIN_FILE="+join, "REPOSE_RUN_DIR="+run, "REPOSE_HOST_JSON="+filepath.Join(dir, "host.json"))
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("repose-launcher-join: %v\n%s", err, out)
	}
	for _, secret := range []string{token, key} {
		if strings.Contains(string(out), secret) {
			t.Errorf("its output carries a secret:\n%s", out)
		}
	}
	for _, w := range []string{"event=join_token_written", "event=hub_bootstrap_written"} {
		if !strings.Contains(string(out), w) {
			t.Errorf("its output does not say %q:\n%s", w, out)
		}
	}
	if b, err := os.ReadFile(filepath.Join(run, "join-token")); err != nil || strings.TrimSpace(string(b)) != token {
		t.Errorf("join-token: %q %v", b, err)
	}
	if b, err := os.ReadFile(filepath.Join(run, "hub.json")); err != nil || !strings.Contains(string(b), key) {
		t.Errorf("hub.json: %q %v", b, err)
	}
	if _, err := os.Stat(join); err == nil {
		t.Error("the bundle outlived its use")
	}
}
