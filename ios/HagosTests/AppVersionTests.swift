import Testing
@testable import Hagos

@MainActor
@Test func appVersionIncludesTheTestFlightBuild() {
    let info = ["CFBundleShortVersionString": "1.12.3", "CFBundleVersion": "1042"]
    #expect(AppVersion.version(in: info) == "1.12.3 (1042)")
    #expect(AppVersion.version(in: ["CFBundleShortVersionString": "1.0", "CFBundleVersion": ""]) == "1.0")
    #expect(AppVersion.version(in: [:]) == "dev")
}
