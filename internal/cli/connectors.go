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
	Kind   string            `json:"kind"`
	Name   string            `json:"name"`
	Inputs map[string]string `json:"inputs"`
	Token  string            `json:"token,omitempty"`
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

func (c *Client) DeleteConnector(ctx context.Context, name string) error {
	return c.delete(ctx, "/me/connectors/"+url.PathEscape(name), nil)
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

func newConnectorsCmd(env func() (*Env, error), g *globalFlags) *cobra.Command {
	root := &cobra.Command{
		Use:   "connectors",
		Short: "Connect providers for your agents to use",
		Long: "A connector is one provider account (Coolify, Grafana, AWS) connected once\n" +
			"for your whole account. Every agent on a project's machine sees it as an MCP\n" +
			"server; a call works while the machine has a grant, which an agent asks for\n" +
			"with repose-ask --grant, or you give with repose connectors grant. The\n" +
			"machine never holds the connector's own token. Alone, list them.",
		Example: "  repose connectors add coolify --url https://coolify.example.com\n" +
			"  repose connectors grant coolify --for 2h\n" +
			"  repose connectors grants",
		SuggestFor: []string{"connector", "integrations", "integration"},
	}

	list := &cobra.Command{
		Use: "list", Aliases: []string{"ls"},
		Short: "List your connectors",
		Long:  "List your connectors with their kind, status and live grants.",
		Args:  noArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			e, err := env()
			if err != nil {
				return err
			}
			return ConnectorsListCmd(cmd.Context(), e)
		},
	}
	list.Flags().BoolVar(&g.json, "json", false, "print every field of every connector as JSON")

	var addURL string
	var addInputs []string
	add := &cobra.Command{
		Use:   "add KIND [NAME]",
		Short: "Connect a provider",
		Long: "Connect a provider of KIND as NAME, the kind unless given. KIND is one of\n" +
			"  " + strings.Join(kindNames(), ", ") + "\n" +
			"GitHub connects from the dashboard. A kind with a token asks for it, or\n" +
			"reads it from a pipe; it is never an argument. --url is the provider's\n" +
			"address; --input sets any other value the kind takes, such as an AWS role ARN.",
		Example: "  repose connectors add coolify --url https://coolify.example.com\n" +
			"  op read op://ops/grafana/token | repose connectors add grafana \\\n" +
			"      --url https://grafana.example.com \\\n" +
			"      --input viewer_service_account_id=2 --input editor_service_account_id=3\n" +
			"  repose connectors add aws \\\n" +
			"      --input viewer_role_arn=arn:aws:iam::123456789012:role/repose-viewer",
		Args: argsN(1, 2, "KIND and an optional NAME"),
		RunE: func(cmd *cobra.Command, args []string) error {
			name := ""
			if len(args) == 2 {
				name = args[1]
			}
			e, err := env()
			if err != nil {
				return err
			}
			return ConnectorsAddCmd(cmd.Context(), e, args[0], name, addURL, addInputs, readConnectorToken(e))
		},
	}
	add.Flags().StringVar(&addURL, "url", "", "the provider's address (`URL`), https")
	add.Flags().StringArrayVar(&addInputs, "input", nil, "another value the kind takes (`KEY=VALUE`, repeatable)")
	add.Flags().BoolVar(&g.json, "json", false, "print the connector as JSON")

	var rmYes bool
	rm := &cobra.Command{
		Use: "rm NAME", Aliases: []string{"remove"}, SuggestFor: []string{"delete", "disconnect"},
		Short: "Disconnect a connector",
		Long:  "Disconnect NAME: every grant of it ends, and its token is deleted from repose.",
		Args:  argsN(1, 1, "one NAME"),
		RunE: func(cmd *cobra.Command, args []string) error {
			e, err := env()
			if err != nil {
				return err
			}
			return ConnectorsRmCmd(cmd.Context(), e, args[0], rmYes)
		},
	}
	rm.Flags().BoolVarP(&rmYes, "yes", "y", false, "disconnect without asking")

	rename := &cobra.Command{
		Use:   "rename NAME NEW",
		Short: "Rename a connector",
		Long:  "Rename NAME to NEW, which is also its MCP server's name on every machine\nfrom the next push.",
		Args:  argsN(2, 2, "NAME and NEW"),
		RunE: func(cmd *cobra.Command, args []string) error {
			e, err := env()
			if err != nil {
				return err
			}
			return ConnectorsRenameCmd(cmd.Context(), e, args[0], args[1])
		},
	}

	var grantScope, grantFor string
	grant := &cobra.Command{
		Use:   "grant NAME [PROJECT]",
		Short: "Let a project's machine use a connector",
		Long: "Grant the project's machine the connector NAME, unasked. --scope picks one of\n" +
			"its scopes (the first unless given); --for is how long, 4h unless given, 24h at\n" +
			"most. A grant ends at repose stop.",
		Example: "  repose connectors grant grafana --scope viewer --for 8h",
		Args:    argsN(1, 2, "NAME and an optional PROJECT"),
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
		Args:  argsN(1, 2, "NAME and an optional PROJECT"),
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
		Args: argsN(0, 1, "an optional NAME"),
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

	root.AddCommand(list, add, rm, rename, grant, revoke, grants)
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

// connectorErr turns the api's answers on the connector routes into the
// line the user reads.
func connectorErr(err error, name string) error {
	var apiErr *APIError
	if !errors.As(err, &apiErr) {
		return err
	}
	switch {
	case apiErr.Status == 404 && (strings.Contains(apiErr.Message, "route not found") || apiErr.Code != "not_found" && apiErr.Code != connectors.APIErrNotAllowed):
		return exitf(ExitGeneric, "This repose api does not have connectors yet.")
	case apiErr.Code == connectors.APIErrNotEnabled:
		return exitf(ExitGeneric, "Connectors are not on for your account yet.")
	case apiErr.Code == "not_found" && name != "":
		return exitf(ExitGeneric, "You have no connector named %s.", name)
	case apiErr.Message != "":
		// The api's own refusals are written for the user
		// (connector_exists, connector_name_reserved, connector_check_failed).
		return exitf(ExitGeneric, "%s", strings.TrimSpace(apiErr.Message))
	}
	return err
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
	if len(list) == 0 {
		_, _ = fmt.Fprintln(e.Out, "No connectors.")
		return nil
	}
	tw := tabwriter.NewWriter(e.Out, 0, 0, 2, ' ', 0)
	_, _ = fmt.Fprintln(tw, "NAME\tKIND\tSTATUS\tGRANTS")
	for _, c := range list {
		status := c.Status
		if c.Status == connectors.StatusBroken && c.StatusReason != "" {
			status += ": " + terminalText(c.StatusReason)
		}
		_, _ = fmt.Fprintf(tw, "%s\t%s\t%s\t%d\n", terminalText(c.Name), terminalText(c.Kind), status, c.LiveGrants)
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

// ConnectorsAddCmd implements `repose connectors add KIND [NAME]`.
func ConnectorsAddCmd(ctx context.Context, e *Env, kind, name, rawURL string, inputFlags []string, readToken func(*connectors.Definition) ([]byte, error)) error {
	def := connectors.Lookup(connectors.Kind(kind))
	if def == nil {
		return cobraUsageError{fmt.Errorf("KIND is one of %s, got %q", strings.Join(kindNames(), ", "), kind)}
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
	inputs := map[string]string{}
	for _, f := range inputFlags {
		k, v, ok := strings.Cut(f, "=")
		if !ok || k == "" {
			return cobraUsageError{fmt.Errorf("--input %s: give KEY=VALUE", f)}
		}
		inputs[k] = v
	}
	if rawURL != "" {
		inputs["url"] = rawURL
	}
	norm, err := def.Normalize(inputs)
	if err != nil {
		return exitf(ExitUsage, "%s", err.Error())
	}
	in := connectInput{Kind: kind, Name: name, Inputs: norm}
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
		return connectorErr(err, "")
	}
	if e.JSON {
		return writeJSONOut(e.Out, c)
	}
	_, _ = fmt.Fprintf(e.Out, "Connected %s (%s).\n", c.Name, def.Title)
	return nil
}

// ConnectorsRmCmd implements `repose connectors rm NAME`.
func ConnectorsRmCmd(ctx context.Context, e *Env, name string, yes bool) error {
	if !connectors.ValidName(name) {
		return exitf(ExitUsage, "You have no connector named %s.", name)
	}
	if !yes {
		if !term.IsTerminal(int(os.Stdin.Fd())) {
			return exitf(ExitUsage, "Disconnecting deletes the token from repose; pass --yes to do it without a terminal.")
		}
		ok, err := askYesNo(ctx, fmt.Sprintf("Disconnect %s? Its grants end and its token is deleted from repose.", name), false, "disconnect")
		if err != nil {
			return err
		}
		if !ok {
			return exitf(ExitGeneric, "Kept %s.", name)
		}
	}
	if err := e.Client.DeleteConnector(ctx, name); err != nil {
		return connectorErr(err, name)
	}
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
		return connectorErr(err, name)
	}
	return nil
}

// ConnectorsGrantCmd implements `repose connectors grant NAME [PROJECT]`.
func ConnectorsGrantCmd(ctx context.Context, e *Env, name, projectArg, scope, forArg string) error {
	if !connectors.ValidName(name) {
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
	_, _ = fmt.Fprintf(e.Out, "%s may use %s (%s) until %s.\n", project.Slug, name, gr.Scope, gr.ExpiresAt.Local().Format("15:04"))
	return nil
}

// ConnectorsRevokeCmd implements `repose connectors revoke NAME [PROJECT]`.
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
		return exitf(ExitGeneric, "%s has no live grant of %s.", project.Slug, name)
	}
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
		state, until := g.State, g.ExpiresAt.Local().Format("Jan 2 15:04")
		if g.State == "ended" {
			state = "ended"
			if g.EndReason != "" {
				state += " (" + g.EndReason + ")"
			}
			if g.EndedAt != nil {
				until = g.EndedAt.Local().Format("Jan 2 15:04")
			}
		}
		_, _ = fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\n", terminalText(g.Connector), terminalText(project), terminalText(g.Scope), state, until, g.GrantedVia)
	}
	return tw.Flush()
}
