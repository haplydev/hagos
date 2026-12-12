# Plan: an iOS app for more than one hub

Written 2026-12-12. Not built yet. Goal: a small native iOS app that holds the phone app of more than one Hagos hub (say a work Mac and a home Mac), with a switcher between them. What you see in each is the web app the hub serves already, so the screens change with `make install`, not with a new app build.

A **hub** here is one Hagos instance: a machine whose watch service serves the phone app (`hagos phone`). The machines of its own fleet show in its phone app already. The switcher is for hubs that do not know each other.

## Today

- `hagos phone` puts the web app (`phone/index.html`, embedded in the binary) on the tailnet at `https://<host>.<tailnet>.ts.net:8400`. You add it to the home screen. Only your own Tailscale user gets in (`Tailscale-User-Login`, behind the path key).
- Notifications are Web Push, encrypted for the phone (`internal/phone/webpush.go`).
- Two hubs means two icons on the home screen, notifications that look the same, and no one place that says which hub needs you.
- The phone app answers with `X-Frame-Options: DENY`, and each hub is its own origin. So one web page cannot hold the other hubs in frames: the switcher has to live outside the web pages.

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

**Native (Swift, changes rarely):** the list of hubs, the switcher, one web view per hub, APNs and the Notification Service Extension, the screen for "can't reach this hub", outside links in Safari. Later the share sheet and widgets.

**Web (each hub serves it, changes often):** every screen there is now: agents, new work, replies, PRs, loops, issues. Plus a few lines to know it runs in the app.

Each hub serves the web app from its own binary, so the screens always match that hub's API. An older hub shows its older screens, and nothing breaks. Only the bridge between web and native must stay compatible, so it is kept small.

## Hubs and the switcher

**Add a hub.** Scan the QR code `hagos phone` prints (it is the URL), or paste the URL. The app takes only `https://`, keeps scheme, host and port, and drops the rest. Then it calls `GET api/hub` on it (new, below):

- 200: added, with the name the hub gives, shown as plain text and cut to 40 characters. You can rename it in the app (two hubs can both be "mac").
- 403: "This hub belongs to another Tailscale user" (the Guard said no).
- No answer: "Can't reach <host>. Is Tailscale on, on the <tailnet> tailnet?" You can add it anyway; it may be asleep.
- 404: an older Hagos. Added, named after the host. It needs an update for notifications in the app.
- The same origin twice: says so, adds nothing.

With no hubs yet, the app opens on this screen. The list is in the app's shared container (App Group), so the notification extension can read the names. No secrets in it.

**Remove a hub.** The app tells the hub to stop sending to this phone (`POST api/push/remove`, new) and deletes the hub's key. When the hub does not answer, the app keeps it on a list and tries again each time it opens. Until then the hub's pushes show only "Open to see", since the key is gone.

**Switch.** The hub's name in the web header is a button. It calls the bridge, and the app shows a native sheet: the hubs, each with how many agents need you, and Add. A hub keeps its own web view, so going back to it is instant and it is where you left it.

Only the view on screen polls. The app tells the others they are hidden (a bridge event), and the web app stops its timers, as for a hidden tab. Without that, five hubs would poll five Macs every few seconds. iOS may kill a hidden web view to save memory; the app reloads it when you go back (`webViewWebContentProcessDidTerminate`).

**Counts for the hubs not on screen.** The page on screen tells the app its count over the bridge. For the others the app calls `GET api/summary` (new), only while the switcher is open and at most every 30 seconds per hub. Each push also carries that hub's count. The sum is the badge on the app icon.

**Two tailnets.** The Tailscale iOS app is on one tailnet at a time; fast user switching changes which one. A hub on the other tailnet does not answer until you switch. The app cannot see which tailnet is on, so the error for a hub names its tailnet (from the host, `<host>.<tailnet>.ts.net`) and says to switch in Tailscale. Notifications from it still come, since APNs does not go through the tailnet; a tap shows the error until you switch.

Node sharing (share the work Mac into your own tailnet) would make the switch go away. But then you call as your other login, and the Guard lets only the hub's owner in. That needs a list of logins the hub lets in (`phone_logins`, new). See Open questions.

## Notifications

Web Push does not work in a WKWebView. It works only in Safari and in web apps on the home screen (Apple's answer on the developer forums, see Sources). So the app needs APNs.

**Who sends.** Each hub sends straight to APNs. It needs the APNs key (a `.p8` file from your Apple Developer account), its key ID, your team ID and the app's bundle ID. `hagos phone apns <file.p8> --key-id ... --team-id ...` copies the key to `~/.config/hagos/apns.p8` (only you can read it) and writes the IDs to the home config. Run it on each hub. The token for APNs is a JWT signed with ES256, as the VAPID one we sign already. Apple turns down tokens older than an hour and new ones made more often than every 20 minutes, so the hub makes one about every 30 minutes and keeps it. Go's `net/http` speaks HTTP/2 to `api.push.apple.com` by itself. A relay on hagos.dev, so other people need no key, is for an App Store app. Not now.

**Same privacy as today.** Web Push is encrypted for the phone, so the push service cannot read the text. APNs is not, by itself. So:

1. The app makes a random 32-byte key and a random ID for each hub, and keeps them in the Keychain (shared with the extension). It sends both to that hub with the device token: `POST api/push` with `{"apns": {"token", "id", "key", "env"}}`. `env` is `sandbox` for builds from Xcode, `production` for TestFlight.
2. The hub sends `{"aps": {"alert": {"title": "Hagos", "body": "Open to see"}, "mutable-content": 1, "thread-id": "<id>"}, "h": "<id>", "e": "<AES-GCM of title, body, path, count>"}`.
3. The Notification Service Extension finds the hub and its key by `h`, decrypts and shows the real text, with the hub's name as subtitle. If that fails, you see "Open to see" and nothing more.

Apple sees the device token, the random ID and "Open to see". Not the hub's host: that has the machine name and the tailnet name in it, which Web Push does not show today either.

Registering twice (a double tap on the bell, the app opened again) replaces the phone's entry, as `AddSub` does for Web Push now.

`thread-id` (the hub's ID) groups the notifications by hub. A tap opens that hub's web view at the path in the push. Today only the morning summary sends a path. Agent notifications get `#a/<pane>` (the watch has the agent where it notifies), so a tap opens the agent; the home screen app gets that too. The app opens a path only when the result stays on that hub's origin.

**Pause.** The bell in the web app pauses one phone on one hub, by `endpoint`. A phone with the app gets the endpoint `apns:<token>`, so `api/push/pause` stays as it is.

**A new token.** APNs can give the app a new device token. The app then sends it to every hub that had notifications on. A hub that does not answer gets it the next time the app opens. APNs answers 410 for the old token, and the hub drops it, as it drops a Web Push endpoint that is gone.

## The bridge

`window.webkit.messageHandlers.hagos.postMessage({type, ...})` gives a Promise (`WKScriptMessageHandlerWithReply`). The app answers only messages from the main frame, from that hub's origin.

| type | what it does |
|---|---|
| `hello` | answers `{version, hub: {name}, features: [...]}`; the web app turns on what is in `features` |
| `switcher` | shows the switcher |
| `push` | asks iOS for permission (once), registers with this hub, answers `{endpoint}` or an error to show |
| `count` | the number of agents that need you, for the switcher and the badge |
| `haptic` | a light tick, in place of the hidden switch trick |

From the app to the page: a `hagos-shell` event on `window`, with `{visible: true|false}` or `{open: "#a/..."}` (a tap on a notification).

Rules: the web app looks at `features` and never assumes. The app answers a type it does not know with an error, never a crash. Nothing over the bridge gives a page anything of another hub (that is why the app, not the page, sends the push key), runs anything, or opens a URL that is not `http(s)`. Plugin pages (`api/plugins/...`) have the same origin and can call it too. That is fine while the bridge stays this harmless.

Links with `target="_blank"` (GitHub, PRs, a shared app) open in Safari (`SFSafariViewController`). Links on the hub's own origin stay in the view.

## The fast loop

This is why the screens are web:

1. **A new screen without an app build.** The web app comes from the hub. A change to `phone/index.html` is on the phone after `make install`, a watch restart and a pull to refresh.
2. **No build at all while you work on it.** A new home config setting, `phone_dir = "~/dev/github.com/haplydev/hagos/phone"`: the watch service serves the phone app from that folder, read on each request. Save, pull to refresh, see it. Point it at a worktree's `phone/` to try that worktree; one folder at a time. Only the top level of `config.toml` can set it, as the files there run with the whole phone API: a repo's `hagos.toml` or `.hagos.toml` (which agents and PRs change) and `-c` must not. It also goes in `hubOnly` (`internal/config/export.go`): a hub must not send it to its machines in `hub.toml`, where it would point at a folder on the hub's disk. `hagos doctor` says when it is on. When the folder has no `index.html`, the watch says so in its log and serves the app in the binary, so the phone never gets an empty page.
3. **Devtools on the phone.** The app sets `isInspectable` on its web views, so Safari on the Mac (Develop menu) shows the console, network and elements of the page on the phone or in the Simulator.
4. **The Simulator.** It uses the Mac's network, so with Tailscale on the Mac it reaches the hubs, as the Mac's user. Most web work needs no phone. (Check in step 0.)
5. **Tests.** The browser tests in `internal/phone` get a fake bridge (a `window.webkit.messageHandlers.hagos` stub), so the paths for the app are tested in Chrome like the rest.

Native code changes rarely: the list, the switcher, push. Those need Xcode and a build.

## Changes to the hub (Go)

- `GET api/hub`: `{name, host, version, apns}`. `name` is `fleet.LocalName()`. `apns` says whether this hub can send to the app (it has the key), so the web app can say what to set up.
- `GET api/summary`: `{needs, working, done, idle}`, from one Herdr call and the agents of other machines the watch has already (`remoteAgents` keeps them). No git, no `gh`, no calls to other machines. `api/state` builds the whole row of each agent (what it works on, its PR, its review), much more than a count needs.
- `POST api/push` takes `{"apns": {...}}` next to a Web Push subscription. `Sub` gets the APNs fields, and `NotifyURL` sends to both kinds. Callers of `phone.Notify` that know the agent send its path. `POST api/push/remove` drops one phone by its endpoint.
  - A trap: `sendWebPush` says "gone" for an endpoint that is not `https`, and `NotifyURL` then deletes it. So `NotifyURL` must pick APNs or Web Push by the kind of entry before `sendWebPush`, or the first notification deletes the phone. `handlePushSubscribe` also turns down anything without `keys.p256dh`, `keys.auth` and an `https` endpoint, so the APNs form needs its own check. A test: an APNs entry is still there after a notification.
- `phone_dir`, and `hagos phone apns ...` with its config keys. Both only in the top level of `config.toml`, and in `hubOnly`, so `ExportText` does not send them to the machines. `Load` must also reset them after the hub layer (next to `cfg.Pools = nil` in `internal/config/config.go`), so it drops them from `hub.toml`: `hubOnly` alone does not do that. `hagos doctor` checks the key file and the IDs.
- `hagos phone` says "or scan it in the Hagos app" next to the QR code.

The Mac app and Shortcuts that call `api/start` use none of this, so they work as before.

## Changes to the web app

- `const shell = window.webkit?.messageHandlers?.hagos`, and `hello` at start. In the app it acts as on the home screen (`standalone`): swipe back, pull to refresh, the reload button.
- The bell uses the bridge in the app, Web Push elsewhere.
- The hub's name in the header is the switcher button.
- Stop the timers on `{visible: false}`; start them and refresh at once on `true`.
- Open `{open: path}` from a notification.

The web app keeps working in Safari and on the home screen, as now. The iOS app is an extra, not a must.

## The iOS project

- `ios/` next to `mac/`: an Xcode project with synchronized folders (Xcode 16 and newer), so new files do not change the project file. Targets: `Hagos` (the app), `HagosNotify` (the extension), `HagosTests`.
- SwiftUI for the shell, `WKWebView` in a `UIViewRepresentable`. No packages. iOS 26 or newer (Liquid Glass, like the Mac app).
- The team ID and bundle ID go in `ios/Local.xcconfig`, kept out of git, so anyone builds with their own account. `make ios` builds for the Simulator, `make ios-test` runs the tests. Not in `make check` or CI at first: it needs full Xcode, since the iOS SDK is not in the Command Line Tools.
- Push needs a paid Apple Developer account; a free personal team cannot use it. Install from Xcode, or with TestFlight (internal testers need no review).
- Info.plist: `NSCameraUsageDescription`, since the photo button can take a picture, and the app crashes without it when you pick the camera. Photos from the library go through the system picker, which asks for nothing.
- No Swift code shared with the Mac app at first: the app makes three API calls. A shared package if it grows.

## Steps

**0. Spike (1-2 days, needs the phone).** A bare app with one WKWebView on a hub, on a real phone with Tailscale. Check: the Guard lets it in, photos (camera and library), dictation from the keyboard, the keyboard and safe areas, swipe back, `target="_blank"` links, Safari's inspector, the Simulator through the Mac's Tailscale, and with node sharing which login the hub sees. Done when: this file lists what works and what does not.

**1. The shell.** Hub list, add by QR or URL, switcher, one view per hub, offline screen, outside links in Safari, bridge `hello`, `switcher` and `haptic`. Hub: `api/hub`. Web: knows it is in the app, header button, timers stop when hidden. Done when: two hubs on the phone, switching keeps both where they were, and the hidden one does not poll (Safari's inspector shows no requests).

**2. The fast loop.** `phone_dir`, `isInspectable`, the fake bridge in the browser tests. `phone_dir` can come before step 1: it helps the home screen app too. Done when: a save in `phone/` shows on the phone after a pull, with no build.

**3. Notifications.** APNs on the hub (key, JWT, HTTP/2, 410), the encrypted payload, the extension, a tap opens the agent, pause, new tokens, `api/push/remove` when you remove a hub. Done when: needs-you from both hubs comes with the hub's name while the app is closed, a tap opens the agent, and a test shows that the part Apple can read has only "Open to see" and the hub's random ID.

**4. Counts.** `api/summary`, counts in the switcher, the badge on the icon. Done when: the badge is the sum over the hubs and goes down when you answer.

**5. Later, if wanted.** A share sheet extension (start work on a hub you pick, in place of the Shortcut), hubs in the icon's quick actions, a widget or Live Activity for working agents, App Intents for Siri, an App Store build with a push relay. Dictation and the Watch: next section.

## Later: dictation and the Watch

Not in steps 0-4, but the app is built so they fit.

**Dictation.** Today the web app has only the keyboard's dictation. The app can do much more, natively, as the Mac app does (`mac/Sources/Hagos/Dictation.swift`: Apple's `SpeechAnalyzer` with `DictationTranscriber`, on the device; on iOS 26 too):

- **In any text box.** A bridge type `dictate`: the page asks for it from a box (new work, reply), the app listens and sends the text as it comes (`hagos-shell` event `{dictation: {text, final}}`). Words it is not sure of yet are lighter, as on the Mac.
- **From outside the app.** The Action button, a control on the Lock Screen, or Siri ("tell work Mac …", App Intents) opens the app listening, with the hub picked.
- **It knows your words.** The hub gives its repo, agent and branch names and its slash commands (`GET api/words`, new). The app passes them to `AnalysisContext.contextualStrings`, so "eng-123" and "hagos" come out right.
- **Spoken commands**, only when what you said is just the command: "send", "enter", "one", "next agent", "stop".
- **Tidy up.** Turn a ramble into a clean prompt, before it goes, and you see it first. On the phone (Apple's on-device model) or on the hub (the harness): open question.
- **Long talks** with the screen off, for thinking out loud. Needs the audio background mode; check what App Review says before a public build.

**The Watch.** watchOS has no web view, so the Watch part is native, and kept small. Two steps:

1. **Free with step 3: actions on notifications.** iOS shows an iPhone app's notification actions on the Watch too. "Needs you" pushes get Enter, 1, 2, 3, Esc and Reply (text: dictation or scribble on the Watch). The iPhone app runs the action in the background and calls the hub (`api/agents/{pane}/keys` or `prompt`), with the pane from the encrypted part of the push. Enter and 1-3 can approve a permission prompt, so they need an unlocked device (`authenticationRequired`). When the hub does not answer (Tailscale off, other tailnet), the app shows a notification that says so. No Watch app yet.
2. **A Watch app.** The agents that need you on all hubs, the last lines of one, the keys, a reply by dictation, and a complication with the count. We found no Tailscale app for watchOS, so the Watch talks through the phone (WatchConnectivity), and the phone calls the hubs. Away from the phone, the Watch shows what it got last. (Check in that step whether watchOS can reach the tailnet in some other way.)

## Not now

- Native screens for agents or replies on the phone. The web screens are the point. (The Watch has no web view, see above.)
- Tailscale inside the app (tsnet: one node per tailnet, each web view through its own proxy) so two tailnets work at the same time. A big job; only if switching tailnets turns out to hurt.
- Android.

## Open questions

1. Do you have a paid Apple Developer account? Push needs it.
2. Which hubs, and on which tailnets? If one is on another tailnet: switch in Tailscale (works now), or share the node into one tailnet and let the hub take a second login (`phone_logins`, new)?
3. The APNs key on every hub (this plan) is fine for one person. A public app needs a relay. OK to wait with that?
4. iOS 26 as the lowest version?
5. Bundle ID and name: `dev.hagos.ios` (the Mac app is `dev.hagos.mac`), "Hagos"?

## Sources

- Web Push does not work in a WKWebView: Apple on the developer forums, [thread 760767](https://developer.apple.com/forums/thread/760767). Web Push is for web apps on the home screen: [WebKit blog](https://webkit.org/blog/13878/web-push-for-web-apps-on-ios-and-ipados/).
- One Tailscale account is on at a time: [Tailscale docs, fast user switching](https://tailscale.com/docs/features/client/fast-user-switching).
- APNs tokens, "no more than once every 20 minutes and no less than once every 60 minutes": [Establishing a token-based connection to APNs](https://developer.apple.com/documentation/usernotifications/establishing-a-token-based-connection-to-apns).
- Push needs the paid program; a personal team cannot use it: [Apple forums, thread 718388](https://developer.apple.com/forums/thread/718388), and the table in [app capabilities](https://developer.apple.com/support/app-capabilities/).
- Custom words for dictation, on iOS 26 (not watchOS): [AnalysisContext.contextualStrings](https://developer.apple.com/documentation/speech/analysiscontext/contextualstrings).
