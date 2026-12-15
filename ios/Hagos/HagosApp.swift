import SwiftUI

@main
struct HagosApp: App {
    @UIApplicationDelegateAdaptor(AppDelegate.self) private var delegate
    @Environment(\.scenePhase) private var scenePhase

    var body: some Scene {
        WindowGroup {
            RootView()
                .environment(delegate.model)
                .task { await delegate.model.notifications.refresh() }
        }
        .onChange(of: scenePhase) { _, phase in
            delegate.model.active = phase == .active
        }
    }
}
