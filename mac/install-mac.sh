#!/bin/sh
# Installs Beam on a Mac from the latest GitHub release:
#   curl -fsSL https://github.com/zainulabedeen123/beam/releases/latest/download/install-mac.sh | sh
set -e
URL="https://github.com/zainulabedeen123/beam/releases/latest/download/Beam-mac.zip"
D="$(mktemp -d)"
trap 'rm -rf "$D"' EXIT
echo "Downloading Beam..."
curl -fL --progress-bar "$URL" -o "$D/Beam-mac.zip"
ditto -x -k "$D/Beam-mac.zip" "$D"
xattr -dr com.apple.quarantine "$D/Beam.app" 2>/dev/null || true
"$D/Beam.app/Contents/MacOS/beam" install
echo "Done. Beam is in your menu bar (the lightning bolt) and starts automatically at login."
