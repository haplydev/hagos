# Hagos for iPhone and iPad

One app for more than one hub. What it does for the user is in [docs/local-names-and-phone.md](../docs/local-names-and-phone.md#phone); the plan and what is still to build is in [docs/ios-app-plan.md](../docs/ios-app-plan.md).

```sh
make ios        # build for the Simulator
make ios-test   # the Swift tests, on the Simulator IOS_SIM (default "iPhone 17")
```

[The window of the Mac app](../mac/README.md#the-window) builds some of these files too: `HubPage.swift`, `Bridge.swift`, `HubStore.swift`, `HubProbe.swift` and the ones they need (links in `mac/Sources/HagosWeb/Shared/`). After a change in one, run `make mac-test`. It also runs their tests, on the Mac.

Needs full Xcode with an iOS 26 Simulator. The app runs on iPhone and iPad with iOS or iPadOS 17.5 or newer (the hub's page needs Safari 17.5 for its colours), so an iPad that stopped at iPadOS 17.7 (like the 2018 iPad) can run it. On iPad it turns with all four sides up. Not part of `make check` or CI yet. SwiftUI, UIKit and WebKit, no packages. The project uses synchronized folders: a new file in `Hagos/` or `HagosTests/` is in the build without touching the project file.

## Signing for a phone

The defaults build for the Simulator without a team. For a phone, copy `Config/Local.example.xcconfig` to `Config/Local.xcconfig` (ignored by git) and set your team ID and a bundle ID. Leave `HAGOS_APNS` unset for a personal team. This builds without push. The app and its `.share` extension use a separate Keychain group for the verified hub list. Then open `Hagos.xcodeproj` in Xcode and run it on the phone. Tailscale must be on, with the account of the hub's tailnet.

For native notifications, use a paid team. For the Hagos team, [register the IDs and refresh the profiles](#provision-hagos-hagosnotify-and-hagosshare), then set these values in `Config/Local.xcconfig`. For another team, use your own app ID, register its `.notify` and `.share` extensions too and enable Push Notifications on the app ID.

```xcconfig
HAGOS_TEAM = E898QEXY2Z
HAGOS_BUNDLE_ID = dev.hagos.ios
HAGOS_APNS = development
```

[Configure a sandbox key on each trusted hub](../docs/local-names-and-phone.md#set-up-a-hub-for-apple-push-notifications). Build for a connected device with Xcode's automatic signing. In **Products**, reveal the signed app in Finder. From `ios/`, check the Hagos team build with its actual path.

```sh
python3 verify_apns.py development "/path/to/Debug-iphoneos/Hagos.app"
```

The checker verifies all three targets and checks that only the app and HagosShare have the hub list group. It checks the app's `aps-environment`, the embedded notification service and the [default Keychain group](https://developer.apple.com/documentation/security/sharing-access-to-keychain-items-among-a-collection-of-apps) where Hagos saves the decryption keys. The TestFlight lanes run the production check automatically.

### Verify sharing on a device

Open Hagos with two connected hubs. Share a screenshot to Hagos, enter a task and tap **Find repo**. Check the repo suggestion against the hub’s `[repo_routes]`. Switching hubs or editing the text must clear the suggestion. Pick a repo, tap **Start** and confirm that one job appears on that hub with the screenshot. Try six photos, a web link, text, an offline hub, a hub without `/api/route` and cancelling after the preview. Remove a hub and check that it disappears from the share sheet.

### Verify haptics and the status bar on a device

Unit tests cannot feel a haptic or tap the status bar, so try both on an iPhone, with System Haptics on. The hub's page sends `kind`, but does not say `scroll-to-top` yet. Test both from Safari's Web Inspector (a debug build):

```js
const app = webkit.messageHandlers.hagos;
addEventListener('hagos-shell', e => console.log(JSON.stringify(e.detail)));
await app.postMessage({type: 'hello', version: 1, features: ['switcher', 'visibility', 'haptic', 'scroll-to-top']});
for (const kind of ['selection', 'impact', 'success', 'error', 'later', undefined]) {
  await app.postMessage({type: 'haptic', kind});
  await new Promise(r => setTimeout(r, 1000));
}
```

1. You feel six haptics: selection, the light tick, success, error, and the light tick two times. In the page itself: a filter in the list gives selection, work that starts gives success, and work that fails gives error.
2. Tap the status bar, left, in the middle and right. Each tap gives one `{"scrollToTop":true}`, also the second and third time, and after you turn the phone.
3. Open the Hubs sheet or a link in Safari's sheet and tap the status bar: no event. Close it: the tap works again. The same after you switch hub and come back, and after the app was in the background.
4. Tap and scroll at the very top of the page, just under the status bar: it works as before.
5. Open a long plugin page and scroll down. A tap on the status bar scrolls it to its top, and there is no event.
6. Do 1 to 3 in the demo too, and 2 on an iPad.

Check the fade behind the status bar on an iPhone.

1. In a long chat, tap **Reply**. When the keyboard lifts the page, scroll the messages and check that text fades out under the clock and signal icons. Try the same in Terminal, in light and dark mode. Turn the phone sideways and check that the fade goes away if the status bar does.
2. Dismiss the keyboard. The fade should disappear as the page settles back into place. Check that the buttons at the top still work.
3. With the phone in light mode, compare the top edge of these screens.
   - Open **⋯ → Clean up** on the dashboard. With the keyboard closed, the dimming behind the sheet should reach the top edge.
   - Close the sheet and tap **New work**. Tap the task field if the keyboard hasn't opened. Look for a light strip above the dimmed page while the keyboard is open. Dismiss the keyboard. Any strip should be gone when the page settles back into place.
   - Close the sheet and open a photo in Chat. The dark background should reach the top edge.
4. On the dashboard, choose **⋯ → Theme → Dark** while the phone is in light mode. Look for a light strip above Chat before, during and after typing a reply. Repeat with **E Ink** on a dark phone and look for a dark strip. Note whether a strip appears while the keyboard is open. It should be gone when the page settles back into place.

To verify the keyboard movement in a debug build, set a breakpoint on the line that sets `shade?.isHidden` in `HubWebHost.show` (`RootView.swift`). Check that `scroll.contentOffset.y` becomes positive when WebKit lifts the page and returns to zero when the page settles.

### Verify delivery on a device

Run these checks first on the development build and then on a manually released TestFlight build with production keys. Record the device model, OS version, app version and build, environment and results in [#296](https://github.com/haplydev/hagos/issues/296). Leave out addresses, tokens, keys, registration IDs, alert text and raw logs.

1. Add two hubs with distinct names. In **Hubs**, tap one bell. Deny permission, use **Open Settings** to allow alerts and return to enable that hub only. Wait for **Waiting to sync** to clear.
2. Select a single event. Check that only that event from the enabled hub arrives. Try a timed pause through expiry, then **Until I resume** and **Resume now**. Check the Home Screen app's bell independently and pause it for the remaining tests.
3. With Hagos closed, check that a decrypted alert shows the correct hub name. Tap local agent, remote agent and plugin alerts both from a cold launch and while viewing another hub. Each tap should open its destination. Check for one alert per remote event.
4. Enable both hubs. Disconnect Tailscale on the device while keeping internet access. Remove one hub and trigger another alert there before the removal syncs. If delivered, it should show only **Hagos / Open to see**. Re-add the hub with **Save it and try later**, reconnect and check that the other hub still works. Opt back in and check for a single named alert.
5. Relaunch to refresh the registration. Check that a new alert arrives after a temporary APNs outage clears. Do not expect a failed send to replay.

Check launch on a device with a saved hub, in light and dark mode. The Hagos mark should stay centered from the system launch screen through connection. The hub button at the bottom should open **Hubs**. Watch for a single transition to the dashboard without a top bar. Try launching with Tailscale still connecting, then with the hub offline. A hub that has answered before opens at once from its saved page, with the list from last time, also when the hub is slow or offline: then the page says so itself. Upgrade the hub and launch again: the new page should replace the saved one within a few seconds, if you have not touched it. Without a saved page (a new hub), a temporary failure gets one automatic retry before **Try again** and **Hubs** appear. Check that an older hub without a switcher still gets a native top bar.

Check the bridge on a device by tapping the hub name in the page’s bottom bar. It should open the native **Hubs** sheet after each of these transitions.

- Reload the hub page. The launch artwork should cover the dashboard while it remounts, without a top bar. Then tap an agent alert while the hub is already open.
- Let the app recover after the WebKit content process ends, both in front and while the phone is locked. The selected hub should load again on return.
- Open a plugin alert, then tap an agent alert. The plugin should have only the native top bar and be usable even while a large image is still loading. The second tap should return to the hub’s agent screen with the bottom bar.

Check short-lived senders alongside the watch service. Enable **Other hub and plugin alerts** and **Agent finished** on a test hub. Run the following command in separate invocations a few minutes apart, with a watch-generated agent completion between them. Confirm both kinds of alert arrive and check the CLI output and watch log for provider token rate limits or HTTP 429. Record any failures for #296 without including device tokens, signing keys or alert contents.

```sh
printf '%s\n' '{"title":"Hagos delivery check","body":"CLI notification"}' | hagos notify
```

## Provision Hagos, HagosNotify and HagosShare

Use a Mac with write access over SSH to `hanse/ninjagains-certificates` and its existing match password. CI has read-only access. Before the first release with HagosShare, register the new ID and refresh the profiles here, including `AppStore_dev.hagos.ios.share.mobileprovision`.

For [App ID registration](https://developer.apple.com/help/account/identifiers/register-an-app-id) and [App Store profile creation](https://developer.apple.com/help/account/provisioning-profiles/create-an-app-store-provisioning-profile), use an [App Store Connect team API key](https://developer.apple.com/help/app-store-connect/get-started/app-store-connect-api/) with **Admin** access for team `E898QEXY2Z`. An Account Holder or Admin can create one under **Users and Access → Integrations → Team Keys**. This key has access across the team. Keep it on the signing Mac outside the repo. Use separate APNs keys for delivery.

Set the following in `ios/fastlane/.env` (ignored by git), replacing the placeholders. Use `APP_STORE_CONNECT_P8_PATH` for the downloaded file. Fastlane reserves `APP_STORE_CONNECT_API_KEY_PATH` for JSON.

```dotenv
APP_STORE_CONNECT_API_KEY_ID=KEY_ID
APP_STORE_CONNECT_API_ISSUER_ID=ISSUER_ID
APP_STORE_CONNECT_P8_PATH=/absolute/path/to/AuthKey.p8
```

From `ios/`, run each step after the previous one succeeds. Enter the existing match password when prompted.

```sh
export BUNDLE_PATH=vendor/bundle
mise exec -- bundle install
mise exec -- bundle exec fastlane register
mise exec -- bundle exec fastlane certificates force:true
mise exec -- bundle exec fastlane build
```

- `register` creates missing IDs for `dev.hagos.ios`, `dev.hagos.ios.notify` and `dev.hagos.ios.share` and enables Push Notifications on the app only. It can be rerun after an interruption. For a first release, also create Hagos in [App Store Connect](https://appstoreconnect.apple.com/apps) with bundle ID `dev.hagos.ios` and SKU `hagos`.
- Use `certificates force:true` once after a capability change. It refreshes just the three Hagos App Store profiles and leaves renewal of the shared distribution certificate to routine provisioning with `certificates`.
- `build` creates a signed archive and IPA without uploading. It checks both with `verify_apns.py production`. The `upload` lane checks the downloaded IPA again before sending it to TestFlight.

To test locally without Apple credentials, run `mise exec -- bundle exec ruby fastlane/test_signing.rb` with the same `BUNDLE_PATH` and `python3 -B -m unittest test_verify_apns` from `ios/`.

## Release to TestFlight

Complete [provisioning](#provision-hagos-hagosnotify-and-hagosshare) and [sandbox delivery checks](#verify-delivery-on-a-device) first. Install a production APNs key on each trusted TestFlight hub. The release lane sets `HAGOS_APNS=production`.

Without a terminal: in GitHub, go to Actions → iOS Release → Run workflow, and pick patch, minor or major. It opens a PR that bumps the version. Merge it.

With a terminal, on main:

```sh
ios/release          # or minor / major
git push
```

`ios/release` bumps the version, sets the build number to the number of commits on main and commits. The iOS Release workflow (`.github/workflows/ios-release.yml`) runs the same script. When the new version is on main, the iOS Publish workflow (`.github/workflows/ios-publish.yml`) builds it, uploads it to TestFlight and tags the commit `ios-<version>`. It skips a version that already has a tag. The Go release's tags are `v*`, so the two never mix.

The workflows need these GitHub secrets: `MATCH_GIT_PRIVATE_KEY`, `MATCH_PASSWORD`, `APP_STORE_CONNECT_API_KEY_ID`, `APP_STORE_CONNECT_API_ISSUER_ID` and `APP_STORE_CONNECT_API_KEY` (base64 of the `.p8`), and the repo setting "Allow GitHub Actions to create and approve pull requests".

To upload from your own Mac instead of CI, run these from `ios/` after `ios/release`.

```sh
BUNDLE_PATH=vendor/bundle mise exec -- bundle exec fastlane beta
git tag ios-0.1.1 && git push origin ios-0.1.1   # the new version. Push the tag first, so iOS Publish skips it
git push
```

The archive signs by hand with the match profiles (fastlane passes the team, bundle ID and profile to `xcodebuild`); the project itself signs automatically, so Simulator and personal-team builds need none of this.

## Release to the App Store

A build goes to the App Store only after it is on TestFlight and a person sends it to review. Nothing here runs by itself.

The store texts and review notes are in `fastlane/metadata` (name, subtitle, description, keywords, privacy and support URLs, categories, copyright, `review_information/notes.txt`), and the age rating (4+) in `fastlane/rating.json`. The privacy URL is [hagos.dev/privacy.html](../site/privacy.html): deploy the site first. App Review cannot reach a hub, so the notes send the reviewer to **Try the demo**. Keep them true to the demo (`Hagos/DemoHub.swift`).

Once, in [App Store Connect](https://appstoreconnect.apple.com/apps), for Hagos: the review contact (name, email, phone), the price (free), the countries, Content Rights, and App Privacy: **Data Not Collected** (`Hagos/PrivacyInfo.xcprivacy` says the same). Export compliance is answered by `ITSAppUsesNonExemptEncryption = NO` in the build: the app uses only Apple's own encryption (HTTPS, CryptoKit).

Screenshots: run `make store-shots` in the repo (10 s, needs a Mac and Chrome), look at them and commit them. It draws the real phone page with the site's made-up hub in the two sizes App Store Connect needs, 6.9" iPhone (1320 × 2868) and 13" iPad (2064 × 2752), and writes `fastlane/screenshots/en-US/`. Captions and screens are in `assets/phone-shots/store.mjs`. Do it again when a screen in them changes. Never use the Simulator for them.

From `ios/`, with the same `fastlane/.env` as for provisioning:

```sh
export BUNDLE_PATH=vendor/bundle
mise exec -- bundle exec fastlane metadata   # texts, age rating, review notes and screenshots
mise exec -- bundle exec fastlane review     # send this version's build to App Review
```

`metadata` renames the page's version to the project's. To fill in the page before `ios/release` has made the version, add `version:1.0.0`. Fill in the review contact on the website first: Apple refuses the review notes without it, and the lane then stops before the screenshots. If it keeps printing `Server error got 500` while it uploads them, Apple's server failed on one: stop the lane and run it again, it replaces them all.

`review` picks the build with the project's `MARKETING_VERSION` and `CURRENT_PROJECT_VERSION`, so run it on the commit the iOS Publish workflow tagged `ios-<version>`, after TestFlight has processed that build. When Apple approves it, press **Release** in App Store Connect. A first public version is a good time for `ios/release major` (1.0.0).

## Files

| File | What is in it |
|---|---|
| `HagosApp.swift`, `RootView.swift` | The app, the selected hub's screen, the fade behind the status bar, the bar for pages without the bridge, the problem screen |
| `LaunchScreen.storyboard`, `Assets.xcassets` | The launch screen and its track and lamp artwork. The connection screen reuses the storyboard until the page is ready. |
| `AppModel.swift` | The hubs' pages: made when first shown, released when hidden without visibility support or when memory runs low, website data deleted on remove. Tapped links to other sites: from the app's own page in the app that claims them (a PR in the GitHub app), else in Safari's sheet |
| `Notifications.swift`, `NotificationSettings.swift`, `AlertSettings.swift` | Device registration, per-hub controls, sync and taps. The bell shows only for a hub with a push key for this build (`PushClient.canSend`) |
| `Shared/PushMessage.swift`, `HagosNotify/NotificationService.swift` | Shared Keychain keys and local notification decryption |
| `HagosShare/ShareViewController.swift`, `Sharing/Share*.swift` | Share sheet, input resizing, verified hubs and requests |
| `HubStore.swift` | The hubs and the selection, in UserDefaults. One hub per origin |
| `Sharing/HubAddress.swift` | Reads the address `hagos phone` prints; refuses anything else |
| `Sharing/HubProbe.swift` | `GET /api/hub`, the manifest check for older hubs, and what each answer means |
| `HubPage.swift` | One hub's `WKWebView`, with its own `WKWebsiteDataStore`, and the bridge handler. Opens a known hub from the page WebKit saved, and asks the hub beside it. Also sends the `hagos-shell` events, for the demo too |
| `Bridge.swift`, `Navigation.swift` | Which messages the bridge takes, from where, and where a page may go |
| `Shell.swift` | Haptics and the tap on the status bar, for a hub's page and the demo |
| `AddHubView.swift`, `ScanSheet.swift`, `HubsSheet.swift` | Add (paste or QR), and the hub list |
| `DemoHub.swift`, `DemoPage.swift` | The demo hub: the hub's phone page (`phone/index.html` and `phone/diff.js`, copied into the app at build time) with made-up agents, served inside the app at `hagos-demo://demo/`. Reads get fixed answers, changes a note. Its data store is not kept |
| `PrivacyInfo.xcprivacy` (also in `HagosNotify/` and `HagosShare/`) | The privacy manifests: no tracking, no data collected, UserDefaults for the hub list |
| `AppIcon.icon` | The app icon, an Icon Composer file: the track, lamp and glow of `assets/icon.svg` as layers, so iOS 26 draws them in glass and in its dark, clear and tinted looks. Older iOS gets a flat picture of it, which Xcode makes. Open it in Icon Composer (in Xcode's Applications folder) to see each look. `make icons` does not touch it |

The Simulator uses the Mac's network, so with Tailscale on the Mac it should reach `https://<host>.<tailnet>.ts.net:8400`; this is not tested yet (step 1 of the plan). In debug builds Safari's Web Inspector can inspect each hub's page (Develop → Simulator).
