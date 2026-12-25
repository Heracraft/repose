#!/bin/bash
# Runs once inside a machine that images/guest/hot started, as root, after the
# boot: what a person's first minutes read. Each "HOT name" on the console ends
# a part; the host notes which blocks were read until then.
say() { sync; sleep 2; echo "HOT $1" >/dev/console; }
dev() { timeout "${T:-120}" runuser -l dev -c "$1" </dev/null >/dev/null 2>&1; }

# What hostd and guestd do to every new machine, and the first connection.
ssh-keygen -A >/dev/null 2>&1
systemctl start ssh >/dev/null 2>&1
dev 'mkdir -p -m 700 ~/.ssh; ssh-keygen -q -t ed25519 -N "" -f ~/.ssh/hot; ssh -o BatchMode=yes -o StrictHostKeyChecking=no localhost true; sudo -n true; python3 --version; node --version; rsync --version; curl --version; repose-hook --help; command -v repose-workspace'
dev 'cd /tmp && git init -q hot && cd hot && echo a >a && git add . && git -c user.name=a -c user.email=a@b commit -qm a && git status && git log -1 && ls -la && rg a; tmux new-session -d -s hot "bash -l"; sleep 3; tmux capture-pane -p -t hot; tmux kill-session -t hot'
# The shell a person gets, with its prompt and a word it does not know, and
# what guestd runs of its own. As a service the Workspace looks at every agent,
# which is for later.
dev 'tmux new-session -d -s sh "bash -l"; sleep 2; for c in "cd /tmp/hot" "nosuchcommand" "git status" "python3 -c 1"; do tmux send-keys -t sh "$c" Enter; sleep 1; done; tmux capture-pane -p -t sh >/tmp/sh.txt; tmux kill-session -t sh'
grep '[^ ]' /tmp/sh.txt | head -6 | sed 's/^/shell| /' >/dev/console
dev 'eval "$(mise activate bash 2>/dev/null)"; mise hook-env; starship prompt; direnv export bash; repose-hook --help; md5sum /usr/local/bin/repose-workspace'
rm -rf /tmp/hot
say boot

# Nothing answers here. An agent told so at once shows its screen at once.
printf '0.0.0.0 %s\n' api.anthropic.com statsig.anthropic.com api.openai.com chatgpt.com auth.openai.com generativelanguage.googleapis.com \
  oauth2.googleapis.com models.dev opencode.ai registry.npmjs.org github.com api.github.com >>/etc/hosts

agent() {
  dev "command -v $1" || return
  dev "cd && tmux new-session -d -s $1 -x 120 -y 40 $1"
  # Its first screen, or a minute and a half: under emulation a start is slow.
  local end=$((SECONDS + 90))
  while [ $SECONDS -lt $end ]; do
    [ "$(runuser -l dev -c "tmux capture-pane -p -t $1 2>/dev/null | grep -c '[^ ]'")" -ge 5 ] && break
    sleep 1
  done
  sleep 5
  runuser -l dev -c "tmux capture-pane -p -t $1" 2>/dev/null | grep '[^ ]' | head -4 | sed "s/^/$1| /" >/dev/console
  dev "tmux kill-session -t $1"
}

# As a new user sees it, and as one whose login the machine shares.
agent claude
dev 'f=~/.claude.json; [ -s $f ] || echo "{}" >$f; jq ".hasCompletedOnboarding = true" $f >$f.new && mv $f.new $f'
agent claude
say claude

# What starts behind the person's back in the first minutes, and the tools an
# agent reaches for. guestd itself has nobody to talk to here.
loginctl enable-linger dev
systemctl start user@1000 repose-workspace.service docker.service >/dev/null 2>&1
dev 'repose-agent-setup; gh --version; mise --version; node -e 0; npm --version; docker ps; apt list --installed'
sleep 10
say tools

for a in codex opencode gemini agy pi; do
  agent "$a"
  say "$a"
done

c=$(ls -d /opt/ms-playwright/chromium-*/chrome-linux*/chrome 2>/dev/null | tail -1)
if [ -n "$c" ]; then
  dev "$c --headless=new --no-sandbox --disable-gpu --screenshot=/tmp/hot.png 'data:text/html,<h1>a</h1>'"
  say browser
fi
say end
systemctl poweroff
