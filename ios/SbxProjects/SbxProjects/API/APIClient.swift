import CryptoKit
import Foundation

nonisolated struct ServerAddress: Codable, Sendable, Hashable {
    var host: String
    var port: Int

    /// Always builds, as every address is checked when it is made.
    var baseURL: URL { Self.url(host: host, port: port)! }

    private static func url(host: String, port: Int) -> URL? {
        // Brackets only go around an IPv6 address, which is kept without
        // them; the others would end the host early.
        guard !host.isEmpty, !host.contains(where: { "[]/?#@ ".contains($0) }) else { return nil }
        let h = host.contains(":") ? "[\(host)]" : host
        guard let url = URL(string: "https://\(h):\(port)"), url.host != nil else { return nil }
        return url
    }

    var display: String { "\(host):\(port)" }

    /// The address the Mac listens on unless told otherwise.
    static let defaultPort = 7443

    /// Reads an address as a person types it: a host name or IP, with or
    /// without a port, a scheme or a trailing path.
    init?(parsing text: String, defaultPort: Int = ServerAddress.defaultPort) {
        var s = text.trimmingCharacters(in: .whitespacesAndNewlines)
        for scheme in ["https://", "http://"] where s.lowercased().hasPrefix(scheme) {
            s.removeFirst(scheme.count)
        }
        if let slash = s.firstIndex(of: "/") {
            s = String(s[..<slash])
        }
        var host = s
        var port = defaultPort
        if s.hasPrefix("[") {
            // [IPv6] or [IPv6]:port
            guard let close = s.firstIndex(of: "]") else { return nil }
            host = String(s[s.index(after: s.startIndex)..<close])
            let rest = s[s.index(after: close)...]
            if !rest.isEmpty {
                guard rest.hasPrefix(":"), let p = Int(rest.dropFirst()) else { return nil }
                port = p
            }
        } else if s.filter({ $0 == ":" }).count == 1, let colon = s.firstIndex(of: ":") {
            host = String(s[..<colon])
            guard let p = Int(s[s.index(after: colon)...]) else { return nil }
            port = p
        }
        self.init(host: host.lowercased(), port: port)
    }

    /// Nil when the host and port don't make a URL the app can connect to,
    /// as with a stray bracket typed in.
    init?(host: String, port: Int) {
        guard (1...65535).contains(port), Self.url(host: host, port: port) != nil else { return nil }
        self.host = host
        self.port = port
    }

    /// Whether this is a private IPv4 address on a home or office network,
    /// which changes as the Mac moves between networks. Tailscale addresses
    /// and host names stay put.
    var isLAN: Bool {
        let parts = host.split(separator: ".", omittingEmptySubsequences: false).compactMap { UInt8($0) }
        guard parts.count == 4 else { return false }
        switch (parts[0], parts[1]) {
        case (10, _), (192, 168), (169, 254): return true
        case (172, 16...31): return true
        default: return false
        }
    }
}

nonisolated enum APIError: LocalizedError {
    /// The Mac answered with an error, whose message is written for people.
    case server(status: Int, message: String)
    /// The device's token isn't accepted any more.
    case signedOut(String)
    /// The certificate isn't the one the device paired with.
    case wrongCertificate
    case badResponse

    var errorDescription: String? {
        switch self {
        case .server(_, let message), .signedOut(let message): message
        case .wrongCertificate: "The Mac's certificate has changed, so the connection was refused. Pair again if you reinstalled sbx-projects."
        case .badResponse: "The Mac sent a response the app doesn't understand. Update sbx-projects on the Mac and the app."
        }
    }
}

/// Talks to sbx-projects api on one Mac. With a fingerprint, the
/// connection only succeeds when the server's certificate matches it.
/// Without one (only while pairing by code), any certificate is accepted
/// and its fingerprint is kept in `seenFingerprint` to be pinned.
nonisolated final class APIClient: Sendable {
    let address: ServerAddress
    private let token: String?
    private let pin: PinningDelegate
    private let session: URLSession

    init(address: ServerAddress, fingerprint: String?, token: String?) {
        self.address = address
        self.token = token
        pin = PinningDelegate(expected: fingerprint)
        let config = URLSessionConfiguration.ephemeral
        config.waitsForConnectivity = false
        config.timeoutIntervalForRequest = 20
        session = URLSession(configuration: config, delegate: pin, delegateQueue: nil)
    }

    deinit {
        session.invalidateAndCancel()
    }

    var seenFingerprint: String? { pin.seen }

    // MARK: Requests

    func serverInfo(timeout: TimeInterval = 20) async throws -> ServerInfo {
        var req = request("GET", "/v1/server")
        req.timeoutInterval = timeout
        return try await perform(req)
    }

    func pair(code: String, device: String) async throws -> PairResponse {
        try await perform(request("POST", "/v1/pair", body: ["code": code, "device": device]))
    }

    func projects() async throws -> [Project] {
        try await perform(request("GET", "/v1/projects"))
    }

    func sandboxes() async throws -> [Sandbox] {
        try await perform(request("GET", "/v1/sandboxes"))
    }

    func sandbox(_ name: String) async throws -> SandboxDetail {
        try await perform(request("GET", "/v1/sandboxes/\(escape(name))"))
    }

    func reply(_ name: String) async throws -> Reply {
        try await perform(request("GET", "/v1/sandboxes/\(escape(name))/reply"))
    }

    /// An image the last reply names, read out of the sandbox. A 404 means
    /// the file isn't there anymore.
    func image(_ name: String, path: String) async throws -> Data {
        // The server reads + in a query as a space, so it is escaped too.
        var allowed = CharacterSet.urlQueryAllowed
        allowed.remove(charactersIn: "&+=#?")
        let query = path.addingPercentEncoding(withAllowedCharacters: allowed) ?? path
        return try await imageData("/v1/sandboxes/\(escape(name))/image?path=\(query)")
    }

    /// A picture shown in the chat with the assistant. A 404 means it isn't
    /// kept anymore.
    func chatImage(_ id: Int64) async throws -> Data {
        try await imageData("/v1/assistant/images/\(id)")
    }

    private func imageData(_ path: String) async throws -> Data {
        var req = request("GET", path)
        req.timeoutInterval = 40
        let data: Data
        let response: URLResponse
        do {
            (data, response) = try await session.data(for: req)
        } catch {
            throw mapError(error)
        }
        try check(response, data: data)
        return data
    }

    func markSeen(_ name: String) async throws -> Sandbox {
        try await perform(request("POST", "/v1/sandboxes/\(escape(name))/seen"))
    }

    func diff(_ name: String) async throws -> Diff {
        var req = request("GET", "/v1/sandboxes/\(escape(name))/diff")
        req.timeoutInterval = 40
        return try await perform(req)
    }

    func options(project: Int64) async throws -> Options {
        try await perform(request("GET", "/v1/options?project=\(project)"))
    }

    /// Files go as a multipart form; the Mac copies them into the sandbox
    /// and the message names their paths there.
    func send(_ text: String, files: [Attachment] = [], to name: String) async throws -> Sandbox {
        let path = "/v1/sandboxes/\(escape(name))/messages"
        guard !files.isEmpty else {
            return try await perform(request("POST", path, body: ["text": text]))
        }
        return try await perform(formRequest(path, fields: ["text": text], files: files))
    }

    private func formRequest(_ path: String, fields: [String: String], files: [Attachment]) -> URLRequest {
        let boundary = "sbxp-\(UUID().uuidString)"
        var req = request("POST", path)
        req.setValue("multipart/form-data; boundary=\(boundary)", forHTTPHeaderField: "Content-Type")
        req.httpBody = Self.form(fields: fields, files: files, boundary: boundary)
        // Photos can take a while over Wi-Fi.
        req.timeoutInterval = 300
        return req
    }

    private static func form(fields: [String: String], files: [Attachment], boundary: String) -> Data {
        var body = Data()
        func add(_ s: String) { body.append(Data(s.utf8)) }
        for (name, value) in fields {
            add("--\(boundary)\r\nContent-Disposition: form-data; name=\"\(name)\"\r\n\r\n\(value)\r\n")
        }
        for f in files {
            let filename = f.name.map { $0 == "\"" || $0.isNewline ? "_" : $0 }
            add("--\(boundary)\r\nContent-Disposition: form-data; name=\"file\"; filename=\"\(String(filename))\"\r\n")
            add("Content-Type: \(f.mimeType)\r\n\r\n")
            body.append(f.data)
            add("\r\n")
        }
        add("--\(boundary)--\r\n")
        return body
    }

    /// Starts one of the actions with no input: "pr", "stop", "resume" or
    /// "checkout".
    func act(_ action: String, on name: String) async throws -> Sandbox {
        try await perform(request("POST", "/v1/sandboxes/\(escape(name))/\(action)"))
    }

    func publishPort(_ r: PublishPortRequest, on name: String) async throws -> Sandbox {
        try await perform(request("POST", "/v1/sandboxes/\(escape(name))/ports", body: r))
    }

    func unpublishPort(_ port: Port, on name: String) async throws -> Sandbox {
        try await perform(request("POST", "/v1/sandboxes/\(escape(name))/ports/unpublish", body: port))
    }

    func remove(_ name: String) async throws -> Sandbox {
        try await perform(request("DELETE", "/v1/sandboxes/\(escape(name))"))
    }

    func create(_ r: CreateRequest) async throws -> Sandbox {
        try await perform(request("POST", "/v1/sandboxes", body: r))
    }

    /// Answers once the project exists, which for a clone can take minutes.
    func newProject(_ r: NewProjectRequest) async throws -> NewProjectResult {
        var req = request("POST", "/v1/projects", body: r)
        req.timeoutInterval = 15 * 60
        return try await perform(req)
    }

    func projectOptions() async throws -> ProjectOptions {
        try await perform(request("GET", "/v1/project-options"))
    }

    /// One request and whatever comes back, for the Apple Watch app.
    func raw(_ method: String, _ path: String, body: Data?, timeout: TimeInterval) async throws -> (status: Int, data: Data) {
        var req = request(method, path)
        req.timeoutInterval = timeout
        if let body {
            req.setValue("application/json", forHTTPHeaderField: "Content-Type")
            req.httpBody = body
        }
        do {
            let (data, response) = try await session.data(for: req)
            guard let http = response as? HTTPURLResponse else { throw APIError.badResponse }
            return (http.statusCode, data)
        } catch {
            throw mapError(error)
        }
    }

    // watchOS allows apps HTTP requests but no WebSockets, though its
    // simulator does (Apple's TN3135). The watch app uses /v1/screens.
    #if !os(watchOS)
    /// Opens the agent's terminal, as Enter attaches to it in the TUI, or
    /// with `shell` a shell in the sandbox, as $ opens one.
    /// Output arrives as binary frames; send keystrokes as binary frames and
    /// resizes as JSON text. The session's delegate pins the certificate.
    /// Without a name, the terminal is the assistant's.
    func terminal(_ name: String?, cols: Int, rows: Int, shell: Bool = false) -> URLSessionWebSocketTask {
        let base = name.map { "/v1/sandboxes/\(escape($0))" } ?? "/v1/assistant"
        var req = request("GET", "\(base)/terminal?cols=\(cols)&rows=\(rows)\(shell ? "&shell=1" : "")")
        req.setValue(Self.terminalProtocol, forHTTPHeaderField: "Sec-WebSocket-Protocol")
        // An idle terminal is quiet for as long as the agent is; the pings
        // both ways are what keep it open.
        req.timeoutInterval = 90
        return session.webSocketTask(with: req)
    }
    #endif

    static let terminalProtocol = "sbxp-terminal"

    /// The change stream. Each event is one "data:" line, so reading line
    /// by line is enough; `lines` drops the blank lines between events.
    func events() -> AsyncThrowingStream<ServerEvent, Error> {
        stream("/v1/events")
    }

    // MARK: The assistant

    /// The chat with the assistant, streamed as events() streams sandboxes.
    func chatEvents() -> AsyncThrowingStream<ChatEvent, Error> {
        stream("/v1/assistant/events")
    }

    private struct Accepted: Decodable {}
    private struct ChatMessage: Encodable {
        let text: String
        let sandbox: String?
    }
    private struct ChatAnswer: Encodable {
        let item: Int64
        let option: String
    }
    private struct ChatSettings: Encodable {
        let model: String?
        let limit: Int?
    }

    /// Sends a message, with the sandbox on screen so "this" means it.
    func sendChat(_ text: String, viewing: String?, files: [Attachment]) async throws {
        let path = "/v1/assistant/messages"
        guard !files.isEmpty else {
            let _: Accepted = try await perform(request("POST", path, body: ChatMessage(text: text, sandbox: viewing)))
            return
        }
        var fields = ["text": text]
        fields["sandbox"] = viewing
        let _: Accepted = try await perform(formRequest(path, fields: fields, files: files))
    }

    func answerChat(_ item: Int64, _ option: String) async throws {
        let _: Accepted = try await perform(request("POST", "/v1/assistant/answer", body: ChatAnswer(item: item, option: option)))
    }

    /// "cancel" or "new".
    func actOnChat(_ action: String) async throws {
        let _: Accepted = try await perform(request("POST", "/v1/assistant/\(action)"))
    }

    func setChat(model: String? = nil, limit: Int? = nil) async throws {
        let _: Accepted = try await perform(request("POST", "/v1/assistant/settings", body: ChatSettings(model: model, limit: limit)))
    }

    private func stream<Event: Decodable & Sendable>(_ path: String) -> AsyncThrowingStream<Event, Error> {
        AsyncThrowingStream { continuation in
            let task = Task {
                do {
                    var req = self.request("GET", path)
                    // The server pings every 15 seconds, so a longer silence
                    // means the connection is gone.
                    req.timeoutInterval = 45
                    // The delegate goes in again for this task: bytes(for:)
                    // doesn't ask the session's delegate about the server's
                    // certificate, so without it the self-signed one fails.
                    let (bytes, response) = try await self.session.bytes(for: req, delegate: self.pin)
                    try self.check(response, data: nil)
                    let decoder = Self.decoder()
                    for try await line in bytes.lines {
                        guard line.hasPrefix("data: ") else { continue }
                        let event = try decoder.decode(Event.self, from: Data(line.dropFirst(6).utf8))
                        continuation.yield(event)
                    }
                    continuation.finish()
                } catch {
                    continuation.finish(throwing: self.mapError(error))
                }
            }
            continuation.onTermination = { _ in task.cancel() }
        }
    }

    // MARK: Plumbing

    private func request(_ method: String, _ path: String) -> URLRequest {
        var req = URLRequest(url: URL(string: path, relativeTo: address.baseURL)!)
        req.httpMethod = method
        if let token {
            req.setValue("Bearer \(token)", forHTTPHeaderField: "Authorization")
        }
        return req
    }

    private func request(_ method: String, _ path: String, body: some Encodable) -> URLRequest {
        var req = request(method, path)
        req.setValue("application/json", forHTTPHeaderField: "Content-Type")
        req.httpBody = try? JSONEncoder().encode(body)
        return req
    }

    private func perform<T: Decodable>(_ req: URLRequest) async throws -> T {
        let data: Data
        let response: URLResponse
        do {
            (data, response) = try await session.data(for: req)
        } catch {
            throw mapError(error)
        }
        try check(response, data: data)
        do {
            return try Self.decoder().decode(T.self, from: data)
        } catch {
            throw APIError.badResponse
        }
    }

    private func check(_ response: URLResponse, data: Data?) throws {
        guard let http = response as? HTTPURLResponse else { throw APIError.badResponse }
        try Self.check(status: http.statusCode, data: data, paired: token != nil)
    }

    /// Throws the Mac's error, if that's what it answered with.
    static func check(status: Int, data: Data?, paired: Bool = true) throws {
        guard !(200..<300).contains(status) else { return }
        var message = HTTPURLResponse.localizedString(forStatusCode: status)
        if let data, let body = try? JSONDecoder().decode([String: String].self, from: data), let m = body["error"] {
            message = m
        }
        if status == 401 && paired {
            throw APIError.signedOut(message)
        }
        throw APIError.server(status: status, message: message)
    }

    private func mapError(_ error: Error) -> Error {
        if let e = error as? URLError, e.code == .cancelled || e.code == .serverCertificateUntrusted, pin.mismatched {
            return APIError.wrongCertificate
        }
        return error
    }

    private func escape(_ name: String) -> String {
        name.addingPercentEncoding(withAllowedCharacters: .urlPathAllowed) ?? name
    }

    static func decoder() -> JSONDecoder {
        let d = JSONDecoder()
        d.dateDecodingStrategy = .secondsSince1970
        return d
    }
}

/// Checks the server's certificate against the pinned fingerprint, the
/// SHA-256 of its DER encoding in lowercase hex, as the Mac prints it.
/// It answers both the session's challenges and a task's, since some
/// tasks only ask their own delegate.
nonisolated final class PinningDelegate: NSObject, URLSessionTaskDelegate, @unchecked Sendable {
    private let expected: String?
    private let lock = NSLock()
    private var _seen: String?
    private var _mismatched = false

    init(expected: String?) {
        self.expected = expected
    }

    var seen: String? { lock.withLock { _seen } }
    var mismatched: Bool { lock.withLock { _mismatched } }

    func urlSession(_ session: URLSession, didReceive challenge: URLAuthenticationChallenge) async
        -> (URLSession.AuthChallengeDisposition, URLCredential?)
    {
        evaluate(challenge)
    }

    func urlSession(_ session: URLSession, task: URLSessionTask, didReceive challenge: URLAuthenticationChallenge) async
        -> (URLSession.AuthChallengeDisposition, URLCredential?)
    {
        evaluate(challenge)
    }

    private func evaluate(_ challenge: URLAuthenticationChallenge) -> (URLSession.AuthChallengeDisposition, URLCredential?) {
        guard challenge.protectionSpace.authenticationMethod == NSURLAuthenticationMethodServerTrust,
              let trust = challenge.protectionSpace.serverTrust,
              let chain = SecTrustCopyCertificateChain(trust) as? [SecCertificate],
              let leaf = chain.first
        else {
            return (.performDefaultHandling, nil)
        }
        let der = SecCertificateCopyData(leaf) as Data
        let fp = SHA256.hash(data: der).map { String(format: "%02x", $0) }.joined()
        let ok = expected == nil || expected == fp
        lock.withLock {
            _seen = fp
            _mismatched = !ok
        }
        return ok ? (.useCredential, URLCredential(trust: trust)) : (.cancelAuthenticationChallenge, nil)
    }
}

/// Formats a fingerprint the way sbx-projects api prints it.
nonisolated func formatFingerprint(_ fp: String, pairs: Int = 16) -> String {
    var parts: [String] = []
    var i = fp.startIndex
    while i < fp.endIndex, parts.count < pairs {
        let j = fp.index(i, offsetBy: 2, limitedBy: fp.endIndex) ?? fp.endIndex
        parts.append(fp[i..<j].uppercased())
        i = j
    }
    return parts.joined(separator: ":")
}
