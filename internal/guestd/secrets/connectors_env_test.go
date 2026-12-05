package secrets

import (
	"context"
	"strings"
	"testing"

	guestdv1 "github.com/heracraft/repose/internal/gen/guestd/v1"
	hostdv1 "github.com/heracraft/repose/internal/gen/hostd/v1"
	gconnectors "github.com/heracraft/repose/internal/guestd/connectors"
)

// awsDelivery is an AWS connector with a live grant: stable env and a
// token file (DECISIONS I-1860).
func awsDelivery(token string) *hostdv1.ConnectorDelivery {
	return &hostdv1.ConnectorDelivery{
		Name: "aws", ConnectorId: "0193aaaa-0000-7000-8000-000000000001", Kind: "aws", Transport: "local",
		Grant: "live", GrantExpiresUnix: 4102444800, State: "ok",
		Files: []*hostdv1.ConnectorFile{{Name: "token", Value: []byte(token)}},
		Env: []*hostdv1.ConnectorEnv{
			{Name: "AWS_ROLE_ARN", Value: "arn:aws:iam::123456789012:role/repose-viewer"},
			{Name: "AWS_WEB_IDENTITY_TOKEN_FILE", Value: "/run/repose/connectors/aws/token"},
		},
	}
}

// TestConnectorEnvReachesANewBashCommand: a connector's env value joins
// the file BASH_ENV loads, so a new bash command has it; a named secret of
// the same name wins; a token refresh, which changes a file and no env
// value, leaves the generation as it was (proposal §3.3, DECISIONS I-1860).
func TestConnectorEnvReachesANewBashCommand(t *testing.T) {
	h, p, _ := newHandler(t)
	ctx := context.Background()
	c := gconnectors.New(p, nil, quietLog(), nil)
	c.RefreshEnv = h.RefreshEnv
	c.Sync = func(context.Context) {}
	if err := h.Write(ctx, []*guestdv1.Secret{{Name: "OTHER", Value: []byte("x")}}); err != nil {
		t.Fatal(err)
	}
	if err := c.Write(ctx, []*hostdv1.ConnectorDelivery{awsDelivery("tok-1")}); err != nil {
		t.Fatal(err)
	}
	loader := loaderFor(t, p.SecretsRefresh())
	got := runBash(t, loader, nil, "-c", `printf '%s|%s|%s\n' "$AWS_ROLE_ARN" "$AWS_WEB_IDENTITY_TOKEN_FILE" "$OTHER"`)
	t.Logf("bash -c sees: %s", strings.TrimSpace(got.stdout))
	if got.stdout != "arn:aws:iam::123456789012:role/repose-viewer|/run/repose/connectors/aws/token|x\n" {
		t.Fatalf("a new bash command sees %q (stderr %q)", got.stdout, got.stderr)
	}
	gen := genOf(t, p)

	// A token refresh: a new file value, the same env.
	if err := c.Write(ctx, []*hostdv1.ConnectorDelivery{awsDelivery("tok-2")}); err != nil {
		t.Fatal(err)
	}
	if g := genOf(t, p); g != gen {
		t.Fatalf("a token refresh changed the generation %s -> %s", gen, g)
	}
	t.Logf("generation after the token refresh: %s (unchanged)", gen)

	// A named secret of the same name wins.
	if err := h.Write(ctx, []*guestdv1.Secret{{Name: "OTHER", Value: []byte("x")}, {Name: "AWS_ROLE_ARN", Value: []byte("mine")}}); err != nil {
		t.Fatal(err)
	}
	got = runBash(t, loader, nil, "-c", `printf '%s|%s\n' "$AWS_ROLE_ARN" "$AWS_WEB_IDENTITY_TOKEN_FILE"`)
	t.Logf("with the secret AWS_ROLE_ARN set: %s", strings.TrimSpace(got.stdout))
	if got.stdout != "mine|/run/repose/connectors/aws/token\n" {
		t.Fatalf("with a named secret of the same name, bash sees %q", got.stdout)
	}

	// The connector goes: its env leaves a new command.
	if err := h.Write(ctx, []*guestdv1.Secret{{Name: "OTHER", Value: []byte("x")}}); err != nil {
		t.Fatal(err)
	}
	if err := c.Write(ctx, nil); err != nil {
		t.Fatal(err)
	}
	got = runBash(t, loader, nil, "-c", `printf '%s|\n' "${AWS_WEB_IDENTITY_TOKEN_FILE-<unset>}"`)
	if got.stdout != "<unset>|\n" {
		t.Fatalf("after the connector left, bash sees %q", got.stdout)
	}
}
