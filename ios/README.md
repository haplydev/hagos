# Hagos for iPhone

One app for more than one hub. What it does for the user is in [docs/local-names-and-phone.md](../docs/local-names-and-phone.md#phone); the plan and what is still to build is in [docs/ios-app-plan.md](../docs/ios-app-plan.md).

```sh
make ios        # build for the Simulator
make ios-test   # the Swift tests, on the Simulator IOS_SIM (default "iPhone 17")
```

Needs full Xcode with an iOS 26 Simulator. Not part of `make check` or CI yet. SwiftUI, UIKit and WebKit, no packages. The project uses synchronized folders: a new file in `Hagos/` or `HagosTests/` is in the build without touching the project file.

## Signing for a phone

The defaults build for the Simulator without a team. For a phone, copy `Config/Local.example.xcconfig` to `Config/Local.xcconfig` (ignored by git) and set your team ID and a bundle ID. A personal team works: this build has no push or shared entitlements. Then open `Hagos.xcodeproj` in Xcode and run it on the phone. Tailscale must be on, with the account of the hub's tailnet.

## Files

| File | What is in it |
|---|---|
| `HagosApp.swift`, `RootView.swift` | The app, the selected hub's screen, the bar for pages without the bridge, the problem screen |
| `AppModel.swift` | The hubs' pages: made when first shown, released when hidden without visibility support or when memory runs low, website data deleted on remove |
| `HubStore.swift` | The hubs and the selection, in UserDefaults. One hub per origin |
| `HubAddress.swift` | Reads the address `hagos phone` prints; refuses anything else |
| `HubProbe.swift` | `GET /api/hub`, the manifest check for older hubs, and what each answer means |
| `HubPage.swift` | One hub's `WKWebView`, with its own `WKWebsiteDataStore`, and the bridge handler |
| `Bridge.swift`, `Navigation.swift` | Which messages the bridge takes, from where, and where a page may go |
| `AddHubView.swift`, `ScanSheet.swift`, `HubsSheet.swift` | Add (paste or QR), and the hub list |

The Simulator uses the Mac's network, so with Tailscale on the Mac it should reach `https://<host>.<tailnet>.ts.net:8400`; this is not tested yet (step 1 of the plan). In debug builds Safari's Web Inspector can inspect each hub's page (Develop → Simulator).
