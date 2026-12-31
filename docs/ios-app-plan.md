# Plan: an iOS app for more than one hub

Written 2026-12-12. One iPhone app (it runs on iPad too) for a work Mac and a home Mac. Switch between them, see which needs you and tap a notification to go straight to the right agent. Each Mac serves its own [phone app](local-names-and-phone.md#phone), so `make install` updates its screens without an iOS release.

A **hub** is one machine whose watch service serves `hagos phone`. Its fleet already shows up inside it. Add each independent hub once, regardless of how many machines it follows.

**First usable version.** Add two hubs, switch, read and reply, even if one hub runs today's Hagos. This works without a push key or a change to who can get in. Test it before taking on notifications, the badge or a hosted service.

**Built so far** (2026-12-12): the first usable version, in `ios/` ([README](../ios/README.md)). Add by QR or paste with the address checks and probe below, the hub list (rename, remove, pending and older hubs), one web view and data store per hub, the native bar for pages without the bridge, the navigation rules, and the bridge with `hello`, `switcher`, `haptic`, `{visible}` and `{scrollToTop}`. On the hub: `GET /api/hub` (outside the node API's mux), and in `phone/src/main.tsx` a floating bar at the bottom in place of the header (the Hubs button with the hub's name, and More), polling that stops while hidden, and no Web Push in the app. Tested in Go, headless Chrome (`shell_browser_test.go`) and Swift unit tests. TestFlight builds go out with fastlane, as in Sillyfie (team `E898QEXY2Z`, `dev.hagos.ios`; see the README). The [native notification controls](local-names-and-phone.md#notifications-on-iphone-and-ipad) now live in the Hubs sheet. Device delivery, `count`, the badge and `phone_dir` still need work or verification. For the App Store (2026-12-20): a demo hub inside the app (`DemoHub.swift`) for App Review and new users, the bell only on hubs with a push key for the app, privacy manifests, [hagos.dev/privacy.html](../site/privacy.html) and the store texts in `ios/fastlane/metadata`.

## Today

- `hagos phone` puts the web app (`phone/index.html`, embedded in the binary) on the tailnet at `https://<host>.<tailnet>.ts.net:8400`. You add it to the home screen. Only your own Tailscale user gets in (`Tailscale-User-Login`, behind the path key).
- The Home Screen app uses Web Push (`internal/phone/webpush.go`). Native builds with the push entitlement use APNs (`internal/phone/apnssend.go`).
- Two hubs means two icons on the home screen, notifications that look the same, and no one place that says which hub needs you.
- Each hub has its own origin and sends `X-Frame-Options: DENY`. The switcher must live outside the pages.

## The shape

```
┌─────────────── iOS app (native, changes rarely) ───────────────┐
│  hub list · switcher · push (APNs) · offline screen · Safari   │
│                                                                │
│    ┌── WKWebView ──┐    ┌── WKWebView ──┐    ┌── WKWebView ──┐ │
│    │ work Mac      │    │ home Mac      │    │ ...           │ │
│    └───────┬───────┘    └───────┬───────┘    └───────┬───────┘ │
│            │   bridge (small, versioned)             │         │
└────────────┼────────────────────┼────────────────────┼─────────┘
             ▼ Tailscale          ▼                    ▼
        work hub:8400        home hub:8400         other hub
        (its own web app)    (its own web app)
```

**Native (Swift)** owns the hub list, navigation, offline screen, APNs, notification extension and share sheet. **Web** owns the agents, replies, new work, PRs, issues, loops and plugin pages. The small bridge between them has to work when either side upgrades first.

## Add a hub

With no hubs the app opens on Add. Scan the QR code `hagos phone` prints or paste its URL. If camera access is denied, paste still works.

1. Accept the address `hagos phone` prints, `https://<host>.<tailnet>.ts.net:8400`, with an optional trailing slash. Parse it once. Check DNS labels, scheme and port. Reject credentials, other paths, queries and fragments. Lowercase the host. Save each origin only once, even if two scans finish together.
2. Show the full address for confirmation. A display name can be misleading. Use system TLS checks, a short timeout and no redirects for native requests, including registration. The app sends no identity header or path key. [Tailscale Serve supplies the login](https://tailscale.com/docs/features/tailscale-serve#identity-headers) and forwards to the keyed path configured by `hagos phone`.
3. Probe `GET /api/hub`. The new endpoint returns a small JSON object such as the one below. Use `fleet.LocalName()` as the suggested name, plain text up to 40 characters, with the host as a fallback. Allow a local rename. Show the host alongside the name in the list. Always build requests from the confirmed origin.

```json
{"app":"hagos","name":"work","version":"dev","features":["apns-v1"],"apnsHubID":"71a0d19fa23db2269bffa9ba9b5b3acaa43fc1929a121c219148a874e1434b61","apns":{"sandbox":"dev.hagos.ios"}}
```

Features say what the hub supports. The optional `apns` map lists configured environments and their app bundle IDs. When the hub supports native notifications, `apnsHubID` is a stable, random 64-character hex string. It lets the app recognize two addresses for the same hub before enabling a second subscription. Use `version` for diagnostics. Ignore unknown features. Recheck on reconnect so an upgrade or rollback takes effect.

A hub that has answered before does not make you wait for the probe. Its page opens at once from WebKit's cache, and the probe runs beside it. When the hub has another version than the page, the app loads the new page, or at the next launch when you already use this one. The table is for a hub without a saved page. For a known hub with one, a timeout or no route leaves the page as it is, and the page says that it cannot reach the hub.

| Probe result | What the phone does |
|---|---|
| 200 with valid Hagos JSON | Open the hub. Offer push only when the app and hub agree on environment and bundle ID. |
| 404 | Check `/manifest.webmanifest` for the existing Hagos manifest before offering to open an older hub. It has no native push or summary. A 404 by itself could be a broken Serve target. |
| 403 | Show “Access denied. Check your Tailscale account and run hagos doctor on the hub.” The Guard can also fail when it cannot establish the owner. |
| Asleep, timeout or no route | Offer to save as pending. Show the host, Retry and Hubs. Verify on reconnect before loading a page or sending registration data. |
| Bad certificate, redirect, wrong app or malformed reply | Stop. Show the address and ask for a fresh `hagos phone` URL. Never bypass TLS. |

**Two tailnets.** [Only one account is active at a time](https://tailscale.com/docs/features/client/fast-user-switching). Show the tailnet from the host as a hint. On return from Tailscale, retry the selected hub. APNs can still deliver an alert from the other hub. A tap waits on that hub's offline screen. Sharing a node can give the Guard a different login. Keep access owner-only in the first release. Allowing a second login would grant the whole phone API, including starting and destroying work.

## Switch, leave and return

- The hub button at the bottom opens **Hubs** during launch and on the dashboard. A finished page without its own switcher (an older hub or a plugin) gets a native top bar. A temporary startup failure without a saved page gets one automatic retry. The failure screen offers **Try again** and **Hubs**. The sheet has Add, Rename, Remove and a row for each hub showing its name, address, reachability and last known count. Remember the last selection. Removing it selects another hub or shows Add.
- Create views on first use. Give each hub its own persistent [`WKWebsiteDataStore(forIdentifier:)`](https://developer.apple.com/documentation/webkit/wkwebsitedatastore) with a local UUID. Drafts, history and cookies stay separate. Keep recent views warm. On memory pressure release hidden views first. On `webViewWebContentProcessDidTerminate` reload only when selected, restoring a safe route. Keep text drafts in local storage. Warn before deliberately closing a page with unsent photos. A process kill can still lose those photos.
- Only the selected page in the foreground polls. Combine native visibility, sent at handshake and on changes, with `document.visibilityState`. Gate startup, `online`, `refresh`, `schedule`, `pollScreen`, delayed refreshes, issue counts and the bell timer in `phone/src/`. Cancel pending reads on hide. A late result must not restart a timer. Resume once with an immediate refresh. Release a hidden page if it lacks visibility support, including an older page or a plugin. Restore it on selection.
- Switching or losing connectivity must never replay a start, reply, key press or destroy. If the answer was lost, show “Check the hub before trying again” and refresh state. Keep drafts with the original hub and agent.
- Removing a hub stops its view, detaches handlers, clears its badge contribution and delivered notifications, then deletes its data store after releasing the view. Retry failed cleanup by UUID. Re-adding the same address gets a new UUID. Push cleanup works even offline (below).

## The bridge

The page calls `window.webkit?.messageHandlers?.hagos?.postMessage({type, ...})` and gets a Promise via [`WKScriptMessageHandlerWithReply`](https://developer.apple.com/documentation/webkit/wkscriptmessagehandlerwithreply). Once the dashboard has mounted and its listeners are installed, the page sends `hello` with its bridge version and features, including visibility support. The app can then uncover the dashboard while its data loads. A visibility event received while waiting for the reply takes precedence over the reply's initial value. Use only features both sides advertise.

| Message | Result |
|---|---|
| `hello` | `{version: 1, features, visible, hub: {name}}` and this hub's bell state when supported |
| `switcher` | Show the native sheet. Return no hub list or selection. |
| `push` (proposed) | The native Hubs sheet already offers the bell. A future shortcut could open it from the web page. |
| `count` | Update this hub's summary from a successful state refresh. |
| `haptic` | What you feel, in place of the hidden switch trick. `kind` is `selection` (the choice moved), `impact` (a light tick), `success` or `error`. No `kind`, or one the app does not know, is the light tick. An older app ignores `kind`, so it has no feature of its own. |

The app sends `hagos-shell` events with `{visible}` and `{scrollToTop: true}`. Proposed: `{open: "#a/..."}` and an updated bell state. Pass data as structured arguments, never as text spliced into JavaScript. Load a plugin destination as a page. An agent tap on a plugin page first returns to the app root.

The features are `switcher`, `visibility`, `haptic` and `scroll-to-top`. The demo has no `visibility`. [The window of the Mac app](../mac/README.md#the-window) has the same bridge, with only `switcher` and `visibility`.

### A tap on the status bar

The app sends `{scrollToTop: true}` when you tap the status bar, and the page scrolls what is on screen to its top. Only a page that said `scroll-to-top` in `hello` gets it, while it is on screen with no sheet of the app over it. A plugin page or an older page keeps WebKit's own way: the tap scrolls the document. The hub's page does what the event says, but does not say `scroll-to-top` yet: that waits for a test on an iPhone.

The web view's own `scrollViewShouldScrollToTop` is no use here:

- UIKit gives the tap to one scroll view, and does nothing [when that one is at its top](https://developer.apple.com/documentation/uikit/uiscrollview/scrollstotop). Scrolling inside the page leaves the outer view at its top. WebKit can move the whole page up for the keyboard. Apple does not say if the delegate is asked when the view is at its top.
- Each part of the page that scrolls has its own scroll view, but [WebKit sets `scrollsToTop = NO` on it](https://github.com/WebKit/WebKit/blob/main/Source/WebKit/UIProcess/RemoteLayerTree/ios/ScrollingTreeScrollingNodeDelegateIOS.mm).

So `StatusBarTap` (`Shell.swift`) is a scroll view behind the web view, as big as it, and a little below its own top. While the page wants the tap, it is the only one with `scrollsToTop`: on an iPhone, two means that none gets it. Its delegate sends the event and answers no. It is all public API, and the web view covers it, so it gets no touches. [Cordova's status bar plugin](https://github.com/apache/cordova-plugin-statusbar/blob/master/src/ios/CDVStatusBar.m) does the same. Another app found on an iPhone 15 Pro that [a view of 1 point in the corner is never asked](https://github.com/austind9999/allclear/pull/2), but one as wide as the screen is. It also found that the Simulator never sends the tap. Not tried in Hagos on a phone yet: see [the steps](../ios/README.md#verify-haptics-and-the-status-bar-on-a-device).

### Who may use it

- When WebKit commits a new main document in a view, enable the bridge only if that document loaded from the hub root (`/`). A plugin page can run scripts in the main frame on the same origin. Changing the address with `history.replaceState` must never give it the bridge.
- For each message, require the main frame and check its [origin](https://developer.apple.com/documentation/webkit/wkframeinfo/securityorigin) against the hub's scheme, host and port. Require the [sending frame's request URL](https://developer.apple.com/documentation/webkit/wkframeinfo/request) to have exactly the root path (`message.frameInfo.request.url?.path(percentEncoded: true) == "/"`). An agent link like `/#a/w12%3Ap34` still has path `/`.
- When you go back from a plugin page, WebKit can show the phone page from memory, without a new `hello`. The app then reloads it, so it always has the bridge.
- Plugins share the app's web API access, so treat every message as untrusted. Only the active phone page can request UI. Reject unknown message types, oversized or malformed bodies and invalid counts. Settle each request once. Ignore late callbacks after navigation, switching or removal. The bridge grants no general HTTP, file or script access. Only the native app chooses the hub and confirms changes to notifications.
- Check top-level navigations, redirects and new windows (`targetFrame == nil`). Keep the phone and its plugin pages on their own origin. Send user-tapped external HTTP(S) links, including `target="_blank"` links to PRs and shared apps, to the app that claims them as a universal link (a PR in the GitHub app), else to `SFSafariViewController`. Only links from the main frame of the app's own page (the page the bridge trusts) may open another app: a script can fake a tap with `a.click()`, so plugin pages and frames always get `SFSafariViewController`. Block unsolicited external navigation and other schemes. Never attach a bridge to an external page.
- On a compatible handshake enable the swipe back, reload button and pull to refresh. In the shell skip Web Push setup, even when native push is unavailable. A missing, rejected or timed-out handshake must leave the web app usable. Safari and the Home Screen keep their current startup and bell.

## Notifications

[Web Push is unavailable in WKWebView](https://developer.apple.com/forums/thread/760767). Keep [Home Screen Web Push](https://webkit.org/blog/13878/web-push-for-web-apps-on-ios-and-ipados/) working independently. Someone who turns on both will get both. Show how to pause the old bell when moving over.

### Turn it on

One person runs the app and owns the hubs. Each trusted hub sends directly to Apple. A hub with the signing key can send alerts as this app. Prefer a [topic-specific key](https://developer.apple.com/documentation/usernotifications/establishing-a-token-based-connection-to-apns) limited to this app and environment. A public build needs a different arrangement, such as a relay on hagos.dev. Until then the app shows the bell only on hubs that have a key for it, so a store user without one sees no dead end.

Run this command once per environment on each hub.

```sh
hagos phone apns --env sandbox --key-id KEY_ID --team-id TEAM_ID --bundle-id dev.hagos.ios AuthKey.p8
```

Validate the IDs and parse the P-256 private key before replacing anything. Keep the key and IDs together in a private file per environment under `~/.config/hagos/` (0600, atomic replacement). This keeps them out of repo settings, config exports and fleet sync. On rotation reload credentials and retire the old connections. Provide `hagos phone apns off --env sandbox` to stop sending and remove that credential. Keep `hagos phone off` for taking the app off the tailnet. Explain that turning off Serve alone cannot revoke a push subscription.

The app matches its signed [`aps-environment`](https://developer.apple.com/documentation/bundleresources/entitlements/aps-environment) to the hub. Use `sandbox` for `development` and `production` for distribution, including TestFlight. Check the signed build in the release test. Show setup help for a missing match.

iOS permission is app-wide. **Opt in separately on each hub** from a native confirmation showing its address. Ask iOS only after the first tap. If denied, offer Settings. Recheck on foreground. [Register with APNs on every launch](https://developer.apple.com/documentation/usernotifications/registering-your-app-with-apns) with push enabled and handle later token callbacks. Keep the device token in memory only. Send each new token to every opted-in hub, including paused ones. A failure leaves that hub pending, with Retry. A cold launch revalidates registrations even if Apple returns the previous token. Returning to the foreground retries pending changes and removals.

### One registration per phone and hub

The app creates a random registration UUID and a random 32-byte key per hub. Save them before sending. The shared Keychain item holds both the key and the local hub name. Use the same lowercase UUID string throughout. Native code alone sends the token and key over HTTPS. The same device token can identify this installation to both hubs. Never expose it as a pause endpoint to JavaScript.

| New JSON POST | Request and result |
|---|---|
| `/api/push/apns` | `{id, revision, token, key, env, bundleID, events, paused?}`. Each revision includes all choices (`blocked`, `done`, `review`, `other`) and the optional RFC 3339 pause. Omitting the pause resumes. Return `{"ok": true}`. |
| `/api/push/apns/remove` | `{id}`. Removing an absent registration succeeds. Never remove by token alone. |

- **Retry or rotate.** Serialize changes per hub. Persist a higher revision for each new registration and reuse it for an identical retry. Ignore stale updates and reject conflicting data at the same revision. Replace the token in place and keep the pause, including “until I turn them on”. Retry only the latest pending state on reconnect. When a reinstall registers the same environment, bundle ID and token, retire the old ID in the same write.
- **Turn off or remove offline.** Turning off this bell or removing its hub retires the ID locally first. Delete the key immediately and keep only the old origin and ID for cleanup. Retry on launch or reconnect with backoff. The hub retains a record of retired IDs without secrets so a late registration cannot revive one. A new opt-in gets a new ID and key. An in-flight alert can still show “Open to see”.
- **Store separately.** Use `apns.json` in the hub's state directory (0600). Older binaries can still read and rewrite `web-push.json`. `sendWebPush` even treats a non-HTTPS endpoint as gone. Leave `Sub`, `GET/POST /api/push` and `/api/push/pause` alone. Guard APNs read-modify-write with a file lock and atomic replacement. `hagos notify` and watch are different processes. Report corrupt state instead of overwriting it. Release the lock before network calls.

### What leaves the hub

```json
{"aps":{"alert":{"title":"Hagos","body":"Open to see"},"mutable-content":1,"thread-id":"<id>"},"v":1,"h":"<id>","e":"<sealed data>"}
```

- Encrypt UTF-8 JSON containing title, body and optional path and summary with AES-256-GCM. Authenticate the exact UTF-8 string `hagos:1:<id>` as additional data. `e` is unpadded base64url of a fresh random 12-byte nonce, ciphertext and 16-byte tag in [CryptoKit order](https://developer.apple.com/documentation/cryptokit/aes/gcm/sealedbox/combined). Apple sees the envelope, token, topic, timing and size. The hub name, tailnet, count and agent text stay inside the encryption or on the phone.
- Measure the **final JSON** against [APNs' 4096-byte limit](https://developer.apple.com/documentation/usernotifications/sending-notification-requests-to-apns). In a Go-to-CryptoKit check, a 3000-byte ASCII body (allowed by `pluginpage.go`) with a Unicode title, remote pane path and summary made a 4403-byte envelope. Shorten text at character boundaries and recheck. Drop an oversized path whole. Fall back to a small encrypted notice, never plaintext. Keep Web Push sizing independent.
- Give the app and `HagosNotify` a shared Keychain access group for keys ([after first unlock, this device only](https://developer.apple.com/documentation/security/ksecattraccessibleafterfirstunlockthisdeviceonly)). The local name is in Keychain alongside the key. Counts would need an App Group. The [notification service extension](https://developer.apple.com/documentation/usernotifications/modifying-content-in-newly-delivered-notifications) decrypts locally, adds the local name as subtitle and completes exactly once. On timeout, missing key, removed ID, unknown version or failed authentication return the generic alert. No network call. Respect notification preview settings.

### Delivery and failures

- Have `phone.NotifyURL` start APNs and Web Push independently, before the current early return for no Web Push subscriptions. Neither VAPID failure nor a slow browser endpoint can block APNs. Include both in `WaitForPushes`. Use bounded concurrency and timeouts.
- Use a reusable HTTP/2 client per environment and signing key. POST `/3/device/<hex token>` only to `api.sandbox.push.apple.com` or `api.push.apple.com` over TLS, without redirects. Send `apns-topic` for the app, `apns-push-type: alert`, a short expiry and bearer JWT (ES256, `kid`, `iss`, `iat`). Share one JWT across simultaneous sends and refresh after about 30 minutes.
- Handle [APNs responses](https://developer.apple.com/documentation/usernotifications/handling-notification-responses-from-apns) by status and reason. On 410, suspend the matching registration. Check the ID, token, topic, environment, revision and invalidation time (milliseconds since epoch) so a late response cannot disable a newer registration. Preserve the pause for re-registration. For a bad token or topic, suspend that delivery and show how to check the build and hub settings. Fix provider errors without deleting phones. Back off a phone for one minute on `TooManyRequests`. A provider token limit applies to the connection and leaves device subscriptions alone. Discard rejected cached provider tokens and retry an expired token once. Drop short-lived alerts on 5xx or timeout. Never log request URLs containing tokens, keys, JWTs or message contents.

### Tap an alert

Carry the actual pane from `watch.go`. For a remote agent use `ra.Pane + "@" + st.Machine.Name`, as in `internal/phone/remote.go`. Encode the whole value once, e.g. `#a/w12%3Ap34%40vm-1`. Keep the separate name for `hagos go` on the Mac. When a notice has neither a visible agent nor a plugin page, open that hub's home page.

`RemoteNotifier.Tick` uses a single `Phone` callback carrying the event and pane. The Mac alert and plugin event are separate, so a phone gets one alert both away and present.

On a tap, look up the key by `h` and verify and decrypt the envelope again in the app, even on cold start. Select the matching hub and wait for its view to be ready. Keep a pending destination tied to that hub through a tailnet switch. Cancel it if the user switches away. If the ID is gone or authentication fails, show Hubs. A tap only navigates.

Accept only the app root, an agent fragment with one valid encoded pane, or an existing relative `api/plugins/<plugin>/...` page like the digest. Resolve from the confirmed root, including when a plugin is open. Reject absolute and scheme-relative URLs, traversal, encoded separators and malformed escapes. Check the resolved origin again. If the agent or page is gone, show the hub home with a short explanation. Apply the same route checks to `phone/sw.js` before focusing, navigating or opening a window.

## Counts and the badge

**What counts.** Match the page title in `phone/src/main.tsx`. Count `blocked` agents, including a blocked main checkout. Exclude review tabs. A completed agent, an unread loop and an unknown status add nothing. This is a sum per hub. If two hubs follow the same machine it can appear twice.

**One snapshot.** Add `GET /api/summary` returning `{needs, asOf, partial}`. Use a hub timestamp in UTC. Compute it once from the watch loop's local agents and `reviewTabs` plus `fw.Snapshot()` (online machines with a node API or tunnel, excluding `RemoteAgent.Review`). Publish it through `phone.Deps`. No extra Herdr, git, `gh` or machine calls. `remoteAgents()` starts background fetches when its cache is old. Calling it here would wake every machine just to open the switcher.

- If there is no local snapshot or it has reached `lookStale`, return 503. Flag a stale remote or `HerdrDown` as partial. Keep the last good value with its age, or show “—” if unknown. A successful empty snapshot clears the count.
- Include the same optional summary in `/api/state` for the active page and in encrypted alerts when available. Build it before sending that tick's alerts. Other processes such as `hagos notify` may omit it. The switcher refreshes other capable hubs only while open, at most once per 30 seconds per hub. Coalesce requests, bound concurrency and let fast hubs answer first.
- [APNs can drop or reorder alerts](https://developer.apple.com/documentation/usernotifications/sending-notification-requests-to-apns). Replace a hub's absolute count only with a newer complete snapshot. Compare times within that hub. Reconcile missed alerts on foreground and when the switcher opens. Never increment for a push or decrement for a tap.
- Update counts in the App Group under a cross-process lock. Ignore removed registrations. The extension sets the badge on the modified notification to the sum of last known counts, including zero. Concurrent deliveries, pauses and unreachable hubs can leave the icon stale. The app recomputes on foreground, refresh and removal. No background polling.

## Changes to the hub and development loop

- In `internal/phone/server.go` keep new routes behind the path key and `Guard` with its JSON-only POST check. Bound request bodies. Keep them out of the shared `rm.Mux()` that `phone.go` hands to the node API under `/v1/phone/`. Test that the node API, hooks and unkeyed local requests cannot register a phone. Keep the existing Mac key, Shortcuts `/api/start`, plugin pages and Web Push routes working.
- Teach `parseArgs` in `main.go` to pass `phone apns` options through to its own parser. Keep `hagos phone [off]` and its QR format. Mention scanning in the app. Update help, completion, [phone docs](local-names-and-phone.md#phone) and [storage docs](storage.md) when the commands land. Have `hagos doctor` check credential permissions, environment and IDs without printing secrets.
- Normally `make install` updates the embedded `phone/index.html` and restarts watch. For development allow `phone_dir = "~/dev/github.com/haplydev/hagos/phone"`. Read just `index.html` on each request through `os.OpenRoot`. Keep the other embedded assets and service worker. Never expose a directory listing. Log a missing, empty or unreadable file and fall back to the embedded page.
- Anyone who can edit that page can use the whole phone API. Use a trusted checkout, show the override in `hagos doctor` and turn it off when done. Only allow `phone_dir` at the top level of the hub's own `config.toml`. Reject it in repo tables, repo files and `-c` (`notPerWorktree`). Exclude it in `hubOnly` for `ExportText` **and** clear it after the `hub.toml` layer in `Load`. Check the exported repo tables too.

## The iOS project

- Add `ios/` beside `mac/`, with a SwiftUI shell and `WKWebView` in `UIViewRepresentable`. Use synchronized folders, no packages and an initial iOS 26 target. Share the envelope decoder and route validation between app and extension.
- Start with `Hagos` and `HagosTests`. The share sheet and app have a dedicated Keychain group for the verified hub list even in builds without push. For the push build embed `HagosNotify`, enable Push Notifications on the app and match App Group and Keychain groups on both targets. [Push needs a paid team](https://developer.apple.com/forums/thread/718388).
- Check in an example configuration. Keep team and bundle IDs in ignored `ios/Local.xcconfig` with Simulator defaults. Set `NSCameraUsageDescription` for QR and photo capture. Enable `isInspectable` only in debug builds.
- Propose `make ios` and `make ios-test` for the Simulator with full Xcode. Keep Go and Chrome tests in `make check`. Run the iOS tests separately until CI has the SDK.

## Steps and acceptance tests

1. **Spike on a real phone** (1–2 days). Try a single view and a native request over Tailscale. Record the device, OS, build and results here. Test the Guard, switching accounts, QR, camera denial, photo picker, keyboard dictation, safe areas, swipe back, external links and Safari inspection. Check separately whether the Simulator reaches the hub through the Mac's Tailscale.
2. **Ship the shell independently.** Add discovery, the switcher and bridge. Test invalid and duplicate URLs, redirects, 403, legacy 404 and pending hubs. In WebKit, accept `hello` at `/` and `/#a/w12%3Ap34`. Reject it from a top-level `/api/plugins/…` page on the same hub, even after it changes the address to `/` with `history.replaceState`. Also test a subframe, a wrong port and a late reply from a previous page. Stub the bridge before page startup in `internal/phone/screen_browser_test.go`. Hide mid-request and check for no further polls, then one refresh on resume. On the phone, switch rapidly between two hubs, one old, with identical pane names and different drafts. Test a killed view, an offline launch, VoiceOver and large text. Check the existing Home Screen app without the bridge.
3. **Fast loop.** Save the web page and pull to refresh without rebuilding. Test the config layers, export, missing file, directory traversal and escaping symlinks. This step can land independently.
4. **Notifications.** Sign the app and extension with the planned team and bundle IDs. First check that the phone decrypts a sandbox alert. Use an HTTP/2 test server and fake clock in Go. Cover both environments, JWT reuse, concurrent registration, pause through token changes, a late 410, 429, 5xx, failed writes, offline removal and re-add. Test Web Push alone, APNs alone and both. Share an encryption fixture between Go and Swift, including tampering, wrong ID, Unicode and oversized messages. Assert the cleartext envelope has only the allowed fields.
5. **Device delivery.** With the app closed, get a named alert from each hub. Test cold and warm taps for local and remote panes, a digest, a gone agent and a hub on the other tailnet. Check foreground presentation, denied permission, locked phone, extension timeout, pause and removal. Repeat for TestFlight before distributing it.
6. **Counts.** Verify the summary triggers no remote fetch. Compare with the web header for review tabs, blocked main checkouts and remote agents. Two hubs with 2 and 1 blocked agents give 3. Answer two on one hub, then deliver its old push twice. The badge stays at 1. Remove the other hub and it clears. Cover partial, unknown and stale counts.

The [share extension](local-names-and-phone.md#phone) starts work from images, text and links. It asks the selected hub for repo choices with `POST /api/route` and submits the confirmed repo, text and any images with `POST /api/start`.

Later options include quick actions, App Intents, a widget or Live Activity and an App Store build with a relay.

## Later: dictation and the Watch

**Dictation.** Today the phone uses keyboard dictation. Try the on-device approach from `mac/Sources/Hagos/Dictation.swift` (`SpeechAnalyzer` and `DictationTranscriber`). Check language support and model availability first. Keep keyboard dictation as a fallback.

- **In a text box.** A `dictate` bridge request opens native recording controls. Ask for microphone access on first use. Show provisional words in a lighter style. Bind the session to a hub, document and text box. Stop on switch, navigation or backgrounding. Never send a late transcript to the next hub.
- **From outside the app.** The Action button, Lock Screen or Siri could open a draft on a chosen hub.
- **Custom vocabulary.** A future `GET /api/words` supplies that hub's repo, branch and agent names and slash commands for [`AnalysisContext.contextualStrings`](https://developer.apple.com/documentation/speech/analysiscontext/contextualstrings).
- **Before sending.** Let the user review any cleanup of a rambling prompt. Explore spoken commands separately, with confirmation for sending and approving. Long recordings with the screen off need their own privacy and background-mode review.

**Apple Watch.** First test how mirrored notifications display the hub name and what [actions fit](https://developer.apple.com/documentation/usernotifications/unnotificationcategory/actions). Start with opening the right agent. Enter or a digit can approve a different prompt by the time an alert arrives. An unlocked device alone cannot prevent this. Defer direct replies and keys until the hub can verify a single-use action against the same agent and pending prompt. Reject stale or repeated actions. Never queue approvals while offline.

A later native Watch app could show agents that need you, their last lines and a complication with the count. Test WatchConnectivity through the paired phone before depending on direct tailnet access. Mark cached results with their age.

## Not now

- Native screens for agents or replies on the phone.
- Running Tailscale inside the app to reach two tailnets simultaneously. Revisit only if account switching proves painful.
- Android.

## Open questions

1. Which two hubs and tailnets should the first device test cover? Is iOS 26 a suitable minimum for the phones in use? (2026-12-13: no, the minimum is now iOS 17.5, for an iPad from 2018 that stops at iPadOS 17.7. The hub's page needs Safari 17.5 for `light-dark()`.)
2. ~~Which paid Apple Developer team and bundle ID should sign the app?~~ Sillyfie's team (`E898QEXY2Z`) and `dev.hagos.ios` (2026-12-12).
3. Can each hub be trusted with a key for that app, or does one need to wait for a relay? The switcher works either way.
