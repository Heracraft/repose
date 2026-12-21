//go:build !desktopd

package cli

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/spf13/cobra"

	"github.com/heracraft/repose/internal/connectors"
	fakeapi "github.com/heracraft/repose/internal/fakes/api"
)

// The customer review rv-cli of the connector commands (connectors
// 2a98886c3): each test is one finding, red before its fix.

func rvEnv(t *testing.T) (*Env, *Project, *fakeapi.Fake, *discardWriter, *discardWriter) {
	t.Helper()
	fake := fakeapi.New(fakeapi.Options{})
	t.Cleanup(fake.Close)
	e, p := newRoundtripEnv(t, fake)
	out, errOut := &discardWriter{}, &discardWriter{}
	e.Out, e.ErrOut = out, errOut
	return e, p, fake, out, errOut
}

func tokenOf(v string) func(*connectors.Definition) ([]byte, error) {
	return func(*connectors.Definition) ([]byte, error) { return []byte(v), nil }
}

// P1-2: `repose questions` and --json show a grant question's connector,
// scope, duration and whether it is a repeat; reply says what it granted,
// and refuses a first grant with where to confirm it.
func TestRVQuestionsShowGrants(t *testing.T) {
	e, p, fake, out, _ := rvEnv(t)
	ctx := context.Background()
	if err := ConnectorsAddCmd(ctx, e, "grafana", "", "https://grafana.example.com", []string{"viewer_service_account_id=2"}, tokenOf("tok")); err != nil {
		t.Fatal(err)
	}
	if _, err := fake.AddGrantQuestion(p.ID, "claude", "grafana", "viewer", 4*3600, "read the dashboards", time.Hour); err != nil {
		t.Fatal(err)
	}
	out.buf.Reset()
	if err := QuestionsCmd(ctx, e, p.Slug); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.buf.String(), "grafana") || !strings.Contains(out.buf.String(), "viewer") || strings.Contains(out.buf.String(), questionsURL) {
		t.Fatalf("first grant listed as:\n%s", out.buf.String())
	}
	t.Logf("$ repose questions\n%s", out.buf.String())
	// A scope marked Confirm (I-1876) is refused here with where to
	// approve it; the first one-tap question is dismissed first.
	if err := DismissCmd(ctx, e, []string{p.Slug}, "", ""); err != nil {
		t.Fatal(err)
	}
	d := connectors.Lookup("grafana")
	for i := range d.Scopes {
		d.Scopes[i].Confirm = true
	}
	if _, err := fake.AddGrantQuestion(p.ID, "claude", "grafana", "viewer", 3600, "read", time.Hour); err != nil {
		t.Fatal(err)
	}
	err := ReplyCmd(ctx, e, []string{p.Slug, "Grant"}, "", "", strings.NewReader(""), false)
	for i := range d.Scopes {
		d.Scopes[i].Confirm = false
	}
	if err == nil || !strings.Contains(err.Error(), questionsURL) {
		t.Fatalf("reply to a confirm grant: %v", err)
	}
	if err := DismissCmd(ctx, e, []string{p.Slug}, "", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := fake.AddGrantQuestion(p.ID, "claude", "grafana", "viewer", 2*3600, "again", time.Hour); err != nil {
		t.Fatal(err)
	}
	e.JSON = true
	out.buf.Reset()
	if err := QuestionsCmd(ctx, e, p.Slug); err != nil {
		t.Fatal(err)
	}
	var qs []Question
	if err := json.Unmarshal([]byte(out.buf.String()), &qs); err != nil || len(qs) != 1 || qs[0].Grant == nil || qs[0].Grant.Confirm || qs[0].Grant.Connector != "grafana" || qs[0].Grant.DurationS != 7200 {
		t.Fatalf("--json: %s %v", out.buf.String(), err)
	}
	e.JSON = false
	out.buf.Reset()
	if err := ReplyCmd(ctx, e, []string{p.Slug, "Grant"}, "", "", strings.NewReader(""), false); err != nil {
		t.Fatal(err)
	}
	if got := out.buf.String(); got != "Granted todo-app the grafana connector (viewer) for 2h.\n" {
		t.Fatalf("reply said %q", got)
	}
}

// P2-3, P2-4, P3: add says what to do next for a federated kind, names
// keys in errors, refuses unknown keys and a --url the kind does not
// take, sends GitHub to the dashboard.
func TestRVAddGuidance(t *testing.T) {
	e, _, _, out, _ := rvEnv(t)
	ctx := context.Background()
	if err := ConnectorsAddCmd(ctx, e, "azure", "", "", []string{"tenant_id=00000000-0000-0000-0000-000000000001"}, tokenOf("")); err != nil {
		t.Fatal(err)
	}
	if got := out.buf.String(); !strings.Contains(got, "https://repose.run/connectors/azure") || !strings.Contains(got, "`repose connectors check azure`.") {
		t.Fatalf("azure add said %q", got)
	}
	for _, c := range []struct {
		what string
		err  error
		want string
	}{
		{"unknown key", ConnectorsAddCmd(ctx, e, "aws", "aws-2", "", []string{"bogus=1"}, tokenOf("")), "AWS takes no --input bogus; its keys are viewer_role_arn, editor_role_arn, audience, region"},
		{"--url on aws", ConnectorsAddCmd(ctx, e, "aws", "aws-3", "https://x.example.com", nil, tokenOf("")), "AWS takes no --url"},
		{"bad region", ConnectorsAddCmd(ctx, e, "aws", "aws-4", "", []string{"region=mars-1"}, tokenOf("")), "like us-east-1 or eu-central-1 (--input region)"},
		{"gcp key named", ConnectorsAddCmd(ctx, e, "gcp", "", "", nil, tokenOf("")), "Workload identity provider (--input audience) is required."},
		{"coolify url named", ConnectorsAddCmd(ctx, e, "coolify", "", "", nil, tokenOf("t")), "Coolify address (--url) is required."},
		{"github", ConnectorsAddCmd(ctx, e, "github", "", "", nil, tokenOf("")), "Connect GitHub on the dashboard, through its install: https://repose.run/connectors/connect/github"},
	} {
		if c.err == nil || !strings.Contains(c.err.Error(), c.want) {
			t.Errorf("%s: %v, want %q", c.what, c.err, c.want)
			continue
		}
		t.Logf("%s: %v", c.what, c.err)
	}
	// --help lists every kind's keys.
	help := newConnectorsCmd(nil, &globalFlags{})
	var add *cobra.Command
	for _, c := range help.Commands() {
		if c.Name() == "add" {
			add = c
		}
	}
	// Azure's tenant_id is listed; it stopped being required when a
	// connector added without it could be set up from the Azure portal
	// (I-2357).
	for _, k := range []string{"--input tenant_id", "--input account_id (required)", "--input audience (required)", "--input region (default us-east-1)", "connect on the dashboard"} {
		if !strings.Contains(add.Long, k) {
			t.Errorf("add --help lacks %q:\n%s", k, add.Long)
		}
	}
}

// P2-6: the word-count advice never echoes the words (a pasted token)
// nor invents --project.
func TestRVArgsAdviceEchoesNothing(t *testing.T) {
	root := newConnectorsCmd(func() (*Env, error) { return nil, nil }, &globalFlags{})
	for _, c := range root.Commands() {
		if c.Name() != "add" {
			continue
		}
		err := c.Args(c, []string{"grafana", "gr", "glsa_SECRET_token"})
		if err == nil || strings.Contains(err.Error(), "glsa_SECRET") || strings.Contains(err.Error(), "--project") || !strings.Contains(err.Error(), "A token is never an argument") {
			t.Fatalf("advice: %v", err)
		}
		t.Logf("%v", err)
	}
}

// P2-5, P3: a broken connector names its fix; revoke prints; an unknown
// connector's revoke says so; a second revoke exits 0; rename collision
// does not suggest the kind; ls shows the env default and MCP off; times
// carry a date and a zone; rm --anyway reaches the api.
func TestRVManageMessages(t *testing.T) {
	e, p, fake, out, _ := rvEnv(t)
	ctx := context.Background()
	if err := ConnectorsAddCmd(ctx, e, "coolify", "", "https://dash.example.com", nil, tokenOf("tok")); err != nil {
		t.Fatal(err)
	}
	if err := ConnectorsAddCmd(ctx, e, "coolify", "coolify-nomcp", "https://nomcp.example.com", nil, tokenOf("tok")); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.buf.String(), "Turn on MCP in Coolify for tools") {
		t.Fatalf("mcp off at add: %q", out.buf.String())
	}
	out.buf.Reset()
	if err := ConnectorsListCmd(ctx, e); err != nil {
		t.Fatal(err)
	}
	ls := out.buf.String()
	if !strings.Contains(ls, "ENV") || !strings.Contains(ls, "default") || !strings.Contains(ls, "ok, no MCP") {
		t.Fatalf("ls:\n%s", ls)
	}
	t.Logf("$ repose connectors ls\n%s", ls)
	out.buf.Reset()
	if err := ConnectorsDefaultCmd(ctx, e, "coolify-nomcp"); err != nil {
		t.Fatal(err)
	}
	if err := ConnectorsGrantCmd(ctx, e, "coolify", p.Slug, "", "2h"); err != nil {
		t.Fatal(err)
	}
	zone := time.Now().Format("MST")
	if got := out.buf.String(); !strings.Contains(got, " "+zone+".") {
		t.Fatalf("grant time without a zone: %q", got)
	}
	if err := ConnectorsGrantCmd(ctx, e, "coolify", p.Slug, "editor", "2h"); err == nil || !strings.Contains(err.Error(), "--scope is one of full for coolify") {
		t.Fatalf("bad scope: %v", err)
	}
	out.buf.Reset()
	if err := ConnectorsRevokeCmd(ctx, e, "coolify", p.Slug); err != nil || out.buf.String() != "Revoked todo-app's grant of coolify.\n" {
		t.Fatalf("revoke: %v %q", err, out.buf.String())
	}
	out.buf.Reset()
	if err := ConnectorsRevokeCmd(ctx, e, "coolify", p.Slug); err != nil || out.buf.String() != "todo-app has no live grant of coolify.\n" {
		t.Fatalf("second revoke: %v %q", err, out.buf.String())
	}
	if err := ConnectorsRenameCmd(ctx, e, "coolify", "coolify-nomcp"); err == nil || err.Error() != "You already have a connector named coolify-nomcp. Choose another name." {
		t.Fatalf("rename collision: %v", err)
	}
	fake.SetConnectorBroken(fakeapi.CannedUser.ID, "coolify")
	if err := ConnectorsGrantCmd(ctx, e, "coolify", p.Slug, "", ""); err == nil || !strings.Contains(err.Error(), "repose connectors replace coolify") || !strings.Contains(err.Error(), "https://repose.run/connectors/coolify") {
		t.Fatalf("broken: %v", err)
	}
	out.buf.Reset()
	if err := ConnectorsRmCmd(ctx, e, "coolify", true, true); err != nil || out.buf.String() != "Disconnected coolify.\n" {
		t.Fatalf("rm --anyway: %v %q", err, out.buf.String())
	}
}
