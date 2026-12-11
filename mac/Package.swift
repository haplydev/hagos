// swift-tools-version: 6.0
// The Hagos Mac app: a menu bar companion for the watch service. Build the
// app bundle with mac/build.sh (make mac), not with swift build alone: the
// microphone and speech need the Info.plist in the bundle.
import PackageDescription

let package = Package(
    name: "HagosMac",
    platforms: [.macOS("26.0")],
    targets: [
        .executableTarget(
            name: "Hagos",
            path: "Sources/Hagos",
            swiftSettings: [.swiftLanguageMode(.v5)]
        ),
        .testTarget(
            name: "HagosTests",
            dependencies: ["Hagos"],
            path: "Tests/HagosTests",
            swiftSettings: [.swiftLanguageMode(.v5)]
        ),
    ]
)
