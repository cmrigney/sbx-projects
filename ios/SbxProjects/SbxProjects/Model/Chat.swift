import Foundation

/// One entry of the chat with the assistant, as internal/assistant/types.go
/// sends it.
nonisolated struct ChatItem: Decodable, Identifiable, Equatable, Sendable {
    let id: Int64
    /// "user", "text", "tool", "ask", "image", "notice" or "error".
    let kind: String
    /// Markdown, in the assistant's own words. An image's caption.
    let text: String?
    /// What a tool is doing.
    let title: String?
    /// "running", "done" or "failed".
    let status: String?
    /// A sandbox the tool started or worked with.
    let sandbox: String?
    let image: ChatImage?
    /// What the user attached to a message.
    let files: [ChatFile]?
    let options: [ChatOption]?
    /// The label of the option picked. An ask without one is open.
    let answer: String?
    /// Signing in to the assistant's agent fixes this error.
    let signIn: Bool?
}

/// A picture the Mac keeps with the chat. An ID always means the same one.
nonisolated struct ChatImage: Decodable, Equatable, Sendable {
    let id: Int64
    let width: Int
    let height: Int
}

/// A file the user attached. One with an image can be shown.
nonisolated struct ChatFile: Decodable, Equatable, Identifiable, Sendable {
    let name: String
    let image: ChatImage?

    /// The Mac gives each file of a message its own name.
    var id: String { name }
}

nonisolated struct ChatOption: Decodable, Identifiable, Hashable, Sendable {
    let id: String
    let label: String
}

nonisolated struct ChatState: Decodable, Equatable, Sendable {
    /// Changes with each new conversation.
    let chat: Int64
    /// "idle", "starting", "working" or "waiting".
    let status: String
    let detail: String?
    let title: String?
    /// Empty for the agent's default.
    let model: String
    let models: [ChatOption]?
    /// How many of the sandboxes it started may run at once.
    let limit: Int

    var busy: Bool { status != "idle" }
    var waiting: Bool { status == "waiting" }
}

/// A "snapshot" has every item, and a "change" only those that changed.
nonisolated struct ChatEvent: Decodable, Sendable {
    let type: String
    let state: ChatState
    let items: [ChatItem]?
}

nonisolated struct Chat: Equatable, Sendable {
    var state: ChatState
    var items: [ChatItem]

    /// The API's MaxLimit.
    static let maxLimit = 20

    /// The chat after an event.
    static func applying(_ event: ChatEvent, to chat: Chat?) -> Chat {
        var items = event.type == "snapshot" ? [] : chat?.items ?? []
        for item in event.items ?? [] {
            // What changes is nearly always the last item.
            if let i = items.lastIndex(where: { $0.id == item.id }) {
                items[i] = item
            } else {
                items.append(item)
            }
        }
        items.sort { $0.id < $1.id }
        return Chat(state: event.state, items: items)
    }

    /// The oldest question still waiting for the user.
    var openAsk: ChatItem? {
        state.waiting ? items.first { $0.kind == "ask" && ($0.answer ?? "").isEmpty } : nil
    }

    /// The chat as it's drawn: steps in a row are one block, with each
    /// sandbox they touched shown once, and so are pictures.
    enum Block: Equatable, Identifiable, Sendable {
        case item(ChatItem)
        case steps([ChatItem], sandboxes: [String])
        case images([ChatItem])

        var id: Int64 {
            switch self {
            case .item(let item): item.id
            case .steps(let steps, _): steps[0].id
            case .images(let images): images[0].id
            }
        }
    }

    var blocks: [Block] {
        var out: [Block] = []
        for item in items {
            if item.kind == "image", item.image != nil {
                var images: [ChatItem] = []
                if case .images(let before)? = out.last {
                    images = before
                    out.removeLast()
                }
                out.append(.images(images + [item]))
                continue
            }
            guard item.kind == "tool" else {
                out.append(.item(item))
                continue
            }
            var steps: [ChatItem] = [], sandboxes: [String] = []
            if case .steps(let s, let b)? = out.last {
                (steps, sandboxes) = (s, b)
                out.removeLast()
            }
            steps.append(item)
            if let name = item.sandbox, !name.isEmpty, !sandboxes.contains(name) {
                sandboxes.append(name)
            }
            out.append(.steps(steps, sandboxes: sandboxes))
        }
        return out
    }
}
