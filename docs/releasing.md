# Releasing

The Release workflow makes a release. The source stays in this private repo; only the builds are public:

- **`haplydev/hagos-releases`** (public) gets the release: a `.tar.gz` per Mac (arm64, amd64), `hagos-app_<version>.zip` and `checksums.txt`. Each archive has `hagos`, the plugins (`hagos-slack`, ...), `dist/hagos-linux-{amd64,arm64}` for `hagos machine sync`, and the zsh completion. The zip has the two Mac apps, `Hagos.app` (the menu bar) and `Hagos Web.app`, for both CPUs.
- **`haplydev/homebrew-tap`** (public) gets two casks. `Casks/hagos.rb`: `brew install haplydev/tap/hagos` installs the CLI and the plugins. `Casks/hagos-app.rb`: `brew install haplydev/tap/hagos-app` installs both apps in `/Applications`, and the `hagos` cask with them (the menu bar app needs the watch service). The apps need macOS 26, the CLI does not, so they are two casks. Other projects can have their casks in the same tap.

[`.goreleaser.yaml`](../.goreleaser.yaml) says what is built, and [`.github/workflows/release.yml`](../.github/workflows/release.yml) runs it. The apps need Xcode, so the workflow's `app` job builds them first on a Mac runner (`make release-app`, [`mac/release.sh`](../mac/release.sh)), signs and notarizes them there, and the release job gives the zip to GoReleaser. GoReleaser's casks cannot have only apps, so [`mac/cask.sh`](../mac/cask.sh) writes `hagos-app.rb`, and the workflow pushes it after GoReleaser.

## Once

1. Make `haplydev/hagos-releases`, public, with a README and the license terms. It needs at least one commit, since the release tags point to it.
2. Make `haplydev/homebrew-tap`, public, with a README (`brew install haplydev/tap/<name>`).
3. Make a token that can write contents of both repos (a fine-grained token, or a GitHub App's), and save it in this repo as the secret `RELEASE_TOKEN`.
4. Optional, but without it macOS may block the builds: sign and notarize. It needs an Apple Developer account. Save these secrets:
   - `MACOS_SIGN_P12`: the Developer ID Application certificate as a `.p12`, base64 (`base64 -i cert.p12`)
   - `MACOS_SIGN_PASSWORD`: its password
   - `MACOS_NOTARY_ISSUER_ID`, `MACOS_NOTARY_KEY_ID`, `MACOS_NOTARY_KEY`: an App Store Connect API key (the `.p8`, base64)

   Without them the builds are not signed, and the cask takes them out of quarantine when it installs them. The apps are signed ad hoc then, and macOS blocks them when they come from Homebrew: open each once, then click **Open Anyway** in System Settings › Privacy & Security, or run `xattr -dr com.apple.quarantine /Applications/Hagos.app "/Applications/Hagos Web.app"`.

## Each release

The workflow rebuilds the [phone app](../phone/README.md) on a separate runner before signing. A mismatch with the committed `phone/index.html` stops the release. Rebuild the page and include it in the commit you release.

In the Actions tab, open **Release**, click **Run workflow** on `main`, and pick **patch** (the default), **minor** or **major**. The workflow bumps the highest stable `vX.Y.Z` tag in this repo, ignoring iOS tags and prereleases. From `v1.2.3` the choices give `v1.2.4`, `v1.3.0` or `v2.0.0`. With no stable tag it starts from `v0.0.0`.

The workflow tags the selected commit on `main`, runs `make check`, builds and publishes, then pushes the tag last. If it fails before publishing, you can retry the same bump. If it fails after publishing (in a cask step or the tag push), the same bump can pick a version already in `hagos-releases`. Before retrying, remove that release and its tag from `hagos-releases` and revert any cask changes for it in `homebrew-tap`, or choose a higher version.

To release an exact version, including a prerelease, push the tag yourself:

```sh
git tag v0.1.0 && git push origin v0.1.0
```

Then write the release notes on the release in `hagos-releases`: they are off, as they would list this repo's commits in public.

The version is the commit time and the tag, like `20261211.1217-v0.1.0`, so `hagos machine sync` can tell which build is newer, also next to builds from `make install` (`20261211.1217-371078c`).

## Try it first

```sh
brew install goreleaser
HOMEBREW_TAP_TOKEN=x make release-snapshot
```

That builds the apps (`make release-app`, needs Xcode; signed ad hoc without the secrets) and it all into `dist/`, and publishes nothing. `dist/homebrew/Casks/hagos.rb` is the cask it would write; `mac/cask.sh <version> build/app/Hagos.zip` prints `hagos-app.rb`.

## After brew upgrade

Homebrew only puts the programs in place (and the apps: `brew upgrade` quits them, so open them again). `hagos setup` does the rest: the agent skill, the Herdr scripts, the Claude Code mods, and the usage proxy and watch service started again with the new build. The cask's caveats say to run it. The services run `/opt/homebrew/bin/hagos`, not the folder of one version, so they still start after an upgrade.

The iOS app is released apart from this, to TestFlight, with tags like `ios-0.1.1`: see [ios/README.md](../ios/README.md#release-to-testflight).
