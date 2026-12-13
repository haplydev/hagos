import Foundation
import Testing
@testable import Hagos

/// Stands in for iOS opening a universal link: keeps what was asked and
/// answers when the test says.
@MainActor
private final class FakeOpener {
    var asked: [URL] = []
    private var waiting: [CheckedContinuation<Bool, Never>] = []

    var open: AppModel.OpenInApp { { url in await self.ask(url) } }

    private func ask(_ url: URL) async -> Bool {
        asked.append(url)
        return await withCheckedContinuation { waiting.append($0) }
    }

    func answer(_ opened: Bool) {
        waiting.removeFirst().resume(returning: opened)
    }
}

@MainActor
struct AppModelTests {
    let defaults: UserDefaults
    let work = try! HubAddress.parse("https://work.tail1.ts.net:8400")
    let home = try! HubAddress.parse("https://home.tail2.ts.net:8400")
    let pr = URL(string: "https://github.com/me/app/pull/5")!
    let offline = HubProbe { _ in throw URLError(.notConnectedToInternet) }

    init() {
        let suite = "hagos-tests-\(UUID().uuidString)"
        defaults = UserDefaults(suiteName: suite)!
        defaults.removePersistentDomain(forName: suite)
    }

    private func model(_ opener: FakeOpener) -> (AppModel, HubPage) {
        let model = AppModel(store: HubStore(defaults: defaults), probe: offline, openInApp: opener.open)
        model.add(work, name: "Work", pending: false, legacy: false)
        return (model, model.page(for: model.store.selected!))
    }

    private func settle() async {
        for _ in 0..<20 { await Task.yield() }
    }

    @Test func claimedLinkOpensInItsApp() async {
        let opener = FakeOpener()
        let (model, page) = model(opener)
        model.open(pr, from: page, inApp: true)
        await settle()
        #expect(opener.asked == [pr])
        opener.answer(true)
        await settle()
        #expect(model.safari == nil)
    }

    @Test func unclaimedLinkOpensInSafari() async {
        let opener = FakeOpener()
        let (model, page) = model(opener)
        model.open(pr, from: page, inApp: true)
        await settle()
        opener.answer(false)
        await settle()
        #expect(model.safari?.url == pr)
    }

    @Test func secondTapWhileAskingIsDropped() async {
        let opener = FakeOpener()
        let (model, page) = model(opener)
        model.open(pr, from: page, inApp: true)
        model.open(pr, from: page, inApp: true)
        await settle()
        #expect(opener.asked == [pr])
        opener.answer(false)
        await settle()
        #expect(model.safari?.url == pr)
        // Closed again: the next tap is asked.
        model.safari = nil
        model.open(pr, from: page, inApp: true)
        await settle()
        #expect(opener.asked == [pr, pr])
        opener.answer(true)
        await settle()
        #expect(model.safari == nil)
    }

    @Test func noSheetAfterSwitchingHub() async {
        let opener = FakeOpener()
        let (model, page) = model(opener)
        model.open(pr, from: page, inApp: true)
        await settle()
        model.add(home, name: "Home", pending: false, legacy: false)
        opener.answer(false)
        await settle()
        #expect(model.safari == nil)
    }

    @Test func pluginPageGetsSafariOnly() async {
        let opener = FakeOpener()
        let (model, page) = model(opener)
        model.open(pr, from: page, inApp: false)
        await settle()
        #expect(opener.asked.isEmpty)
        #expect(model.safari?.url == pr)
    }

    @Test func hiddenPageCannotOpen() async {
        let opener = FakeOpener()
        let (model, page) = model(opener)
        model.active = false
        model.open(pr, from: page, inApp: true)
        await settle()
        #expect(opener.asked.isEmpty)
        #expect(model.safari == nil)
    }
}
