#!/usr/bin/env bash
# Installs or updates SyncCam Box on a Linux computer (Intel/AMD 64-bit, systemd).
#
#   sudo ./syncam-box/install.sh --code K7Q4XM92   first install: pair with a dashboard code
#   sudo ./syncam-box/install.sh                    reinstall or update: keeps the pairing
#
# The program goes to /opt/syncam-box/<version>, with /opt/syncam-box/current
# pointing at the running version, so an update switches in one step and the
# previous version stays for a manual rollback. Pairing, recorder passwords
# and models stay in /var/lib/syncam (root only). The box runs as the
# syncam-box systemd service, starts with the computer and restarts a minute
# after it stops. Installed boxes start this script themselves to update.
set -euo pipefail

PREFIX=/opt/syncam-box
BOX_HOME=/var/lib/syncam
UNIT=/etc/systemd/system/syncam-box.service

fail() { echo "SyncCam Box: $*" >&2; exit 1; }

code=""
while [ $# -gt 0 ]; do
  case "$1" in
    --code) [ $# -ge 2 ] || fail "--code needs the 8-character code from the dashboard"; code="$2"; shift 2 ;;
    --code=*) code="${1#--code=}"; shift ;;
    -h|--help) sed -n '2,13p' "$0"; exit 0 ;;
    *) fail "unknown option $1 (use --code <code>)" ;;
  esac
done
code="$(printf '%s' "$code" | tr -d ' -' | tr '[:lower:]' '[:upper:]')"
if [ -n "$code" ] && ! printf '%s' "$code" | grep -Eq '^[A-Z0-9]{8}$'; then
  fail "the pairing code has 8 letters and digits, for example K7Q4-XM92"
fi

[ "$(id -u)" -eq 0 ] || fail "run this with sudo"
[ "$(uname -m)" = "x86_64" ] || fail "this build is for Intel/AMD 64-bit computers; this one is $(uname -m)"
[ -d /run/systemd/system ] || fail "this computer does not run systemd, which SyncCam Box needs to start with the computer"

source_dir="$(cd "$(dirname "$0")" && pwd)"
[ -x "$source_dir/syncam-box" ] || fail "syncam-box was not found next to this script"
version="$("$source_dir/syncam-box" --version | awk '{print $NF}')"
printf '%s' "$version" | grep -Eq '^[0-9]+\.[0-9]+\.[0-9]+$' || fail "could not read the version of $source_dir/syncam-box"
target="$PREFIX/$version"

echo "Installing SyncCam Box $version..."
install -d -m 755 "$PREFIX"
if [ "$source_dir" != "$target" ]; then
  rm -rf "$target.new"
  cp -a "$source_dir" "$target.new"
  chown -R root:root "$target.new"
  chmod -R go-w "$target.new"
  rm -rf "$target"
  mv "$target.new" "$target"
fi
previous="$(readlink "$PREFIX/current" 2>/dev/null || true)"
ln -sfn "$target" "$PREFIX/current.new"
mv -T "$PREFIX/current.new" "$PREFIX/current"

# Only root may read the box folder: the vault key sits next to the vault.
install -d -m 700 -o root -g root "$BOX_HOME" "$BOX_HOME/logs"
chmod 700 "$BOX_HOME"

setup=("$PREFIX/current/syncam-box" setup --name "$(hostname)" --log-file "$BOX_HOME/logs/setup.log")
code_file=""
if [ -n "$code" ]; then
  # The code goes through a root-only file, not the command line other users can see.
  code_file="$(mktemp)"
  trap 'rm -f "$code_file"' EXIT
  chmod 600 "$code_file"
  printf '%s' "$code" > "$code_file"
  setup+=(--code-file "$code_file")
fi
echo "Downloading the detection model and pairing this computer..."
if ! "${setup[@]}"; then
  echo "SyncCam Box is installed, but setup did not finish (pairing or model download)." >&2
  echo "Details: $BOX_HOME/logs/setup.log. If pairing failed, create a new code in the dashboard and run:" >&2
  echo "  sudo $PREFIX/current/syncam-box pair --code <code>" >&2
fi
[ -z "$code_file" ] || rm -f "$code_file"

install -m 644 "$target/syncam-box.service" "$UNIT"
systemctl daemon-reload
systemctl enable --quiet syncam-box.service
systemctl restart syncam-box.service

# Keep the running version and the one before it; remove older ones.
for folder in "$PREFIX"/*/; do
  folder="${folder%/}"
  case "$folder" in "$target"|"$previous"|"$PREFIX/current") continue ;; esac
  rm -rf "$folder"
done

echo "SyncCam Box $version is running and starts with the computer."
echo "Status page on this computer: http://127.0.0.1:8790/  Logs: journalctl -u syncam-box"
