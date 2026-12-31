// swift-tools-version: 6.2
// The Mac app. Hagos is the app and its menu bar part, a companion for the
// watch service. HagosWeb is its window, with a hub's web app in it.
// Build the app bundle with mac/build.sh (make mac), not with swift build
// alone: the microphone and speech need the Info.plist in the bundle.
import PackageDescription

let package = Package(
    name: "HagosMac",
    platforms: [.macOS("26.0")],
    targets: [
        .executableTarget(
            name: "Hagos",
            dependencies: ["HagosWeb"],
            path: "Sources/Hagos",
            swiftSettings: [.swiftLanguageMode(.v5)]
        ),
        .testTarget(
            name: "HagosTests",
            dependencies: ["Hagos"],
            path: "Tests/HagosTests",
            swiftSettings: [.swiftLanguageMode(.v5)]
        ),
        // Shared/ in it, and in its tests, is links to files of the iOS app.
        .target(
            name: "HagosWeb",
            path: "Sources/HagosWeb",
            swiftSettings: sameAsIOS
        ),
        .testTarget(
            name: "HagosWebTests",
            dependencies: ["HagosWeb"],
            path: "Tests/HagosWebTests",
            swiftSettings: sameAsIOS
        ),
    ]
)

/// The Swift settings of ios/Hagos.xcodeproj, as the two share files.
var sameAsIOS: [SwiftSetting] {
    [
        .swiftLanguageMode(.v6),
        .defaultIsolation(MainActor.self),
        .enableUpcomingFeature("MemberImportVisibility"),
        .enableUpcomingFeature("InferIsolatedConformances"),
        .enableUpcomingFeature("NonisolatedNonsendingByDefault"),
    ]
}
