import Foundation
#if !os(watchOS)
import Network
#endif
import Security

/// A Mac this iPhone is paired with. The token lives in the Keychain;
/// the rest in UserDefaults, through `PairedServers`.
nonisolated struct PairedServer: Codable, Sendable, Hashable, Identifiable {
    /// The first 16 hex digits of the certificate's fingerprint, which the
    /// Mac also advertises over Bonjour.
    let id: String
    var name: String
    let fingerprint: String
    /// Everywhere the Mac has been reached or says it can be reached, such
    /// as its LAN address, Tailscale address and MagicDNS name. The one that
    /// last answered is first. Never empty.
    private(set) var addresses: [ServerAddress]
    /// The addresses the person typed in. They stay in addresses whatever
    /// the Mac reports, as one can be a private IP the Mac doesn't know it
    /// is reached at, such as through a router onto another network.
    private(set) var entered: Set<ServerAddress>

    /// The address the app uses until it stops answering.
    var address: ServerAddress { addresses[0] }

    /// The most addresses kept besides those typed in, so ones from old
    /// networks don't pile up.
    private static let maxAddresses = 8

    init(id: String, name: String, fingerprint: String, addresses: [ServerAddress], entered: Set<ServerAddress> = []) {
        self.id = id
        self.name = name
        self.fingerprint = fingerprint
        self.entered = entered
        self.addresses = Self.unique(addresses, entered: entered)
    }

    /// Puts the address that answered first. With the Mac's own list of
    /// addresses, that list replaces the LAN addresses kept from before, as
    /// those go stale when the Mac changes networks; addresses typed in or
    /// from Tailscale are kept.
    mutating func reached(at address: ServerAddress, reported hosts: [String]?) {
        var next = [address]
        // An empty list means the Mac didn't say, such as for a device it
        // has signed out.
        if let hosts, !hosts.isEmpty {
            next += hosts.compactMap { ServerAddress(host: $0, port: address.port) }
            next += addresses.filter { !$0.isLAN || entered.contains($0) }
        } else {
            next += addresses
        }
        addresses = Self.unique(next, entered: entered)
    }

    /// Drops repeats, and all but maxAddresses of the addresses not typed
    /// in. Typed ones missing from the list go at the end.
    private static func unique(_ list: [ServerAddress], entered: Set<ServerAddress>) -> [ServerAddress] {
        var seen = Set<ServerAddress>()
        var others = 0
        var out: [ServerAddress] = []
        for a in list + entered.sorted(by: { $0.display < $1.display }) where seen.insert(a).inserted {
            if entered.contains(a) {
                out.append(a)
            } else if others < maxAddresses {
                out.append(a)
                others += 1
            }
        }
        return out
    }

    private enum CodingKeys: String, CodingKey {
        case id, name, fingerprint, addresses, entered
        /// Where the one address lived before there could be several.
        case address
    }

    init(from decoder: any Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        id = try c.decode(String.self, forKey: .id)
        name = try c.decode(String.self, forKey: .name)
        fingerprint = try c.decode(String.self, forKey: .fingerprint)
        let list = try c.decodeIfPresent([ServerAddress].self, forKey: .addresses) ?? []
        addresses = list.isEmpty ? [try c.decode(ServerAddress.self, forKey: .address)] : list
        entered = try c.decodeIfPresent(Set<ServerAddress>.self, forKey: .entered) ?? []
    }

    func encode(to encoder: any Encoder) throws {
        var c = encoder.container(keyedBy: CodingKeys.self)
        try c.encode(id, forKey: .id)
        try c.encode(name, forKey: .name)
        try c.encode(fingerprint, forKey: .fingerprint)
        try c.encode(addresses, forKey: .addresses)
        try c.encode(entered, forKey: .entered)
    }
}

/// The Macs this iPhone is paired with, in the order they were paired, and
/// which one the app shows.
nonisolated enum PairedServers {
    private static let listKey = "pairedServers"
    private static let currentKey = "currentServer"
    /// Where the one Mac lived before the app could pair with several.
    private static let legacyKey = "pairedServer"

    static func load() -> (servers: [PairedServer], current: String?) {
        let d = UserDefaults.standard
        if let data = d.data(forKey: listKey), let servers = try? JSONDecoder().decode([PairedServer].self, from: data) {
            return (servers, d.string(forKey: currentKey))
        }
        guard let data = d.data(forKey: legacyKey), let s = try? JSONDecoder().decode(PairedServer.self, from: data) else {
            return ([], nil)
        }
        save([s], current: s.id)
        d.removeObject(forKey: legacyKey)
        return ([s], s.id)
    }

    static func save(_ servers: [PairedServer], current: String?) {
        let d = UserDefaults.standard
        d.set(try? JSONEncoder().encode(servers), forKey: listKey)
        d.set(current, forKey: currentKey)
    }
}

nonisolated enum Keychain {
    private static let service = "sbx-projects"

    static func token(for serverID: String) -> String? {
        let q: [String: Any] = [
            kSecClass as String: kSecClassGenericPassword,
            kSecAttrService as String: service,
            kSecAttrAccount as String: serverID,
            kSecReturnData as String: true,
            kSecMatchLimit as String: kSecMatchLimitOne,
        ]
        var out: CFTypeRef?
        guard SecItemCopyMatching(q as CFDictionary, &out) == errSecSuccess, let data = out as? Data else { return nil }
        return String(data: data, encoding: .utf8)
    }

    static func setToken(_ token: String, for serverID: String) {
        deleteToken(for: serverID)
        let q: [String: Any] = [
            kSecClass as String: kSecClassGenericPassword,
            kSecAttrService as String: service,
            kSecAttrAccount as String: serverID,
            kSecAttrAccessible as String: kSecAttrAccessibleAfterFirstUnlockThisDeviceOnly,
            kSecValueData as String: Data(token.utf8),
        ]
        SecItemAdd(q as CFDictionary, nil)
    }

    static func deleteToken(for serverID: String) {
        let q: [String: Any] = [
            kSecClass as String: kSecClassGenericPassword,
            kSecAttrService as String: service,
            kSecAttrAccount as String: serverID,
        ]
        SecItemDelete(q as CFDictionary)
    }
}

/// Finding which of a Mac's addresses answers.
nonisolated enum Reach {
    struct Answer: Sendable {
        let address: ServerAddress
        let info: ServerInfo
        /// The certificate the Mac presented.
        let fingerprint: String?
    }

    struct Failure: Error, Sendable {
        let address: ServerAddress
        let error: Error
    }

    /// Asks every address at once and returns the first to answer with the
    /// expected certificate, so an address on another network doesn't hold
    /// up one that works. Without a fingerprint, any certificate is taken
    /// and returned for the person to check. With no answer, failures holds
    /// each address's error.
    static func first(
        of addresses: [ServerAddress], fingerprint: String?, token: String? = nil, timeout: TimeInterval
    ) async -> (answer: Answer?, failures: [Failure]) {
        await withTaskGroup(of: Result<Answer, Failure>.self) { group in
            for a in addresses {
                group.addTask {
                    let c = APIClient(address: a, fingerprint: fingerprint, token: token)
                    do {
                        let info = try await c.serverInfo(timeout: timeout)
                        return .success(Answer(address: a, info: info, fingerprint: c.seenFingerprint))
                    } catch {
                        return .failure(Failure(address: a, error: error))
                    }
                }
            }
            var failures: [Failure] = []
            for await result in group {
                switch result {
                case .success(let answer):
                    group.cancelAll()
                    return (answer, failures)
                case .failure(let f):
                    failures.append(f)
                }
            }
            return (nil, failures)
        }
    }

    /// Why each address couldn't be reached, one per line.
    static func describe(_ failures: [Failure]) -> String {
        failures.map { f in
            let ns = f.error as NSError
            return "\(f.address.display): \(f.error.localizedDescription) (\(ns.domain) \(ns.code))"
        }
        .joined(separator: "\n")
    }
}

/// What the pairing QR code carries:
/// sbxp://pair?v=1&name=…&fp=…&hosts=a,b&port=7443&code=…
nonisolated struct PairingLink: Sendable {
    let name: String
    let fingerprint: String
    let hosts: [String]
    let port: Int
    let code: String

    init?(string: String) {
        guard let c = URLComponents(string: string), c.scheme == "sbxp", c.host == "pair" else { return nil }
        var q: [String: String] = [:]
        for item in c.queryItems ?? [] {
            q[item.name] = item.value
        }
        guard let fp = q["fp"], fp.count == 64, let code = q["code"], let port = Int(q["port"] ?? "") else { return nil }
        name = q["name"] ?? "your Mac"
        fingerprint = fp.lowercased()
        hosts = (q["hosts"] ?? "").split(separator: ",").map(String.init)
        self.port = port
        self.code = code
    }
}

// watchOS allows apps no Bonjour. The iPhone tells the watch where the Mac is.
#if !os(watchOS)
/// Finds Macs running sbx-projects api on the local network.
@MainActor @Observable
final class MacBrowser {
    nonisolated static let serviceType = "_sbxp._tcp"

    struct Found: Identifiable, Hashable {
        /// The Bonjour service name, which is the Mac's name.
        let id: String
        let serverID: String?
        let endpoint: NWEndpoint
        var name: String { id }
    }

    private(set) var found: [Found] = []
    private(set) var error: String?
    private var browser: NWBrowser?

    func start() {
        guard browser == nil else { return }
        let b = NWBrowser(for: .bonjourWithTXTRecord(type: Self.serviceType, domain: nil), using: NWParameters())
        b.browseResultsChangedHandler = { [weak self] results, _ in
            MainActor.assumeIsolated { self?.update(results) }
        }
        b.stateUpdateHandler = { [weak self] state in
            MainActor.assumeIsolated {
                if case .failed(let e) = state {
                    self?.error = e.localizedDescription
                } else if case .waiting(let e) = state {
                    // Usually Local Network access being turned off.
                    self?.error = e.localizedDescription
                }
            }
        }
        b.start(queue: .main)
        browser = b
    }

    func stop() {
        browser?.cancel()
        browser = nil
        found = []
    }

    private func update(_ results: Set<NWBrowser.Result>) {
        error = nil
        found = results.compactMap { r in
            guard case .service(let name, _, _, _) = r.endpoint else { return nil }
            var id: String?
            if case .bonjour(let txt) = r.metadata {
                id = txt["id"]
            }
            return Found(id: name, serverID: id, endpoint: r.endpoint)
        }
        .sorted { $0.name.localizedStandardCompare($1.name) == .orderedAscending }
    }

    /// Looks up the IPv4 address and port behind a Bonjour service.
    nonisolated static func resolve(_ endpoint: NWEndpoint, timeout: Duration = .seconds(5)) async throws -> ServerAddress {
        let params = NWParameters.tcp
        if let ip = params.defaultProtocolStack.internetProtocol as? NWProtocolIP.Options {
            ip.version = .v4
        }
        let conn = NWConnection(to: endpoint, using: params)
        let once = Once()
        return try await withTaskCancellationHandler {
            try await withCheckedThrowingContinuation { (cont: CheckedContinuation<ServerAddress, Error>) in
                conn.stateUpdateHandler = { state in
                    switch state {
                    case .ready:
                        if case .hostPort(let host, let port)? = conn.currentPath?.remoteEndpoint {
                            if let a = ServerAddress(host: hostString(host), port: Int(port.rawValue)) {
                                once.run { cont.resume(returning: a) }
                            } else {
                                once.run { cont.resume(throwing: URLError(.cannotFindHost)) }
                            }
                        } else {
                            once.run { cont.resume(throwing: URLError(.cannotFindHost)) }
                        }
                        conn.cancel()
                    case .failed(let e), .waiting(let e):
                        once.run { cont.resume(throwing: e) }
                        conn.cancel()
                    default:
                        break
                    }
                }
                conn.start(queue: .global())
                DispatchQueue.global().asyncAfter(deadline: .now() + Double(timeout.components.seconds)) {
                    once.run { cont.resume(throwing: URLError(.timedOut)) }
                    conn.cancel()
                }
            }
        } onCancel: {
            conn.cancel()
        }
    }

    nonisolated private static func hostString(_ host: NWEndpoint.Host) -> String {
        switch host {
        // From the bytes, as the description can carry an interface ("%en0").
        case .ipv4(let a): a.rawValue.map(String.init).joined(separator: ".")
        case .ipv6(let a): "\(a)"
        case .name(let n, _): n
        @unknown default: "\(host)"
        }
    }
}
#endif

/// Runs a closure at most once, from any thread.
nonisolated final class Once: @unchecked Sendable {
    private let lock = NSLock()
    private var done = false

    func run(_ fn: () -> Void) {
        let first = lock.withLock {
            defer { done = true }
            return !done
        }
        if first { fn() }
    }
}
