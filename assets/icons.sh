#!/bin/sh
# Draw every icon file from assets/icon.svg: the site's icon.svg, favicon.ico
# and apple-touch-icon.png, and the phone app's two PNGs. Run it with:
#   make icons
# It needs Chrome (it draws the SVG) and ImageMagick (it crops and packs).
set -eu
cd "$(dirname "$0")/.."
CHROME="${CHROME:-/Applications/Google Chrome.app/Contents/MacOS/Google Chrome}"
[ -x "$CHROME" ] || { echo "Chrome not found at $CHROME; set CHROME to your Chrome binary" >&2; exit 1; }
command -v magick >/dev/null || { echo "magick not found; install ImageMagick (brew install imagemagick)" >&2; exit 1; }

# Everything is made in a temp dir first, so a failure leaves the old icons.
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
cp assets/icon.svg "$tmp/icon.svg"

# png <size>: Chrome's window can not be very small, so take 600px and crop.
png() {
	printf '<body style="margin:0"><img src="icon.svg" width="%s" height="%s" style="display:block">' "$1" "$1" > "$tmp/page.html"
	w=$1; [ "$w" -lt 600 ] && w=600
	"$CHROME" --headless=new --disable-gpu --hide-scrollbars --force-device-scale-factor=1 \
		--window-size="$w,$w" --screenshot="$tmp/shot.png" "file://$tmp/page.html" >/dev/null 2>&1
	[ -s "$tmp/shot.png" ] || { echo "Chrome did not draw the $1px icon" >&2; exit 1; }
	magick "$tmp/shot.png" -crop "$1x$1+0+0" +repage -strip "PNG24:$tmp/$1.png"
	rm -f "$tmp/shot.png"
}
for size in 16 32 48 180 512; do png "$size"; done
magick "$tmp/48.png" "$tmp/32.png" "$tmp/16.png" "$tmp/favicon.ico"

cp "$tmp/icon.svg" site/icon.svg
cp "$tmp/favicon.ico" site/favicon.ico
cp "$tmp/180.png" site/apple-touch-icon.png
cp "$tmp/180.png" phone/icon-180.png
cp "$tmp/512.png" phone/icon-512.png
echo "icons drawn from assets/icon.svg"
