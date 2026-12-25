import SwiftUI
import UIKit

struct SandboxDetailView: View {
    let name: String

    @Environment(AppModel.self) private var app
    @Environment(\.dismiss) private var dismiss
    @State private var detail: SandboxDetail?
    @State private var loadError: String?
    @State private var tab: Tab = .activity
    @State private var showReply = false
    @State private var diffPath: DiffTarget?
    @State private var confirmRemove = false
    @State private var attached: TerminalKind?
    @FocusState private var composing: Bool

    enum Tab: String, CaseIterable {
        case activity = "Activity", changes = "Changes", setup = "Setup"
    }

    /// The list's view is the freshest; the detail fills in the rest.
    private var sandbox: Sandbox? { app.sandboxes[name] ?? detail?.sandbox }

    var body: some View {
        Group {
            if let sandbox {
                content(sandbox)
            } else if let loadError {
                ContentUnavailableView("Couldn't load \(name)", systemImage: "exclamationmark.triangle", description: Text(loadError))
            } else {
                ProgressView()
            }
        }
        .navigationTitle(sandbox?.name ?? name)
        .navigationBarTitleDisplayMode(.inline)
        .background(Theme.bg)
        // Every change to the sandbox reloads its tabs.
        .task(id: app.sandboxes[name]) { await load() }
        .onChange(of: app.sandboxes[name] == nil) { _, gone in
            if gone && detail != nil { dismiss() }
        }
        .sheet(isPresented: $showReply) {
            if let sandbox { ReplySheet(sandbox: sandbox) }
        }
        .sheet(item: $diffPath) { DiffView(name: name, jumpTo: $0.path) }
        .fullScreenCover(item: $attached) { TerminalScreen(name: name, shell: $0 == .shell) }
    }

    private func load() async {
        do {
            detail = try await app.detail(name)
            loadError = nil
        } catch is CancellationError {
        } catch {
            loadError = error.localizedDescription
        }
    }

    private func content(_ s: Sandbox) -> some View {
        ScrollView {
            VStack(alignment: .leading, spacing: 16) {
                header(s)
                if s.state == .needsYou {
                    Callout(color: Theme.needs, icon: "apple.terminal", head: "\(s.agentLabel) is asking", at: s.activeAt,
                            text: s.statusText, link: "Answer below") { composing = true }
                } else if s.unread && s.hasReply {
                    Callout(color: Theme.accent, icon: "text.bubble", head: "New reply", at: s.activeAt,
                            text: s.statusText, link: "Read it") { showReply = true }
                }
                Picker("Tab", selection: $tab) {
                    ForEach(Tab.allCases, id: \.self) { Text($0.rawValue) }
                }
                .pickerStyle(.segmented)
                switch tab {
                case .activity: ActivityTab(sandbox: s, detail: detail)
                case .changes: ChangesTab(sandbox: s, detail: detail, openDiff: { diffPath = DiffTarget(path: $0) })
                case .setup: SetupTab(sandbox: s, detail: detail)
                }
            }
            .padding(.horizontal)
            .padding(.bottom, 24)
        }
        .scrollDismissesKeyboard(.interactively)
        // Inside the inset, so it floats above the message box.
        .assistantButton(viewing: s.name)
        .safeAreaInset(edge: .bottom) { Composer(sandbox: s, focused: $composing) }
        .toolbar {
            ToolbarItemGroup(placement: .topBarTrailing) {
                // A tap attaches; a long press offers a shell too.
                Menu {
                    Button { attached = .agent } label: { Label("Attach to the agent", systemImage: "apple.terminal") }
                    Button { attached = .shell } label: { Label("Open a shell", systemImage: "terminal") }
                } label: {
                    Label("Attach", systemImage: "apple.terminal")
                } primaryAction: {
                    attached = .agent
                }
                .disabled(s.busy)
                actions(s)
            }
        }
        .confirmationDialog("Remove \(s.name)?", isPresented: $confirmRemove, titleVisibility: .visible) {
            Button("Remove", role: .destructive) { Task { await app.remove(s.name) } }
        } message: {
            Text(removeMessage(s))
        }
    }

    private func header(_ s: Sandbox) -> some View {
        VStack(alignment: .leading, spacing: 8) {
            HStack(spacing: 10) {
                StatusTag(state: s.state)
                if let at = s.activeAt {
                    Text(shortAgo(at)).font(.caption.monospaced()).foregroundStyle(Theme.dim)
                }
            }
            Text(s.title)
                .font(.title2.bold())
                .foregroundStyle(Theme.text)
            if let branch = s.branch {
                BranchLabel(branch: branch).font(.mono).foregroundStyle(Theme.muted)
            }
            // The callout below says it in full.
            if s.state != .needsYou && !(s.unread && s.hasReply) {
                Text(s.statusText)
                    .font(.subheadline)
                    .foregroundStyle(s.state == .failed ? Theme.fail : Theme.muted)
                    .lineLimit(2)
            }
            FlowTags(tags: tags(s))
        }
        .padding(.top, 8)
    }

    private func tags(_ s: Sandbox) -> [String] {
        var t = [s.modelLabel.map { "\(s.agentLabel) · \($0)" } ?? s.agentLabel]
        if let cpus = s.cpus, let mem = s.memoryMiB, cpus > 0 {
            t.append("\(cpus) cpu · \(memoryLabel(mem))")
        }
        t.append(s.clone ? "private clone" : "your working tree")
        return t
    }

    private func actions(_ s: Sandbox) -> some View {
        Menu {
            Button { showReply = true } label: { Label("Last reply", systemImage: "text.bubble") }
                .disabled(!s.hasReply)
            Button { Task { await app.openPR(s.name) } } label: { Label("Open draft PR", systemImage: "arrow.triangle.pull") }
                .disabled(!s.canPR)
            Button { Task { await app.checkout(s.name) } } label: { Label("Check out on Mac", systemImage: "laptopcomputer.and.arrow.down") }
                .disabled(!s.canCheckout)
            Divider()
            if s.running {
                Button { Task { await app.stop(s.name) } } label: { Label("Stop", systemImage: "stop.circle") }
            } else {
                Button { Task { await app.resume(s.name) } } label: { Label("Resume", systemImage: "play.circle") }
            }
            Button(role: .destructive) { confirmRemove = true } label: { Label("Remove…", systemImage: "trash") }
        } label: {
            Image(systemName: "ellipsis.circle")
        }
        .disabled(s.busy)
    }

    private func removeMessage(_ s: Sandbox) -> String {
        var m = s.clone
            ? "This deletes the sandbox, its private clone and agent history. Commits that were not pushed are lost."
            : "This deletes the sandbox and its agent history."
        if s.running { m += " The sandbox is stopped first." }
        return m
    }
}

/// What Attach opens: the agent's session, or a shell beside it.
enum TerminalKind: Identifiable {
    case agent, shell
    var id: Self { self }
}

struct DiffTarget: Identifiable {
    var id: String { path ?? "" }
    let path: String?
}

/// The agent's question, or its unread reply, above the tabs.
private struct Callout: View {
    let color: Color
    let icon: String
    let head: String
    let at: Date?
    let text: String
    let link: String
    let action: () -> Void

    var body: some View {
        Button(action: action) {
            VStack(alignment: .leading, spacing: 8) {
                HStack {
                    Label(head.uppercased(), systemImage: icon)
                        .font(.system(size: 11.5, weight: .semibold, design: .monospaced))
                        .tracking(0.6)
                        .foregroundStyle(color)
                    Spacer()
                    if let at {
                        Text("\(shortAgo(at)) ago").font(.caption.monospaced()).foregroundStyle(Theme.dim)
                    }
                }
                Text(text)
                    .font(.body.weight(.medium))
                    .foregroundStyle(Theme.text)
                    .lineLimit(3)
                    .multilineTextAlignment(.leading)
                Text(link)
                    .font(.subheadline.weight(.semibold))
                    .foregroundStyle(color)
                    .padding(.top, 2)
            }
            .padding(.leading, 17)
            .padding([.trailing, .vertical], 14)
            .frame(maxWidth: .infinity, alignment: .leading)
            .background(RailBackground(rail: color, tint: 0.09))
        }
        .buttonStyle(.plain)
    }
}

/// Small mono tags that wrap onto more lines when they don't fit.
private struct FlowTags: View {
    let tags: [String]

    var body: some View {
        ViewThatFits(in: .horizontal) {
            HStack(spacing: 6) { ForEach(tags, id: \.self) { tag($0) } }
            VStack(alignment: .leading, spacing: 6) { ForEach(tags, id: \.self) { tag($0) } }
        }
    }

    private func tag(_ t: String) -> some View {
        Text(t)
            .font(.system(size: 11.5, weight: .medium, design: .monospaced))
            .foregroundStyle(Theme.muted)
            .padding(.horizontal, 8)
            .padding(.vertical, 5)
            .background(Theme.panel, in: RoundedRectangle(cornerRadius: 6, style: .continuous))
            .overlay(RoundedRectangle(cornerRadius: 6, style: .continuous).strokeBorder(Theme.line, lineWidth: 1))
    }
}
