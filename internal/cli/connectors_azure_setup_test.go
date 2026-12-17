//go:build !desktopd

package cli

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/heracraft/repose/internal/connectors"
	fakeapi "github.com/heracraft/repose/internal/fakes/api"
)

func TestConnectorsSetupAzureSubscriptionAndDryRun(t *testing.T) {
	f := fakeapi.New(fakeapi.Options{})
	t.Cleanup(f.Close)

	e, _ := newRoundtripEnv(t, f)
	out := &bytes.Buffer{}
	errBuf := &bytes.Buffer{}
	e.Out, e.ErrOut = out, errBuf

	// Add azure without tenant_id.
	if err := ConnectorsAddWithOptions(context.Background(), e, "azure", "azure-prod", "", nil, ConnectorsAddOptions{}, nil); err != nil {
		t.Fatalf("add azure: %v", err)
	}
	out.Reset()

	// Dry-run prints the exact az script without invoking az.
	origExec := execAz
	origRoleDelays := azRoleRetryDelays
	origVerifyDelays := azVerifyRetryDelays
	t.Cleanup(func() {
		execAz = origExec
		azRoleRetryDelays = origRoleDelays
		azVerifyRetryDelays = origVerifyDelays
	})
	execAz = func(ctx context.Context, args ...string) (string, string, error) {
		t.Fatalf("dry-run must not invoke az, got %v", args)
		return "", "", nil
	}
	if err := ConnectorsSetupAzureCmd(context.Background(), e, "azure-prod", AzureSetupOptions{DryRun: true, ResourceGroup: "dev-rg", NoDataPlanes: true}); err != nil {
		t.Fatalf("dry-run: %v", err)
	}
	if !strings.Contains(out.String(), "RG='dev-rg'") || strings.Contains(out.String(), connectors.AzureRoleStorageBlobDataReader) {
		t.Fatalf("unexpected dry-run output:\n%s", out.String())
	}

	// Full setup with simulated PrincipalNotFound retry and fake API check pass.
	out.Reset()
	errBuf.Reset()
	azRoleRetryDelays = []time.Duration{time.Millisecond}
	azVerifyRetryDelays = []time.Duration{time.Millisecond}

	var calls [][]string
	retried := false
	execAz = func(ctx context.Context, args ...string) (string, string, error) {
		calls = append(calls, append([]string(nil), args...))
		switch {
		case len(args) >= 2 && args[0] == "account" && args[1] == "show":
			return `{"id":"sub-123","tenantId":"aaaaaaaa-0000-0000-0000-000000000000"}`, "", nil
		case len(args) >= 2 && args[0] == "provider" && args[1] == "show":
			return "Registered", "", nil
		case len(args) >= 2 && args[0] == "identity" && args[1] == "create":
			if strings.Contains(strings.Join(args, " "), "-viewer") {
				return `{"clientId":"11111111-1111-1111-1111-111111111111","principalId":"obj-viewer"}`, "", nil
			}
			return `{"clientId":"22222222-2222-2222-2222-222222222222","principalId":"obj-editor"}`, "", nil
		case len(args) >= 3 && args[0] == "role" && args[1] == "assignment" && args[2] == "create":
			if !retried {
				retried = true
				return "", "PrincipalNotFound: Principal obj-viewer does not exist in the directory.", errors.New("exit 1")
			}
			return "", "", nil
		default:
			return "", "", nil
		}
	}
	f.CheckPasses(fakeapi.CannedUser.ID, "azure-prod")

	if err := ConnectorsSetupAzureCmd(context.Background(), e, "azure-prod", AzureSetupOptions{Location: "westus2"}); err != nil {
		t.Fatalf("setup azure: %v", err)
	}
	if !retried {
		t.Fatal("expected PrincipalNotFound retry to run")
	}
	if !strings.Contains(out.String(), "Configured azure-prod (Azure) on /subscriptions/sub-123.") {
		t.Fatalf("unexpected success output: %q", out.String())
	}
	got, err := e.Client.GetConnector(context.Background(), "azure-prod")
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != connectors.StatusOK || got.Inputs["tenant_id"] != "aaaaaaaa-0000-0000-0000-000000000000" ||
		got.Inputs["viewer_client_id"] != "11111111-1111-1111-1111-111111111111" ||
		got.Inputs["editor_client_id"] != "22222222-2222-2222-2222-222222222222" {
		t.Fatalf("connector not updated cleanly: %+v", got)
	}
	// Verify all 15 roles (ARM + 5 data planes) were assigned with ServicePrincipal.
	roleCalls := 0
	for _, c := range calls {
		if len(c) >= 3 && c[0] == "role" && c[1] == "assignment" && c[2] == "create" {
			roleCalls++
			joined := strings.Join(c, " ")
			if !strings.Contains(joined, "--assignee-principal-type ServicePrincipal") {
				t.Fatalf("role assignment missing ServicePrincipal: %s", joined)
			}
		}
	}
	wantRoleCalls := len(connectors.AzureSetupRoles) + 1 // +1 for simulated retry
	if roleCalls != wantRoleCalls {
		t.Fatalf("role assignment calls = %d, want %d", roleCalls, wantRoleCalls)
	}
}
