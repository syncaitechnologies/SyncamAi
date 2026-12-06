#!/usr/bin/env bash
# Removes SyncCam Box: sudo /opt/syncam-box/current/uninstall.sh
#
# The box folder /var/lib/syncam (pairing, recorder passwords, models) is kept
# so a reinstall continues where it left off. Delete it to remove everything:
#   sudo rm -rf /var/lib/syncam
set -euo pipefail

[ "$(id -u)" -eq 0 ] || { echo "SyncCam Box: run this with sudo" >&2; exit 1; }
systemctl disable --now syncam-box.service 2>/dev/null || true
systemctl stop syncam-box-update.service 2>/dev/null || true
rm -f /etc/systemd/system/syncam-box.service
systemctl daemon-reload
rm -rf /opt/syncam-box
echo "SyncCam Box is removed. Its settings are kept in /var/lib/syncam."
