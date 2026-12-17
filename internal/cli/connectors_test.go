//go:build !desktopd

package cli

import (
	"context"
	"strings"
	"testing"

	"github.com/heracraft/repose/internal/connectors"
	fakeapi "github.com/heracraft/repose/internal/fakes/api"
)

// TestConnectorsCLI is `repose connectors` against the fake api (DECISIONS
// I-1834, I-1852): add asks for the token and never takes it as an
// argument, list, rename, grant, grants, revoke and rm; the api's
// refusals reach the user in its words, and a bad name is refused before
// any call.
func TestConnectorsCLI(t *testing.T) {
	fake := fakeapi.New(fakeapi.Options{})
	defer fake.Close()
	e, p := newRoundtripEnv(t, fake)
	ctx := context.Background()
	out, errOut := &discardWriter{}, &discardWriter{}
	e.Out, e.ErrOut = out, errOut
	asked := 0
	token := func(string) func(*connectors.Definition) ([]byte, error) {
		return func(d *connectors.Definition) ([]byte, error) {
			asked++
			return []byte("tok-" + string(d.Kind) + "\n"), nil
		}
	}
	step := func(what string, err error) {
		t.Helper()
		if err != nil {
			t.Fatalf("%s: %v", what, err)
		}
		t.Logf("$ repose connectors %s\n%s", what, out.buf.String())
		out.buf.Reset()
	}
	step("add coolify --url https://coolify.example.com", ConnectorsAddCmd(ctx, e, "coolify", "", "https://coolify.example.com", nil, token("")))
	if asked != 1 {
		t.Fatalf("the token was asked %d times", asked)
	}
	step("add grafana --url ... --input ...", ConnectorsAddCmd(ctx, e, "grafana", "", "https://grafana.example.com",
		[]string{"viewer_service_account_id=2", "editor_service_account_id=3"}, token("")))
	step("list", ConnectorsListCmd(ctx, e))
	step("rename grafana grafana-ops", ConnectorsRenameCmd(ctx, e, "grafana", "grafana-ops"))
	step("grant coolify --for 2h", ConnectorsGrantCmd(ctx, e, "coolify", p.Slug, "", "2h"))
	step("grants", ConnectorsGrantsCmd(ctx, e, "", p.Slug, false))
	step("grants coolify", ConnectorsGrantsCmd(ctx, e, "coolify", "", false))
	on, off := true, false
	step("set coolify --auto-extend on", ConnectorsSetCmd(ctx, e, "coolify", ConnectorsSetOptions{AutoExtend: &on}))
	if c, err := e.Client.GetConnector(ctx, "coolify"); err != nil || !c.AutoExtend {
		t.Fatalf("auto-extend on: %+v %v", c, err)
	}
	step("set coolify --auto-extend off", ConnectorsSetCmd(ctx, e, "coolify", ConnectorsSetOptions{AutoExtend: &off}))
	if c, err := e.Client.GetConnector(ctx, "coolify"); err != nil || c.AutoExtend {
		t.Fatalf("auto-extend off: %+v %v", c, err)
	}
	step("add cloudflare --input ... --auto-read", ConnectorsAddWithOptions(ctx, e, "cloudflare", "", "", []string{"account_id=0123456789abcdef0123456789abcdef"}, ConnectorsAddOptions{AutoRead: true}, token("")))
	if c, err := e.Client.GetConnector(ctx, "cloudflare"); err != nil || !c.AutoRead {
		t.Fatalf("add --auto-read: %+v %v", c, err)
	}
	step("set cloudflare --auto-read off", ConnectorsSetCmd(ctx, e, "cloudflare", ConnectorsSetOptions{AutoRead: &off}))
	if c, err := e.Client.GetConnector(ctx, "cloudflare"); err != nil || c.AutoRead {
		t.Fatalf("auto-read off: %+v %v", c, err)
	}
	step("set cloudflare --auto-read on", ConnectorsSetCmd(ctx, e, "cloudflare", ConnectorsSetOptions{AutoRead: &on}))
	if c, err := e.Client.GetConnector(ctx, "cloudflare"); err != nil || !c.AutoRead {
		t.Fatalf("auto-read on: %+v %v", c, err)
	}
	step("rm cloudflare --yes", ConnectorsRmCmd(ctx, e, "cloudflare", true, false))
	step("revoke coolify", ConnectorsRevokeCmd(ctx, e, "coolify", p.Slug))
	step("grants --all", ConnectorsGrantsCmd(ctx, e, "", p.Slug, true))
	step("rm grafana-ops --yes", ConnectorsRmCmd(ctx, e, "grafana-ops", true, false))
	step("list", ConnectorsListCmd(ctx, e))

	for _, c := range []struct {
		what string
		err  error
		want string
	}{
		{"add coolify again", ConnectorsAddCmd(ctx, e, "coolify", "", "https://coolify.example.com", nil, token("")), "coolify"},
		{"add a reserved name", ConnectorsAddCmd(ctx, e, "coolify", "playwright", "https://coolify.example.com", nil, token("")), "a name repose uses"},
		{"add a bad name", ConnectorsAddCmd(ctx, e, "coolify", "Bad_Name", "https://coolify.example.com", nil, token("")), "lower-case letters"},
		{"add an unknown kind", ConnectorsAddCmd(ctx, e, "jira", "", "", nil, token("")), "KIND is one of"},
		{"add a private address", ConnectorsAddCmd(ctx, e, "coolify", "c2", "https://10.0.0.5", nil, token("")), "reachable from the internet"},
		{"rm a missing one", ConnectorsRmCmd(ctx, e, "nope", true, false), "no connector named nope"},
		{"revoke an unknown connector", ConnectorsRevokeCmd(ctx, e, "nope", p.Slug), "no connector named nope"},
		{"grant for 25h", ConnectorsGrantCmd(ctx, e, "coolify", p.Slug, "", "25h"), "at most 24h"},
		{"set a missing one", ConnectorsSetCmd(ctx, e, "nope", ConnectorsSetOptions{AutoExtend: &on}), "no connector named nope"},
		{"set auto-read on non-narrow kind", ConnectorsSetCmd(ctx, e, "coolify", ConnectorsSetOptions{AutoRead: &on}), "does not support narrow scopes"},
		{"add --auto-read on non-narrow kind", ConnectorsAddWithOptions(ctx, e, "coolify", "c3", "https://coolify.example.com", nil, ConnectorsAddOptions{AutoRead: true}, token("")), "does not support narrow scopes"},
	} {
		if c.err == nil || !strings.Contains(c.err.Error(), c.want) {
			t.Errorf("%s: %v, want %q", c.what, c.err, c.want)
			continue
		}
		t.Logf("%s: %v", c.what, c.err)
	}
}
