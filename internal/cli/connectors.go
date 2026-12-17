//go:build !desktopd

package cli

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"sort"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"
	"golang.org/x/term"

	"github.com/heracraft/repose/internal/connectors"
)

// Connectors (DECISIONS I-1834, I-1852): `repose connectors` lists,
// connects, renames and disconnects the account's provider connections,
// and grants and revokes a project's machine's use of one. The api's
// shapes are docs/interfaces/api.md "Connectors".

// Connector is one connector as the api answers it.
type Connector struct {
	ID           string            `json:"id"`
	Name         string            `json:"name"`
	Kind         string            `json:"kind"`
	Title        string            `json:"title,omitempty"`
	Inputs       map[string]string `json:"inputs,omitempty"`
	HasToken     bool              `json:"has_token"`
	Status       string            `json:"status"`
	StatusReason string            `json:"status_reason,omitempty"`
	EnvDefault   bool              `json:"env_default"`
	Projects     []string          `json:"projects"`
	UpstreamMCP  string            `json:"upstream_mcp,omitempty"`
	Tools        []string          `json:"tools"`
	LiveGrants   int               `json:"live_grants"`
	CreatedAt    time.Time         `json:"created_at"`
	// MCPOff: the provider answered its REST check but not its MCP server
	// (a Coolify with MCP off); machines get no MCP entry for it.
	MCPOff bool `json:"mcp_off,omitempty"`
	// AutoExtend: an agent's ask for more time on its machine's grant, at
	// the same scope, is granted without asking (DECISIONS I-2050).
	AutoExtend bool `json:"auto_extend"`
	// AutoRead: an agent's ask for a safe read-only narrow scope is
	// granted immediately without waking the owner (DECISIONS I-2344).
	AutoRead bool `json:"auto_read"`
	// HasNarrow: the kind accepts narrow scopes.
	HasNarrow bool `json:"has_narrow,omitempty"`
	// HasEnv: the kind sets environment variables, so the env default
	// means something.
	HasEnv bool `json:"has_env"`
	// Next is the api's next step for a connector not working yet.
	Next string `json:"next,omitempty"`
}

// ConnectorGrant is one grant as the api answers it.
type ConnectorGrant struct {
	ID         string     `json:"id"`
	Connector  string     `json:"connector"`
	Kind       string     `json:"kind"`
	ProjectID  string     `json:"project_id"`
	Scope      string     `json:"scope"`
	State      string     `json:"state"` // live|pending|ended
	StartsAt   time.Time  `json:"starts_at"`
	ExpiresAt  time.Time  `json:"expires_at"`
	EndedAt    *time.Time `json:"ended_at,omitempty"`
	EndReason  string     `json:"end_reason,omitempty"`
	GrantedVia string     `json:"granted_via"`
}

type connectInput struct {
	Kind     string            `json:"kind"`
	Name     string            `json:"name"`
	Inputs   map[string]string `json:"inputs"`
	Token    string            `json:"token,omitempty"`
	AutoRead bool              `json:"auto_read,omitempty"`
}

type grantInput struct {
	Connector string `json:"connector"`
	Scope     string `json:"scope,omitempty"`
	DurationS int    `json:"duration_s,omitempty"`
	Via       string `json:"via"`
}

func (c *Client) ListConnectors(ctx context.Context) ([]Connector, error) {
	out := []Connector{}
	return out, c.get(ctx, "/me/connectors", &out)
}

func (c *Client) CreateConnector(ctx context.Context, in connectInput) (*Connector, error) {
	var out Connector
	return &out, c.post(ctx, "/me/connectors", in, &out)
}

func (c *Client) RenameConnector(ctx context.Context, name, to string) (*Connector, error) {
	var out Connector
	return &out, c.patch(ctx, "/me/connectors/"+url.PathEscape(name), map[string]any{"name": to}, &out)
}

func (c *Client) DeleteConnector(ctx context.Context, name string, anyway bool) error {
	p := "/me/connectors/" + url.PathEscape(name)
	if anyway {
		p += "?anyway=1"
	}
	return c.delete(ctx, p, nil)
}

func (c *Client) PatchConnector(ctx context.Context, name string, body map[string]any) (*Connector, error) {
	var out Connector
	return &out, c.patch(ctx, "/me/connectors/"+url.PathEscape(name), body, &out)
}

func (c *Client) CheckConnector(ctx context.Context, name string) (*Connector, error) {
	var out Connector
	return &out, c.post(ctx, "/me/connectors/"+url.PathEscape(name)+"/check", nil, &out)
}

func (c *Client) GetConnector(ctx context.Context, name string) (*Connector, error) {
	var out Connector
	return &out, c.get(ctx, "/me/connectors/"+url.PathEscape(name), &out)
}

// ConnectorSetup is the setup payload from GET /v1/me/connectors/{name}/setup.
type ConnectorSetup struct {
	Issuer           string `json:"issuer"`
	Audience         string `json:"audience"`
	DeployURL        string `json:"deploy_url,omitempty"`
	DeployRGURL      string `json:"deploy_rg_url,omitempty"`
	CloudShellURL    string `json:"cloud_shell_url,omitempty"`
	CloudShellScript string `json:"cloud_shell_script,omitempty"`
	CallbackURL      string `json:"callback_url,omitempty"`
	CLICommand       string `json:"cli_command,omitempty"`
}

func (c *Client) GetConnectorSetup(ctx context.Context, name string) (*ConnectorSetup, error) {
	var out ConnectorSetup
	return &out, c.get(ctx, "/me/connectors/"+url.PathEscape(name)+"/setup", &out)
}

func (c *Client) ConnectorGrants(ctx context.Context, name string) ([]ConnectorGrant, error) {
	out := []ConnectorGrant{}
	return out, c.get(ctx, "/me/connectors/"+url.PathEscape(name)+"/grants", &out)
}

func (c *Client) ProjectConnectorGrants(ctx context.Context, projectID string) ([]ConnectorGrant, error) {
	out := []ConnectorGrant{}
	return out, c.get(ctx, "/projects/"+url.PathEscape(projectID)+"/connector-grants", &out)
}

func (c *Client) GrantConnector(ctx context.Context, projectID string, in grantInput) (*ConnectorGrant, error) {
	var out ConnectorGrant
	return &out, c.post(ctx, "/projects/"+url.PathEscape(projectID)+"/connector-grants", in, &out)
}

func (c *Client) RevokeConnectorGrant(ctx context.Context, projectID, grantID string) error {
	return c.delete(ctx, "/projects/"+url.PathEscape(projectID)+"/connector-grants/"+url.PathEscape(grantID), nil)
}

// connArgs checks a connectors command's word count without repeating
// the words: a pasted token must never be echoed back, and these commands
// take PROJECT as a word, so no --project advice is given (rv-cli P2-6).
func connArgs(min, max int, takes string) cobra.PositionalArgs {
	return func(cmd *cobra.Command, args []string) error {
		if len(args) >= min && len(args) <= max {
			return nil
		}
		// The words are shown, as every command shows them, except an extra
		// word for a command that reads a token: that is where one gets
		// pasted.
		got := gotArgs(args)
		tokenCmd := cmd.Name() == "add" || cmd.Name() == "replace"
		if tokenCmd && len(args) > max {
			got = fmt.Sprintf("%d arguments", len(args))
		}
		msg := fmt.Sprintf("%s takes %s, got %s.", cmd.CommandPath(), takes, got)
		if tokenCmd && len(args) > max {
			msg += " A token is never an argument: it is asked for, or read from a pipe."
		}
		return cobraUsageError{errors.New(msg)}
	}
}

// connectorPage is a connector's page on the dashboard.
func connectorPage(name string) string { return connectors.SettingsURL + "/" + url.PathEscape(name) }

// kindHelp lists each kind and the --url and --input keys it takes.
func kindHelp() string {
	var b strings.Builder
	for _, k := range connectors.Built() {
		d := connectors.Lookup(k)
		if d.SetupOnly {
			fmt.Fprintf(&b, "  %s: connect on the dashboard,\n    %s/connect/%s\n", k, connectors.SettingsURL, k)
			continue
		}
		fmt.Fprintf(&b, "  %s:", k)
		var parts []string
		for _, in := range d.Inputs {
			key := "--input " + in.Name
			if in.Name == "url" {
				key = "--url"
			}
			switch {
			case in.Required:
				key += " (required)"
			case in.Default != "":
				key += " (default " + in.Default + ")"
			}
			parts = append(parts, key)
		}
		if d.HasParent {
			parts = append(parts, "a token")
		}
		b.WriteString("\n")
		for _, p := range parts {
			fmt.Fprintf(&b, "    %s\n", p)
		}
	}
	return strings.TrimRight(b.String(), "\n")
}

func newConnectorsCmd(env func() (*Env, error), g *globalFlags) *cobra.Command {
	var listQuiet bool
	runList := func(cmd *cobra.Command, args []string) error {
		e, err := env()
		if err != nil {
			return err
		}
		if listQuiet && e.JSON {
			return cobraUsageError{errors.New("-q and --json are two different outputs; pass one")}
		}
		e.Quiet = listQuiet
		return ConnectorsListCmd(cmd.Context(), e)
	}
	root := &cobra.Command{
		Use:   "connectors",
		Short: "Connect providers for your agents to use",
		Long: "A connector is one provider account (" + strings.Join(kindNames()[:4], ", ") + ",\n" +
			strings.Join(kindNames()[4:], ", ") + ") connected once for your whole account.\n" +
			"Every agent on a project's machine sees it as an MCP server; a call works\n" +
			"while the machine has a grant, which an agent asks for with repose-ask\n" +
			"--grant, or you give with repose connectors grant. The machine never holds\n" +
			"a relayed connector's own token. Alone, list them.",
		Example: "  repose connectors add coolify --url https://coolify.example.com\n" +
			"  repose connectors grant coolify --for 2h\n" +
			"  repose connectors grants",
		SuggestFor: []string{"connector", "integrations", "integration"},
	}
	root.Flags().BoolVar(&g.json, "json", false, "print every field of every connector as JSON")
	root.Flags().BoolVarP(&listQuiet, "quiet", "q", false, "print only the names, one per line")

	list := &cobra.Command{
		Use: "list", Aliases: []string{"ls"},
		Short: "List your connectors",
		Long:  "List your connectors with their kind, status, env default and live grants.",
		Args:  noArgs,
		RunE:  runList,
	}
	list.Flags().BoolVar(&g.json, "json", false, "print every field of every connector as JSON")
	list.Flags().BoolVarP(&listQuiet, "quiet", "q", false, "print only the names, one per line")

	var addURL string
	var addInputs []string
	var addAutoRead bool
	var addSetup bool
	var addAzureOpts AzureSetupOptions
	add := &cobra.Command{
		Use:   "add KIND [NAME]",
		Short: "Connect a provider",
		Long: "Connect a provider of KIND as NAME, the kind unless given. A kind with a\n" +
			"token asks for it, or reads it from a pipe; it is never an argument. --url is\n" +
			"the provider's address; --input KEY=VALUE sets any other value. For azure,\n" +
			"--setup creates the viewer and editor managed identities and RBAC roles using\n" +
			"your local az login. What each kind takes:\n" + kindHelp(),
		Example: "  repose connectors add coolify --url https://coolify.example.com\n" +
			"  op read op://ops/grafana/token | repose connectors add grafana \\\n" +
			"      --url https://grafana.example.com\n" +
			"  repose connectors add azure --setup --auto-read",
		Args: connArgs(1, 2, "KIND and an optional NAME"),
		RunE: func(cmd *cobra.Command, args []string) error {
			name := ""
			if len(args) == 2 {
				name = args[1]
			}
			if !addSetup && (addAzureOpts.Subscription != "" || addAzureOpts.ResourceGroup != "" || addAzureOpts.Location != "" || addAzureOpts.NoDataPlanes) {
				return cobraUsageError{errors.New("--subscription, --resource-group, --location and --no-data-planes require --setup")}
			}
			e, err := env()
			if err != nil {
				return err
			}
			return ConnectorsAddWithOptions(cmd.Context(), e, args[0], name, addURL, addInputs, ConnectorsAddOptions{
				AutoRead:   addAutoRead,
				Setup:      addSetup,
				AzureSetup: addAzureOpts,
			}, readConnectorToken(e))
		},
	}
	add.Flags().StringVar(&addURL, "url", "", "the provider's address (`URL`), https")
	add.Flags().StringArrayVar(&addInputs, "input", nil, "another value the kind takes (`KEY=VALUE`, repeatable)")
	add.Flags().BoolVar(&addAutoRead, "auto-read", false, "approve safe read-only narrow scopes without asking")
	add.Flags().BoolVar(&addSetup, "setup", false, "azure only: create viewer and editor managed identities and RBAC roles with local az")
	add.Flags().StringVar(&addAzureOpts.Subscription, "subscription", "", "azure --setup: target subscription id or name (`SUB`)")
	add.Flags().StringVar(&addAzureOpts.ResourceGroup, "resource-group", "", "azure --setup: scope RBAC to one existing resource group (`RG`)")
	add.Flags().StringVar(&addAzureOpts.Location, "location", "", "azure --setup: region for the new resource group and identities (`LOC`)")
	add.Flags().BoolVar(&addAzureOpts.NoDataPlanes, "no-data-planes", false, "azure --setup: assign ARM Reader and Contributor only (skip data-plane roles)")
	add.Flags().BoolVar(&g.json, "json", false, "print the connector as JSON")

	var setupOpts AzureSetupOptions
	setupCmd := &cobra.Command{
		Use:   "setup NAME",
		Short: "Set up an Azure connector with local az",
		Long: "Create viewer and editor User-Assigned Managed Identities, attach repose's\n" +
			"OIDC federated credentials, assign ARM and data-plane RBAC roles using your\n" +
			"local az login, and verify the connector NAME.\n\n" +
			"By default, roles are assigned at subscription scope with all five data\n" +
			"planes enabled (Storage, ACR, Key Vault, OpenAI, Log Analytics). Pass\n" +
			"--resource-group to scope RBAC to one existing resource group, or\n" +
			"--no-data-planes for ARM Reader and Contributor only.",
		Example: "  repose connectors setup azure\n" +
			"  repose connectors setup azure --resource-group dev-rg --no-data-planes\n" +
			"  repose connectors setup azure --dry-run",
		Args: connArgs(1, 1, "one NAME"),
		RunE: func(cmd *cobra.Command, args []string) error {
			e, err := env()
			if err != nil {
				return err
			}
			return ConnectorsSetupAzureCmd(cmd.Context(), e, args[0], setupOpts)
		},
	}
	setupCmd.Flags().StringVar(&setupOpts.Subscription, "subscription", "", "target Azure subscription id or name (`SUB`)")
	setupCmd.Flags().StringVar(&setupOpts.ResourceGroup, "resource-group", "", "scope RBAC to one existing resource group (`RG`)")
	setupCmd.Flags().StringVar(&setupOpts.Location, "location", "", "region for the new resource group and identities (`LOC`, default eastus)")
	setupCmd.Flags().BoolVar(&setupOpts.NoDataPlanes, "no-data-planes", false, "assign ARM Reader and Contributor only (skip data-plane roles)")
	setupCmd.Flags().BoolVar(&setupOpts.DryRun, "dry-run", false, "print the az commands without running them")
	setupCmd.Flags().BoolVar(&g.json, "json", false, "print the connector as JSON")

	var rmYes, rmAnyway bool
	rm := &cobra.Command{
		Use: "rm NAME", Aliases: []string{"remove"}, SuggestFor: []string{"delete", "disconnect"},
		Short: "Disconnect a connector",
		Long: "Disconnect NAME: every grant of it ends, and its token is deleted from repose.\n" +
			"When a token it minted at the provider could not be revoked, it is kept;\n" +
			"--anyway disconnects it all the same, leaving that token at the provider.",
		Args: connArgs(1, 1, "one NAME"),
		RunE: func(cmd *cobra.Command, args []string) error {
			e, err := env()
			if err != nil {
				return err
			}
			return ConnectorsRmCmd(cmd.Context(), e, args[0], rmYes, rmAnyway)
		},
	}
	rm.Flags().BoolVarP(&rmYes, "yes", "y", false, "disconnect without asking")
	rm.Flags().BoolVar(&rmAnyway, "anyway", false, "disconnect even when a minted token could not be revoked")

	rename := &cobra.Command{
		Use:   "rename NAME NEW",
		Short: "Rename a connector",
		Long:  "Rename NAME to NEW, which is also its MCP server's name on every machine\nfrom the next push.",
		Args:  connArgs(2, 2, "NAME and NEW"),
		RunE: func(cmd *cobra.Command, args []string) error {
			e, err := env()
			if err != nil {
				return err
			}
			return ConnectorsRenameCmd(cmd.Context(), e, args[0], args[1])
		},
	}

	check := &cobra.Command{
		Use:   "check NAME",
		Short: "Check a connector again",
		Long:  "Run NAME's check again: after you made its setup at the provider, or to see\nwhether a broken one works again.",
		Args:  connArgs(1, 1, "one NAME"),
		RunE: func(cmd *cobra.Command, args []string) error {
			e, err := env()
			if err != nil {
				return err
			}
			return ConnectorsCheckCmd(cmd.Context(), e, args[0])
		},
	}
	check.Flags().BoolVar(&g.json, "json", false, "print the connector as JSON")

	replace := &cobra.Command{
		Use:   "replace NAME",
		Short: "Replace a connector's token",
		Long:  "Replace NAME's token. It is asked for, or read from a pipe, and checked before\nit is kept; every live grant then uses the new one.",
		Args:  connArgs(1, 1, "one NAME"),
		RunE: func(cmd *cobra.Command, args []string) error {
			e, err := env()
			if err != nil {
				return err
			}
			return ConnectorsReplaceCmd(cmd.Context(), e, args[0], readConnectorToken(e))
		},
	}

	setDefault := &cobra.Command{
		Use:   "default NAME",
		Short: "Make a connector its kind's env default",
		Long:  "Make NAME the connector whose environment variables machines get, when the\naccount has two of its kind.",
		Args:  connArgs(1, 1, "one NAME"),
		RunE: func(cmd *cobra.Command, args []string) error {
			e, err := env()
			if err != nil {
				return err
			}
			return ConnectorsDefaultCmd(cmd.Context(), e, args[0])
		},
	}

	var setAutoExtend, setAutoRead string
	set := &cobra.Command{
		Use:   "set NAME [--auto-extend on|off] [--auto-read on|off]",
		Short: "Change a connector's settings",
		Long: "Change NAME's settings.\n\n" +
			"--auto-extend on gives an agent more time on its machine's live grant\n" +
			"of NAME when it asks, up to 24 hours, at a scope the live grant covers,\n" +
			"without a question; you get a notice. A wider scope still asks you.\n\n" +
			"--auto-read on grants an agent's ask for a safe read-only narrow scope\n" +
			"without asking you, and logs a quiet event. Presets, edit scopes, and\n" +
			"sensitive data or parameter reads still ask you.",
		Example: "  repose connectors set aws --auto-extend on\n  repose connectors set azure --auto-read on",
		Args:    connArgs(1, 1, "one NAME"),
		RunE: func(cmd *cobra.Command, args []string) error {
			var opts ConnectorsSetOptions
			if cmd.Flags().Changed("auto-extend") {
				v, err := parseOnOff("--auto-extend", setAutoExtend)
				if err != nil {
					return err
				}
				opts.AutoExtend = &v
			}
			if cmd.Flags().Changed("auto-read") {
				v, err := parseOnOff("--auto-read", setAutoRead)
				if err != nil {
					return err
				}
				opts.AutoRead = &v
			}
			if opts.AutoExtend == nil && opts.AutoRead == nil {
				return cobraUsageError{errors.New("pass --auto-extend on|off or --auto-read on|off")}
			}
			e, err := env()
			if err != nil {
				return err
			}
			return ConnectorsSetCmd(cmd.Context(), e, args[0], opts)
		},
	}
	set.Flags().StringVar(&setAutoExtend, "auto-extend", "", "`on|off`: extend a grant an agent asks more time for, without asking you")
	_ = set.RegisterFlagCompletionFunc("auto-extend", cobra.FixedCompletions([]string{"on", "off"}, cobra.ShellCompDirectiveNoFileComp))
	set.Flags().StringVar(&setAutoRead, "auto-read", "", "`on|off`: approve safe read-only narrow scopes without asking you")
	_ = set.RegisterFlagCompletionFunc("auto-read", cobra.FixedCompletions([]string{"on", "off"}, cobra.ShellCompDirectiveNoFileComp))
	set.Flags().BoolVar(&g.json, "json", false, "print the connector as JSON")

	var grantScope, grantFor string
	grant := &cobra.Command{
		Use:   "grant NAME [PROJECT]",
		Short: "Let a project's machine use a connector",
		Long: "Grant the project's machine the connector NAME, unasked. --scope picks one of\n" +
			"its scopes (the first unless given); --for is how long, 1h unless given, 24h at\n" +
			"most. A grant ends at repose stop.",
		Example: "  repose connectors grant grafana --scope viewer --for 8h",
		Args:    connArgs(1, 2, "NAME and an optional PROJECT"),
		RunE: func(cmd *cobra.Command, args []string) error {
			project := g.project
			if len(args) == 2 {
				project = args[1]
			}
			e, err := env()
			if err != nil {
				return err
			}
			return ConnectorsGrantCmd(cmd.Context(), e, args[0], project, grantScope, grantFor)
		},
	}
	grant.Flags().StringVar(&grantScope, "scope", "", "one of the connector's scopes (`SCOPE`)")
	grant.Flags().StringVar(&grantFor, "for", "", "how long (`DURATION`), like 2h or 30m")
	grant.Flags().BoolVar(&g.json, "json", false, "print the grant as JSON")

	revoke := &cobra.Command{
		Use:   "revoke NAME [PROJECT]",
		Short: "End a project's grant of a connector",
		Long:  "End the project's live grant of NAME. The machine's next call through it\nis refused.",
		Args:  connArgs(1, 2, "NAME and an optional PROJECT"),
		RunE: func(cmd *cobra.Command, args []string) error {
			project := g.project
			if len(args) == 2 {
				project = args[1]
			}
			e, err := env()
			if err != nil {
				return err
			}
			return ConnectorsRevokeCmd(cmd.Context(), e, args[0], project)
		},
	}

	var grantsAll bool
	grants := &cobra.Command{
		Use:   "grants [NAME]",
		Short: "List grants",
		Long: "List the project's grants, live ones first, or with NAME every grant of that\n" +
			"connector across projects. --all includes ended ones.",
		Args: connArgs(0, 1, "an optional NAME"),
		RunE: func(cmd *cobra.Command, args []string) error {
			name := ""
			if len(args) == 1 {
				name = args[0]
			}
			e, err := env()
			if err != nil {
				return err
			}
			return ConnectorsGrantsCmd(cmd.Context(), e, name, g.project, grantsAll)
		},
	}
	grants.Flags().BoolVar(&grantsAll, "all", false, "include ended grants")
	grants.Flags().BoolVar(&g.json, "json", false, "print every field of every grant as JSON")

	root.AddCommand(list, add, setupCmd, rm, rename, check, replace, setDefault, set, grant, revoke, grants)
	bareRuns(root, list)
	return root
}

func kindNames() []string {
	var out []string
	for _, k := range connectors.Built() {
		out = append(out, string(k))
	}
	return out
}

// whenText is a time as the CLI prints it: date, time and zone.
func whenText(t time.Time) string { return t.Local().Format("Jan 2 15:04 MST") }

// connectorErr turns the api's answers on the connector routes into the
// line the user reads. A 5xx goes back as it came, so the CLI's one
// wording with the request id prints it (rv-cli P3).
func connectorErr(err error, name string) error {
	var apiErr *APIError
	if !errors.As(err, &apiErr) || apiErr.Raw || apiErr.Status >= 500 {
		return err
	}
	switch {
	case apiErr.Status == 404 && (strings.Contains(apiErr.Message, "route not found") || apiErr.Code != "not_found" && apiErr.Code != connectors.APIErrNotAllowed):
		return exitf(ExitGeneric, "This repose api does not have connectors yet.")
	case apiErr.Code == connectors.APIErrNotEnabled:
		return exitf(ExitGeneric, "Connectors are not on for your account yet.")
	case apiErr.Code == "not_found" && name != "":
		return exitf(ExitGeneric, "You have no connector named %s.", name)
	case apiErr.Code == "connector_broken" && name != "":
		return exitf(ExitGeneric, "The %s connector is broken. Fix it on its page, %s, or replace its token with `repose connectors replace %s`.", name, connectorPage(name), name)
	case apiErr.Message != "":
		// The api's own refusals are written for the user
		// (connector_exists, connector_name_reserved, connector_check_failed).
		return exitf(ExitGeneric, "%s", strings.TrimSpace(apiErr.Message))
	}
	return err
}

// statusText is a connector's STATUS cell.
func statusText(c Connector) string {
	switch {
	case c.Status == connectors.StatusBroken && c.StatusReason == "setup":
		return "not set up"
	case c.Status == connectors.StatusBroken && c.StatusReason != "":
		return "broken: " + terminalText(c.StatusReason)
	case c.MCPOff:
		return c.Status + ", no MCP"
	}
	return c.Status
}

// ConnectorsListCmd implements `repose connectors` and `repose connectors ls`.
func ConnectorsListCmd(ctx context.Context, e *Env) error {
	list, err := e.Client.ListConnectors(ctx)
	if err != nil {
		return connectorErr(err, "")
	}
	if e.JSON {
		return writeJSONOut(e.Out, list)
	}
	if e.Quiet {
		for _, c := range list {
			_, _ = fmt.Fprintln(e.Out, terminalText(c.Name))
		}
		return nil
	}
	if len(list) == 0 {
		_, _ = fmt.Fprintln(e.Out, "No connectors.")
		return nil
	}
	tw := tabwriter.NewWriter(e.Out, 0, 0, 2, ' ', 0)
	_, _ = fmt.Fprintln(tw, "NAME\tKIND\tSTATUS\tENV\tGRANTS")
	for _, c := range list {
		envDefault := "-"
		switch {
		case c.HasEnv && c.EnvDefault:
			envDefault = "default"
		case c.HasEnv:
			envDefault = "no"
		}
		_, _ = fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%d\n", terminalText(c.Name), terminalText(c.Kind), statusText(c), envDefault, c.LiveGrants)
	}
	return tw.Flush()
}

// readConnectorToken asks for a token at a terminal, without echo, or
// reads it from a pipe; it is never an argument.
func readConnectorToken(e *Env) func(def *connectors.Definition) ([]byte, error) {
	return func(def *connectors.Definition) ([]byte, error) {
		if !term.IsTerminal(int(os.Stdin.Fd())) {
			return readPipedSecret(os.Stdin, "the token")
		}
		if def.Warning != "" {
			_, _ = fmt.Fprintln(e.ErrOut, def.Warning)
		}
		_, _ = fmt.Fprintf(e.ErrOut, "%s token: ", def.Title)
		return readHiddenLine()
	}
}

// inputFlag is how an input is given on the command line.
func inputFlag(key string) string {
	if key == "url" {
		return "--url"
	}
	return "--input " + key
}

// ConnectorsAddOptions are optional settings passed to `repose connectors add`.
type ConnectorsAddOptions struct {
	AutoRead   bool
	Setup      bool
	AzureSetup AzureSetupOptions
}

// ConnectorsAddCmd implements `repose connectors add KIND [NAME]`.
func ConnectorsAddCmd(ctx context.Context, e *Env, kind, name, rawURL string, inputFlags []string, readToken func(*connectors.Definition) ([]byte, error)) error {
	return ConnectorsAddWithOptions(ctx, e, kind, name, rawURL, inputFlags, ConnectorsAddOptions{}, readToken)
}

// ConnectorsAddWithOptions implements `repose connectors add KIND [NAME]` with optional flags.
func ConnectorsAddWithOptions(ctx context.Context, e *Env, kind, name, rawURL string, inputFlags []string, opts ConnectorsAddOptions, readToken func(*connectors.Definition) ([]byte, error)) error {
	def := connectors.Lookup(connectors.Kind(kind))
	if def == nil {
		return cobraUsageError{fmt.Errorf("KIND is one of %s, got %q", strings.Join(kindNames(), ", "), kind)}
	}
	if def.SetupOnly {
		return exitf(ExitUsage, "Connect %s on the dashboard, through its install: %s/connect/%s", def.Title, connectors.SettingsURL, kind)
	}
	if opts.AutoRead && !def.HasNarrow() {
		return exitf(ExitUsage, "%s does not support narrow scopes.", def.Title)
	}
	if opts.Setup && def.Kind != connectors.KindAzure {
		return exitf(ExitUsage, "--setup is only supported for azure connectors.")
	}
	if name == "" {
		name = kind
	}
	if !connectors.ValidName(name) {
		return exitf(ExitUsage, "NAME is 2 to 32 lower-case letters, digits and dashes, starting with a letter, got %q", name)
	}
	if connectors.Reserved(name) {
		return exitf(ExitUsage, "%s is a name repose uses; choose another.", name)
	}
	known := map[string]bool{}
	var keys []string
	for _, in := range def.Inputs {
		known[in.Name] = true
		if in.Name != "url" {
			keys = append(keys, in.Name)
		}
	}
	inputs := map[string]string{}
	for _, f := range inputFlags {
		k, v, ok := strings.Cut(f, "=")
		if !ok || k == "" {
			return cobraUsageError{fmt.Errorf("--input takes KEY=VALUE")}
		}
		if !known[k] || k == "url" {
			if len(keys) == 0 {
				return exitf(ExitUsage, "%s takes no --input.", def.Title)
			}
			return exitf(ExitUsage, "%s takes no --input %s; its keys are %s.", def.Title, terminalText(k), strings.Join(keys, ", "))
		}
		inputs[k] = v
	}
	if rawURL != "" {
		if !known["url"] {
			return exitf(ExitUsage, "%s takes no --url.", def.Title)
		}
		inputs["url"] = rawURL
	}
	norm, err := def.Normalize(inputs)
	if err != nil {
		var ie *connectors.ErrInput
		if errors.As(err, &ie) && ie.Input != "" {
			// The api's words name the key, as "(region)": the CLI names
			// the flag that sets it.
			msg := ie.Message
			if k := "(" + ie.Input + ")"; strings.Contains(msg, k) {
				msg = strings.Replace(msg, k, "("+inputFlag(ie.Input)+")", 1)
			} else {
				msg = inputFlag(ie.Input) + ": " + msg
			}
			if inputs[ie.Input] == "" && len(def.Steps) > 0 {
				msg += "\nTo connect " + def.Title + ":\n  " + strings.Join(def.Steps, "\n  ")
			}
			return exitf(ExitUsage, "%s", msg)
		}
		return exitf(ExitUsage, "%s", err.Error())
	}
	in := connectInput{Kind: kind, Name: name, Inputs: norm, AutoRead: opts.AutoRead}
	if def.HasParent {
		tok, err := readToken(def)
		if err != nil {
			return err
		}
		if strings.TrimSpace(string(tok)) == "" {
			return exitf(ExitUsage, "No token given.")
		}
		in.Token = strings.TrimSpace(string(tok))
	}
	c, err := e.Client.CreateConnector(ctx, in)
	if err != nil {
		var apiErr *APIError
		if def.HasParent && !errors.As(err, &apiErr) {
			// The api never answered: the token went nowhere.
			_, _ = fmt.Fprintln(e.ErrOut, "The token was not saved; run the command again.")
		}
		return connectorErr(err, "")
	}
	if opts.Setup {
		return ConnectorsSetupAzureCmd(ctx, e, c.Name, opts.AzureSetup)
	}
	if e.JSON {
		return writeJSONOut(e.Out, c)
	}
	_, _ = fmt.Fprintf(e.Out, "Connected %s (%s).\n", c.Name, def.Title)
	if c.Next != "" {
		// rv-cli P2-3: the api's next step, with the command that checks.
		_, _ = fmt.Fprintln(e.Out, nextLine(c))
	}
	if c.MCPOff {
		_, _ = fmt.Fprintf(e.Out, "Turn on MCP in %s for tools; until then agents reach its API through the connector.\n", def.Title)
	}
	return nil
}

// nextLine is the api's next step with the CLI's command for the check.
func nextLine(c *Connector) string {
	check := "`repose connectors check " + c.Name + "`"
	if n, ok := strings.CutSuffix(c.Next, "check again."); ok {
		return n + "check again with " + check + "."
	}
	return c.Next + " Then run " + check + "."
}

// ConnectorsCheckCmd implements `repose connectors check NAME`.
func ConnectorsCheckCmd(ctx context.Context, e *Env, name string) error {
	c, err := e.Client.CheckConnector(ctx, name)
	if err != nil {
		if got, gerr := e.Client.GetConnector(ctx, name); gerr == nil && got.Next != "" {
			_, _ = fmt.Fprintln(e.ErrOut, nextLine(got))
		}
		return connectorErr(err, name)
	}
	if e.JSON {
		return writeJSONOut(e.Out, c)
	}
	_, _ = fmt.Fprintf(e.Out, "%s works.\n", c.Name)
	if c.MCPOff {
		_, _ = fmt.Fprintf(e.Out, "Turn on MCP in %s for tools.\n", c.Title)
	}
	return nil
}

// ConnectorsReplaceCmd implements `repose connectors replace NAME`.
func ConnectorsReplaceCmd(ctx context.Context, e *Env, name string, readToken func(*connectors.Definition) ([]byte, error)) error {
	c, err := e.Client.GetConnector(ctx, name)
	if err != nil {
		return connectorErr(err, name)
	}
	def := connectors.Lookup(connectors.Kind(c.Kind))
	if def == nil || !def.HasParent {
		return exitf(ExitUsage, "%s has no token to replace; fix it on its page, %s.", name, connectorPage(name))
	}
	tok, err := readToken(def)
	if err != nil {
		return err
	}
	t := strings.TrimSpace(string(tok))
	if t == "" {
		return exitf(ExitUsage, "No token given.")
	}
	if _, err := e.Client.PatchConnector(ctx, name, map[string]any{"token": t}); err != nil {
		return connectorErr(err, name)
	}
	_, _ = fmt.Fprintf(e.Out, "Replaced %s's token.\n", name)
	return nil
}

// ConnectorsDefaultCmd implements `repose connectors default NAME`.
func ConnectorsDefaultCmd(ctx context.Context, e *Env, name string) error {
	if _, err := e.Client.PatchConnector(ctx, name, map[string]any{"env_default": true}); err != nil {
		return connectorErr(err, name)
	}
	_, _ = fmt.Fprintf(e.Out, "%s sets its kind's environment variables on machines from the next push.\n", name)
	return nil
}

// ConnectorsSetOptions holds the settings changed by `repose connectors set`.
type ConnectorsSetOptions struct {
	AutoExtend *bool
	AutoRead   *bool
}

func parseOnOff(flag, val string) (bool, error) {
	switch val {
	case "on":
		return true, nil
	case "off":
		return false, nil
	default:
		return false, cobraUsageError{fmt.Errorf("%s is on or off, got %q", flag, val)}
	}
}

// ConnectorsSetCmd implements `repose connectors set NAME` (DECISIONS I-2050,
// I-2344).
func ConnectorsSetCmd(ctx context.Context, e *Env, name string, opts ConnectorsSetOptions) error {
	patch := map[string]any{}
	if opts.AutoExtend != nil {
		patch["auto_extend"] = *opts.AutoExtend
	}
	if opts.AutoRead != nil {
		patch["auto_read"] = *opts.AutoRead
	}
	c, err := e.Client.PatchConnector(ctx, name, patch)
	var apiErr *APIError
	if errors.As(err, &apiErr) && apiErr.Status == 400 {
		if strings.Contains(apiErr.Message, "auto_read") {
			return exitf(ExitGeneric, "This repose api does not support --auto-read yet.")
		}
		if strings.Contains(apiErr.Message, "auto_extend") {
			// An api from before I-2050 refuses the field it does not know.
			return exitf(ExitGeneric, "This repose api cannot extend grants without asking yet.")
		}
	}
	if err != nil {
		return connectorErr(err, name)
	}
	if e.JSON {
		return writeJSONOut(e.Out, c)
	}
	if opts.AutoExtend != nil {
		if *opts.AutoExtend {
			_, _ = fmt.Fprintf(e.Out, "An agent that asks for more time on its %s grant gets it without a question, up to 24 hours. You get a notice.\n", name)
		} else {
			_, _ = fmt.Fprintf(e.Out, "An agent that asks for more time on its %s grant waits for your answer.\n", name)
		}
	}
	if opts.AutoRead != nil {
		if *opts.AutoRead {
			_, _ = fmt.Fprintf(e.Out, "Safe read-only narrow scopes on %s are granted without asking you. Presets, edit scopes, and sensitive data reads still ask.\n", name)
		} else {
			_, _ = fmt.Fprintf(e.Out, "Read-only narrow scopes on %s wait for your answer.\n", name)
		}
	}
	return nil
}

// ConnectorsRmCmd implements `repose connectors rm NAME`.
func ConnectorsRmCmd(ctx context.Context, e *Env, name string, yes, anyway bool) error {
	if !connectors.ValidName(name) {
		if err := e.loggedIn(); err != nil {
			return err
		}
		return exitf(ExitUsage, "You have no connector named %s.", name)
	}
	if !yes {
		if !term.IsTerminal(int(os.Stdin.Fd())) {
			return exitf(ExitUsage, "Disconnecting deletes the token from repose; pass --yes to do it without a terminal.")
		}
		ok, err := askYesNo(ctx, fmt.Sprintf("Disconnect %s? Its grants end and its token is deleted from repose. [y/N] ", name), false, "disconnect")
		if err != nil {
			return err
		}
		if !ok {
			return exitf(ExitGeneric, "Kept %s.", name)
		}
	}
	if err := e.Client.DeleteConnector(ctx, name, anyway); err != nil {
		var apiErr *APIError
		if errors.As(err, &apiErr) && apiErr.Status == 503 && !anyway && !apiErr.Raw {
			return exitf(ExitGeneric, "%s Run `repose connectors rm %s --anyway` to disconnect it all the same.", strings.TrimSpace(apiErr.Message), name)
		}
		return connectorErr(err, name)
	}
	_, _ = fmt.Fprintf(e.Out, "Disconnected %s.\n", name)
	return nil
}

// ConnectorsRenameCmd implements `repose connectors rename NAME NEW`.
func ConnectorsRenameCmd(ctx context.Context, e *Env, name, to string) error {
	if !connectors.ValidName(to) {
		return exitf(ExitUsage, "NEW is 2 to 32 lower-case letters, digits and dashes, starting with a letter, got %q", to)
	}
	if connectors.Reserved(to) {
		return exitf(ExitUsage, "%s is a name repose uses; choose another.", to)
	}
	if _, err := e.Client.RenameConnector(ctx, name, to); err != nil {
		var apiErr *APIError
		if errors.As(err, &apiErr) && apiErr.Code == connectors.APIErrExists {
			return exitf(ExitGeneric, "You already have a connector named %s. Choose another name.", to)
		}
		return connectorErr(err, name)
	}
	_, _ = fmt.Fprintf(e.Out, "Renamed %s to %s.\n", name, to)
	return nil
}

// ConnectorsGrantCmd implements `repose connectors grant NAME [PROJECT]`.
func ConnectorsGrantCmd(ctx context.Context, e *Env, name, projectArg, scope, forArg string) error {
	if !connectors.ValidName(name) {
		if err := e.loggedIn(); err != nil {
			return err
		}
		return exitf(ExitUsage, "You have no connector named %s.", name)
	}
	secs := 0
	if forArg != "" {
		d, err := time.ParseDuration(forArg)
		if err != nil || d <= 0 {
			return cobraUsageError{fmt.Errorf("--for %s: a duration like 2h or 30m", forArg)}
		}
		if d > time.Duration(connectors.MaxGrantSeconds)*time.Second {
			return cobraUsageError{errors.New("--for is at most 24h")}
		}
		secs = int(d / time.Second)
	}
	if scope != "" {
		// The scopes, when the scope is not one of them (rv-cli P3).
		if c, err := e.Client.GetConnector(ctx, name); err == nil {
			if def := connectors.Lookup(connectors.Kind(c.Kind)); def != nil && !def.HasScope(scope) {
				return exitf(ExitUsage, "--scope is one of %s for %s.", strings.Join(def.ScopeNames(), ", "), name)
			}
		} else {
			return connectorErr(err, name)
		}
	}
	project, err := requireProject(ctx, e, projectArg)
	if err != nil {
		return err
	}
	gr, err := e.Client.GrantConnector(ctx, project.ID, grantInput{Connector: name, Scope: scope, DurationS: secs, Via: connectors.ViaCLI})
	if err != nil {
		return connectorErr(err, name)
	}
	if e.JSON {
		return writeJSONOut(e.Out, gr)
	}
	if gr.State == connectors.GrantPending {
		_, _ = fmt.Fprintf(e.Out, "%s will use %s (%s) until %s, once its credential is made.\n", project.Slug, name, gr.Scope, whenText(gr.ExpiresAt))
		return nil
	}
	_, _ = fmt.Fprintf(e.Out, "%s may use %s (%s) until %s.\n", project.Slug, name, gr.Scope, whenText(gr.ExpiresAt))
	return nil
}

// ConnectorsRevokeCmd implements `repose connectors revoke NAME [PROJECT]`.
// No live grant is not an error: the grant is ended either way.
func ConnectorsRevokeCmd(ctx context.Context, e *Env, name, projectArg string) error {
	project, err := requireProject(ctx, e, projectArg)
	if err != nil {
		return err
	}
	gs, err := e.Client.ProjectConnectorGrants(ctx, project.ID)
	if err != nil {
		return connectorErr(err, name)
	}
	n := 0
	for _, g := range gs {
		if g.Connector != name || g.State == "ended" {
			continue
		}
		if err := e.Client.RevokeConnectorGrant(ctx, project.ID, g.ID); err != nil {
			return connectorErr(err, name)
		}
		n++
	}
	if n == 0 {
		if _, err := e.Client.GetConnector(ctx, name); err != nil {
			return connectorErr(err, name)
		}
		_, _ = fmt.Fprintf(e.Out, "%s has no live grant of %s.\n", project.Slug, name)
		return nil
	}
	_, _ = fmt.Fprintf(e.Out, "Revoked %s's grant of %s.\n", project.Slug, name)
	return nil
}

// ConnectorsGrantsCmd implements `repose connectors grants [NAME]`.
func ConnectorsGrantsCmd(ctx context.Context, e *Env, name, projectArg string, all bool) error {
	var gs []ConnectorGrant
	var err error
	slugs := map[string]string{}
	if name != "" {
		if gs, err = e.Client.ConnectorGrants(ctx, name); err != nil {
			return connectorErr(err, name)
		}
		if ps, perr := e.Client.ListProjects(ctx); perr == nil {
			for _, p := range ps {
				slugs[p.ID] = p.Slug
			}
		}
	} else {
		project, perr := requireProject(ctx, e, projectArg)
		if perr != nil {
			return perr
		}
		if gs, err = e.Client.ProjectConnectorGrants(ctx, project.ID); err != nil {
			return connectorErr(err, "")
		}
		slugs[project.ID] = project.Slug
	}
	if !all {
		live := gs[:0]
		for _, g := range gs {
			if g.State != "ended" {
				live = append(live, g)
			}
		}
		gs = live
	}
	sort.SliceStable(gs, func(i, j int) bool {
		if (gs[i].State == "ended") != (gs[j].State == "ended") {
			return gs[i].State != "ended"
		}
		return gs[i].StartsAt.After(gs[j].StartsAt)
	})
	if e.JSON {
		return writeJSONOut(e.Out, gs)
	}
	if len(gs) == 0 {
		_, _ = fmt.Fprintln(e.Out, "No grants.")
		return nil
	}
	tw := tabwriter.NewWriter(e.Out, 0, 0, 2, ' ', 0)
	_, _ = fmt.Fprintln(tw, "CONNECTOR\tPROJECT\tSCOPE\tSTATE\tUNTIL\tBY")
	for _, g := range gs {
		project := slugs[g.ProjectID]
		if project == "" {
			project = g.ProjectID
		}
		state, until := g.State, whenText(g.ExpiresAt)
		if g.State == "ended" {
			state = "ended"
			if g.EndReason != "" {
				state += " (" + g.EndReason + ")"
			}
			if g.EndedAt != nil {
				until = whenText(*g.EndedAt)
			}
		}
		_, _ = fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\n", terminalText(g.Connector), terminalText(project), terminalText(g.Scope), state, until, g.GrantedVia)
	}
	return tw.Flush()
}
