import QuickLook
import SwiftUI

extension View {
    /// Puts the assistant's button in the corner. `viewing` is the sandbox
    /// on screen, which "this" in a message then means.
    func assistantButton(viewing: String? = nil) -> some View {
        overlay(alignment: .bottomTrailing) {
            AssistantButton(viewing: viewing)
                .padding(.trailing, 16)
                .padding(.bottom, 12)
        }
    }
}

private struct AssistantButton: View {
    let viewing: String?

    @Environment(AppModel.self) private var app

    var body: some View {
        // A Mac with an older sbx-projects has no assistant.
        if let chat = app.chat {
            Button {
                app.openChat(viewing: viewing)
            } label: {
                Image(systemName: "sparkles")
                    .font(.system(size: 22, weight: .semibold))
                    .foregroundStyle(Theme.accentInk)
                    .frame(width: 54, height: 54)
                    .background(Theme.accentFill, in: Circle())
                    .shadow(color: .black.opacity(0.22), radius: 10, y: 4)
                    .overlay(alignment: .topTrailing) { mark(chat) }
            }
            .buttonStyle(.plain)
            .accessibilityLabel(label(chat))
        }
    }

    private func label(_ chat: Chat) -> String {
        if chat.state.waiting { return "Assistant, needs an answer" }
        if chat.state.busy { return "Assistant, working" }
        return app.chatUnread ? "Assistant, new reply" : "Assistant"
    }

    @ViewBuilder
    private func mark(_ chat: Chat) -> some View {
        if chat.state.busy || app.chatUnread {
            Circle()
                .fill(chat.state.waiting ? Theme.needs : Theme.work)
                .frame(width: 14, height: 14)
                .overlay(Circle().strokeBorder(Theme.bg, lineWidth: 2))
        }
    }
}

/// The chat with the assistant, which belongs to no project.
struct AssistantView: View {
    /// The sandbox that was on screen when the chat opened.
    let viewing: String?

    @Environment(AppModel.self) private var app
    @Environment(\.dismiss) private var dismiss
    @State private var text = ""
    @State private var confirmNew = false
    @State private var signingIn = false
    /// The picture open in Quick Look.
    @State private var preview: URL?
    @FocusState private var composing: Bool

    var body: some View {
        NavigationStack {
            Group {
                if let chat = app.chat {
                    if chat.items.isEmpty {
                        EmptyChat { text = $0; composing = true }
                    } else {
                        conversation(chat)
                    }
                } else {
                    ContentUnavailableView("Can't reach the assistant", systemImage: "wifi.slash",
                                           description: Text(app.chatError ?? "Reconnecting to your Mac…"))
                }
            }
            .frame(maxWidth: .infinity, maxHeight: .infinity)
            .background(Theme.bg)
            .navigationTitle(title)
            .navigationBarTitleDisplayMode(.inline)
            .toolbar {
                ToolbarItem(placement: .topBarLeading) {
                    if let chat = app.chat { menu(chat) }
                }
                ToolbarItem(placement: .topBarTrailing) {
                    Button("Done") { dismiss() }.fontWeight(.semibold)
                }
            }
            .safeAreaInset(edge: .bottom) { composer }
        }
        // The app's own toasts are behind the sheet.
        .overlay(alignment: .top) { ToastView() }
        .presentationDetents([.large, .medium])
        .presentationDragIndicator(.visible)
        .presentationBackground(Theme.bg)
        .confirmationDialog("Start a new chat?", isPresented: $confirmNew, titleVisibility: .visible) {
            Button("New Chat", role: .destructive) { Task { await app.newChat() } }
        } message: {
            Text("This one is cleared. Sandboxes it started keep running.")
        }
        .quickLookPreview($preview)
        .fullScreenCover(isPresented: $signingIn) { TerminalScreen(name: nil, shell: true) }
        .onChange(of: app.chat?.items.last?.id, initial: true) { app.markChatSeen() }
    }

    private var title: String {
        let t = app.chat?.state.title ?? ""
        return t.isEmpty ? "Assistant" : t
    }

    private func conversation(_ chat: Chat) -> some View {
        let ask = chat.openAsk?.id
        return ScrollViewReader { proxy in
            ScrollView {
                LazyVStack(alignment: .leading, spacing: 14) {
                    ForEach(chat.blocks) { block in
                        switch block {
                        case .item(let item):
                            if let files = item.files, !files.isEmpty {
                                ChatFiles(files: files) { preview = $0 }
                            }
                            ChatEntry(item: item, open: item.id == ask,
                                      answer: { option in Task { await app.answerChat(item.id, option) } },
                                      signIn: { signingIn = true })
                                .equatable()
                        case .images(let images):
                            ChatImages(images: images) { preview = $0 }
                        case .steps(let steps, let sandboxes):
                            VStack(alignment: .leading, spacing: 8) {
                                ForEach(steps) { ChatStep(item: $0) }
                                ForEach(sandboxes, id: \.self) { name in
                                    ChatSandboxCard(name: name) { app.openFromChat(name) }
                                }
                            }
                        }
                    }
                    if chat.state.busy, !chat.state.waiting {
                        HStack(spacing: 8) {
                            PulsingDots(dot: 5, gap: 3).foregroundStyle(Theme.work)
                            Text(working(chat.state)).font(.subheadline).foregroundStyle(Theme.muted)
                        }
                        .accessibilityElement(children: .combine)
                    }
                    Color.clear.frame(height: 1).id("end")
                }
                .padding(.horizontal)
                .padding(.vertical, 12)
            }
            // Stays at the newest words as they stream in, until the reader
            // scrolls up.
            .defaultScrollAnchor(.bottom)
            .scrollDismissesKeyboard(.interactively)
            .onChange(of: chat.items.last { $0.kind == "user" }?.id) {
                withAnimation { proxy.scrollTo("end", anchor: .bottom) }
            }
            .onChange(of: ask) {
                if ask != nil { withAnimation { proxy.scrollTo("end", anchor: .bottom) } }
            }
        }
    }

    private func working(_ state: ChatState) -> String {
        let detail = state.detail ?? ""
        return detail.isEmpty ? "Working" : detail
    }

    private func menu(_ chat: Chat) -> some View {
        Menu {
            Button("New Chat", systemImage: "square.and.pencil") { confirmNew = true }
                .disabled(chat.items.isEmpty)
            let models = chat.state.models ?? []
            if !models.isEmpty {
                Picker(selection: Binding(get: { chat.state.model }, set: { m in Task { await app.setChatModel(m) } })) {
                    Text("Default").tag("")
                    ForEach(models) { Text($0.label).tag($0.id) }
                } label: {
                    Label("Model", systemImage: "cpu")
                }
                .pickerStyle(.menu)
            }
            Picker(selection: Binding(get: { chat.state.limit }, set: { n in Task { await app.setChatLimit(n) } })) {
                ForEach(1...Chat.maxLimit, id: \.self) { Text("\($0)").tag($0) }
            } label: {
                Label("Sandboxes at Once", systemImage: "square.stack.3d.up")
            }
            .pickerStyle(.menu)
            Button("Open a Shell", systemImage: "terminal") { signingIn = true }
        } label: {
            Label("Options", systemImage: "ellipsis.circle")
        }
    }

    private var composer: some View {
        MessageBox(text: $text, placeholder: placeholder, focused: $composing, blocked: app.chat == nil,
                   stop: app.chat?.state.busy == true ? { Task { await app.stopChat() } } : nil) { message, files in
            await app.sendChat(message, viewing: viewing, files: files)
        }
    }

    private var placeholder: String {
        viewing == nil ? "Ask anything" : "Ask about this sandbox, or anything"
    }
}

private struct EmptyChat: View {
    let pick: (String) -> Void

    private let suggestions = ["What needs me right now?", "Summarize what my agents did today", "Start a sandbox to "]

    var body: some View {
        ScrollView {
            VStack(alignment: .leading, spacing: 12) {
                Text("What can I help with?").font(.title2.bold()).foregroundStyle(Theme.text)
                Text("Ask about any of your projects, start sandboxes on them, or work something out that belongs to none.")
                    .foregroundStyle(Theme.muted)
                ForEach(suggestions, id: \.self) { s in
                    Button { pick(s) } label: {
                        Text(s.hasSuffix(" ") ? "\(s.dropLast())…" : s)
                            .foregroundStyle(Theme.text)
                            .frame(maxWidth: .infinity, alignment: .leading)
                            .padding(14)
                            .background(Theme.panel, in: RoundedRectangle(cornerRadius: Theme.radius, style: .continuous))
                            .overlay(RoundedRectangle(cornerRadius: Theme.radius, style: .continuous).strokeBorder(Theme.line, lineWidth: 1))
                    }
                    .buttonStyle(.plain)
                }
            }
            .padding()
            .padding(.top, 20)
        }
        .scrollDismissesKeyboard(.interactively)
    }
}

/// Anything but a step. Equatable, so a streamed word redraws only its own
/// entry.
private struct ChatEntry: View, Equatable {
    let item: ChatItem
    /// Whether this is the question waiting for an answer.
    let open: Bool
    let answer: (String) -> Void
    let signIn: () -> Void

    nonisolated static func == (a: ChatEntry, b: ChatEntry) -> Bool {
        a.item == b.item && a.open == b.open
    }

    var body: some View {
        let text = item.text ?? ""
        switch item.kind {
        case "user" where text.isEmpty:
            EmptyView()
        case "user":
            Text(text)
                .foregroundStyle(Theme.text)
                .textSelection(.enabled)
                .padding(.horizontal, 13)
                .padding(.vertical, 9)
                .background(Theme.accent.opacity(0.12), in: RoundedRectangle(cornerRadius: 16, style: .continuous))
                .overlay(RoundedRectangle(cornerRadius: 16, style: .continuous).strokeBorder(Theme.accent.opacity(0.25), lineWidth: 1))
                .padding(.leading, 48)
                .frame(maxWidth: .infinity, alignment: .trailing)
        case "text":
            MarkdownView(markdown: text).textSelection(.enabled)
        case "ask":
            notice(color: Theme.needs) {
                Text(text).foregroundStyle(Theme.text)
                if let given = item.answer, !given.isEmpty {
                    Text(given).font(.subheadline).foregroundStyle(Theme.muted)
                } else if open {
                    let options = item.options ?? []
                    ForEach(options) { o in
                        if o == options.first {
                            Button { answer(o.id) } label: { Text(o.label).frame(maxWidth: .infinity) }.buttonStyle(PrimaryButtonStyle())
                        } else {
                            Button { answer(o.id) } label: { Text(o.label).frame(maxWidth: .infinity) }.buttonStyle(SecondaryButtonStyle())
                        }
                    }
                }
            }
        case "error":
            notice(color: Theme.fail) {
                Text(text).foregroundStyle(Theme.text)
                if item.signIn == true {
                    Button(action: signIn) { Text("Open a shell to sign in").frame(maxWidth: .infinity) }.buttonStyle(SecondaryButtonStyle())
                }
            }
        default:
            Text(text).font(.subheadline).foregroundStyle(Theme.dim)
        }
    }

    private func notice(color: Color, @ViewBuilder _ content: () -> some View) -> some View {
        VStack(alignment: .leading, spacing: 10) { content() }
            .frame(maxWidth: .infinity, alignment: .leading)
            .padding(14)
            .background(RailBackground(rail: color, tint: 0.08))
    }
}

private struct ChatStep: View {
    let item: ChatItem

    var body: some View {
        HStack(alignment: .firstTextBaseline, spacing: 8) {
            Group {
                switch item.status {
                case "running":
                    // A spinner has no baseline to line up with the title, so
                    // it goes where the checkmark will be.
                    Image(systemName: "checkmark").hidden().overlay { ProgressView().controlSize(.mini) }
                case "failed": Image(systemName: "xmark").foregroundStyle(Theme.fail)
                default: Image(systemName: "checkmark").foregroundStyle(Theme.ready)
                }
            }
            .font(.caption.weight(.bold))
            .frame(width: 16)
            VStack(alignment: .leading, spacing: 2) {
                Text(item.title ?? "")
                if item.status == "failed", let text = item.text, !text.isEmpty {
                    Text(text).font(.caption).foregroundStyle(Theme.dim)
                }
            }
            .font(.subheadline)
            .foregroundStyle(Theme.muted)
        }
        .accessibilityElement(children: .combine)
    }
}

/// A sandbox the assistant worked with, as it is now.
private struct ChatSandboxCard: View {
    let name: String
    let open: () -> Void

    @Environment(AppModel.self) private var app

    var body: some View {
        if let s = app.sandboxes[name] {
            Button(action: open) {
                HStack(spacing: 12) {
                    StatusBadge(state: s.state, size: 26)
                    VStack(alignment: .leading, spacing: 2) {
                        Text(s.title.isEmpty ? s.name : s.title).font(.subheadline.weight(.semibold)).foregroundStyle(Theme.text)
                        Text([app.project(s.projectId)?.name, s.statusText].compactMap { $0 }.filter { !$0.isEmpty }.joined(separator: " · "))
                            .font(.caption).foregroundStyle(Theme.muted)
                    }
                    .lineLimit(1)
                    Spacer(minLength: 0)
                    Image(systemName: "chevron.right").font(.caption.weight(.semibold)).foregroundStyle(Theme.dim)
                }
                .padding(12)
                .background(RailBackground(rail: s.state.color))
            }
            .buttonStyle(.plain)
        } else {
            Text("\(name) is gone").font(.subheadline).foregroundStyle(Theme.dim)
        }
    }
}
