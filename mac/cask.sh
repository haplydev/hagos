#!/bin/sh
# Prints the hagos-app cask, for haplydev/homebrew-tap:
#   mac/cask.sh <version> <Hagos.zip>
# release.yml pushes it after GoReleaser has made the release, which has
# the zip as hagos-app_<version>.zip. It installs the two apps in the zip:
# the menu bar app and Hagos Web. GoReleaser writes the hagos cask
# itself, but its casks cannot have only apps.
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
  desc "Menu bar app for Hagos, and its web app in a window"
  homepage "https://hagos.dev/"

  livecheck do
    skip "Written on each release"
  end

  depends_on cask: "haplydev/tap/hagos"
  depends_on macos: :tahoe

  app "Hagos.app"
  app "Hagos Web.app"

  uninstall quit: [
    "dev.hagos.mac",
    "dev.hagos.web",
  ]

  zap trash: [
    "~/Library/Preferences/dev.hagos.web.plist",
    "~/Library/WebKit/dev.hagos.web",
  ]

  caveats <<~EOS
    Hagos is the menu bar app. Open it once from Applications. "Open at
    login" in its menu starts it with the Mac. It talks to the watch
    service:
      hagos watch --install
    Hagos Web shows your hub's web app in a window. Paste the address this
    prints into it (needs Tailscale):
      hagos phone
  EOS
end
CASK
