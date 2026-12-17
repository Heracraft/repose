//go:build !desktopd

package cli

// The help topics' tables (DECISIONS I-635): `repose help environment`,
// `help exit-codes` and `help config-file` print these, and
// TestHelpTopicsMatchTheDocs fails when a row here and its row in
// apps/web/src/content/docs/cli.md differ, so the two cannot drift.
// Each cell is the docs' Markdown; the help prints it as plain text.

// topicRow is one row: the first cells (the variable, the code, the key
// and its default) and what it does.
type topicRow struct {
	keys []string
	text string
}

// envTopic is cli.md's "Environment variables" table.
var envTopic = []topicRow{
	{[]string{"`REPOSE_PROJECT`"}, "The project to act on, like `--project`."},
	{[]string{"`REPOSE_NO_FORWARD=1`"}, "Don't forward ports automatically while attached, in either direction."},
	{[]string{"`REPOSE_TIMING=1`"}, "Print how long each step of `run` and `attach` took."},
	{[]string{"`REPOSE_NO_SPINNER=1`"}, "One line per step instead of a progress line. `TERM=dumb` does the same. Questions are still asked."},
	{[]string{"`REPOSE_NO_FASTPATH=1`"}, "Check with the server before every connection instead of reusing the last one. Slower; for when a connection keeps failing."},
	{[]string{"`REPOSE_NO_BROWSER=1`"}, "Never open a browser, even with `repose login --browser` or for a link the machine opens while you're attached."},
	{[]string{"`REPOSE_NO_INPUT_PROXY=1`"}, "Don't copy dropped files or pasted images to the machine; `run` and `attach` hand the terminal straight to `ssh`. `REPOSE_INPUT_PROXY=0` is its old name."},
	{[]string{"`REPOSE_NO_CLIPBOARD_PATH=1`"}, "On macOS, leave the clipboard alone while you are attached, so `Cmd+V` with only an image on it pastes nothing; `Ctrl+V` still pastes the image. `REPOSE_CLIPBOARD_PATH=0` is its old name."},
	{[]string{"`REPOSE_API_URL`"}, "Like `--api-url`."},
	{[]string{"`REPOSE_TOKEN`"}, "An [API token](/docs/api) to use in place of your login. Commands that open SSH (`run`, `attach`, `exec`, `ssh`, `cp`) need a login and are refused with it; `repose login --status` says which token the api sees."},
	{[]string{"`REPOSE=1`"}, "Set on every repose machine, so scripts can tell where they run."},
	{[]string{"`XDG_CONFIG_HOME`"}, "If set, the CLI's files are in `$XDG_CONFIG_HOME/repose/`."},
	{[]string{"`CLAUDE_CONFIG_DIR`"}, "Where your laptop's Claude Code setup is copied from, instead of `~/.claude`."},
	{[]string{"`CODEX_HOME`"}, "Where `repose mcp forward` reads your Codex config, instead of `~/.codex`."},
	{[]string{"`VISUAL`, `EDITOR`"}, "The editor for `repose config edit`. Default `vi`."},
	{[]string{"`WAYLAND_DISPLAY`"}, "On Linux, `repose paste` reads the Wayland clipboard with `wl-paste` when this is set."},
	{[]string{"`DISPLAY`"}, "Otherwise it reads the X11 clipboard with `xclip`."},
	{[]string{"`REPOSE_EDITOR`"}, "The editor `repose code` opens: `code`, `cursor`, `zed` or `claude`, over `editor` in config.toml."},
}

// exitTopic is cli.md's "Exit codes" table.
var exitTopic = []topicRow{
	{[]string{"0"}, "Worked."},
	{[]string{"1"}, "Failed, or you answered no to a question; the message says why. A network failure, the login server's included, exits 1 too."},
	{[]string{"2"}, "Wrong usage."},
	{[]string{"3"}, "Not logged in, the login expired, or `REPOSE_TOKEN` was refused."},
	{[]string{"4"}, "No such project."},
	{[]string{"5"}, "The machine isn't running."},
	{[]string{"6"}, "The machine changed files the sync would write, in its commits or outside them, or is in the middle of a merge or rebase; the sync stopped. From a terminal it [asks which copy to keep](/docs/sync#when-the-machine-has-changes-of-its-own) first."},
	{[]string{"7"}, "A plan or account limit refused it (memory, disk, egress, the project count), or a payment problem; the message names it."},
	{[]string{"8"}, "No capacity, before or during a start. The message says which kind and what works for it: free memory, the host's disk pool, its build queue, its store, or a host being emptied. Stopping a machine frees memory, and nothing else. Choosing a plan while every seat is taken answers with your place on the [waitlist](/docs/limits#when-repose-is-full) and this code too, and so does `repose host add` when repose has no room for another host."},
	{[]string{"10"}, "A configuration change failed: a build, or an install on the machine."},
	{[]string{"130"}, "Interrupted with `Ctrl-C`, at a question too."},
}

// configTopic is cli.md's "config.toml" table.
var configTopic = []topicRow{
	{[]string{"`default_size`", "`large`"}, "Size of new projects: `tiny`, `small`, `large` or `xl`; anything else makes every command exit 2 naming the file. `default_class` is its old name and still works; `default_size` wins when a file has both."},
	{[]string{"`default_agent`", "`claude`"}, "Agent for new projects: `claude`, `opencode`, `codex`, `gemini`, `agy` or `pi`."},
	{[]string{"`editor`", "none"}, "What `repose code` opens: `code`, `cursor`, `zed` or `claude`. `--editor` and `REPOSE_EDITOR` win over it."},
	{[]string{"`default_multiplexer`", "none"}, "`tmux` or `herdr` for new projects. Without it, a project you create from a herdr pane gets herdr and any other gets tmux. Any other value stops every command with an error naming the key."},
	{[]string{"`remote_control`", "`false`"}, "Offer the machine's Claude Code to the Claude app, so you can read and drive its agents from your phone. See [Drive it from the Claude app](/docs/agents#drive-it-from-the-claude-app)."},
	{[]string{"`sync.exclude`", "none"}, "More gitignore-style patterns the sync leaves out."},
	{[]string{"`logins.skip`", "none"}, "Logins `repose run` leaves on your laptop: `gh`, `codex`, `opencode`, `env`, `mcp`. `repose secrets choose` sets it."},
	{[]string{"`mcp.forward`", "none"}, "MCP servers [`repose mcp forward`](#repose-mcp-forward-name) runs whenever you're attached to any project, until the last attach to that project ends."},
	{[]string{"`forward.reverse`", "none"}, "Ports of your laptop that the machine's `localhost` reaches while you're attached: `5037` for the same port on both sides, `\"15432:5432\"` to listen on another one, at most 16, 1024 and above, not 9222, 9229, 2375 or 2376. Everything on the machine, agents included, reaches a lent port as a program on your laptop would: see [Your laptop's ports on the machine](/docs/machine#your-laptops-ports-on-the-machine)."},
	{[]string{"`projects`", "none"}, "Per-project tables. `[projects.NAME.logins]` with `skip` replaces `logins.skip` for that project; `skip = []` copies everything for it. `[projects.NAME.mcp]` with `forward` adds servers for that project, and `[projects.NAME.forward]` with `reverse` adds ports. `[projects.NAME]` with `remote_control` replaces `remote_control` for that project."},
	{[]string{"`api_url`", "hosted"}, "See [Other servers](#other-servers)."},
	{[]string{"`logto_issuer`", "hosted"}, "The login server. See [Other servers](#other-servers)."},
	{[]string{"`logto_client_id`", "hosted"}, "The CLI's application id there. See [Other servers](#other-servers)."},
}
