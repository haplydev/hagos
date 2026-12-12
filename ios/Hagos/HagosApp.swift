import SwiftUI

@main
struct HagosApp: App {
    @State private var model = AppModel(store: HubStore())
    @Environment(\.scenePhase) private var scenePhase

    var body: some Scene {
        WindowGroup {
            RootView()
                .environment(model)
        }
        .onChange(of: scenePhase) { _, phase in
            model.active = phase == .active
        }
    }
}
