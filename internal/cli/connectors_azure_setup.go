//go:build !desktopd

package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"time"

	"github.com/heracraft/repose/internal/connectors"
)

// AzureSetupOptions configures `repose connectors setup` and
// `repose connectors add azure --setup` (DECISIONS I-2357).
type AzureSetupOptions struct {
	Subscription  string
	ResourceGroup string
	Location      string
	NoDataPlanes  bool
	DryRun        bool
}

// execAz runs a local `az` command and returns stdout/stderr. Overridden in tests.
var execAz = defaultExecAz

// azRoleRetryDelays bounds RBAC PrincipalNotFound retries after creating a new
// User-Assigned Managed Identity (DECISIONS I-2357).
var azRoleRetryDelays = []time.Duration{
	2 * time.Second,
	4 * time.Second,
	6 * time.Second,
	8 * time.Second,
}

// azVerifyRetryDelays bounds Entra FIC propagation retries after patching the
// Azure connector with brand-new UAMI client IDs (DECISIONS I-2357).
var azVerifyRetryDelays = []time.Duration{
	3 * time.Second,
	5 * time.Second,
	8 * time.Second,
	10 * time.Second,
}

func defaultExecAz(ctx context.Context, args ...string) (string, string, error) {
	if _, err := exec.LookPath("az"); err != nil {
		return "", "", exitf(ExitGeneric, "Azure CLI (az) is not installed on this machine. Install it or use the Deploy to Azure or Cloud Shell tab on the dashboard.")
	}
	cmd := exec.CommandContext(ctx, "az", args...)
	var out, errBuf bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &errBuf
	err := cmd.Run()
	return strings.TrimSpace(out.String()), strings.TrimSpace(errBuf.String()), err
}

// ConnectorsSetupAzureCmd provisions viewer and editor User-Assigned Managed
// Identities, OIDC federated credentials, and ARM plus optional data-plane
// RBAC roles using the local `az` CLI, then saves and verifies the connector
// (DECISIONS I-2357).
func ConnectorsSetupAzureCmd(ctx context.Context, e *Env, name string, opts AzureSetupOptions) error {
	c, err := e.Client.GetConnector(ctx, name)
	if err != nil {
		return connectorErr(err, name)
	}
	if c.Kind != string(connectors.KindAzure) {
		return exitf(ExitUsage, "%s is a %s connector; `repose connectors setup` only sets up Azure connectors.", name, c.Kind)
	}
	st, err := e.Client.GetConnectorSetup(ctx, name)
	if err != nil {
		return connectorErr(err, name)
	}
	aud := st.Audience
	if aud == "" {
		aud = connectors.AzureAudience
	}
	includeDP := !opts.NoDataPlanes
	loc := strings.TrimSpace(opts.Location)
	if loc == "" {
		loc = "eastus"
	}
	rgScope := strings.TrimSpace(opts.ResourceGroup)

	if opts.DryRun {
		script := connectors.AzureCloudShellScriptWithLocation(st.Issuer, aud, c.ID, c.Name, "", includeDP, rgScope, strings.TrimSpace(opts.Location))
		if opts.Subscription != "" {
			script = fmt.Sprintf("az account set --subscription %q\n%s", opts.Subscription, script)
		}
		_, _ = fmt.Fprint(e.Out, script)
		return nil
	}

	acctArgs := []string{"account", "show", "--output", "json"}
	if opts.Subscription != "" {
		acctArgs = append(acctArgs, "--subscription", opts.Subscription)
	}
	acctOut, acctErr, err := execAz(ctx, acctArgs...)
	if err != nil {
		var ee *exitError
		if errors.As(err, &ee) {
			return err
		}
		if strings.Contains(strings.ToLower(acctErr), "az login") || strings.Contains(strings.ToLower(acctErr), "please run") {
			return exitf(ExitGeneric, "Azure CLI is not signed in. Run `az login` first.")
		}
		return exitf(ExitGeneric, "Could not read the active Azure subscription: %s", azFirstLine(acctErr, err.Error()))
	}
	var acct struct {
		ID       string `json:"id"`
		TenantID string `json:"tenantId"`
	}
	if err := json.Unmarshal([]byte(acctOut), &acct); err != nil || acct.ID == "" || acct.TenantID == "" {
		return exitf(ExitGeneric, "Azure CLI returned an unexpected account payload.")
	}

	defaultRG, viewerName, editorName, viewerFIC, editorFIC := connectors.AzureIdentityNames(c.ID, c.Name)
	subFlag := []string{"--subscription", acct.ID}
	rg := defaultRG
	scope := "/subscriptions/" + acct.ID

	if rgScope != "" {
		rg = rgScope
		scope = "/subscriptions/" + acct.ID + "/resourceGroups/" + rg
		rgLoc, rgErr, err := execAz(ctx, append([]string{"group", "show", "-n", rg, "--query", "location", "-o", "tsv"}, subFlag...)...)
		if err != nil {
			return exitf(ExitGeneric, "Resource group %s was not found in subscription %s: %s", rg, acct.ID, azFirstLine(rgErr, err.Error()))
		}
		if opts.Location == "" && rgLoc != "" {
			loc = rgLoc
		}
	} else {
		_, _ = fmt.Fprintf(e.ErrOut, "Creating resource group %s (%s)...\n", rg, loc)
		if _, errText, err := execAz(ctx, append([]string{"group", "create", "-n", rg, "-l", loc, "-o", "none"}, subFlag...)...); err != nil {
			return exitf(ExitGeneric, "Could not create resource group %s: %s", rg, azFirstLine(errText, err.Error()))
		}
	}

	regState, _, _ := execAz(ctx, append([]string{"provider", "show", "-n", "Microsoft.ManagedIdentity", "--query", "registrationState", "-o", "tsv"}, subFlag...)...)
	if regState != "Registered" {
		_, _ = fmt.Fprintln(e.ErrOut, "Registering Microsoft.ManagedIdentity provider...")
		if _, errText, err := execAz(ctx, append([]string{"provider", "register", "-n", "Microsoft.ManagedIdentity", "--wait", "-o", "none"}, subFlag...)...); err != nil {
			return exitf(ExitGeneric, "Could not register Microsoft.ManagedIdentity: %s", azFirstLine(errText, err.Error()))
		}
	}

	type identityOut struct {
		ClientID    string `json:"clientId"`
		PrincipalID string `json:"principalId"`
	}
	createIdentity := func(idName, ficName, subClaim string) (identityOut, error) {
		_, _ = fmt.Fprintf(e.ErrOut, "Configuring managed identity %s...\n", idName)
		raw, errText, err := execAz(ctx, append([]string{"identity", "create", "-g", rg, "-n", idName, "-l", loc, "-o", "json"}, subFlag...)...)
		if err != nil {
			return identityOut{}, exitf(ExitGeneric, "Could not create managed identity %s: %s", idName, azFirstLine(errText, err.Error()))
		}
		var out identityOut
		if err := json.Unmarshal([]byte(raw), &out); err != nil || out.ClientID == "" || out.PrincipalID == "" {
			return identityOut{}, exitf(ExitGeneric, "Azure CLI returned no clientId/principalId for %s.", idName)
		}
		if _, errText, err := execAz(ctx, append([]string{
			"identity", "federated-credential", "create",
			"--name", ficName,
			"--identity-name", idName,
			"-g", rg,
			"--issuer", st.Issuer,
			"--subject", subClaim,
			"--audiences", aud,
			"-o", "none",
		}, subFlag...)...); err != nil {
			return identityOut{}, exitf(ExitGeneric, "Could not attach federated credential %s: %s", ficName, azFirstLine(errText, err.Error()))
		}
		return out, nil
	}

	viewerID, err := createIdentity(viewerName, viewerFIC, connectors.FederationSub(c.ID, "viewer"))
	if err != nil {
		return err
	}
	editorID, err := createIdentity(editorName, editorFIC, connectors.FederationSub(c.ID, "editor"))
	if err != nil {
		return err
	}

	roles := connectors.AzureRolesFor(includeDP)
	_, _ = fmt.Fprintf(e.ErrOut, "Assigning %d RBAC roles on %s...\n", len(roles), scope)
	for _, r := range roles {
		principal := viewerID.PrincipalID
		if r.Scope == "editor" {
			principal = editorID.PrincipalID
		}
		if err := assignAzureRoleWithRetry(ctx, subFlag, principal, r.RoleID, r.RoleName, scope); err != nil {
			return err
		}
	}

	_, _ = fmt.Fprintln(e.ErrOut, "Saving identities and verifying with Entra...")
	updated, patchErr := e.Client.PatchConnector(ctx, name, map[string]any{
		"inputs": map[string]string{
			"tenant_id":        acct.TenantID,
			"viewer_client_id": viewerID.ClientID,
			"editor_client_id": editorID.ClientID,
		},
	})
	if patchErr != nil {
		// Patch saves the IDs even when Entra is still propagating brand-new
		// federated credentials; retry CheckConnector briefly before giving up.
		var apiErr *APIError
		if errors.As(patchErr, &apiErr) && apiErr.Code == connectors.APIErrCheckFailed {
			lastErr := patchErr
			for _, d := range azVerifyRetryDelays {
				timer := time.NewTimer(d)
				select {
				case <-ctx.Done():
					timer.Stop()
					return ctx.Err()
				case <-timer.C:
				}
				checked, cerr := e.Client.CheckConnector(ctx, name)
				if cerr == nil {
					updated = checked
					lastErr = nil
					break
				}
				lastErr = cerr
			}
			if lastErr != nil {
				return exitf(ExitGeneric, "Saved Azure identities for %s, but Entra has not finished propagating the new federated credentials yet. Check again in a minute.", name)
			}
		} else {
			return connectorErr(patchErr, name)
		}
	}

	if e.JSON {
		return writeJSONOut(e.Out, updated)
	}
	_, _ = fmt.Fprintf(e.Out, "Configured %s (%s) on %s.\n", updated.Name, updated.Title, scope)
	return nil
}

func assignAzureRoleWithRetry(ctx context.Context, subFlag []string, principalID, roleID, roleName, scope string) error {
	args := append([]string{
		"role", "assignment", "create",
		"--assignee-object-id", principalID,
		"--assignee-principal-type", "ServicePrincipal",
		"--role", roleID,
		"--scope", scope,
		"-o", "none",
	}, subFlag...)
	var lastErr string
	for attempt := 0; attempt <= len(azRoleRetryDelays); attempt++ {
		_, errText, err := execAz(ctx, args...)
		if err == nil {
			return nil
		}
		lastErr = azFirstLine(errText, err.Error())
		if !isPrincipalReplicationErr(errText) || attempt == len(azRoleRetryDelays) {
			break
		}
		timer := time.NewTimer(azRoleRetryDelays[attempt])
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
	}
	return exitf(ExitGeneric, "Could not assign role %s on %s (Owner or User Access Administrator required): %s", roleName, scope, lastErr)
}

func isPrincipalReplicationErr(stderr string) bool {
	s := strings.ToLower(stderr)
	return strings.Contains(s, "principalnotfound") || strings.Contains(s, "does not exist in the directory")
}

func azFirstLine(s, fallback string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return fallback
	}
	if line, _, ok := strings.Cut(s, "\n"); ok {
		return strings.TrimSpace(line)
	}
	return s
}
