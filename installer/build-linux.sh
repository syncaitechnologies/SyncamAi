#!/usr/bin/env bash
# Builds the Linux site box: a PyInstaller bundle of the box plus its install
# scripts, as a .tar.gz. Used by .github/workflows/site-box-installer.yml (in a
# Debian 11 container, so it runs on Ubuntu 20.04+ and Debian 11+); also runs
# on any x86_64 Linux with Python 3.12.
#
#   installer/build-linux.sh [version]        PYTHON=python3.12 to choose Python
#
# Output: dist/SyncCamBox-linux-x86_64-<version>.tar.gz and
# dist/SyncCamBox-linux-x86_64.tar.gz (same file, stable name for the
# dashboard's download link). No model files are bundled.
set -euo pipefail

here="$(cd "$(dirname "$0")" && pwd)"
repo="$(dirname "$here")"
python="${PYTHON:-python3}"
source_version="$(sed -n 's/^VERSION = "\([0-9.]*\)"$/\1/p' "$repo/ai-services/src/syncam_ai/site_worker/version.py")"
version="${1:-$source_version}"
[ -n "$source_version" ] || { echo "could not read VERSION from version.py" >&2; exit 1; }
[ "$version" = "$source_version" ] || { echo "version $version does not match version.py ($source_version)" >&2; exit 1; }
[ "$(uname -m)" = "x86_64" ] || { echo "build on x86_64 Linux" >&2; exit 1; }

for script in "$here"/linux/install.sh "$here"/linux/uninstall.sh "$here"/linux/syncam-box-service; do
  bash -n "$script"
done

build="$repo/build/linux"
dist="$repo/dist"
venv="$build/venv"
[ -x "$venv/bin/python" ] || "$python" -m venv "$venv"
py="$venv/bin/python"
"$py" -m pip install --quiet --upgrade pip
"$py" -m pip install --quiet -r "$here/requirements-build.txt" "$repo/ai-services[site-worker]"

(cd "$here" && "$py" -m PyInstaller --noconfirm --clean --log-level WARN \
  --distpath "$build/pyinstaller/dist" --workpath "$build/pyinstaller/work" syncam-box.spec)
bundle="$build/pyinstaller/dist/syncam-box"
"$bundle/syncam-box" --version
"$bundle/syncam-box" selftest

install -m 755 "$here/linux/install.sh" "$here/linux/uninstall.sh" "$here/linux/syncam-box-service" "$bundle/"
install -m 644 "$here/linux/syncam-box.service" "$bundle/"

mkdir -p "$dist"
archive="$dist/SyncCamBox-linux-x86_64-$version.tar.gz"
tar -C "$(dirname "$bundle")" --owner=0 --group=0 --numeric-owner -czf "$archive" syncam-box
cp "$archive" "$dist/SyncCamBox-linux-x86_64.tar.gz"
echo "Built $archive ($(du -m "$archive" | cut -f1) MB, SHA-256 $(sha256sum "$archive" | cut -d' ' -f1))"
