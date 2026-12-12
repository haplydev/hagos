#!/bin/sh
# Draw every icon file from assets/icon.svg: the site's icon.svg, favicon.ico
# and apple-touch-icon.png, the phone app's two PNGs, and the Mac and iOS
# apps' icons. Run it with:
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
for size in 16 32 48 180 512 824 1024; do png "$size"; done
mv "$tmp/1024.png" "$tmp/ios.png" # the Mac icon below makes its own 1024.png
magick "$tmp/48.png" "$tmp/32.png" "$tmp/16.png" "$tmp/favicon.ico"

# The Mac app's icon: the mark with round corners and a soft shadow, 824px
# on a 1024px canvas, as macOS draws app icons.
magick -size 824x824 xc:none -fill white -draw "roundrectangle 0,0,823,823,185,185" "$tmp/mask.png"
magick "$tmp/824.png" "$tmp/mask.png" -alpha off -compose CopyOpacity -composite "$tmp/rounded.png"
magick -size 1024x1024 xc:none \( "$tmp/rounded.png" -background black -shadow 30x10+0+8 \) -gravity center -geometry +0+6 \
	-compose over -composite "$tmp/rounded.png" -gravity center -compose over -composite "$tmp/1024.png"
mkdir -p "$tmp/AppIcon.iconset"
for s in 16 32 128 256 512; do
	magick "$tmp/1024.png" -resize "${s}x${s}" "$tmp/AppIcon.iconset/icon_${s}x${s}.png"
	magick "$tmp/1024.png" -resize "$((s * 2))x$((s * 2))" "$tmp/AppIcon.iconset/icon_${s}x${s}@2x.png"
done
iconutil -c icns "$tmp/AppIcon.iconset" -o "$tmp/AppIcon.icns"

cp "$tmp/icon.svg" site/icon.svg
cp "$tmp/AppIcon.icns" mac/Resources/AppIcon.icns
cp "$tmp/favicon.ico" site/favicon.ico
cp "$tmp/180.png" site/apple-touch-icon.png
cp "$tmp/180.png" phone/icon-180.png
cp "$tmp/512.png" phone/icon-512.png
# The iOS app's icon: square and opaque; iOS rounds the corners.
magick "$tmp/ios.png" -background "#0d1117" -alpha remove -alpha off "PNG24:ios/Hagos/Assets.xcassets/AppIcon.appiconset/icon-1024.png"
echo "icons drawn from assets/icon.svg"
