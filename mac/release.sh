#!/bin/sh
# Builds Hagos.app and "Hagos Web.app" for a release, for Apple silicon and
# Intel Macs:
#   mac/release.sh <version> <dir>     (make release-app does this)
# It makes the two apps in <dir>, and <dir>/Hagos.zip with both (for the
# release and the hagos-app cask), and replaces the ones that are there.
# Needs Xcode: the Command Line Tools cannot build for both CPUs.
#
# With MACOS_SIGN_P12 set (release.yml has it), the apps are signed with the
# Developer ID and notarized, and then need these too:
#   MACOS_SIGN_PASSWORD   the .p12's password
#   MACOS_NOTARY_ISSUER_ID, MACOS_NOTARY_KEY_ID, MACOS_NOTARY_KEY
#                         an App Store Connect API key (the .p8 as base64)
# Without it the apps are signed ad hoc, and macOS blocks them when they
# come from a download.
set -eu
if [ $# -ne 2 ]; then
	echo "usage: mac/release.sh <version> <dir>" >&2
	exit 2
fi
# release.yml supplies the tag for both a manual release and a pushed tag.
version=$1${HAGOS_RELEASE_TAG:+-$HAGOS_RELEASE_TAG}
# Before the build, so a missing secret fails at once.
if [ -n "${MACOS_SIGN_P12:-}" ]; then
	for v in MACOS_SIGN_PASSWORD MACOS_NOTARY_ISSUER_ID MACOS_NOTARY_KEY_ID MACOS_NOTARY_KEY; do
		eval "val=\${$v:-}"
		if [ -z "$val" ]; then
			echo "release.sh: MACOS_SIGN_P12 is set, but $v is not: set it too, or unset MACOS_SIGN_P12" >&2
			exit 1
		fi
	done
fi
mkdir -p "$2"
dir=$(cd "$2" && pwd)
cd "$(dirname "$0")"

work=$(mktemp -d)
keychain=""
old_list=""
cleanup() {
	# shellcheck disable=SC2086 # one keychain path per word
	if [ -n "$old_list" ]; then security list-keychains -d user -s $old_list || true; fi
	if [ -n "$keychain" ]; then security delete-keychain "$keychain" 2>/dev/null || true; fi
	rm -rf "$work"
}
trap cleanup EXIT

# Without the extended attributes: ditto would add them as ._ files, which
# unzip unpacks as files of their own, and then the signature does not
# match. The apps need none of them.
pack() {
	rm -f "$work/Hagos.zip"
	ditto -c -k --norsrc --noextattr "$apps" "$work/Hagos.zip"
}

# Built aside and moved in last, so a failed run leaves no half-made app.
# Only the apps are in this folder: the zip has what is in it.
apps="$work/apps"
mkdir "$apps"
./bundle.sh "$version" "$apps" --arch arm64 --arch x86_64

if [ -z "${MACOS_SIGN_P12:-}" ]; then
	echo "release.sh: MACOS_SIGN_P12 is not set: the apps are signed ad hoc, not notarized" >&2
else
	# The certificate goes in a keychain of its own, deleted at the end.
	keychain="$work/sign.keychain-db"
	pass=$(uuidgen)
	security create-keychain -p "$pass" "$keychain"
	security set-keychain-settings -lut 3600 "$keychain"
	security unlock-keychain -p "$pass" "$keychain"
	printf '%s' "$MACOS_SIGN_P12" | base64 -d > "$work/cert.p12"
	security import "$work/cert.p12" -k "$keychain" -P "$MACOS_SIGN_PASSWORD" -T /usr/bin/codesign >/dev/null
	security set-key-partition-list -S apple-tool:,apple:,codesign: -s -k "$pass" "$keychain" >/dev/null
	# The certificate between ours and Apple's root, in case the .p12 and
	# the Mac do not have it: codesign needs the whole chain.
	curl -fsSL -o "$work/ca.cer" https://www.apple.com/certificateauthority/DeveloperIDG2CA.cer
	security import "$work/ca.cer" -k "$keychain" >/dev/null 2>&1 || true
	# codesign looks for the chain in the search list. The old list comes
	# back at the end.
	old_list=$(security list-keychains -d user | tr -d '"' | xargs)
	# shellcheck disable=SC2086 # one keychain path per word
	security list-keychains -d user -s "$keychain" $old_list
	identity=$(security find-identity -v -p codesigning "$keychain" | awk '/Developer ID Application/ { print $2; exit }')
	if [ -z "$identity" ]; then
		echo "release.sh: MACOS_SIGN_P12 has no Developer ID Application certificate" >&2
		exit 1
	fi

	# Hardened runtime, which notarizing needs. With it the microphone of the
	# menu bar app needs an entitlement (Resources/Hagos.entitlements).
	codesign --force --options runtime --timestamp --keychain "$keychain" \
		--entitlements Resources/Hagos.entitlements --identifier dev.hagos.mac \
		--sign "$identity" "$apps/Hagos.app"
	codesign --force --options runtime --timestamp --keychain "$keychain" \
		--identifier dev.hagos.web --sign "$identity" "$apps/Hagos Web.app"

	printf '%s' "$MACOS_NOTARY_KEY" | base64 -d > "$work/notary.p8"
	pack
	out=$(xcrun notarytool submit "$work/Hagos.zip" --wait --output-format json \
		--key "$work/notary.p8" --key-id "$MACOS_NOTARY_KEY_ID" --issuer "$MACOS_NOTARY_ISSUER_ID") || true
	status=$(printf '%s' "$out" | plutil -extract status raw -o - - 2>/dev/null || true)
	if [ "$status" != Accepted ]; then
		echo "release.sh: Apple did not notarize the apps (${status:-no status}):" >&2
		echo "$out" >&2
		id=$(printf '%s' "$out" | plutil -extract id raw -o - - 2>/dev/null || true)
		if [ -n "$id" ]; then
			xcrun notarytool log "$id" --key "$work/notary.p8" --key-id "$MACOS_NOTARY_KEY_ID" --issuer "$MACOS_NOTARY_ISSUER_ID" >&2 || true
		fi
		exit 1
	fi
	for app in "$apps"/*.app; do
		xcrun stapler staple "$app"
		# What macOS asks when you open a downloaded app.
		spctl --assess --type execute -vv "$app"
	done
fi

pack
rm -rf "$dir/Hagos.app" "$dir/Hagos Web.app" "$dir/Hagos.zip"
mv "$apps/Hagos.app" "$apps/Hagos Web.app" "$work/Hagos.zip" "$dir"
echo "Hagos.app, Hagos Web.app and Hagos.zip are in $dir"
