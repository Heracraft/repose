//go:build !desktopd

package cli

import "github.com/spf13/cobra"

func newCodeCmd(env func() (*Env, error), g *globalFlags) *cobra.Command {
	var editor string
	cmd := &cobra.Command{
		Use:   "code [PROJECT[:CHECKOUT]]",
		Short: "Open the checkout in VS Code, Cursor, Zed or Claude Desktop over SSH",
		Long: "Open the project's checkout in VS Code, Cursor, Zed or Claude Desktop on this\n" +
			"laptop, over SSH to PROJECT.repose. A stopped machine starts first.",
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
			return CodeCmd(cmd.Context(), e, project, editor)
		},
	}
	cmd.Flags().StringVar(&editor, "editor", "", "code, cursor, zed or claude (default: $REPOSE_EDITOR, editor in config.toml, else the first one installed of code, cursor and zed)")
	_ = cmd.RegisterFlagCompletionFunc("editor", cobra.FixedCompletions(editorNames(), cobra.ShellCompDirectiveNoFileComp))
	return cmd
}
