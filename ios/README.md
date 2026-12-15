# Hagos for iPhone and iPad

One app for more than one hub. What it does for the user is in [docs/local-names-and-phone.md](../docs/local-names-and-phone.md#phone); the plan and what is still to build is in [docs/ios-app-plan.md](../docs/ios-app-plan.md).

```sh
make ios        # build for the Simulator
make ios-test   # the Swift tests, on the Simulator IOS_SIM (default "iPhone 17")
```

Needs full Xcode with an iOS 26 Simulator. The app runs on iPhone and iPad with iOS or iPadOS 17.5 or newer (the hub's page needs Safari 17.5 for its colours), so an iPad that stopped at iPadOS 17.7 (like the 2018 iPad) can run it. On iPad it turns with all four sides up. Not part of `make check` or CI yet. SwiftUI, UIKit and WebKit, no packages. The project uses synchronized folders: a new file in `Hagos/` or `HagosTests/` is in the build without touching the project file.

## Signing for a phone

The defaults build for the Simulator without a team. For a phone, copy `Config/Local.example.xcconfig` to `Config/Local.xcconfig` (ignored by git) and set your team ID and a bundle ID. Leave `HAGOS_APNS` unset for a personal team. This builds without push or shared entitlements. Then open `Hagos.xcodeproj` in Xcode and run it on the phone. Tailscale must be on, with the account of the hub's tailnet.

For native notifications, use a paid team. Register both your app ID and its `.notify` extension ID, enable Push Notifications for the app, and set `HAGOS_APNS = development` in `Config/Local.xcconfig`. The app and extension share a Keychain group for the decryption keys. [Configure a sandbox key on each trusted hub](../docs/local-names-and-phone.md#set-up-a-hub-for-apple-push-notifications). The TestFlight lane selects `production` instead and needs a production key on the hub. Setting up APNs is independent of the App Store Connect API key.

On a device, check **Hubs → bell** with two hubs. Enable only one, allow notifications, and verify a named alert when the app is closed. Tap it to switch hubs. Check a paused hub, only one event selected, denied permission and re-enabling, and removal with Tailscale offline. Repeat on TestFlight before distribution.

For the [signed delivery checks in #296](https://github.com/haplydev/hagos/issues/296), inspect the signed app and extension. Verify both have the same notifications Keychain group and the TestFlight app has the production push entitlement. Confirm the extension decrypts a named alert on the device.

Check launch on a device with a saved hub, in light and dark mode. The Hagos mark should stay centered from the system launch screen through connection. The hub button at the bottom should open **Hubs**. Watch for a single transition to the dashboard without a top bar. Try launching with Tailscale still connecting, then with the hub offline. A temporary failure gets one automatic retry before **Try again** and **Hubs** appear. Check that an older hub without a switcher still gets a native top bar.

Check the bridge on a device by tapping the hub name in the page’s bottom bar. It should open the native **Hubs** sheet after each of these transitions.

- Reload the hub page. The launch artwork should cover the dashboard while it remounts, without a top bar. Then tap an agent alert while the hub is already open.
- Let the app recover after the WebKit content process ends, both in front and while the phone is locked. The selected hub should load again on return.
- Open a plugin alert, then tap an agent alert. The plugin should have only the native top bar and be usable even while a large image is still loading. The second tap should return to the hub’s agent screen with the bottom bar.

Check short-lived senders alongside the watch service. Enable **Other hub and plugin alerts** and **Agent finished** on a test hub. Run the following command in separate invocations a few minutes apart, with a watch-generated agent completion between them. Confirm both kinds of alert arrive and check the CLI output and watch log for provider token rate limits or HTTP 429. Record any failures for #296 without including device tokens, signing keys or alert contents.

```sh
printf '%s\n' '{"title":"Hagos delivery check","body":"CLI notification"}' | hagos notify
```

## Release to TestFlight

Complete the registration and profile steps below before merging the next iOS Release PR. The publish workflow needs profiles for both Hagos and HagosNotify.

Signed by the team `E898QEXY2Z` as `dev.hagos.ios`, with fastlane (`fastlane/`) and match. The certificates and profiles are in `hanse/ninjagains-certificates`, shared with Sillyfie.

Without a terminal: in GitHub, go to Actions → iOS Release → Run workflow, and pick patch, minor or major. It opens a PR that bumps the version. Merge it.

With a terminal, on main:

```sh
ios/release          # or minor / major
git push
```

`ios/release` bumps the version, sets the build number to the number of commits on main and commits. The iOS Release workflow (`.github/workflows/ios-release.yml`) runs the same script. When the new version is on main, the iOS Publish workflow (`.github/workflows/ios-publish.yml`) builds it, uploads it to TestFlight and tags the commit `ios-<version>`. It skips a version that already has a tag. The Go release's tags are `v*`, so the two never mix.

The workflows need these GitHub secrets: `MATCH_GIT_PRIVATE_KEY`, `MATCH_PASSWORD`, `APP_STORE_CONNECT_API_KEY_ID`, `APP_STORE_CONNECT_API_ISSUER_ID` and `APP_STORE_CONNECT_API_KEY` (base64 of the `.p8`), and the repo setting "Allow GitHub Actions to create and approve pull requests".

Run the lanes from `ios/` with `BUNDLE_PATH=vendor/bundle mise exec -- bundle exec fastlane <lane>`. They log in with the App Store Connect API key, never an Apple ID: put the three `APP_STORE_CONNECT_*` values in `fastlane/.env` (ignored by git). Once, before the first release:

1. `register` registers `dev.hagos.ios` and `dev.hagos.ios.notify`. Enable Push Notifications for `dev.hagos.ios` in Certificates, Identifiers & Profiles. Existing installs also need this step and refreshed profiles before the next release.
2. On [App Store Connect](https://appstoreconnect.apple.com/apps), make the app: + → New App, iOS, name Hagos, English (U.S.), bundle ID `dev.hagos.ios`, SKU `hagos`. Apple's API cannot make apps.
3. Run `certificates force:true` once after enabling Push Notifications to regenerate the app and extension profiles. For routine provisioning, `certificates` reuses valid profiles. Both use the match password. CI only reads the repo.

To upload from your own Mac instead of CI, after `ios/release`:

```sh
BUNDLE_PATH=vendor/bundle mise exec -- bundle exec fastlane beta
git tag ios-0.1.1 && git push origin ios-0.1.1   # the new version. Push the tag first, so iOS Publish skips it
git push
```

The archive signs by hand with the match profiles (fastlane passes the team, bundle ID and profile to `xcodebuild`); the project itself signs automatically, so Simulator and personal-team builds need none of this. No App Store texts, screenshots or review yet: TestFlight only.

## Files

| File | What is in it |
|---|---|
| `HagosApp.swift`, `RootView.swift` | The app, the selected hub's screen, the bar for pages without the bridge, the problem screen |
| `LaunchScreen.storyboard`, `Assets.xcassets` | The launch screen and its track and lamp artwork. The connection screen reuses the storyboard until the page is ready. |
| `AppModel.swift` | The hubs' pages: made when first shown, released when hidden without visibility support or when memory runs low, website data deleted on remove. Tapped links to other sites: from the app's own page in the app that claims them (a PR in the GitHub app), else in Safari's sheet |
| `Notifications.swift`, `NotificationSettings.swift`, `AlertSettings.swift` | Device registration, per-hub controls, sync and taps |
| `Shared/PushMessage.swift`, `HagosNotify/NotificationService.swift` | Shared Keychain keys and local notification decryption |
| `HubStore.swift` | The hubs and the selection, in UserDefaults. One hub per origin |
| `HubAddress.swift` | Reads the address `hagos phone` prints; refuses anything else |
| `HubProbe.swift` | `GET /api/hub`, the manifest check for older hubs, and what each answer means |
| `HubPage.swift` | One hub's `WKWebView`, with its own `WKWebsiteDataStore`, and the bridge handler |
| `Bridge.swift`, `Navigation.swift` | Which messages the bridge takes, from where, and where a page may go |
| `AddHubView.swift`, `ScanSheet.swift`, `HubsSheet.swift` | Add (paste or QR), and the hub list |
| `AppIcon.icon` | The app icon, an Icon Composer file: the track, lamp and glow of `assets/icon.svg` as layers, so iOS 26 draws them in glass and in its dark, clear and tinted looks. Older iOS gets a flat picture of it, which Xcode makes. Open it in Icon Composer (in Xcode's Applications folder) to see each look. `make icons` does not touch it |

The Simulator uses the Mac's network, so with Tailscale on the Mac it should reach `https://<host>.<tailnet>.ts.net:8400`; this is not tested yet (step 1 of the plan). In debug builds Safari's Web Inspector can inspect each hub's page (Develop → Simulator).
