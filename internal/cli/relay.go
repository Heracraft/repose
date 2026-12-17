//go:build !desktopd

package cli

import (
	"context"
	"errors"
	"fmt"
	"net/url"

	"github.com/spf13/cobra"
)

// The agent relay's machine switch (DECISIONS I-1786): whether the agents
// on a machine may message each other with the repose-agents tools, and
// how many messages they sent in the last 24 hours.

// RelayState is GET and PUT /projects/:id/relay.
type RelayState struct {
	On          bool `json:"on"`
	Messages24h int  `json:"messages_24h"`
}

// GetRelay reads a project's relay switch and count.
func (c *Client) GetRelay(ctx context.Context, id string) (*RelayState, error) {
	var out RelayState
	if err := c.get(ctx, "/projects/"+url.PathEscape(id)+"/relay", &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// SetRelay turns a project's relay on or off.
func (c *Client) SetRelay(ctx context.Context, id string, on bool) (*RelayState, error) {
	var out RelayState
	if err := c.put(ctx, "/projects/"+url.PathEscape(id)+"/relay", map[string]any{"on": on}, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func newRelayCmd(env func() (*Env, error), g *globalFlags) *cobra.Command {
	var showJSON bool
	root := &cobra.Command{
		Use:   "relay [PROJECT]",
		Short: "Show or switch whether a machine's agents can message each other",
		Long: "Show whether the agents on a machine can message each other with the\n" +
			"repose-agents tools, and how many messages they sent in the last 24 hours.",
		Example:           "  repose relay\n  repose relay off todo-app",
		Args:              projectArgs,
		ValidArgsFunction: completeProject(env),
		RunE: func(cmd *cobra.Command, args []string) error {
			g.json = showJSON
			project, err := projectFrom(args, g)
			if err != nil {
				return err
			}
			e, err := env()
			if err != nil {
				return err
			}
			return RelayCmd(cmd.Context(), e, project, nil)
		},
	}
	root.Flags().BoolVar(&showJSON, "json", false, "print the switch and the count as JSON")
	for _, on := range []bool{true, false} {
		word := map[bool]string{true: "on", false: "off"}[on]
		root.AddCommand(&cobra.Command{
			Use:               word + " [PROJECT]",
			Short:             "Turn the agent relay " + word,
			Args:              projectArgs,
			ValidArgsFunction: completeProject(env),
			RunE: func(cmd *cobra.Command, args []string) error {
				project, err := projectFrom(args, g)
				if err != nil {
					return err
				}
				e, err := env()
				if err != nil {
					return err
				}
				return RelayCmd(cmd.Context(), e, project, &on)
			},
		})
	}
	return root
}

// RelayCmd shows the switch, or sets it when set is not nil.
func RelayCmd(ctx context.Context, e *Env, projectArg string, set *bool) error {
	project, err := requireProject(ctx, e, projectArg)
	if err != nil {
		return err
	}
	var st *RelayState
	if set == nil {
		st, err = e.Client.GetRelay(ctx, project.ID)
	} else {
		st, err = e.Client.SetRelay(ctx, project.ID, *set)
	}
	if err != nil {
		var apiErr *APIError
		if errors.As(err, &apiErr) && apiErr.Status == 404 && apiErr.Code == "not_found" {
			return exitf(ExitGeneric, "This server does not have the agent relay's switch yet.")
		}
		return err
	}
	if set == nil && e.JSON {
		return writeJSONOut(e.Out, st)
	}
	if set != nil {
		_, _ = fmt.Fprintf(e.Out, "Turned the agent relay %s for %s.\n", onOff(st.On), project.Slug)
		return nil
	}
	noun := "messages"
	if st.Messages24h == 1 {
		noun = "message"
	}
	_, _ = fmt.Fprintf(e.Out, "%s: %d %s between agents in the last 24 hours\n", onOff(st.On), st.Messages24h, noun)
	return nil
}
