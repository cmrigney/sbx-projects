import SwiftUI

@main
struct SbxProjectsWatchApp: App {
    @State private var model = WatchModel()
    @Environment(\.scenePhase) private var scenePhase

    var body: some Scene {
        WindowGroup {
            HomeView()
                .environment(model)
                .tint(Theme.accent)
                .onChange(of: scenePhase, initial: true) { _, phase in
                    // It stays connected with the wrist down, until the
                    // system puts it in the background.
                    if phase == .active {
                        model.connect()
                    } else if phase == .background {
                        model.disconnect()
                    }
                }
        }
    }
}
