import AppKit
import Darwin

/// The terminal app that shows Herdr, found from the herdr client up
/// through its parent processes.
enum Terminal {
    struct Proc: Equatable {
        var ppid: Int32
        var path: String
    }

    struct App: Equatable {
        var pid: Int32
        var bundleID: String
    }

    /// The terminal of the first herdr process that has one. The herdr
    /// server and herdr agent start have none: launchd and hagos are above
    /// them. A terminal that runs its shells in a helper outside its bundle
    /// (Rex) is found by its bundle ID in the helper's path, as in
    /// ~/Library/Application Support/com.superlogical.rex/RexServer/….
    static func pick(_ procs: [Int32: Proc], apps: [App]) -> App? {
        for (_, herdr) in procs.sorted(by: { $0.key < $1.key }) where (herdr.path as NSString).lastPathComponent == "herdr" {
            var pid = herdr.ppid
            var seen = Set<Int32>()
            while pid > 1, seen.insert(pid).inserted {
                if let app = apps.first(where: { $0.pid == pid }) { return app }
                guard let p = procs[pid] else { break }
                if let app = apps.first(where: { !$0.bundleID.isEmpty && p.path.contains("/\($0.bundleID)/") }) { return app }
                pid = p.ppid
            }
        }
        return nil
    }

    @MainActor static func activate() {
        let running = NSWorkspace.shared.runningApplications.filter { $0.activationPolicy == .regular }
        let apps = running.map { App(pid: $0.processIdentifier, bundleID: $0.bundleIdentifier ?? "") }
        guard let found = pick(processes(), apps: apps),
              let app = running.first(where: { $0.processIdentifier == found.pid }) else { return }
        app.activate(from: .current, options: [])
    }

    private static func processes() -> [Int32: Proc] {
        let n = proc_listallpids(nil, 0)
        guard n > 0 else { return [:] }
        var pids = [Int32](repeating: 0, count: Int(n) + 64) // room for ones that start meanwhile
        let got = proc_listallpids(&pids, Int32(pids.count * MemoryLayout<Int32>.size))
        guard got > 0 else { return [:] }
        var out: [Int32: Proc] = [:]
        var buf = [CChar](repeating: 0, count: Int(4 * MAXPATHLEN))
        for pid in pids.prefix(Int(got)) where pid > 0 {
            // sysctl, not proc_pidinfo: that one refuses root's processes,
            // such as the login between Terminal.app and its shells.
            var info = kinfo_proc()
            var size = MemoryLayout<kinfo_proc>.size
            var mib: [Int32] = [CTL_KERN, KERN_PROC, KERN_PROC_PID, pid]
            guard sysctl(&mib, 4, &info, &size, nil, 0) == 0, size > 0 else { continue }
            let len = proc_pidpath(pid, &buf, UInt32(buf.count))
            let path = len > 0 ? String(decoding: buf.prefix(Int(len)).map { UInt8(bitPattern: $0) }, as: UTF8.self) : ""
            out[pid] = Proc(ppid: info.kp_eproc.e_ppid, path: path)
        }
        return out
    }
}
