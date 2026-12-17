//go:build !desktopd

package cli

import "github.com/spf13/cobra"

func newSSHPrepareCmd(env func() (*Env, error)) *cobra.Command {
	return &cobra.Command{
		Use:    "ssh-prepare HOST",
		Short:  "Renew the SSH certificate and write the Host block for HOST (run by ssh)",
		Hidden: true,
		Args:   cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return sshPrepare(cmd.Context(), args[0], env)
		},
	}
}
