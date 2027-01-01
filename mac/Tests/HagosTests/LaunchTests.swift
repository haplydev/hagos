import AppKit
import Testing
@testable import Hagos

/// The event macOS starts an app with. At login it says so.
private func start(atLogin: Bool) -> NSAppleEventDescriptor {
    let event = NSAppleEventDescriptor(
        eventClass: AEEventClass(kCoreEventClass), eventID: AEEventID(kAEOpenApplication), targetDescriptor: nil,
        returnID: AEReturnID(kAutoGenerateReturnID), transactionID: AETransactionID(kAnyTransactionID))
    if atLogin {
        event.setParam(NSAppleEventDescriptor(enumCode: OSType(keyAELaunchedAsLogInItem)), forKeyword: AEKeyword(keyAEPropData))
    }
    return event
}

@Test func theWindowOpensWhenYouOpenHagos() {
    #expect(Launch.opensWindow(["Hagos"], event: start(atLogin: false)))
    #expect(Launch.opensWindow(["Hagos"], event: nil))
}

@Test func theWindowStaysClosedAtLoginAndWithMenuBar() {
    #expect(!Launch.opensWindow(["Hagos"], event: start(atLogin: true)))
    #expect(!Launch.opensWindow(["Hagos", "--menu-bar"], event: start(atLogin: false)))
}
