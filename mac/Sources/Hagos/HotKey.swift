import AppKit
import Carbon.HIToolbox

/// A global keyboard shortcut, with Carbon's hot keys: they need no
/// accessibility permission, and they tell both press and release, so a
/// held key can mean "talk".
@MainActor
final class HotKey {
    struct Combo: Equatable, Codable {
        var keyCode: UInt32
        var modifiers: UInt32 // Carbon: cmdKey, optionKey, controlKey, shiftKey

        static let prompt = Combo(keyCode: UInt32(kVK_Space), modifiers: UInt32(optionKey | shiftKey))
        static let reply = Combo(keyCode: UInt32(kVK_ANSI_A), modifiers: UInt32(optionKey | shiftKey))

        /// ⌥⇧Space
        var label: String {
            var s = ""
            if modifiers & UInt32(controlKey) != 0 { s += "⌃" }
            if modifiers & UInt32(optionKey) != 0 { s += "⌥" }
            if modifiers & UInt32(shiftKey) != 0 { s += "⇧" }
            if modifiers & UInt32(cmdKey) != 0 { s += "⌘" }
            return s + Self.keyName(keyCode)
        }

        static func keyName(_ code: UInt32) -> String {
            switch Int(code) {
            case kVK_Space: return "Space"
            case kVK_Return: return "↩"
            default:
                let names: [Int: String] = [
                    kVK_ANSI_A: "A", kVK_ANSI_B: "B", kVK_ANSI_C: "C", kVK_ANSI_D: "D", kVK_ANSI_E: "E", kVK_ANSI_F: "F",
                    kVK_ANSI_G: "G", kVK_ANSI_H: "H", kVK_ANSI_I: "I", kVK_ANSI_J: "J", kVK_ANSI_K: "K", kVK_ANSI_L: "L",
                    kVK_ANSI_M: "M", kVK_ANSI_N: "N", kVK_ANSI_O: "O", kVK_ANSI_P: "P", kVK_ANSI_Q: "Q", kVK_ANSI_R: "R",
                    kVK_ANSI_S: "S", kVK_ANSI_T: "T", kVK_ANSI_U: "U", kVK_ANSI_V: "V", kVK_ANSI_W: "W", kVK_ANSI_X: "X",
                    kVK_ANSI_Y: "Y", kVK_ANSI_Z: "Z",
                ]
                return names[Int(code)] ?? "?"
            }
        }
    }

    var onPress: (() -> Void)?
    var onRelease: (() -> Void)?

    private var ref: EventHotKeyRef?
    private let id: UInt32
    private static var next: UInt32 = 1
    private static var all: [UInt32: HotKey] = [:]
    private static var handler: EventHandlerRef?

    init(_ combo: Combo) {
        id = Self.next
        Self.next += 1
        Self.installHandler()
        Self.all[id] = self
        let hkID = EventHotKeyID(signature: OSType(0x4867_6F73), id: id) // "Hgos"
        RegisterEventHotKey(combo.keyCode, combo.modifiers, hkID, GetApplicationEventTarget(), 0, &ref)
    }

    func unregister() {
        if let ref { UnregisterEventHotKey(ref) }
        ref = nil
        Self.all[id] = nil
    }

    private static func installHandler() {
        guard handler == nil else { return }
        var types = [
            EventTypeSpec(eventClass: OSType(kEventClassKeyboard), eventKind: UInt32(kEventHotKeyPressed)),
            EventTypeSpec(eventClass: OSType(kEventClassKeyboard), eventKind: UInt32(kEventHotKeyReleased)),
        ]
        InstallEventHandler(GetApplicationEventTarget(), { _, event, _ -> OSStatus in
            var hk = EventHotKeyID()
            GetEventParameter(event, EventParamName(kEventParamDirectObject), EventParamType(typeEventHotKeyID),
                              nil, MemoryLayout<EventHotKeyID>.size, nil, &hk)
            let kind = GetEventKind(event)
            let id = hk.id
            MainActor.assumeIsolated {
                guard let key = HotKey.all[id] else { return }
                if kind == UInt32(kEventHotKeyPressed) { key.onPress?() } else { key.onRelease?() }
            }
            return noErr
        }, types.count, &types, nil, &handler)
    }
}
