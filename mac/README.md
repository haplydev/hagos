# Hagos for the Mac

One app, `Hagos.app`, in two parts: the menu bar (`Sources/Hagos/`) and a window with a hub's phone app in it (`Sources/HagosWeb/`, a library). What it does for the user is in [docs/local-names-and-phone.md](../docs/local-names-and-phone.md#mac-app).

```sh
make mac          # build it and put it in ~/Applications (restarts it when it runs)
make mac-test     # the Swift tests, with the tests of the files shared with iOS
make release-app  # the release's Hagos.app and Hagos.zip in build/app/, for both CPUs (needs Xcode)
```

A release has the app in `hagos-app_<version>.zip`, and the `hagos-app` cask installs it. `release.sh` builds it, and signs it with the Developer ID and notarizes it when the signing secrets are set (release.yml's app job, on a Mac runner). With the hardened runtime that notarizing needs, the microphone needs the entitlement in `Resources/Hagos.entitlements`. `cask.sh` writes the cask. See [docs/releasing.md](../docs/releasing.md).

`build.sh` and `make mac-test` build with the SDK `sdk.sh` picks. In the macOS 27 SDK, SwiftUI's `@State` is a macro whose plugin comes only with Xcode, so with just the Command Line Tools it takes the newest SDK that can build it (macOS 26). Set `SDKROOT` to choose one yourself.

SwiftUI and AppKit, no other packages. macOS 26 or newer (Liquid Glass, and `DictationTranscriber` for dictation on the Mac).

Hagos is an accessory app (`LSUIElement`), so it is only in the menu bar. `HubsWindow` makes it a normal app, with a Dock icon and menus, while the window is open. The window opens when you open Hagos yourself, but not at login and not with `--menu-bar`, which `build.sh` uses when the window was closed.

## The menu bar

In `Sources/Hagos/`.

| File | What is in it |
|---|---|
| `App.swift` | The app's start, the status item, the panels, the hot keys (`⌥⇧Space`, `⌥⇧A`), the cards under the icon |
| `Store.swift` | Polls the watch service: every 2s while a panel is open, else every 5s. Machines, plan limits and the plans of open workstreams only while a panel is open |
| `Client.swift`, `Models.swift` | The phone app's API, with the Mac key (`~/.local/state/hagos/mac-key`) |
| `PrompterView.swift` | New work |
| `ReplyView.swift` | An agent's terminal, its keys and the reply box |
| `StatusView.swift` | Machines, plan limits (`api/usage`) and agents |
| `WorkstreamView.swift`, `Workstream.swift` | The workstreams in the status panel: the plan and your go, the lead and the pieces |
| `Dictation.swift` | Microphone to text, on the Mac |
| `PromptEditor.swift` | The text box (NSTextView): `⏎` sends, `⇧⏎` new line, dictated words shown lighter until final (typing goes before them) |
| `Panel.swift`, `Theme.swift` | The floating panel (it grows and shrinks with its content, top edge fixed, and the menus' keys do nothing in it), the glass, colors, the mark |

To work on the look without a watch service, run it against a fake API:

```sh
HAGOS_MAC_API=http://127.0.0.1:18399 XDG_STATE_HOME=/tmp/fake-state HAGOS_MAC_SHOW=status .build/debug/Hagos
```

`HAGOS_MAC_API` is the API's address (only 127.0.0.1 or localhost: the app never sends the key off the Mac), `XDG_STATE_HOME` where it reads `hagos/mac-key`, and `HAGOS_MAC_SHOW` opens a panel or the window at start (`status`, `workstream`: the same with the first workstream open, `prompter`, `reply`, `toast`, `window`). `HAGOS_MAC_DEBUG=1` logs each panel's window number, for `screencapture -l`.

## The window

In `Sources/HagosWeb/`. It is the iOS app's Mac twin: a native window around the page each hub serves, with the same bridge ([docs/ios-app-plan.md](../docs/ios-app-plan.md#the-bridge)). It knows nothing about the menu bar part, and does not use the Mac key: that API has no `/api/hub` and no config, so it goes to the hub over Tailscale, as the phone does.

| File | What is in it |
|---|---|
| `Shared/` | Links to the files it shares with iOS, in `ios/Hagos/`, `ios/Sharing/` and `ios/Shared/`: the web view and who may use the bridge (`HubPage.swift`), the list of hubs, the address and the check of a new hub |
| `App.swift` | The window, the Dock icon that comes and goes with it, and the menus |
| `HubsModel.swift` | The hubs and their pages, which one shows, and the size of the page |
| `RootView.swift`, `HubsSheet.swift` | The window's content, and the sheet with the hubs |
| `Shell.swift` | What differs from iOS: links go to `NSWorkspace`, no haptics, the file picker, and the window that says if anyone can see the page |

Change a shared file in `ios/`, with `#if os(iOS)` around what the Mac does not have, and run `make mac-test`. It also runs the tests of the shared files (links to `ios/HagosTests/`), without the Simulator. Then compile the iOS app too. The package has the same Swift settings as the Xcode project (`sameAsIOS` in `Package.swift`).

It has no demo, no QR code to scan and no notifications of its own. The list of hubs is in the defaults of `dev.hagos.mac`, and each hub's sign-in and drafts in `~/Library/WebKit/dev.hagos.mac`.
