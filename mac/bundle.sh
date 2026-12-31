#!/bin/sh
# Builds the two Mac apps in <dir>, signed ad hoc: Hagos.app (the menu bar
# app) and "Hagos Web.app" (a hub's web app in a window). build.sh and
# release.sh use it.
#   mac/bundle.sh <version> <dir> [swift build flags]
# The flags go to swift build: release.sh gives --arch arm64 --arch x86_64.
set -eu
cd "$(dirname "$0")"
version=${1:-dev}
dir=$2
shift 2

SDKROOT=$(./sdk.sh)
export SDKROOT

# The plist's version is the commit's, like hagos --version, as numbers
# only (20261211.0723 or 1.2.3): macOS wants that. dev builds are 0.
short=$(printf '%s' "$version" | sed -e 's/^v//' -e 's/-.*//')
case "$short" in *[!0-9.]* | "") short=0 ;; esac

# bundle <product> <app> <plist> <bundle id> [swift build flags]
bundle() {
	product=$1
	app=$2
	plist=$3
	id=$4
	shift 4

	swift build -c release --product "$product" "$@"
	bin=$(swift build -c release --product "$product" --show-bin-path "$@")/$product

	mkdir -p "$app/Contents/MacOS" "$app/Contents/Resources"
	cp "$bin" "$app/Contents/MacOS/$product"
	cp Resources/AppIcon.icns "$app/Contents/Resources/AppIcon.icns"
	sed -e "s|<string>VERSION</string>|<string>$short</string>|" "$plist" > "$app/Contents/Info.plist"
	# The apps also show the release tag or git revision that macOS's
	# numeric version fields cannot hold.
	plutil -insert HagosVersion -string "$version" "$app/Contents/Info.plist"
	codesign --force --sign - --identifier "$id" "$app" >/dev/null
}

bundle Hagos "$dir/Hagos.app" Resources/Info.plist dev.hagos.mac "$@"
bundle HagosWeb "$dir/Hagos Web.app" Resources/HagosWeb-Info.plist dev.hagos.web "$@"
