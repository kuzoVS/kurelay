#!/bin/sh
set -eu

if [ "$(id -u)" -ne 0 ]; then
  echo "Run as root: sudo ./uninstall.sh" >&2
  exit 1
fi

if command -v kuzrelay >/dev/null 2>&1; then
  if kuzrelay list 2>/dev/null | awk 'NR > 1 {found=1} END {exit !found}'; then
    echo "Configured exit relays still exist; remove them first." >&2
    exit 1
  fi
  if kuzrelay entry-list 2>/dev/null | awk 'NR > 1 {found=1} END {exit !found}'; then
    echo "Configured entry relays still exist; remove them first." >&2
    exit 1
  fi
  if kuzrelay balance-list 2>/dev/null | awk 'NR > 1 {found=1} END {exit !found}'; then
    echo "Configured balancers still exist; remove them first." >&2
    exit 1
  fi
fi

systemctl disable --now kuzrelay-api.service 2>/dev/null || true
systemctl disable --now kuzrelay-update.timer kuzrelay-remnawave-sync.timer 2>/dev/null || true
rm -f \
  /etc/systemd/system/kuzrelay-api.service \
  /etc/systemd/system/kuzrelay-update.service \
  /etc/systemd/system/kuzrelay-update.timer \
  /etc/systemd/system/kuzrelay-remnawave-sync.service \
  /etc/systemd/system/kuzrelay-remnawave-sync.timer \
  /usr/local/bin/kuzrelay
systemctl daemon-reload
echo "Program removed. FRP binaries and /etc/kuzrelay were preserved."
