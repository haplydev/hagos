import Testing
import UIKit
@testable import Hagos

@MainActor
@Test func appVersionIncludesTheTestFlightBuild() {
    let info = ["CFBundleShortVersionString": "1.12.3", "CFBundleVersion": "1042"]
    #expect(AppVersion.version(in: info) == "1.12.3 (1042)")
    #expect(AppVersion.version(in: ["CFBundleShortVersionString": "1.0", "CFBundleVersion": ""]) == "1.0")
    #expect(AppVersion.version(in: [:]) == "dev")
}

@MainActor
@Test func appIncludesLaunchArtwork() throws {
    let name = try #require(Bundle.main.object(forInfoDictionaryKey: "UILaunchStoryboardName") as? String)
    #expect(name == "LaunchScreen")
    let controller = try #require(UIStoryboard(name: name, bundle: .main).instantiateInitialViewController())
    let mark = try #require(controller.view.subviews.compactMap { $0 as? UIImageView }.first)
    #expect(mark.image?.size == CGSize(width: 296, height: 112))
    #expect(UIColor(named: "LaunchBackground") != nil)
}
