#!/bin/sh
# Builds Hagos.app and puts it in ~/Applications.
#   mac/build.sh [version]     (make mac does this)
# It needs Swift with a macOS 26 SDK or newer: Xcode, or the Command Line
# Tools (sdk.sh picks an SDK they can build with). The app is signed ad hoc:
# it runs on this Mac, and macOS asks for the microphone the first time
# you dictate.
set -eu
cd "$(dirname "$0")"
version=${1:-dev}
dest=${HAGOS_APP_DIR:-$HOME/Applications}

# Made next to the target (same volume) and moved into place, so a running
# app is never half replaced.
mkdir -p "$dest"
tmp=$(mktemp -d "$dest/.Hagos.XXXXXX")
mkdir "$tmp/old"

# A running app ends before the move, and opens again after it, with its
# window only if that was open: macOS calls it Foreground then.
menu=false
window=false
reopen() {
	if $window; then
		open "$dest/Hagos.app"
	elif $menu; then
		open "$dest/Hagos.app" --args --menu-bar
	fi
}

# The old app goes aside first. If the move fails or is stopped, it comes
# back, so you are not left without one.
moving=false
finish() {
	if $moving; then
		# Only the new one: the old one can still be there, not moved yet.
		if [ ! -e "$tmp/Hagos.app" ]; then rm -rf "$dest/Hagos.app"; fi
		for app in "$tmp/old"/*.app; do
			if [ -e "$app" ]; then mv "$app" "$dest"; fi
		done
		echo "build.sh: could not put Hagos.app in $dest: what was there before is back" >&2
		reopen
	fi
	rm -rf "$tmp"
}
trap finish EXIT

./bundle.sh "$version" "$tmp/Hagos.app"

if pgrep -xq Hagos; then
	menu=true
	if lsappinfo info -only ApplicationType -app dev.hagos.mac | grep -q Foreground; then window=true; fi
	pkill -x Hagos || true
fi
# Hagos Web was an app of its own for a short time, only in builds from the
# source. It is the window of Hagos now.
if pgrep -xq HagosWeb; then window=true; pkill -x HagosWeb || true; fi

moving=true
for app in "Hagos.app" "Hagos Web.app"; do
	if [ -e "$dest/$app" ]; then mv "$dest/$app" "$tmp/old"; fi
done
mv "$tmp/Hagos.app" "$dest"
moving=false

echo "Hagos.app is in $dest"
if [ -e "$tmp/old/Hagos Web.app" ]; then
	echo "Hagos Web.app is gone: its window is in Hagos.app now. Add your hubs there again."
	echo "To delete the old list of hubs, sign-ins and drafts:"
	echo "  defaults delete dev.hagos.web; rm -rf ~/Library/WebKit/dev.hagos.web"
fi
reopen
