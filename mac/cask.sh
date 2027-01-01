#!/bin/sh
# Prints the hagos-app cask, for haplydev/homebrew-tap:
#   mac/cask.sh <version> <Hagos.zip>
# release.yml pushes it after GoReleaser has made the release, which has
# the zip as hagos-app_<version>.zip. GoReleaser writes the hagos cask
# itself, but its casks cannot have only an app.
set -eu
version=$1
zip=$2
case "$version" in
"" | *[!0-9A-Za-z.-]*)
	echo "cask.sh: $version is not a version like 0.1.0" >&2
	exit 1
	;;
esac
if [ ! -f "$zip" ]; then
	echo "cask.sh: no file $zip (make release-app makes it)" >&2
	exit 1
fi
sha=$(shasum -a 256 <"$zip")
sha=${sha%% *}

cat <<CASK
cask "hagos-app" do
  version "$version"
  sha256 "$sha"

  url "https://github.com/haplydev/hagos-releases/releases/download/v#{version}/hagos-app_#{version}.zip"
  name "Hagos"
  desc "Hagos in the menu bar, and its web app in a window"
  homepage "https://hagos.dev/"

  livecheck do
    skip "Written on each release"
  end

  depends_on cask: "haplydev/tap/hagos"
  depends_on macos: :tahoe

  app "Hagos.app"

  uninstall quit: "dev.hagos.mac"

  zap trash: [
    "~/Library/Preferences/dev.hagos.mac.plist",
    "~/Library/WebKit/dev.hagos.mac",
  ]

  caveats <<~EOS
    Open Hagos once from Applications. "Open at login" in its menu in the
    menu bar starts it with the Mac. It talks to the watch service:
      hagos watch --install
    Its window shows your hub's web app. Paste the address this prints into
    it (needs Tailscale):
      hagos phone
  EOS
end
CASK
