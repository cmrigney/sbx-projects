import SwiftUI

/// The conversation with the assistant that every client shows.
struct ChatView: View {
    @Environment(WatchModel.self) private var model
    @State private var confirmNew = false

    /// The newest blocks shown; the rest are on the other clients.
    private static let shown = 40

    var body: some View {
        Group {
            if let chat = model.chat {
                conversation(chat)
            } else if model.chatMissing {
                Text("Update sbx-projects on your Mac to talk to the assistant.")
                    .font(.footnote).foregroundStyle(Theme.muted).multilineTextAlignment(.center).padding()
            } else {
                ConnectionCover()
                if model.phase == .live { ProgressView() }
            }
        }
        .navigationTitle("Assistant")
        .navigationBarTitleDisplayMode(.inline)
        .toolbar {
            if let chat = model.chat, !chat.items.isEmpty {
                ToolbarItem(placement: .topBarTrailing) {
                    Button("New Chat", systemImage: "square.and.pencil") { confirmNew = true }
                        // The bar fills it with the tint.
                        .foregroundStyle(Theme.text)
                        .tint(Theme.line)
                }
            }
        }
        .confirmationDialog("Start a new chat?", isPresented: $confirmNew, titleVisibility: .visible) {
            Button("New Chat", role: .destructive) { Task { await model.newChat() } }
        } message: {
            Text("This one is cleared. Sandboxes it started keep running.")
        }
    }

    private func conversation(_ chat: Chat) -> some View {
        let ask = chat.openAsk?.id
        return ScrollViewReader { proxy in
            ScrollView {
                VStack(alignment: .leading, spacing: 10) {
                    if chat.items.isEmpty {
                        Text("What can I help with?").font(.headline).foregroundStyle(Theme.text)
                        Text("Ask about any of your projects, or have it start sandboxes on them.")
                            .font(.footnote).foregroundStyle(Theme.muted)
                    }
                    ForEach(chat.blocks.suffix(Self.shown)) { block in
                        switch block {
                        case .item(let item):
                            ChatEntry(item: item, open: item.id == ask) { option in await model.answer(item.id, option) }
                        case .images(let images):
                            ForEach(images) { ChatPicture(item: $0) }
                        case .steps(let steps, _):
                            ChatSteps(steps: steps)
                        }
                    }
                    if chat.state.busy, !chat.state.waiting {
                        HStack(spacing: 6) {
                            ProgressView().controlSize(.mini).frame(width: 16)
                            Text((chat.state.detail ?? "").isEmpty ? "Working" : chat.state.detail!)
                                .font(.footnote).foregroundStyle(Theme.muted)
                        }
                        .accessibilityElement(children: .combine)
                    }
                    problem
                    Color.clear.frame(height: 1).id("end")
                }
                .frame(maxWidth: .infinity, alignment: .leading)
                .padding(.horizontal, 4)
            }
            // Stays at the newest words until the reader scrolls up.
            .defaultScrollAnchor(.bottom)
            .onChange(of: chat.items.last { $0.kind == "user" }?.id) { withAnimation { proxy.scrollTo("end", anchor: .bottom) } }
            .onChange(of: ask) { if ask != nil { withAnimation { proxy.scrollTo("end", anchor: .bottom) } } }
            .onChange(of: model.problem) { withAnimation { proxy.scrollTo("end", anchor: .bottom) } }
        }
        .safeAreaInset(edge: .bottom, spacing: 4) { composer(chat) }
        .ignoresSafeArea(edges: .bottom)
    }

    @ViewBuilder
    private var problem: some View {
        if let text = model.unsent {
            Text(text).font(.footnote).foregroundStyle(Theme.muted)
        }
        if let problem = model.problem {
            Label(problem, systemImage: "exclamationmark.triangle.fill").font(.footnote).foregroundStyle(Theme.fail)
        }
        if model.unsent != nil {
            Button("Send Again") { Task { await model.sendAgain() } }.buttonStyle(PanelButtonStyle(primary: true))
            Button("Discard") { model.discardUnsent() }.buttonStyle(PanelButtonStyle())
        }
    }

    private func composer(_ chat: Chat) -> some View {
        let mac = model.server?.id
        return HStack(spacing: 6) {
            // The system's text input: dictation, or its keyboard and
            // Scribble. It shows the words before Done sends them.
            TextFieldLink(prompt: Text("Ask anything")) {
                Label(chat.state.busy ? "Ask" : "Ask anything", systemImage: "mic.fill").lineLimit(1).minimumScaleFactor(0.7)
            } onSubmit: { text in
                Task { await model.say(text, to: mac) }
            }
            // Out of the way of an answer or sending again.
            .buttonStyle(PanelButtonStyle(primary: chat.openAsk == nil && model.unsent == nil))
            if chat.state.busy {
                Button { Task { await model.stop() } } label: { Image(systemName: "stop.fill") }
                    .buttonStyle(PanelButtonStyle())
                    .frame(width: 46)
                    .accessibilityLabel("Stop")
            }
        }
        .padding(.horizontal, 10)
        .padding(.bottom, 10)
        .padding(.top, 4)
        .background(.black.opacity(0.85))
        .disabled(model.phase != .live)
    }
}

private struct ChatEntry: View {
    let item: ChatItem
    /// Whether this is the question waiting for an answer.
    let open: Bool
    /// Whether the answer was taken.
    let answer: (String) async -> Bool

    @State private var answering = false

    var body: some View {
        let text = item.text ?? ""
        switch item.kind {
        case "user":
            VStack(alignment: .trailing, spacing: 2) {
                if !text.isEmpty { Text(text).foregroundStyle(Theme.text) }
                ForEach(item.files ?? []) { Label($0.name, systemImage: "paperclip").font(.caption2).foregroundStyle(Theme.muted) }
            }
            .padding(.horizontal, 10)
            .padding(.vertical, 6)
            .background(Theme.accent.opacity(0.16), in: RoundedRectangle(cornerRadius: 12, style: .continuous))
            .frame(maxWidth: .infinity, alignment: .trailing)
            .padding(.leading, 20)
        case "text":
            WatchMarkdown(markdown: text)
        case "ask":
            notice(Theme.needs) {
                Text(text).foregroundStyle(Theme.text)
                if let given = item.answer, !given.isEmpty {
                    Text(given).font(.footnote).foregroundStyle(Theme.muted)
                } else if open {
                    let options = item.options ?? []
                    ForEach(options) { o in
                        Button(o.label) {
                            answering = true
                            Task {
                                // Once taken, off until the chat shows it.
                                answering = await answer(o.id)
                            }
                        }
                        .buttonStyle(PanelButtonStyle(primary: o == options.first))
                        .disabled(answering)
                    }
                }
            }
        case "error":
            notice(Theme.fail) {
                Text(text).foregroundStyle(Theme.text)
                if item.signIn == true {
                    Text("Sign in from the iPhone or web app.").font(.footnote).foregroundStyle(Theme.muted)
                }
            }
        default:
            Text(text).font(.footnote).foregroundStyle(Theme.dim)
        }
    }

    private func notice(_ color: Color, @ViewBuilder _ content: () -> some View) -> some View {
        VStack(alignment: .leading, spacing: 8) { content() }
            .frame(maxWidth: .infinity, alignment: .leading)
            .padding(10)
            .background(color.opacity(0.14))
            .overlay(alignment: .leading) { Rectangle().fill(color).frame(width: 3) }
            .clipShape(RoundedRectangle(cornerRadius: Theme.radius, style: .continuous))
    }
}

/// Steps in a row, of which only the last few matter on a wrist.
private struct ChatSteps: View {
    let steps: [ChatItem]

    var body: some View {
        VStack(alignment: .leading, spacing: 3) {
            if steps.count > 3 {
                Text("\(steps.count - 3) earlier steps").font(.caption2).foregroundStyle(Theme.dim).padding(.leading, 22)
            }
            ForEach(steps.suffix(3)) { step in
                HStack(alignment: .firstTextBaseline, spacing: 6) {
                    Image(systemName: symbol(step))
                        .font(.caption2.weight(.bold))
                        .foregroundStyle(step.status == "failed" ? Theme.fail : step.status == "running" ? Theme.work : Theme.ready)
                        .frame(width: 16)
                    Text(step.title ?? "").font(.footnote).foregroundStyle(Theme.muted)
                }
                .accessibilityElement(children: .combine)
            }
        }
    }

    private func symbol(_ step: ChatItem) -> String {
        switch step.status {
        case "running": "ellipsis"
        case "failed": "xmark"
        default: "checkmark"
        }
    }
}

private struct ChatPicture: View {
    let item: ChatItem

    @Environment(WatchModel.self) private var model
    @State private var image: UIImage?
    @State private var failed = false

    var body: some View {
        VStack(alignment: .leading, spacing: 3) {
            if let image {
                Image(uiImage: image).resizable().scaledToFit()
                    .clipShape(RoundedRectangle(cornerRadius: Theme.radius, style: .continuous))
            } else {
                RoundedRectangle(cornerRadius: Theme.radius, style: .continuous).fill(Theme.panel)
                    .aspectRatio(shape, contentMode: .fit)
                    .overlay {
                        if failed { Image(systemName: "photo").foregroundStyle(Theme.dim) } else { ProgressView() }
                    }
            }
            if let text = item.text, !text.isEmpty {
                Text(text).font(.caption2).foregroundStyle(Theme.muted)
            }
        }
        .accessibilityElement()
        .accessibilityLabel(item.text ?? "Picture")
        .task {
            guard image == nil, let id = item.image?.id else { return }
            image = (try? await model.picture(id)).flatMap { UIImage(data: $0) }
            failed = image == nil
        }
    }

    private var shape: CGFloat {
        guard let i = item.image, i.width > 0, i.height > 0 else { return 1.5 }
        return CGFloat(i.width) / CGFloat(i.height)
    }
}

/// Enough markdown for a small screen: headings, lists, code and inline
/// styles. Tables show as they were written.
struct WatchMarkdown: View {
    let markdown: String

    var body: some View {
        VStack(alignment: .leading, spacing: 5) {
            ForEach(Array(Self.lines(markdown).enumerated()), id: \.offset) { _, line in
                switch line {
                case .text(let s): Text(Self.inline(s))
                case .heading(let s): Text(Self.inline(s)).font(.headline)
                case .bullet(let mark, let s, let depth):
                    HStack(alignment: .firstTextBaseline, spacing: 5) {
                        Text(mark).foregroundStyle(Theme.accent)
                        Text(Self.inline(s))
                    }
                    .padding(.leading, CGFloat(min(depth, 3)) * 8)
                case .code(let s):
                    Text(s).font(.system(.caption2, design: .monospaced))
                        .padding(6)
                        .frame(maxWidth: .infinity, alignment: .leading)
                        .background(Theme.panel, in: RoundedRectangle(cornerRadius: 6, style: .continuous))
                }
            }
        }
        .foregroundStyle(Theme.text)
    }

    enum Line: Equatable {
        case text(String), heading(String), code(String)
        case bullet(String, String, depth: Int)
    }

    static func lines(_ markdown: String) -> [Line] {
        var out: [Line] = []
        var code: [String]?
        var joins = false // whether the next line continues a paragraph
        for raw in markdown.components(separatedBy: "\n") {
            let line = raw.trimmingCharacters(in: .whitespaces)
            if line.hasPrefix("```") {
                if let c = code {
                    out.append(.code(c.joined(separator: "\n")))
                    code = nil
                } else {
                    code = []
                }
                joins = false
            } else if code != nil {
                code?.append(raw)
            } else if line.isEmpty {
                joins = false
            } else if let m = line.firstMatch(of: /^#{1,6}\s+(.*)$/) {
                out.append(.heading(String(m.1)))
                joins = false
            } else if let m = line.firstMatch(of: /^([-*+]|\d+[.)])\s+(.*)$/) {
                let mark = "-*+".contains(m.1) ? "•" : String(m.1)
                out.append(.bullet(mark, String(m.2), depth: raw.prefix { $0 == " " }.count / 2))
                joins = false
            } else if joins, case .text(let before)? = out.last {
                out[out.count - 1] = .text(before + "\n" + line)
            } else {
                out.append(.text(line))
                joins = true
            }
        }
        // A block still being written.
        if let code { out.append(.code(code.joined(separator: "\n"))) }
        return out
    }

    static func inline(_ s: String) -> AttributedString {
        (try? AttributedString(markdown: s, options: .init(interpretedSyntax: .inlineOnlyPreservingWhitespace))) ?? AttributedString(s)
    }
}

#if DEBUG
#Preview("Asking") {
    NavigationStack { ChatView().environment(WatchModel(phase: .live, chat: Samples.chat)) }
}

#Preview("Working") {
    NavigationStack { ChatView().environment(WatchModel(phase: .live, chat: Samples.working)) }
}

#Preview("Not sent") {
    NavigationStack { ChatView().environment(WatchModel.unsentSample) }
}

#Preview("Empty") {
    NavigationStack { ChatView().environment(WatchModel(phase: .live, chat: Samples.empty)) }
}
#endif
