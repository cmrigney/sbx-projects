import Foundation
import Observation
import WatchKit

/// Everything the watch shows comes from here.
///
/// It reaches the Mac by itself when it can, over HTTPS with the Mac's
/// certificate pinned as on the iPhone, and otherwise through the iPhone app,
/// which may be on a tailnet the watch isn't. Both carry the same requests.
/// One that changes something is sent once, by one way: a request with no
/// answer may still have arrived.
@MainActor @Observable
final class WatchModel {
    enum Phase: Equatable {
        /// Waiting for the iPhone to say which Mac to show.
        case needsPhone
        /// The iPhone isn't paired with a Mac.
        case unpaired
        case connecting
        case live
        case offline(String)
        case signedOut(String)
    }

    /// How requests get to the Mac.
    enum Route: Sendable {
        case direct(APIClient)
        case phone

        var isPhone: Bool {
            if case .phone = self { true } else { false }
        }
    }

    private(set) var phase: Phase = .needsPhone
    private(set) var server: PairedServer?
    private(set) var route: Route?
    private(set) var chat: Chat?
    /// The Mac's sbx-projects is older than the assistant.
    private(set) var chatMissing = false
    private(set) var projects: [Project] = []
    private(set) var sandboxes: [Sandbox] = []
    /// Whether the sandboxes have been listed yet.
    private(set) var listed = false
    /// A message that didn't get through, or may not have, to send again.
    private(set) var unsent: String?
    /// The ID it was sent with. The Mac takes a message with an ID it has
    /// seen only once.
    private var unsentID: String?
    /// What went wrong with the last thing asked for.
    var problem: String?

    private var token: String?
    /// The digest of the token the iPhone has, when it isn't the one here.
    private var wanted: String?
    /// Goes up when the Mac shown or its token changes, so what was asked for
    /// before isn't used after.
    private var epoch = 0
    private let phone = PhoneLink()
    private var runner: Task<Void, Never>?
    private var follower: Task<Void, Error>?
    private var nudged = false
    /// The Mac's event stream didn't get through, so the chat is asked for.
    private var streamFails = false

    init() {
        let saved = PairedServers.load()
        server = saved.servers.first
        token = server.flatMap { Keychain.token(for: $0.id) }
        phase = token == nil ? .needsPhone : .connecting
        phone.onContext = { [weak self] context in
            Task { @MainActor [weak self] in self?.heard(context) }
        }
        phone.start()
    }

    #if DEBUG
    /// A model for previews, which never connects.
    init(phase: Phase, chat: Chat? = nil, projects: [Project] = [], sandboxes: [Sandbox] = [], unsent: String? = nil) {
        self.phase = phase
        self.chat = chat
        self.projects = projects
        self.sandboxes = sandboxes
        self.unsent = unsent
        listed = true
    }
    #endif

    // MARK: Which Mac

    private func heard(_ context: WatchLink.Context) {
        switch context {
        case .unknown:
            break
        case .unpaired:
            forget()
            phase = .unpaired
        case .paired(let s, let digest):
            if s.id == server?.id, let token, WatchLink.digest(token) == digest {
                // The iPhone knows best where the Mac is now.
                if s != server {
                    server = s
                    PairedServers.save([s], current: s.id)
                }
            } else {
                if s.id != server?.id {
                    // Nothing more goes to the Mac shown until now, even if
                    // the iPhone can't be asked for the new one's token yet.
                    forget()
                    phase = .connecting
                }
                wanted = digest
                follower?.cancel()
            }
        }
    }

    private func forget() {
        if let server { Keychain.deleteToken(for: server.id) }
        PairedServers.save([], current: nil)
        server = nil
        token = nil
        wanted = nil
        epoch += 1
        clear()
    }

    private func clear() {
        follower?.cancel()
        route = nil
        chat = nil
        chatMissing = false
        projects = []
        sandboxes = []
        listed = false
        problem = nil
        discardUnsent()
        streamFails = false
    }

    /// Gets the Mac the iPhone shows, and its token.
    private func fetchCredentials() async -> Bool {
        let asked = epoch
        // The iPhone may have changed its mind while this waited.
        guard let answer = try? await phone.credentials(), asked == epoch else { return false }
        if let server, answer.server.id != server.id {
            forget()
        } else if answer.token != token {
            route = nil // it carries the old token
            epoch += 1
        }
        Keychain.setToken(answer.token, for: answer.server.id)
        PairedServers.save([answer.server], current: answer.server.id)
        server = answer.server
        token = answer.token
        wanted = nil
        return true
    }

    // MARK: Connection

    func connect() {
        guard runner == nil else { return }
        runner = Task { await run() }
    }

    func disconnect() {
        runner?.cancel()
        runner = nil
        follower?.cancel()
        // What worked may not when the app is back.
        route = nil
    }

    /// Looks for the Mac again, now.
    func retry() {
        disconnect()
        phase = token == nil ? .needsPhone : .connecting
        connect()
    }

    private func run() async {
        while !Task.isCancelled {
            if token == nil || wanted != nil {
                if !(await fetchCredentials()) {
                    if token == nil, phase != .unpaired { phase = .needsPhone }
                    try? await Task.sleep(for: .seconds(2))
                    if token == nil { continue }
                }
            }
            if route == nil {
                if phase == .live { phase = .connecting }
                let asked = epoch
                let found = await findRoute()
                if Task.isCancelled { return }
                if asked != epoch { continue }
                guard let found else {
                    phase = .offline("Can't reach \(server?.name ?? "your Mac"), by itself or through your iPhone.")
                    try? await Task.sleep(for: .seconds(4))
                    continue
                }
                route = found
                phase = .live
            }
            let task = Task { try await followChat() }
            follower = task
            let result = await withTaskCancellationHandler { await task.result } onCancel: { task.cancel() }
            if Task.isCancelled { return }
            if case .failure(APIError.signedOut(let message)) = result {
                // Pairing the iPhone again gives it a new token.
                let old = token
                _ = await fetchCredentials()
                if token == old {
                    phase = .signedOut(message)
                    try? await Task.sleep(for: .seconds(5))
                } else if token != nil {
                    phase = .live
                }
                continue
            }
            route = nil
            try? await Task.sleep(for: .milliseconds(500))
        }
    }

    /// Asks the Mac both ways and takes the first to answer, with a head
    /// start for the direct one, which is faster when it works.
    private func findRoute() async -> Route? {
        guard let server, let token else { return nil }
        let phone = phone
        let found = await withTaskGroup(of: (Route, Reach.Answer?)?.self) { group in
            group.addTask {
                guard let answer = await Reach.first(of: server.addresses, fingerprint: server.fingerprint, token: token, timeout: 6).answer else { return nil }
                return (.direct(APIClient(address: answer.address, fingerprint: server.fingerprint, token: token)), answer)
            }
            group.addTask {
                try? await Task.sleep(for: .milliseconds(700))
                let ask = WatchLink.Request(serverID: server.id, method: "GET", path: "/v1/server", body: nil, timeout: 8)
                guard let answer = try? await phone.send(ask), answer.status == 200 else { return nil }
                return (.phone, nil)
            }
            for await result in group {
                if let result {
                    group.cancelAll()
                    return Optional(result)
                }
            }
            return nil
        }
        guard let (route, answer) = found else { return nil }
        if let answer, var s = self.server, s.id == server.id {
            s.reached(at: answer.address, reported: answer.info.hosts)
            if s != self.server {
                self.server = s
                PairedServers.save([s], current: s.id)
            }
        }
        return route
    }

    /// Sends one request, once.
    private func send(_ method: String, _ path: String, body: Data? = nil, timeout: TimeInterval) async throws -> Data {
        guard let route, let server else { throw LinkError.notSent("Not connected to your Mac yet.") }
        let asked = epoch
        let answer: (status: Int, data: Data)
        do {
            switch route {
            case .direct(let client):
                answer = try await client.raw(method, path, body: body, timeout: timeout)
            case .phone:
                answer = try await phone.send(WatchLink.Request(serverID: server.id, method: method, path: path, body: body, timeout: timeout))
            }
        } catch {
            if asked == epoch, !(error is CancellationError), (error as? URLError)?.code != .cancelled {
                follower?.cancel() // and look for another way
            }
            throw Self.linkError(error)
        }
        // An answer from another Mac says nothing about this one.
        guard self.server?.id == server.id else { throw CancellationError() }
        try APIClient.check(status: answer.status, data: answer.data)
        return answer.data
    }

    private static func linkError(_ error: Error) -> Error {
        switch error {
        case let e as URLError:
            switch e.code {
            case .cancelled: CancellationError()
            case .cannotConnectToHost, .cannotFindHost, .dnsLookupFailed, .notConnectedToInternet: LinkError.notSent(e.localizedDescription)
            default: LinkError.uncertain(e.localizedDescription)
            }
        case APIError.wrongCertificate: LinkError.notSent(error.localizedDescription)
        default: error
        }
    }

    func get<T: Decodable>(_ path: String, timeout: TimeInterval = 20) async throws -> T {
        try Self.decode(await send("GET", path, timeout: timeout))
    }

    func post<T: Decodable>(_ path: String, _ body: some Encodable) async throws -> T {
        try Self.decode(await send("POST", path, body: JSONEncoder().encode(body), timeout: 20))
    }

    func delete(_ path: String) async {
        _ = try? await send("DELETE", path, timeout: 5)
    }

    private static func decode<T: Decodable>(_ data: Data) throws -> T {
        do {
            return try APIClient.decoder().decode(T.self, from: data)
        } catch {
            throw APIError.badResponse
        }
    }

    // MARK: The assistant

    /// Follows the chat until it can't. The Mac streams it to a watch that
    /// reaches it directly; through the iPhone it's asked for again and again.
    private func followChat() async throws {
        while true {
            try Task.checkCancellation()
            do {
                if case .direct(let client)? = route, !streamFails {
                    try await streamChat(client)
                } else {
                    let event: ChatEvent = try await get("/v1/assistant")
                    show(event)
                }
                chatMissing = false
            } catch APIError.server(status: 404, _) {
                chat = nil
                chatMissing = true
                // Notice the connection going, and an update.
                try await Task.sleep(for: .seconds(10))
                continue
            }
            // Sooner while there's something to watch, or after sending.
            nudged = false
            for _ in 0..<(chat?.state.busy == true ? 5 : 16) where !nudged {
                try await Task.sleep(for: .milliseconds(250))
            }
        }
    }

    private func streamChat(_ client: APIClient) async throws {
        var heard = false
        let reader = Task {
            for try await event in client.chatEvents() {
                try Task.checkCancellation()
                heard = true
                show(event)
            }
        }
        // The stream starts with the whole chat. Something between that
        // holds streams back would otherwise show nothing.
        let watchdog = Task {
            try await Task.sleep(for: .seconds(8))
            if !heard {
                streamFails = true
                reader.cancel()
            }
        }
        defer { watchdog.cancel() }
        do {
            try await withTaskCancellationHandler { try await reader.value } onCancel: { reader.cancel() }
        } catch {
            if streamFails, !Task.isCancelled { return }
            throw error
        }
        try Task.checkCancellation()
    }

    private func show(_ event: ChatEvent) {
        let before = chat
        let next = Chat.applying(event, to: before)
        guard next != before else { return }
        chat = next
        guard let before, before.state.chat == next.state.chat else { return }
        if next.openAsk != nil, next.openAsk != before.openAsk {
            WKInterfaceDevice.current().play(.notification)
        } else if before.state.busy, !next.state.busy {
            WKInterfaceDevice.current().play(.success)
        }
    }

    private struct Accepted: Decodable {}
    private struct Message: Encodable {
        let text: String
        let id: String
    }
    private struct Answer: Encodable {
        let item: Int64
        let option: String
    }
    private struct Nothing: Encodable {}

    /// Says something to the assistant of the Mac that was shown when the
    /// user began to.
    func say(_ text: String, to mac: String?) async {
        let text = text.trimmingCharacters(in: .whitespacesAndNewlines)
        guard !text.isEmpty else { return }
        let id = UUID().uuidString
        guard mac == server?.id else {
            (unsent, unsentID) = (text, id)
            problem = "Your iPhone shows another Mac now, so this wasn't sent."
            return
        }
        await say(text, id: id)
    }

    func sendAgain() async {
        guard let unsent, let unsentID else { return }
        await say(unsent, id: unsentID)
    }

    private func say(_ text: String, id: String) async {
        discardUnsent()
        let mac = server?.id
        do {
            let _: Accepted = try await post("/v1/assistant/messages", Message(text: text, id: id))
            nudged = true
        } catch {
            guard mac == server?.id else { return } // it was for another Mac
            (unsent, unsentID) = (text, id)
            problem = Self.explain(error, uncertain: "It may have arrived. Check the chat before sending it again.")
        }
    }

    func discardUnsent() {
        unsent = nil
        unsentID = nil
        problem = nil
    }

    func answer(_ item: Int64, _ option: String) async -> Bool {
        await act("/v1/assistant/answer", Answer(item: item, option: option))
    }

    func stop() async { await act("/v1/assistant/cancel", Nothing()) }

    func newChat() async { await act("/v1/assistant/new", Nothing()) }

    @discardableResult
    private func act(_ path: String, _ body: some Encodable) async -> Bool {
        problem = nil
        let mac = server?.id
        do {
            let _: Accepted = try await post(path, body)
            nudged = true
            return true
        } catch {
            guard mac == server?.id else { return false }
            problem = Self.explain(error, uncertain: "It may have worked. Check the chat before trying again.")
            return false
        }
    }

    static func explain(_ error: Error, uncertain: String) -> String {
        if case LinkError.uncertain = error { return uncertain }
        return error.localizedDescription
    }

    func picture(_ id: Int64) async throws -> Data {
        let data = try await send("GET", "/v1/assistant/images/\(id)", timeout: 40)
        return WatchLink.thumbnail(data) ?? data
    }

    // MARK: Sandboxes

    func loadSandboxes() async {
        guard route != nil else { return }
        if let list: [Sandbox] = try? await get("/v1/sandboxes") {
            sandboxes = list
            listed = true
        }
        if projects.isEmpty || sandboxes.contains(where: { s in !projects.contains { $0.id == s.projectId } }),
           let list: [Project] = try? await get("/v1/projects") {
            projects = list
        }
    }

    /// In the TUI's order: by group, then newest.
    func sandboxes(in group: StatusGroup) -> [Sandbox] {
        sandboxes.filter { $0.group == group }.sorted { ($0.createdAt, $1.name) > ($1.createdAt, $0.name) }
    }

    func projectName(_ s: Sandbox) -> String {
        projects.first { $0.id == s.projectId }?.name ?? ""
    }
}
