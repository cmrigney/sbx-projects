import SwiftUI

enum Screen: Hashable {
    case assistant
    case terminal(String)
}

/// The assistant, then every sandbox. It opens on the assistant, which is
/// what the watch is mostly for.
struct HomeView: View {
    @Environment(WatchModel.self) private var model
    @State var path: [Screen] = [.assistant]
    @AppStorage("terminalText") private var size = TerminalSize.medium

    var body: some View {
        NavigationStack(path: $path) {
            List {
                NavigationLink(value: Screen.assistant) { assistant }
                    .listRowBackground(row)
                ForEach(StatusGroup.allCases, id: \.self) { group in
                    let list = model.sandboxes(in: group)
                    if !list.isEmpty {
                        Section(group.label) {
                            ForEach(list) { s in
                                NavigationLink(value: Screen.terminal(s.name)) { SandboxRow(sandbox: s, project: model.projectName(s)) }
                                    .listRowBackground(row)
                            }
                        }
                    }
                }
                if model.sandboxes.isEmpty, model.phase == .live {
                    Text(model.listed ? "No sandboxes yet. Ask the assistant to start one." : "Loading…")
                        .font(.footnote).foregroundStyle(Theme.muted)
                        .listRowBackground(Color.clear)
                }
                Section("Terminal") {
                    Picker("Text size", selection: $size) {
                        ForEach(TerminalSize.allCases, id: \.self) { Text($0.label) }
                    }
                    .listRowBackground(row)
                }
            }
            .navigationTitle("Sandboxes")
            .navigationDestination(for: Screen.self) { screen in
                switch screen {
                case .assistant: ChatView()
                case .terminal(let name): TerminalView(name: name)
                }
            }
            .onChange(of: model.server?.id) { old, _ in
                // The next Mac may have a sandbox with the same name.
                if old != nil { path.removeAll { $0 != .assistant } }
            }
            .task(id: path.isEmpty) {
                // Only while the list is on screen.
                while path.isEmpty, !Task.isCancelled {
                    await model.loadSandboxes()
                    try? await Task.sleep(for: .seconds(model.listed ? 5 : 1))
                }
            }
            .overlay {
                if path.isEmpty { ConnectionCover() }
            }
        }
    }

    private var row: some View {
        RoundedRectangle(cornerRadius: Theme.radius, style: .continuous).fill(Theme.panel)
    }

    private var assistant: some View {
        HStack(spacing: 10) {
            Image(systemName: "sparkles").foregroundStyle(Theme.accent)
            VStack(alignment: .leading, spacing: 1) {
                Text("Assistant").font(.headline).foregroundStyle(Theme.text)
                if let state = model.chat?.state, state.busy {
                    Text(state.waiting ? "Needs an answer" : "Working")
                        .font(.caption2).foregroundStyle(state.waiting ? Theme.needs : Theme.work)
                }
            }
        }
    }
}

private struct SandboxRow: View {
    let sandbox: Sandbox
    let project: String

    var body: some View {
        HStack(spacing: 10) {
            Image(systemName: sandbox.state.symbol)
                .font(.caption.weight(.heavy))
                .foregroundStyle(sandbox.state.color)
                .frame(width: 20)
            VStack(alignment: .leading, spacing: 1) {
                Text(sandbox.title.isEmpty ? sandbox.name : sandbox.title)
                    .font(.subheadline.weight(.semibold)).foregroundStyle(Theme.text).lineLimit(2)
                Text([project, sandbox.statusText].filter { !$0.isEmpty }.joined(separator: " · "))
                    .font(.caption2).foregroundStyle(Theme.muted).lineLimit(1)
            }
        }
        .accessibilityElement(children: .combine)
    }
}

/// Says why there's nothing to show, over a screen that has nothing.
struct ConnectionCover: View {
    @Environment(WatchModel.self) private var model

    var body: some View {
        switch model.phase {
        case .live:
            EmptyView()
        case .connecting:
            if !hasContent { cover { ProgressView(); Text("Connecting…").foregroundStyle(Theme.muted) } }
        case .needsPhone:
            message("iphone", "Open SbxProjects on your iPhone", "Your watch gets your Mac from it. Keep it nearby.", again: true)
        case .unpaired:
            message("iphone", "Pair your iPhone first", "Pair it with your Mac in SbxProjects. Your watch follows.", again: true)
        case .offline(let why):
            if !hasContent { message("wifi.slash", "Can't connect", why, again: true) }
        case .signedOut:
            message("lock", "Signed out", "Your Mac doesn't accept this iPhone and watch any more. Pair again on your iPhone.", again: true)
        }
    }

    private var hasContent: Bool { model.chat != nil || !model.sandboxes.isEmpty }

    private func message(_ symbol: String, _ title: String, _ text: String, again: Bool) -> some View {
        cover {
            Image(systemName: symbol).font(.title3).foregroundStyle(Theme.accent)
            Text(title).font(.headline).foregroundStyle(Theme.text)
            Text(text).font(.footnote).foregroundStyle(Theme.muted)
            if again {
                Button("Try Again") { model.retry() }.buttonStyle(PanelButtonStyle()).padding(.top, 4)
            }
        }
    }

    private func cover(@ViewBuilder _ content: () -> some View) -> some View {
        ScrollView {
            VStack(spacing: 6) { content() }
                .multilineTextAlignment(.center)
                .frame(maxWidth: .infinity)
                .padding(.top, 8)
        }
        .background(.black)
    }
}

#if DEBUG
#Preview("Sandboxes") {
    HomeView(path: []).environment(WatchModel(phase: .live, chat: Samples.chat, projects: Samples.projects, sandboxes: Samples.sandboxes))
}

#Preview("No iPhone") {
    ConnectionCover().environment(WatchModel(phase: .needsPhone))
}
#endif
