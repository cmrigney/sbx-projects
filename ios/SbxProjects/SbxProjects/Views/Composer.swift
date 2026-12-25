import PhotosUI
import SwiftUI
import UIKit
import UniformTypeIdentifiers

/// Types a message into the agent's session. A stopped sandbox is started,
/// and an agent that isn't running is started with the message. Attached
/// photos and files are copied into the sandbox and the message names
/// their paths there.
struct Composer: View {
    let sandbox: Sandbox
    var placeholder: String?
    var focused: FocusState<Bool>.Binding
    var onSent: () -> Void = {}

    @Environment(AppModel.self) private var app
    @State private var text = ""

    var body: some View {
        MessageBox(text: $text, placeholder: placeholder ?? "Message \(sandbox.agentLabel)", focused: focused, blocked: sandbox.busy) { message, files in
            guard await app.send(message, files: files, to: sandbox.name) else { return false }
            onSent()
            return true
        }
    }
}

/// Where a message is typed, and photos and files are attached to it. What
/// is in it stays when sending fails.
struct MessageBox: View {
    @Binding var text: String
    let placeholder: String
    var focused: FocusState<Bool>.Binding
    /// Keeps the message from being sent for now.
    var blocked = false
    /// Given while there is something to stop, which the button does when
    /// there is nothing to send.
    var stop: (() -> Void)?
    /// Sends the message, and says whether that worked.
    let onSend: (String, [Attachment]) async -> Bool

    @State private var files: [Attachment] = []
    @State private var sending = false
    @State private var loading = false
    @State private var choosingPhotos = false
    @State private var choosingFiles = false
    @State private var photos: [PhotosPickerItem] = []
    @State private var attachError: String?

    private var trimmed: String { text.trimmingCharacters(in: .whitespacesAndNewlines) }
    private var empty: Bool { trimmed.isEmpty && files.isEmpty && !loading }
    private var canSend: Bool { !empty && !sending && !loading && !blocked }
    private var stops: Bool { stop != nil && empty && !sending }

    var body: some View {
        let shape = RoundedRectangle(cornerRadius: 14, style: .continuous)
        VStack(alignment: .leading, spacing: 0) {
            if !files.isEmpty || loading {
                attachments
            }
            HStack(alignment: .bottom, spacing: 10) {
                attachMenu
                TextField(placeholder, text: $text, axis: .vertical)
                    .lineLimit(1...6)
                    .focused(focused)
                    .padding(.vertical, 8)
                let ready = canSend || stops
                Button {
                    if stops { stop?() } else { send() }
                } label: {
                    Group {
                        if sending {
                            ProgressView().controlSize(.small).tint(Theme.accentInk)
                        } else {
                            Image(systemName: stops ? "stop.fill" : "arrow.up").font(.body.weight(.bold))
                        }
                    }
                    .frame(width: 34, height: 34)
                    .foregroundStyle(ready || sending ? Theme.accentInk : Theme.dim)
                    .background(ready || sending ? Theme.accentFill : Theme.panel2, in: RoundedRectangle(cornerRadius: 9, style: .continuous))
                }
                .disabled(!ready)
                .accessibilityLabel(stops ? "Stop" : "Send")
            }
            .padding(.leading, 6)
            .padding(.trailing, 5)
            .padding(.vertical, 5)
        }
        .background(Theme.panel, in: shape)
        .overlay(shape.strokeBorder(focused.wrappedValue ? Theme.accent.opacity(0.7) : Theme.line, lineWidth: 1))
        .padding(.horizontal)
        .padding(.vertical, 8)
        .background(.bar)
        .photosPicker(isPresented: $choosingPhotos, selection: $photos, maxSelectionCount: 10, matching: .images)
        .onChange(of: photos) { _, items in
            guard !items.isEmpty else { return }
            photos = []
            Task { await addPhotos(items) }
        }
        .fileImporter(isPresented: $choosingFiles, allowedContentTypes: [.item], allowsMultipleSelection: true) { result in
            switch result {
            case .success(let urls): Task { await addFiles(urls) }
            case .failure(let error): attachError = error.localizedDescription
            }
        }
        .alert("Couldn't attach", isPresented: Binding(get: { attachError != nil }, set: { if !$0 { attachError = nil } })) {
            Button("OK", role: .cancel) {}
        } message: {
            Text(attachError ?? "")
        }
    }

    private var attachMenu: some View {
        Menu {
            Button("Photo Library", systemImage: "photo.on.rectangle") { choosingPhotos = true }
            Button("Choose File", systemImage: "folder") { choosingFiles = true }
        } label: {
            Image(systemName: "paperclip")
                .font(.body.weight(.semibold))
                .foregroundStyle(Theme.accent)
                .frame(width: 34, height: 34)
        }
        .disabled(sending)
        .accessibilityLabel("Attach")
    }

    /// Tapping a file adds its name to the message, so the message can say
    /// which file it means.
    private var attachments: some View {
        ScrollView(.horizontal, showsIndicators: false) {
            HStack(spacing: 6) {
                ForEach(files) { f in
                    HStack(spacing: 4) {
                        Button {
                            mention(f)
                        } label: {
                            HStack(spacing: 5) {
                                Image(systemName: f.mimeType.hasPrefix("image/") ? "photo" : "doc")
                                Text(f.name).lineLimit(1).truncationMode(.middle)
                                Text(ByteCountFormatter.string(fromByteCount: Int64(f.data.count), countStyle: .file))
                                    .foregroundStyle(Theme.dim)
                            }
                        }
                        .accessibilityHint("Mentions it in the message")
                        Button {
                            files.removeAll { $0.id == f.id }
                        } label: {
                            Image(systemName: "xmark").font(.caption2.weight(.bold)).foregroundStyle(Theme.muted)
                        }
                        .accessibilityLabel("Remove \(f.name)")
                    }
                    .font(.caption.monospaced())
                    .foregroundStyle(Theme.text)
                    .frame(maxWidth: 220)
                    .padding(.horizontal, 8)
                    .padding(.vertical, 6)
                    .background(Theme.panel2, in: RoundedRectangle(cornerRadius: 8, style: .continuous))
                    .overlay(RoundedRectangle(cornerRadius: 8, style: .continuous).strokeBorder(Theme.line, lineWidth: 1))
                }
                if loading {
                    ProgressView().controlSize(.small).padding(.horizontal, 8)
                }
            }
            .padding(.horizontal, 8)
            .padding(.top, 8)
        }
    }

    private func mention(_ f: Attachment) {
        let gap = text.isEmpty || text.last?.isWhitespace == true ? "" : " "
        text += gap + f.name + " "
        focused.wrappedValue = true
    }

    private func add(_ name: String, _ data: Data, _ mimeType: String) {
        let unique = Attachment.uniqueName(Attachment.safeName(name), among: files.map(\.name))
        files.append(Attachment(name: unique, data: data, mimeType: mimeType))
    }

    /// Why another file of `bytes` can't go in this message, or nil when it
    /// can. The Mac would refuse it, so it is better not to read it at all.
    private func overLimit(adding bytes: Int, _ what: String) -> String? {
        if files.count >= Attachment.maxFiles {
            return "A message can carry at most \(Attachment.maxFiles) files."
        }
        let total = files.reduce(0) { $0 + $1.data.count } + bytes
        if total > Attachment.maxBytes {
            let limit = ByteCountFormatter.string(fromByteCount: Int64(Attachment.maxBytes), countStyle: .file)
            return "\(what) would take this message over \(limit). Send it on its own or pick something smaller."
        }
        return nil
    }

    /// Photos arrive as JPEG, since agents can't read HEIC.
    private func addPhotos(_ items: [PhotosPickerItem]) async {
        loading = true
        defer { loading = false }
        for item in items {
            if let problem = overLimit(adding: 0, "A photo") {
                attachError = problem
                return
            }
            guard let data = try? await item.loadTransferable(type: Data.self) else {
                attachError = "A photo couldn't be loaded. If it's in iCloud, try again once it has downloaded."
                continue
            }
            let isPNG = item.supportedContentTypes.contains(.png)
            let photo: (String, Data, String)? = isPNG
                ? ("photo.png", data, "image/png")
                : UIImage(data: data)?.jpegData(compressionQuality: 0.85).map { ("photo.jpg", $0, "image/jpeg") }
            guard let photo else {
                attachError = "A photo isn't in a format that can be sent."
                continue
            }
            if let problem = overLimit(adding: photo.1.count, "A photo") {
                attachError = problem
                return
            }
            add(photo.0, photo.1, photo.2)
        }
    }

    /// Checks each file's size before reading it, and reads it off the main
    /// thread, so a large video or archive is refused without loading it.
    private func addFiles(_ urls: [URL]) async {
        loading = true
        defer { loading = false }
        for url in urls {
            let name = url.lastPathComponent
            let scoped = url.startAccessingSecurityScopedResource()
            defer { if scoped { url.stopAccessingSecurityScopedResource() } }
            // A file not downloaded from iCloud yet may not know its size;
            // it is checked again once read.
            let size = (try? url.resourceValues(forKeys: [.fileSizeKey]).fileSize) ?? 0
            if let problem = overLimit(adding: size, name) {
                attachError = problem
                return
            }
            do {
                let data = try await Task.detached { try Data(contentsOf: url, options: .mappedIfSafe) }.value
                if let problem = overLimit(adding: data.count, name) {
                    attachError = problem
                    return
                }
                let type = UTType(filenameExtension: url.pathExtension)?.preferredMIMEType ?? "application/octet-stream"
                add(name, data, type)
            } catch {
                attachError = "\(name) couldn't be read: \(error.localizedDescription)"
            }
        }
    }

    private func send() {
        let message = trimmed
        let sent = files
        sending = true
        Task {
            if await onSend(message, sent) {
                text = ""
                files = []
            }
            sending = false
        }
    }
}
