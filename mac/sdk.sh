#!/bin/sh
# Prints the macOS SDK to build the Mac app with (build.sh and make
# mac-test use it as SDKROOT).
#
# In the macOS 27 SDK, SwiftUI's @State is a macro. Its plugin comes with
# Xcode, not with the Command Line Tools, so with only the Command Line
# Tools the default SDK cannot build the app. Then we take the newest SDK
# (macOS 26 or newer) that can. An SDKROOT you set is used as it is.
set -eu

if [ -n "${SDKROOT:-}" ]; then
	echo "$SDKROOT"
	exit 0
fi

tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
cat > "$tmp/probe.swift" <<'EOF'
import SwiftUI
struct Probe: View {
	@State private var on = false
	var body: some View { Text(on ? "on" : "off") }
}
EOF
works() { swiftc -sdk "$1" -typecheck "$tmp/probe.swift" >"$tmp/err" 2>&1; }

default=$(xcrun --sdk macosx --show-sdk-path)
if works "$default"; then
	echo "$default"
	exit 0
fi
# Kept for the error below: the probe can fail for other reasons too
# (Xcode license not accepted, a removed Xcode, a broken toolchain).
mv "$tmp/err" "$tmp/default-err"

# The other SDKs next to the default one, newest first. MacOSX.sdk and
# MacOSX27.sdk are links to one of them.
dir=$(dirname "$default")
for v in $(ls "$dir" | sed -n 's/^MacOSX\([0-9][0-9.]*\)\.sdk$/\1/p' | sort -t. -k1,1nr -k2,2nr -k3,3nr); do
	sdk="$dir/MacOSX$v.sdk"
	[ -L "$sdk" ] && continue
	[ "${v%%.*}" -ge 26 ] || continue
	if works "$sdk"; then
		echo "$sdk"
		exit 0
	fi
done

echo "sdk.sh: no macOS SDK in $dir can build SwiftUI's @State." >&2
echo "The default SDK ($default) failed with:" >&2
sed 's/^/  /' "$tmp/default-err" >&2
echo "Install Xcode (xcode-select -s /Applications/Xcode.app), or set SDKROOT to a macOS 26 SDK." >&2
exit 1
