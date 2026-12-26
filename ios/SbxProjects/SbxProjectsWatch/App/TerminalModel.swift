import Foundation
import Observation

/// What a terminal shows, as internal/api/screen.go sends it.
nonisolated struct ScreenView: Decodable, Equatable, Sendable {
    let rev: Int64
    /// "starting", "open" or "closed".
    let status: String
    let message: String?
    let cols: Int
    let rows: Int
    /// Nil when nothing has changed.
    let lines: [[ScreenRun]]?
    let cursor: ScreenCursor?
}

nonisolated struct ScreenCursor: Decodable, Equatable, Sendable {
    let x: Int
    let y: Int
}

nonisolated struct ScreenRun: Decodable, Equatable, Sendable {
    let x: Int
    let t: String
    /// "rrggbb", or "0" to "15" for the terminal's own colours.
    let f: String?
    let b: String?
    let bold: Bool?
    let faint: Bool?
    let reverse: Bool?
}

/// An agent's terminal. The Mac draws it, and the watch asks for each change,
/// as watchOS has no WebSockets. A request that's lost loses nothing: the
/// next has the whole screen.
@MainActor @Observable
final class TerminalModel {
    enum Phase: Equatable {
        case opening
        case open
        case closed(String)
    }

    enum Key: String {
        case enter, esc, tab, backspace, up, down, left, right
        case shiftTab = "shift-tab"
        case ctrlC = "ctrl-c"
    }

    private(set) var phase: Phase = .opening
    private(set) var lines: [[ScreenRun]] = []
    private(set) var cursor: ScreenCursor?
    /// Why the last input may not have got there.
    var problem: String?

    @ObservationIgnored private var path: String?
    /// The ID of the Mac it was opened on. Nothing goes to another.
    @ObservationIgnored private var mac: String?
    @ObservationIgnored private var sending: Task<Void, Never>?
    @ObservationIgnored private var turns = 0
    @ObservationIgnored private var scrolling = false

    private struct Size: Encodable {
        let cols: Int
        let rows: Int
    }
    private struct Opened: Decodable { let id: String }
    private struct Accepted: Decodable {}
    private struct Input: Encodable {
        var text: String?
        var key: String?
        var scroll: Int?
    }

    #if DEBUG
    /// A terminal for previews.
    init(lines: [[ScreenRun]], cursor: ScreenCursor?) {
        phase = .open
        self.lines = lines
        self.cursor = cursor
    }
    #endif

    init() {}

    /// Attaches and follows the screen until it closes or the task is
    /// cancelled, which detaches; the agent keeps running.
    func run(_ name: String, cols: Int, rows: Int, on model: WatchModel) async {
        phase = .opening
        problem = nil
        mac = model.server?.id
        while !Task.isCancelled, !(await open(name, cols: cols, rows: rows, on: model)) {}
        var rev: Int64 = 0
        while !Task.isCancelled, mac == model.server?.id, let path {
            do {
                // Shorter through the iPhone, which has little time to spend
                // in the background.
                let wait = model.route?.isPhone == true ? 6 : 20
                let s: ScreenView = try await model.get("\(path)?after=\(rev)&wait=\(wait)", timeout: TimeInterval(wait + 10))
                if Task.isCancelled { break }
                rev = s.rev
                if let new = s.lines { lines = new }
                cursor = s.cursor
                switch s.status {
                case "open": phase = .open
                case "closed":
                    phase = .closed(s.message ?? "Detached")
                    self.path = nil
                default: phase = .opening
                }
            } catch APIError.server(status: 404, _) {
                // Let go of while the watch was asleep. tmux draws all of it
                // again on attaching.
                self.path = nil
                while !Task.isCancelled, !(await open(name, cols: cols, rows: rows, on: model)) {}
                rev = 0
            } catch APIError.signedOut(let message) {
                phase = .closed(message)
                self.path = nil
            } catch {
                // The model is finding another way to the Mac.
                try? await Task.sleep(for: .milliseconds(500))
            }
        }
        if let path {
            self.path = nil
            guard mac == model.server?.id else { return }
            // The task is cancelled, and its requests with it.
            Task { await model.delete(path) }
        }
    }

    /// Returns whether to stop trying.
    private func open(_ name: String, cols: Int, rows: Int, on model: WatchModel) async -> Bool {
        guard mac == model.server?.id else {
            phase = .closed("Your iPhone shows another Mac now.")
            return true
        }
        let escaped = name.addingPercentEncoding(withAllowedCharacters: .urlPathAllowed) ?? name
        do {
            // Safe to repeat: a terminal nobody asks for closes by itself.
            let opened: Opened = try await model.post("/v1/sandboxes/\(escaped)/screen", Size(cols: cols, rows: rows))
            path = "/v1/screens/\(opened.id)"
            return true
        } catch APIError.server(status: 404, _) {
            phase = .closed("Update sbx-projects on your Mac to open terminals here.")
            return true
        } catch let error as APIError {
            phase = .closed(error.localizedDescription)
            return true
        } catch {
            try? await Task.sleep(for: .milliseconds(500))
            return false
        }
    }

    // MARK: Input

    /// Types text without pressing Enter, so it can be read first.
    func type(_ text: String, on model: WatchModel) {
        guard !text.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty else { return }
        send(Input(text: text), on: model)
    }

    func press(_ key: Key, on model: WatchModel) {
        send(Input(key: key.rawValue), on: model)
    }

    /// Scrolls the session's history, up when positive.
    func scroll(_ n: Int, on model: WatchModel) {
        turns += n
        guard !scrolling, turns != 0 else { return }
        scrolling = true
        Task {
            // A turn of the crown is many of these; send them together.
            try? await Task.sleep(for: .milliseconds(120))
            scrolling = false
            let n = turns
            turns = 0
            if n != 0 { send(Input(scroll: n), on: model) }
        }
    }

    /// Sends input in the order it was given, each once.
    private func send(_ input: Input, on model: WatchModel) {
        guard phase == .open, let path else { return }
        problem = nil
        let mac = mac
        let before = sending
        sending = Task {
            await before?.value
            guard mac == model.server?.id else { return }
            do {
                let _: Accepted = try await model.post("\(path)/input", input)
            } catch {
                // Scrolling again does no harm.
                guard input.scroll == nil else { return }
                problem = WatchModel.explain(error, uncertain: "That may not have arrived. Check the screen.")
            }
        }
    }
}
