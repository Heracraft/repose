# agy's first-run screens

Antigravity CLI 1.5.20 shows these in a fresh home before its prompt,
in this order, captured from its tmux pane (`tmux capture-pane -p`) on
the dev box, 2026-11-30 (DECISIONS I-1762):

- `colour-scheme.txt`: "Choose your color scheme:"
- `consent.txt`: "Terms of Service & Data Use", with the data-use
  agreement pre-ticked; Enter toggles it.
- `folder-trust.txt`: "Do you trust the contents of this project?";
  `agentwindow.AgyTrustScript` pre-trusts the checkout, so a window repose
  opens there skips it.

The first two stay: they ask for the user's own agreement, which repose
does not give for them. A typed say into a window at either would answer
it, so say's dialog guard should refuse on them (ai-say, ENG-232).
The path in `folder-trust.txt` is rewritten to /home/dev/todo-app.
