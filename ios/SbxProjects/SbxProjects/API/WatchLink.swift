import CryptoKit
import Foundation
import ImageIO
import UniformTypeIdentifiers

/// What the iPhone and Apple Watch apps say to each other over
/// WatchConnectivity.
///
/// The iPhone keeps the watch told which Mac it shows, in the application
/// context. That is stored on both devices, so it never carries the token:
/// the watch asks for that in a message, which isn't stored, and puts it in
/// its own Keychain. Messages also carry the watch's requests to the Mac when
/// it can't reach it by itself.
nonisolated enum WatchLink {
    // MARK: The application context

    private static let serverKey = "server"
    private static let digestKey = "digest"
    private static let tokenKey = "token"

    /// The Mac the iPhone shows, or that it shows none. The digest tells the
    /// watch when the token it has is out of date.
    static func context(server: PairedServer?, token: String?) -> [String: Any] {
        guard let server, let token, let data = try? JSONEncoder().encode(server) else { return [serverKey: Data()] }
        return [serverKey: data, digestKey: digest(token)]
    }

    enum Context {
        /// The iPhone hasn't said anything yet.
        case unknown
        case unpaired
        case paired(PairedServer, digest: String)
    }

    static func parse(context: [String: Any]) -> Context {
        guard let data = context[serverKey] as? Data else { return .unknown }
        guard let server = try? JSONDecoder().decode(PairedServer.self, from: data), let digest = context[digestKey] as? String else { return .unpaired }
        return .paired(server, digest: digest)
    }

    static func digest(_ token: String) -> String {
        SHA256.hash(data: Data(token.utf8)).prefix(8).map { String(format: "%02x", $0) }.joined()
    }

    // MARK: Asking for the token

    static let credentialsRequest: [String: Any] = ["credentials": true]

    static func isCredentialsRequest(_ message: [String: Any]) -> Bool {
        message["credentials"] != nil
    }

    static func credentials(server: PairedServer?, token: String?) -> [String: Any] {
        guard let server, let token, let data = try? JSONEncoder().encode(server) else { return [serverKey: Data()] }
        return [serverKey: data, tokenKey: token]
    }

    static func parse(credentials: [String: Any]) -> (server: PairedServer, token: String)? {
        guard let data = credentials[serverKey] as? Data, let token = credentials[tokenKey] as? String,
              let server = try? JSONDecoder().decode(PairedServer.self, from: data) else { return nil }
        return (server, token)
    }

    // MARK: Requests to the Mac

    struct Request: Sendable {
        let serverID: String
        let method: String
        let path: String
        let body: Data?
        let timeout: TimeInterval

        init(serverID: String, method: String, path: String, body: Data?, timeout: TimeInterval) {
            self.serverID = serverID
            self.method = method
            self.path = path
            self.body = body
            self.timeout = timeout
        }

        /// What the watch app asks for, and so all that the iPhone passes on.
        private static let allowed = [
            "GET /v1/server", "GET /v1/projects", "GET /v1/sandboxes",
            "GET /v1/assistant", "GET /v1/assistant/images/*",
            "POST /v1/assistant/messages", "POST /v1/assistant/answer", "POST /v1/assistant/cancel", "POST /v1/assistant/new",
            "POST /v1/sandboxes/*/screen", "GET /v1/screens/*", "POST /v1/screens/*/input", "DELETE /v1/screens/*",
        ].map { $0.split(separator: "/", omittingEmptySubsequences: false) }

        static func allows(_ method: String, _ path: String) -> Bool {
            let parts = "\(method) \(path.prefix { $0 != "?" })".split(separator: "/", omittingEmptySubsequences: false)
            return allowed.contains { pattern in
                pattern.count == parts.count && zip(pattern, parts).allSatisfy { $0 == "*" ? isName($1) : $0 == $1 }
            }
        }

        /// Whether it stays one part of the path in a URL.
        private static func isName(_ part: Substring) -> Bool {
            guard let name = String(part).removingPercentEncoding else { return false }
            return !["", ".", ".."].contains(name) && !name.contains("/") && !name.contains("\\") && !part.contains("#")
        }

        init?(message: [String: Any]) {
            guard let serverID = message["id"] as? String, let method = message["method"] as? String,
                  let path = message["path"] as? String, Self.allows(method, path) else { return nil }
            self.init(serverID: serverID, method: method, path: path, body: message["body"] as? Data,
                      timeout: message["timeout"] as? Double ?? 20)
        }

        var message: [String: Any] {
            var m: [String: Any] = ["id": serverID, "method": method, "path": path, "timeout": timeout]
            m["body"] = body
            return m
        }
    }

    enum Response: Sendable {
        case answer(status: Int, data: Data)
        /// The iPhone couldn't get an answer from the Mac. Unless it was
        /// never sent, the request may have arrived all the same.
        case failed(String, sent: Bool)

        init(message: [String: Any]) {
            if let status = message["status"] as? Int, let data = message["data"] as? Data {
                let plain = data.isEmpty ? data : (try? (data as NSData).decompressed(using: .zlib)) as Data?
                self = plain.map { .answer(status: status, data: $0) } ?? .failed("Your iPhone sent something unreadable.", sent: true)
            } else {
                self = .failed(message["error"] as? String ?? "Your iPhone couldn't reach the Mac.", sent: message["sent"] as? Bool ?? true)
            }
        }

        var message: [String: Any] {
            switch self {
            case .answer(let status, let data): ["status": status, "data": WatchLink.pack(data)]
            case .failed(let why, let sent): ["error": why, "sent": sent]
            }
        }
    }

    /// WatchConnectivity refuses messages over 64 KB, so answers stay below
    /// it with room for the rest of the message.
    static let maxPacked = 60_000

    static func pack(_ data: Data) -> Data {
        data.isEmpty ? data : ((try? (data as NSData).compressed(using: .zlib)) as Data?) ?? data
    }

    /// The end of a chat too long for one message, from GET /v1/assistant.
    static func shortened(chat data: Data) -> Data {
        guard pack(data).count > maxPacked, var chat = try? JSONSerialization.jsonObject(with: data) as? [String: Any],
              var items = chat["items"] as? [Any] else { return data }
        var out = data
        while pack(out).count > maxPacked, items.count > 1 {
            items = Array(items.suffix(items.count / 2))
            chat["items"] = items
            guard let next = try? JSONSerialization.data(withJSONObject: chat) else { return data }
            out = next
        }
        return out
    }

    /// A picture as large as a watch can use.
    static func thumbnail(_ data: Data, pixels: Int = 400) -> Data? {
        let options: [CFString: Any] = [
            kCGImageSourceCreateThumbnailFromImageAlways: true,
            kCGImageSourceCreateThumbnailWithTransform: true,
            kCGImageSourceThumbnailMaxPixelSize: pixels,
        ]
        let out = NSMutableData()
        guard let source = CGImageSourceCreateWithData(data as CFData, nil),
              let image = CGImageSourceCreateThumbnailAtIndex(source, 0, options as CFDictionary),
              let dest = CGImageDestinationCreateWithData(out, UTType.jpeg.identifier as CFString, 1, nil) else { return nil }
        CGImageDestinationAddImage(dest, image, [kCGImageDestinationLossyCompressionQuality: 0.6] as CFDictionary)
        return CGImageDestinationFinalize(dest) ? out as Data : nil
    }
}
