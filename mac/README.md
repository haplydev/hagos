# Hagos for the Mac

The menu bar app. What it does for the user is in [docs/local-names-and-phone.md](../docs/local-names-and-phone.md#mac-app).

```sh
make mac          # build Hagos.app and put it in ~/Applications (restarts it if it runs)
make mac-test     # the Swift tests
make release-app  # the release's build/app/Hagos.app and Hagos.zip, for both CPUs (needs Xcode)
```

A release has the app as `hagos-app_<version>.zip`, and the `hagos-app` cask installs it. `release.sh` builds it, and signs it with the Developer ID and notarizes it when the signing secrets are set (release.yml's app job, on a Mac runner). With the hardened runtime that notarizing needs, the microphone needs the entitlement in `Resources/Hagos.entitlements`. `cask.sh` writes the cask. See [docs/releasing.md](../docs/releasing.md).

`build.sh` and `make mac-test` build with the SDK `sdk.sh` picks. In the macOS 27 SDK, SwiftUI's `@State` is a macro whose plugin comes only with Xcode, so with just the Command Line Tools it takes the newest SDK that can build it (macOS 26). Set `SDKROOT` to choose one yourself.

SwiftUI and AppKit, no other packages. macOS 26 or newer (Liquid Glass, and `DictationTranscriber` for dictation on the Mac).

| File | What is in it |
|---|---|
| `App.swift` | The status item, the panels, the hot keys (`⌥⇧Space`, `⌥⇧A`), the cards under the icon |
| `Store.swift` | Polls the watch service: every 2s while a panel is open, else every 5s. Machines, plan limits and the plans of open workstreams only while a panel is open |
| `Client.swift`, `Models.swift` | The phone app's API, with the Mac key (`~/.local/state/hagos/mac-key`) |
| `PrompterView.swift` | New work |
| `ReplyView.swift` | An agent's terminal, its keys and the reply box |
| `StatusView.swift` | Machines, plan limits (`api/usage`) and agents |
| `WorkstreamView.swift`, `Workstream.swift` | The workstreams in the status panel: the plan and your go, the lead and the pieces |
| `Dictation.swift` | Microphone to text, on the Mac |
| `PromptEditor.swift` | The text box (NSTextView): `⏎` sends, `⇧⏎` new line, dictated words shown lighter until final (typing goes before them) |
| `Panel.swift`, `Theme.swift` | The floating panel (it grows and shrinks with its content, top edge fixed), the glass, colors, the mark |

To work on the look without a watch service, run it against a fake API:

```sh
HAGOS_MAC_API=http://127.0.0.1:18399 XDG_STATE_HOME=/tmp/fake-state HAGOS_MAC_SHOW=status .build/debug/Hagos
```

`HAGOS_MAC_API` is the API's address (only 127.0.0.1 or localhost: the app never sends the key off the Mac), `XDG_STATE_HOME` where it reads `hagos/mac-key`, and `HAGOS_MAC_SHOW` opens a panel at start (`status`, `workstream`: the same with the first workstream open, `prompter`, `reply`, `toast`). `HAGOS_MAC_DEBUG=1` logs each panel's window number, for `screencapture -l`.
