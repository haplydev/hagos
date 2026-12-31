#!/bin/sh
# Builds Hagos.app, the menu bar app, and "Hagos Web.app", a hub's web app
# in a window, and puts them in ~/Applications.
#   mac/build.sh [version]     (make mac does this)
# It needs Swift with a macOS 26 SDK or newer: Xcode, or the Command Line
# Tools (sdk.sh picks an SDK they can build with). The apps are signed ad
# hoc: they run on this Mac, and macOS asks for the microphone the first
# time you dictate.
set -eu
cd "$(dirname "$0")"
version=${1:-dev}
dest=${HAGOS_APP_DIR:-$HOME/Applications}

# Made next to the target (same volume) and moved into place, so a running
# app is never half replaced.
mkdir -p "$dest"
tmp=$(mktemp -d "$dest/.Hagos.XXXXXX")
trap 'rm -rf "$tmp"' EXIT
mkdir "$tmp/new" "$tmp/old"
./bundle.sh "$version" "$tmp/new"

# The apps that run: they end now, and open again at the end.
menu=false
web=false
if pgrep -xq Hagos; then menu=true; pkill -x Hagos || true; fi
if pgrep -xq HagosWeb; then web=true; pkill -x HagosWeb || true; fi
reopen() {
	if $menu; then open "$dest/Hagos.app"; fi
	if $web; then open "$dest/Hagos Web.app"; fi
}

# The old apps go aside first and come back if a new one cannot go in, so
# you are not left without one, or with one old and one new.
restore() {
	for app in "Hagos.app" "Hagos Web.app"; do
		if [ -e "$tmp/old/$app" ]; then
			rm -rf "${dest:?}/$app"
			mv "$tmp/old/$app" "$dest/$app"
		elif [ ! -e "$tmp/new/$app" ]; then
			rm -rf "${dest:?}/$app" # new here, and there was none before
		fi
	done
}
for app in "Hagos.app" "Hagos Web.app"; do
	if { [ ! -e "$dest/$app" ] || mv "$dest/$app" "$tmp/old/$app"; } && mv "$tmp/new/$app" "$dest/$app"; then
		continue
	fi
	restore
	echo "build.sh: could not put $app in $dest: what was there before is back" >&2
	reopen
	exit 1
done
echo "Hagos.app and Hagos Web.app are in $dest"
reopen
