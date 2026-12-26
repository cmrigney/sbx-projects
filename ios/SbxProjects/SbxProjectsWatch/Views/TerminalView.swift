import SwiftUI
import UIKit
import WatchKit

enum TerminalSize: String, CaseIterable {
    case small, medium, large

    var label: String { rawValue.capitalized }

    var points: CGFloat {
        switch self {
        case .small: 7.5
        case .medium: 9
        case .large: 11
        }
    }
}

/// The agent's terminal. The microphone types what's said without pressing
/// Enter, as on the Wio Terminal, so it can be read before it's sent. The
/// Digital Crown scrolls. Leaving detaches; the agent keeps running.
struct TerminalView: View {
    let name: String

    @Environment(WatchModel.self) private var model
    @AppStorage("terminalText") private var size = TerminalSize.medium
    @State private var terminal = TerminalModel()
    @State private var attempt = 0

    var body: some View {
        VStack(spacing: 3) {
            GeometryReader { geo in
                let cell = TerminalGrid.cell(size.points)
                let cols = max(Int(geo.size.width / cell.width), 10), rows = max(Int(geo.size.height / cell.height), 4)
                TerminalGrid(lines: terminal.lines, cursor: terminal.cursor, points: size.points)
                    .crownScroll { terminal.scroll($0, on: model) }
                    .task(id: "\(cols)x\(rows) \(attempt)") {
                        // The size settles as the screen slides in.
                        try? await Task.sleep(for: .milliseconds(100))
                        if Task.isCancelled { return }
                        await terminal.run(name, cols: cols, rows: rows, on: model)
                    }
            }
            .overlay { cover }
            .overlay(alignment: .bottom) { problem }
            TerminalKeys(terminal: terminal)
        }
        .padding(.horizontal, 4)
        .padding(.bottom, 8)
        .ignoresSafeArea(edges: .bottom)
        .navigationTitle(name)
        .navigationBarTitleDisplayMode(.inline)
    }

    @ViewBuilder
    private var cover: some View {
        switch terminal.phase {
        case .opening:
            if terminal.lines.isEmpty || model.phase != .live {
                if case .offline(let why) = model.phase {
                    Text(why).font(.footnote).foregroundStyle(Theme.muted).multilineTextAlignment(.center)
                } else {
                    ProgressView()
                }
            }
        case .open:
            if model.phase != .live {
                ProgressView().padding(10).background(.black.opacity(0.7), in: Circle())
            }
        case .closed(let message):
            ScrollView {
                VStack(spacing: 8) {
                    Text(message).font(.footnote).foregroundStyle(Theme.text).multilineTextAlignment(.center)
                    Button("Attach Again") { attempt += 1 }.buttonStyle(PanelButtonStyle(primary: true))
                }
                .padding(.top, 8)
            }
            .background(.black.opacity(0.85))
        }
    }

    @ViewBuilder
    private var problem: some View {
        if let problem = terminal.problem {
            Text(problem)
                .font(.caption2).foregroundStyle(Theme.fail)
                .padding(6)
                .background(Theme.panel, in: RoundedRectangle(cornerRadius: 6, style: .continuous))
                .onTapGesture { terminal.problem = nil }
        }
    }
}

/// The keys an agent's terminal needs, a row at a time so the screen stays
/// in view. Enter and the button to the next row never move.
private struct TerminalKeys: View {
    let terminal: TerminalModel

    @Environment(WatchModel.self) private var model
    @State private var page = 0

    var body: some View {
        HStack(spacing: 4) {
            switch page {
            case 0:
                key("Esc", .esc)
                TextFieldLink(prompt: Text("Type at the prompt")) {
                    Image(systemName: "mic.fill").frame(maxWidth: .infinity)
                } onSubmit: { text in
                    terminal.type(text, on: model)
                }
                .buttonStyle(KeyStyle(primary: true))
                .accessibilityLabel("Dictate")
            case 1:
                key("arrow.up", .up, "Up")
                key("arrow.down", .down, "Down")
            case 2:
                key("arrow.left", .left, "Left")
                key("arrow.right", .right, "Right")
            case 3:
                key("arrow.right.to.line", .tab, "Tab")
                key("arrow.left.to.line", .shiftTab, "Shift Tab")
            default:
                key("Ctrl+C", .ctrlC)
                key("delete.left", .backspace, "Delete")
            }
            key("return", .enter, "Enter")
            Button { page = (page + 1) % 5 } label: { Image(systemName: "ellipsis") }
                .buttonStyle(KeyStyle())
                .accessibilityLabel("More keys")
        }
        .disabled(terminal.phase != .open)
    }

    /// A key shown by its name or, with a label, a symbol.
    private func key(_ face: String, _ key: TerminalModel.Key, _ label: String? = nil) -> some View {
        Button {
            WKInterfaceDevice.current().play(.click)
            terminal.press(key, on: model)
        } label: {
            if label == nil { Text(face) } else { Image(systemName: face) }
        }
        .buttonStyle(KeyStyle())
        .accessibilityLabel(label ?? face)
    }
}

private struct KeyStyle: ButtonStyle {
    var primary = false
    @Environment(\.isEnabled) private var isEnabled

    func makeBody(configuration: Configuration) -> some View {
        configuration.label
            .font(.footnote.weight(.semibold))
            .lineLimit(1)
            .minimumScaleFactor(0.6)
            .foregroundStyle(primary ? Theme.accentInk : Theme.text)
            .frame(maxWidth: .infinity, minHeight: 34)
            .background(primary ? Theme.accent : Theme.panel, in: RoundedRectangle(cornerRadius: 9, style: .continuous))
            .opacity(isEnabled ? (configuration.isPressed ? 0.6 : 1) : 0.4)
    }
}

/// Draws the screen's runs on a grid, so columns line up whatever the font
/// does with a character.
private struct TerminalGrid: View {
    let lines: [[ScreenRun]]
    let cursor: ScreenCursor?
    let points: CGFloat

    static func cell(_ points: CGFloat) -> CGSize {
        let font = UIFont.monospacedSystemFont(ofSize: points, weight: .regular)
        return CGSize(width: ("M" as NSString).size(withAttributes: [.font: font]).width, height: ceil(font.lineHeight))
    }

    var body: some View {
        let cell = Self.cell(points)
        Canvas { context, _ in
            for (y, line) in lines.enumerated() {
                for run in line {
                    let origin = CGPoint(x: CGFloat(run.x) * cell.width, y: CGFloat(y) * cell.height)
                    var fg = Self.color(run.f) ?? Theme.text, bg = Self.color(run.b)
                    if run.reverse == true { (fg, bg) = (bg ?? .black, fg) }
                    let text = context.resolve(Text(Self.plain(run.t))
                        .font(.system(size: points, weight: run.bold == true ? .bold : .regular, design: .monospaced))
                        .foregroundStyle(run.faint == true ? fg.opacity(0.6) : fg))
                    if let bg {
                        let width = text.measure(in: CGSize(width: 10_000, height: 10_000)).width
                        let columns = (width / cell.width).rounded()
                        context.fill(Path(CGRect(origin: origin, size: CGSize(width: columns * cell.width, height: cell.height))), with: .color(bg))
                    }
                    context.draw(text, at: origin, anchor: .topLeading)
                }
            }
            if let cursor {
                let rect = CGRect(x: CGFloat(cursor.x) * cell.width, y: CGFloat(cursor.y) * cell.height, width: cell.width, height: cell.height)
                context.fill(Path(rect), with: .color(Theme.accent.opacity(0.6)))
            }
        }
        .accessibilityElement()
        .accessibilityLabel("Terminal")
        .accessibilityValue(lines.map { $0.map(\.t).joined(separator: " ") }.filter { !$0.isEmpty }.joined(separator: "\n"))
    }

    /// Keeps characters that are only sometimes emoji, such as the ⏺ of
    /// Claude Code, as text, which is a column wide.
    private static func plain(_ s: String) -> String {
        guard s.unicodeScalars.contains(where: { $0.value > 0xFF && $0.properties.isEmoji }) else { return s }
        var out = String.UnicodeScalarView()
        for u in s.unicodeScalars {
            out.append(u)
            if u.value > 0xFF, u.properties.isEmoji, !u.properties.isEmojiPresentation { out.append("\u{FE0E}") }
        }
        return String(out)
    }

    private static func color(_ s: String?) -> Color? {
        guard let s else { return nil }
        if s.count < 6 { return Int(s).flatMap { Theme.palette.indices.contains($0) ? Theme.palette[$0] : nil } }
        return UInt32(s, radix: 16).map { Color(hex: $0) }
    }
}

private extension View {
    /// Calls back with turns of the wheel, up when positive, as the Digital
    /// Crown turns.
    func crownScroll(_ scroll: @escaping (Int) -> Void) -> some View { modifier(CrownScroll(scroll: scroll)) }
}

private struct CrownScroll: ViewModifier {
    let scroll: (Int) -> Void

    @State private var position = 0.0
    @State private var sent = 0
    @FocusState private var focused: Bool

    func body(content: Content) -> some View {
        content
            .focusable()
            .focused($focused)
            .digitalCrownRotation($position, from: -1_000_000, through: 1_000_000, sensitivity: .low, isContinuous: false, isHapticFeedbackEnabled: true)
            .onChange(of: position) { _, now in
                // As in a list, turning it up goes on to what's below.
                let whole = Int(now.rounded())
                if whole != sent {
                    scroll(sent - whole)
                    sent = whole
                }
            }
            .onAppear { focused = true }
    }
}

#if DEBUG
#Preview("Terminal") {
    let model = TerminalModel(lines: Samples.screen, cursor: ScreenCursor(x: 2, y: 9))
    VStack(spacing: 3) {
        TerminalGrid(lines: model.lines, cursor: model.cursor, points: TerminalSize.medium.points)
        TerminalKeys(terminal: model)
    }
    .environment(WatchModel(phase: .live))
}
#endif
