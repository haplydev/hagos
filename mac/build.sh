#!/bin/sh
# Builds Hagos.app, the menu bar app, and puts it in ~/Applications.
#   mac/build.sh [version]     (make mac does this)
# It needs Swift with a macOS 26 SDK or newer: Xcode, or the Command Line
# Tools (sdk.sh picks an SDK they can build with). The app is signed ad hoc:
# it runs on this Mac, and macOS asks for the microphone the first time
# you dictate.
set -eu
cd "$(dirname "$0")"
version=${1:-dev}
dest=${HAGOS_APP_DIR:-$HOME/Applications}

SDKROOT=$(./sdk.sh)
export SDKROOT
swift build -c release --product Hagos
bin=$(swift build -c release --product Hagos --show-bin-path)/Hagos

# Made next to the target (same volume) and moved into place, so a running
# app is never half replaced.
mkdir -p "$dest"
tmp=$(mktemp -d "$dest/.Hagos.XXXXXX")
trap 'rm -rf "$tmp"' EXIT
app="$tmp/Hagos.app"
mkdir -p "$app/Contents/MacOS" "$app/Contents/Resources"
cp "$bin" "$app/Contents/MacOS/Hagos"
cp Resources/AppIcon.icns "$app/Contents/Resources/AppIcon.icns"
# The plist's version is the commit's, like hagos --version, as numbers
# only (20261211.0723 or 1.2.3): macOS wants that. dev builds are 0.
short=$(printf '%s' "$version" | sed -e 's/^v//' -e 's/-.*//')
case "$short" in *[!0-9.]* | "") short=0 ;; esac
sed -e "s|<string>VERSION</string>|<string>$short</string>|" Resources/Info.plist > "$app/Contents/Info.plist"
codesign --force --sign - --identifier dev.hagos.mac "$app" >/dev/null

running=false
if pgrep -xq Hagos; then running=true; pkill -x Hagos || true; fi
# The old app goes aside first and comes back if the new one cannot go
# in, so you are not left without one.
if [ -e "$dest/Hagos.app" ]; then mv "$dest/Hagos.app" "$tmp/old.app"; fi
if ! mv "$app" "$dest/Hagos.app"; then
	if [ -e "$tmp/old.app" ]; then mv "$tmp/old.app" "$dest/Hagos.app"; fi
	if $running; then open "$dest/Hagos.app"; fi
	exit 1
fi
echo "Hagos.app is in $dest"
if $running; then open "$dest/Hagos.app"; fi
