import SwiftUI
import UIKit

/// Pictures the assistant showed together: one as large as fits, several
/// side by side to compare.
struct ChatImages: View {
    let images: [ChatItem]
    let onOpen: (URL) -> Void

    var body: some View {
        if images.count == 1, let image = images[0].image {
            ChatImageTile(image: image, caption: images[0].text ?? "", ratio: ratio(image), onOpen: onOpen)
        } else if let first = images.first?.image {
            // One shape for all of them, so they line up.
            let shape = min(2, max(0.5, ratio(first)))
            LazyVGrid(columns: [GridItem(.flexible(), spacing: 12, alignment: .top), GridItem(.flexible(), alignment: .top)], spacing: 12) {
                ForEach(images) { item in
                    if let image = item.image {
                        ChatImageTile(image: image, caption: item.text ?? "", ratio: shape, onOpen: onOpen)
                    }
                }
            }
        }
    }

    private func ratio(_ image: ChatImage) -> CGFloat {
        CGFloat(max(1, image.width)) / CGFloat(max(1, image.height))
    }
}

/// What the user attached to a message: images as thumbnails, the rest by
/// name.
struct ChatFiles: View {
    let files: [ChatFile]
    let onOpen: (URL) -> Void

    var body: some View {
        VStack(alignment: .trailing, spacing: 8) {
            let pictures = files.filter { $0.image != nil }
            if !pictures.isEmpty {
                // Rows of three, against the message's side.
                let rows = stride(from: 0, to: pictures.count, by: 3).map { Array(pictures[$0..<min($0 + 3, pictures.count)]) }
                ForEach(rows, id: \.first?.id) { row in
                    HStack(spacing: 8) {
                        ForEach(row) { file in
                            if let image = file.image {
                                ChatImageTile(image: image, caption: file.name, ratio: 1, thumbnail: true, onOpen: onOpen)
                                    .frame(width: 88, height: 88)
                            }
                        }
                    }
                }
            }
            ForEach(files.filter { $0.image == nil }) { file in
                Label(file.name, systemImage: "doc")
                    .font(.caption.monospaced())
                    .foregroundStyle(Theme.muted)
                    .lineLimit(1)
                    .truncationMode(.middle)
                    .padding(.horizontal, 10)
                    .padding(.vertical, 7)
                    .background(Theme.panel2, in: RoundedRectangle(cornerRadius: 10, style: .continuous))
            }
        }
        .padding(.leading, 48)
        .frame(maxWidth: .infinity, alignment: .trailing)
    }
}

/// One picture with its caption. Tapping it opens the file in Quick Look,
/// which zooms, shares and saves it.
private struct ChatImageTile: View {
    let image: ChatImage
    let caption: String
    let ratio: CGFloat
    /// Fills its frame, with no caption.
    var thumbnail = false
    let onOpen: (URL) -> Void

    @Environment(AppModel.self) private var app
    @State private var phase: Phase = .loading
    @State private var tries = 0

    private enum Phase {
        case loading
        case shown(UIImage, URL)
        case gone
        case failed(String)
    }

    var body: some View {
        VStack(alignment: .leading, spacing: 4) {
            // Sized before it loads, so the chat doesn't jump.
            Color.clear
                .aspectRatio(ratio, contentMode: .fit)
                .overlay { content }
                .background(Theme.panel2)
                .clipShape(RoundedRectangle(cornerRadius: 10, style: .continuous))
                .overlay(RoundedRectangle(cornerRadius: 10, style: .continuous).strokeBorder(Theme.line, lineWidth: 1))
                .frame(maxWidth: 360 * ratio, maxHeight: 360, alignment: .leading)
            if !thumbnail {
                Text(caption).font(.footnote).foregroundStyle(Theme.muted)
            }
        }
        .frame(maxWidth: .infinity, alignment: .leading)
        .task(id: tries) { await load() }
    }

    @ViewBuilder
    private var content: some View {
        switch phase {
        case .loading:
            ProgressView()
        case .shown(let picture, let file):
            Button {
                onOpen(file)
            } label: {
                Image(uiImage: picture).resizable().aspectRatio(contentMode: thumbnail ? .fill : .fit)
            }
            .buttonStyle(.plain)
            .accessibilityLabel("Open \(caption)")
        case .gone:
            note("This picture isn't kept anymore")
        case .failed(let message):
            Button {
                phase = .loading
                tries += 1
            } label: {
                note("\(message) Tap to try again.")
            }
            .buttonStyle(.plain)
        }
    }

    private func note(_ text: String) -> some View {
        Text(text).font(.footnote).foregroundStyle(Theme.dim).multilineTextAlignment(.center).padding(8)
    }

    private func load() async {
        guard case .loading = phase else { return }
        do {
            let data = try await app.chatImage(image.id)
            guard let full = UIImage(data: data) else {
                phase = .failed("The app can't show this picture.")
                return
            }
            // Drawn from a smaller copy, as a screenshot can be far larger
            // than the screen. Quick Look opens the file itself.
            let scale = min(1, 1200 / max(full.size.width, full.size.height, 1))
            let size = CGSize(width: max(1, full.size.width * scale), height: max(1, full.size.height * scale))
            let small = await full.byPreparingThumbnail(ofSize: size) ?? full
            phase = .shown(small, try ReplyImageFiles.save(data, named: fileName(data)))
        } catch APIError.server(let status, _) where status == 404 {
            phase = .gone
        } catch {
            // Scrolled away or closed; it loads again when it's back.
            if Task.isCancelled || (error as? URLError)?.code == .cancelled { return }
            phase = .failed(error.localizedDescription)
        }
    }

    /// Quick Look shows the name, so it's the caption.
    private func fileName(_ data: Data) -> String {
        let kind = switch data.first {
        case 0xFF: "jpeg"
        case 0x47: "gif"
        default: "png"
        }
        let base = thumbnail ? (caption as NSString).deletingPathExtension : caption
        let name = base.components(separatedBy: CharacterSet(charactersIn: "/:\n")).joined(separator: " ").prefix(60)
        return "\(name.isEmpty ? "Picture" : String(name)).\(kind)"
    }
}
