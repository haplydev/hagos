import Testing
@testable import Hagos

/// Started from Finder or at login, the app has launchd's PATH. hagos must
/// still find herdr in /opt/homebrew/bin.
@Test func hagosGetsTheInstallFoldersOnPath() {
    let env = HagosCLI.environment(["PATH": "/usr/bin:/bin:/usr/sbin:/sbin", "HOME": "/Users/x"], home: "/Users/x")
    #expect(env["PATH"] == "/usr/bin:/bin:/usr/sbin:/sbin:/Users/x/.local/bin:/opt/homebrew/bin:/usr/local/bin")
    #expect(env["HOME"] == "/Users/x")
}

/// A PATH from a shell keeps its order, and folders are not added twice.
@Test func hagosKeepsAShellPath() {
    let env = HagosCLI.environment(["PATH": "/opt/homebrew/bin:/usr/bin"], home: "/Users/x")
    #expect(env["PATH"] == "/opt/homebrew/bin:/usr/bin:/Users/x/.local/bin:/usr/local/bin")
}

@Test func hagosGetsAPathWhenThereIsNone() {
    #expect(HagosCLI.environment([:], home: "/Users/x")["PATH"] == "/Users/x/.local/bin:/opt/homebrew/bin:/usr/local/bin")
}
