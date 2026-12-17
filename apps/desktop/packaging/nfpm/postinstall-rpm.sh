#!/bin/sh
set -eu

if [ -f /opt/repose-desktop/chrome-sandbox ]; then
  chown root:root /opt/repose-desktop/chrome-sandbox
  chmod 4755 /opt/repose-desktop/chrome-sandbox
fi

if command -v update-desktop-database >/dev/null 2>&1; then
  update-desktop-database /usr/share/applications >/dev/null 2>&1 || true
fi
if command -v gtk-update-icon-cache >/dev/null 2>&1; then
  gtk-update-icon-cache -f -t /usr/share/icons/hicolor >/dev/null 2>&1 || true
fi
