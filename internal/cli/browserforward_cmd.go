//go:build !desktopd

package cli

import "github.com/spf13/cobra"

func newBrowserForwardHelperCmd() *cobra.Command {
	return &cobra.Command{
		Use:    browserForwardHelperCmd,
		Hidden: true,
		Args:   cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := runBrowserForwardFromEnv(cmd.Context()); err != nil {
				return &exitError{code: ExitGeneric, msg: err.Error(), cause: err}
			}
			return nil
		},
	}
}
