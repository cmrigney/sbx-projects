import SwiftUI
import UIKit

/// Where images read out of a sandbox are kept for Quick Look, which opens
/// files rather than data. Cleared each time a reply or the chat opens.
enum ReplyImageFiles {
    static let dir = FileManager.default.temporaryDirectory.appendingPathComponent("reply-images", isDirectory: true)

    static func clear() {
        try? FileManager.default.removeItem(at: dir)
    }

    static func save(_ data: Data, named name: String) throws -> URL {
        // A folder each, so two images with the same name both stay.
        let folder = dir.appendingPathComponent(UUID().uuidString, isDirectory: true)
        try FileManager.default.createDirectory(at: folder, withIntermediateDirectories: true)
        let file = folder.appendingPathComponent(name)
        try data.write(to: file)
        return file
    }
}

/// One image from the agent's reply. Tapping it opens the file in Quick
/// Look, which zooms, shares and saves it.
struct ReplyImageTile: View {
    let sandbox: String
    let path: String
    var alt: String = ""
    /// Inline in the reply's text, larger than in the gallery after it.
    var inline = false
    let onOpen: (URL) -> Void

    @Environment(AppModel.self) private var app
    @State private var phase: Phase = .loading

    enum Phase {
        case loading
        case shown(UIImage, URL)
        case gone
        case failed(String)
    }

    var body: some View {
        content
            .frame(maxWidth: .infinity)
            .background(Theme.panel2)
            .clipShape(RoundedRectangle(cornerRadius: 10, style: .continuous))
            .overlay(RoundedRectangle(cornerRadius: 10, style: .continuous).strokeBorder(Theme.line, lineWidth: 1))
            .task(id: path) { await load() }
    }

    @ViewBuilder
    private var content: some View {
        switch phase {
        case .loading:
            ProgressView()
                .frame(maxWidth: .infinity, minHeight: inline ? 160 : 110)
        case .shown(let image, let file):
            Button {
                onOpen(file)
            } label: {
                Image(uiImage: image)
                    .resizable()
                    .aspectRatio(contentMode: .fit)
                    .frame(maxWidth: .infinity, maxHeight: inline ? 360 : 140)
            }
            .buttonStyle(.plain)
            .accessibilityLabel(alt.isEmpty ? "Open \(name)" : "Open \(alt)")
        case .gone:
            note("photo", "\(name) isn't in the sandbox anymore")
        case .failed(let message):
            note("exclamationmark.triangle", "\(name): \(message)")
        }
    }

    private var name: String { (path as NSString).lastPathComponent }

    private func note(_ icon: String, _ text: String) -> some View {
        Label(text, systemImage: icon)
            .font(.footnote)
            .foregroundStyle(Theme.dim)
            .frame(maxWidth: .infinity, alignment: .leading)
            .padding(12)
    }

    private func load() async {
        guard case .loading = phase else { return }
        do {
            let data = try await app.image(sandbox, path: path)
            guard let image = UIImage(data: data) else {
                phase = .failed("The file isn't an image the app can show")
                return
            }
            let file = try ReplyImageFiles.save(data, named: name)
            phase = .shown(image, file)
        } catch APIError.server(let status, _) where status == 404 {
            phase = .gone
        } catch {
            // Scrolled away or closed; it loads again when it's back.
            if Task.isCancelled || (error as? URLError)?.code == .cancelled { return }
            phase = .failed(error.localizedDescription)
        }
    }
}

/// The images a reply names but doesn't show itself, such as a path in a
/// sentence.
struct ReplyImageGallery: View {
    let sandbox: String
    let paths: [String]
    let onOpen: (URL) -> Void

    var body: some View {
        if !paths.isEmpty {
            VStack(alignment: .leading, spacing: 10) {
                Label(paths.count == 1 ? "Image" : "\(paths.count) images", systemImage: "photo.on.rectangle")
                    .font(.caption.weight(.semibold))
                    .textCase(.uppercase)
                    .foregroundStyle(Theme.muted)
                LazyVGrid(columns: [GridItem(.adaptive(minimum: 140), spacing: 12)], spacing: 12) {
                    ForEach(paths, id: \.self) { p in
                        VStack(alignment: .leading, spacing: 4) {
                            ReplyImageTile(sandbox: sandbox, path: p, onOpen: onOpen)
                            Text((p as NSString).lastPathComponent)
                                .font(.caption2.monospaced())
                                .foregroundStyle(Theme.dim)
                                .lineLimit(1)
                                .truncationMode(.middle)
                        }
                    }
                }
            }
        }
    }
}
