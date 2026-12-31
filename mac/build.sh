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
mkdir "$tmp/new" "$tmp/old"

# The apps that run end before the move, and open again after it.
menu=false
web=false
reopen() {
	if $menu; then open "$dest/Hagos.app"; fi
	if $web; then open "$dest/Hagos Web.app"; fi
}

# The old apps go aside first. If the move fails or is stopped, they come
# back, so you are not left without one, or with one old and one new.
moving=false
finish() {
	if $moving; then
		for app in "Hagos.app" "Hagos Web.app"; do
			if [ -e "$tmp/old/$app" ]; then
				rm -rf "${dest:?}/$app"
				mv "$tmp/old/$app" "$dest/$app"
			elif [ ! -e "$tmp/new/$app" ]; then
				rm -rf "${dest:?}/$app" # new here, and there was none before
			fi
		done
		echo "build.sh: could not put the apps in $dest: what was there before is back" >&2
		reopen
	fi
	rm -rf "$tmp"
}
trap finish EXIT

./bundle.sh "$version" "$tmp/new"

if pgrep -xq Hagos; then menu=true; pkill -x Hagos || true; fi
if pgrep -xq HagosWeb; then web=true; pkill -x HagosWeb || true; fi

moving=true
for app in "Hagos.app" "Hagos Web.app"; do
	if [ -e "$dest/$app" ]; then mv "$dest/$app" "$tmp/old/$app"; fi
	mv "$tmp/new/$app" "$dest/$app"
done
moving=false

echo "Hagos.app and Hagos Web.app are in $dest"
reopen
