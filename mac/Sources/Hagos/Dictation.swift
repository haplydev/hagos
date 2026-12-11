import AppKit
import AVFoundation
import Foundation
import Observation
import Speech

/// Talk instead of type: on-device dictation with Apple's DictationTranscriber
/// (punctuation, long form). Text that is final goes in `final`; what it
/// still guesses at goes in `volatile`, so the view can show it lighter.
@MainActor @Observable
final class Dictation {
    enum Phase: Equatable { case off, preparing, listening, stopping, failed(String) }

    var phase: Phase = .off
    var final = ""
    var volatile = ""
    /// The voice's level, 0...1, for the meter. A few recent values.
    var levels: [Float] = Array(repeating: 0, count: 28)

    /// The language to listen for, saved between launches.
    var localeID: String {
        get { UserDefaults.standard.string(forKey: "dictationLocale") ?? Self.defaultLocale }
        set { UserDefaults.standard.set(newValue, forKey: "dictationLocale") }
    }

    /// English, as agents get English; the Mac's own language is one tap away.
    static let defaultLocale = "en-US"

    var listening: Bool { phase == .listening || phase == .preparing }

    private var engine: AVAudioEngine?
    private var analyzer: SpeechAnalyzer?
    private var input: AsyncStream<AnalyzerInput>.Continuation?
    private var results: Task<Void, Never>?
    /// Counts the times it started, so a late step of an old session
    /// does not touch the new one.
    private var session = 0
    /// start() came while stopping: start when that is done.
    private var startAfterStop = false

    /// The languages to offer: English and the Mac's own, when that differs.
    static var locales: [Locale] {
        var out = [Locale(identifier: defaultLocale)]
        let mine = Locale.current
        if mine.language.languageCode != out[0].language.languageCode {
            out.append(mine)
        }
        return out
    }

    func toggle() {
        if listening { stop() } else { start() }
    }

    func start() {
        if phase == .stopping {
            // The last session is still finishing: start once it is done.
            startAfterStop = true
            return
        }
        guard !listening else { return }
        session += 1
        let id = session
        // Not final: words from the last session may not be taken yet. The
        // views take final and empty it.
        volatile = ""
        phase = .preparing
        Task {
            do {
                try await begin(id)
                if session == id, phase == .preparing { phase = .listening }
            } catch is CancellationError {
                // Stopped while it got ready; stop() cleans up.
            } catch {
                guard session == id else { return }
                results?.cancel()
                halt()
                levels = Array(repeating: 0, count: levels.count)
                phase = .failed(error.localizedDescription)
            }
        }
    }

    /// Stops listening and keeps what was heard. The last words come in a
    /// moment later; phase is .stopping until then.
    func stop() {
        if phase == .stopping {
            // A start waits for this stop: stop means not that either.
            startAfterStop = false
            return
        }
        guard listening else { return }
        phase = .stopping
        let analyzer = analyzer, results = results
        halt()
        Task {
            // Finalize turns the last guesses into final text. Do not wait
            // for ever: a stuck finalize must not block sending.
            let done = Flag()
            Task {
                try? await analyzer?.finalizeAndFinishThroughEndOfInput()
                done.on = true
            }
            let deadline = ContinuousClock.now + .seconds(3)
            while !done.on, ContinuousClock.now < deadline {
                try? await Task.sleep(for: .milliseconds(40))
            }
            // The last results come in after finalize; give them a moment.
            try? await Task.sleep(for: .milliseconds(150))
            results?.cancel()
            if !self.volatile.isEmpty {
                self.final += self.volatile
                self.volatile = ""
            }
            self.levels = Array(repeating: 0, count: self.levels.count)
            if self.phase == .stopping { self.phase = .off }
            if self.startAfterStop {
                self.startAfterStop = false
                self.start()
            }
        }
    }

    /// Listens again, in the language just picked.
    func restart() {
        guard listening else { return }
        stop()
        start()
    }

    /// ⇥ while listening: stop and keep the text, the way ⇥ takes a
    /// suggestion elsewhere. A tab character in a prompt is not useful.
    nonisolated static func isDone(_ e: NSEvent) -> Bool {
        e.keyCode == 48 && e.modifierFlags.intersection([.command, .option, .control, .shift]).isEmpty
    }

    /// Everything heard, for the text box.
    var text: String { final + volatile }

    /// Stops the microphone and lets go of this session's parts.
    private func halt() {
        input?.finish()
        engine?.stop()
        engine?.inputNode.removeTap(onBus: 0)
        engine = nil
        analyzer = nil
        input = nil
        results = nil
    }

    @MainActor private final class Flag { var on = false }

    private func begin(_ id: Int) async throws {
        guard await AVCaptureDevice.requestAccess(for: .audio) else {
            throw Problem("Hagos may not use the microphone. Allow it in System Settings → Privacy & Security → Microphone.")
        }
        let wanted = Locale(identifier: localeID)
        guard let locale = await DictationTranscriber.supportedLocale(equivalentTo: wanted) else {
            throw Problem("Dictation does not support \(wanted.localizedString(forIdentifier: wanted.identifier) ?? wanted.identifier).")
        }
        let transcriber = DictationTranscriber(locale: locale, preset: .progressiveLongDictation)
        if let req = try await AssetInventory.assetInstallationRequest(supporting: [transcriber]) {
            try await req.downloadAndInstall()
        }
        let analyzer = SpeechAnalyzer(modules: [transcriber])
        guard let format = await SpeechAnalyzer.bestAvailableAudioFormat(compatibleWith: [transcriber]) else {
            throw Problem("No audio format for dictation.")
        }
        try await analyzer.prepareToAnalyze(in: format)
        // Stopped, or started again, while it got ready.
        guard session == id, phase == .preparing else { throw CancellationError() }

        let (stream, cont) = AsyncStream<AnalyzerInput>.makeStream()
        input = cont
        self.analyzer = analyzer

        results = Task { [weak self] in
            do {
                for try await r in transcriber.results {
                    let t = String(r.text.characters)
                    await MainActor.run {
                        guard let self, self.session == id else { return }
                        if r.isFinal {
                            self.final += t
                            self.volatile = ""
                        } else {
                            self.volatile = t
                        }
                    }
                }
            } catch {}
        }

        let engine = AVAudioEngine()
        let node = engine.inputNode
        let micFormat = node.outputFormat(forBus: 0)
        guard let converter = AVAudioConverter(from: micFormat, to: format) else {
            throw Problem("Cannot read the microphone's audio.")
        }
        node.installTap(onBus: 0, bufferSize: 2048, format: micFormat) { [weak self] buffer, _ in
            let level = Self.level(buffer)
            if let out = Self.convert(buffer, with: converter, to: format) {
                cont.yield(AnalyzerInput(buffer: out))
            }
            Task { @MainActor in self?.push(level) }
        }
        engine.prepare()
        try engine.start()
        self.engine = engine
        try await analyzer.start(inputSequence: stream)
    }

    private func push(_ level: Float) {
        levels.removeFirst()
        levels.append(level)
    }

    nonisolated private static func level(_ b: AVAudioPCMBuffer) -> Float {
        guard let ch = b.floatChannelData?[0], b.frameLength > 0 else { return 0 }
        var sum: Float = 0
        for i in 0..<Int(b.frameLength) { sum += ch[i] * ch[i] }
        let rms = sqrt(sum / Float(b.frameLength))
        // Speech sits around -50...-10 dB; map that to 0...1.
        let db = 20 * log10(max(rms, 0.000_01))
        return max(0, min(1, (db + 55) / 45))
    }

    nonisolated private static func convert(_ b: AVAudioPCMBuffer, with c: AVAudioConverter, to f: AVAudioFormat) -> AVAudioPCMBuffer? {
        if b.format == f { return b }
        let cap = AVAudioFrameCount(Double(b.frameLength) * f.sampleRate / b.format.sampleRate) + 16
        guard let out = AVAudioPCMBuffer(pcmFormat: f, frameCapacity: cap) else { return nil }
        // The block runs at once, on this thread, before convert returns,
        // so b is not shared with another thread.
        nonisolated(unsafe) let input = b
        var fed = false
        var err: NSError?
        c.convert(to: out, error: &err) { _, status in
            if fed {
                status.pointee = .noDataNow
                return nil
            }
            fed = true
            status.pointee = .haveData
            return input
        }
        return err == nil ? out : nil
    }

    struct Problem: LocalizedError {
        var text: String
        init(_ t: String) { text = t }
        var errorDescription: String? { text }
    }
}
