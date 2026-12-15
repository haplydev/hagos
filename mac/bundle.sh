#!/bin/sh
# Builds Hagos.app at <path>, signed ad hoc. build.sh and release.sh use it.
#   mac/bundle.sh <version> <path> [swift build flags]
# The flags go to swift build: release.sh gives --arch arm64 --arch x86_64.
set -eu
cd "$(dirname "$0")"
version=${1:-dev}
app=$2
shift 2

SDKROOT=$(./sdk.sh)
export SDKROOT
swift build -c release --product Hagos "$@"
bin=$(swift build -c release --product Hagos --show-bin-path "$@")/Hagos

mkdir -p "$app/Contents/MacOS" "$app/Contents/Resources"
cp "$bin" "$app/Contents/MacOS/Hagos"
cp Resources/AppIcon.icns "$app/Contents/Resources/AppIcon.icns"
# The plist's version is the commit's, like hagos --version, as numbers
# only (20261211.0723 or 1.2.3): macOS wants that. dev builds are 0.
short=$(printf '%s' "$version" | sed -e 's/^v//' -e 's/-.*//')
case "$short" in *[!0-9.]* | "") short=0 ;; esac
sed -e "s|<string>VERSION</string>|<string>$short</string>|" Resources/Info.plist > "$app/Contents/Info.plist"
# The menu also needs the release tag or git revision that macOS's
# numeric version fields cannot hold.
plutil -insert HagosVersion -string "$version" "$app/Contents/Info.plist"
codesign --force --sign - --identifier dev.hagos.mac "$app" >/dev/null
