import Foundation
import UIKit
import WatchConnectivity

/// The iPhone's side of the Apple Watch app: tells it which Mac to show and
/// carries its requests there. A message from the watch wakes this app in
/// the background, with no scene, so it works from what is stored rather
/// than from AppModel.
nonisolated final class WatchRelay: NSObject, WCSessionDelegate, @unchecked Sendable {
    static let shared = WatchRelay()

    /// The way to the Mac that worked last.
    private struct Route {
        let serverID: String
        let token: String
        let client: APIClient
        var checked: Date
    }

    private let lock = NSLock()
    private var route: Route?

    /// How long a way to the Mac is trusted without asking again. Longer
    /// would risk sending something where the Mac no longer is, which can't
    /// be repeated.
    private static let trustFor: TimeInterval = 20

    /// Called as the app launches, as a message may be what launched it.
    func start() {
        guard WCSession.isSupported() else { return }
        WCSession.default.delegate = self
        WCSession.default.activate()
    }

    /// Tells the watch which Mac the app shows and where it is.
    func push() {
        guard WCSession.isSupported() else { return }
        let session = WCSession.default
        guard session.activationState == .activated, session.isPaired, session.isWatchAppInstalled else { return }
        let (server, token) = Self.current()
        try? session.updateApplicationContext(WatchLink.context(server: server, token: token))
    }

    private static func current() -> (PairedServer?, String?) {
        let saved = PairedServers.load()
        let server = saved.servers.first { $0.id == saved.current } ?? saved.servers.first
        return (server, server.flatMap { Keychain.token(for: $0.id) })
    }

    // MARK: WCSessionDelegate

    func session(_ session: WCSession, activationDidCompleteWith state: WCSessionActivationState, error: Error?) {
        push()
    }

    func sessionDidBecomeInactive(_ session: WCSession) {}

    /// Another watch was put on.
    func sessionDidDeactivate(_ session: WCSession) {
        session.activate()
    }

    func sessionWatchStateDidChange(_ session: WCSession) {
        push()
    }

    func session(_ session: WCSession, didReceiveMessage message: [String: Any], replyHandler: @escaping ([String: Any]) -> Void) {
        if WatchLink.isCredentialsRequest(message) {
            let (server, token) = Self.current()
            replyHandler(WatchLink.credentials(server: server, token: token))
            return
        }
        guard let request = WatchLink.Request(message: message) else {
            replyHandler(WatchLink.Response.failed("Update the app on your iPhone.", sent: false).message)
            return
        }
        let reply = Reply(send: replyHandler)
        // Answered from a task, so one waiting for the Mac doesn't hold up
        // the messages after it.
        Task {
            let background = await BackgroundTime()
            reply.send(await self.answer(request).message)
            await background.end()
        }
    }

    private struct Reply: @unchecked Sendable {
        let send: ([String: Any]) -> Void
    }

    // MARK: Requests

    private func answer(_ request: WatchLink.Request) async -> WatchLink.Response {
        let client = await client(for: request.serverID)
        // Asked after finding the Mac, as that takes a while.
        guard Self.current().0?.id == request.serverID else {
            return .failed("Your iPhone shows another Mac now.", sent: false)
        }
        guard let client else {
            return .failed("Your iPhone can't reach the Mac.", sent: false)
        }
        do {
            // Once only: a request that fails may still have arrived.
            var (status, data) = try await client.raw(request.method, request.path, body: request.body, timeout: request.timeout)
            lock.withLock { route?.checked = .now }
            if status == 200, request.path == "/v1/assistant" {
                data = WatchLink.shortened(chat: data)
            } else if status == 200, request.path.hasPrefix("/v1/assistant/images/") {
                data = WatchLink.thumbnail(data) ?? data
            }
            guard WatchLink.pack(data).count <= WatchLink.maxPacked else {
                return .failed("That's too much to send to your watch.", sent: true)
            }
            return .answer(status: status, data: data)
        } catch {
            lock.withLock { route = nil }
            return .failed(error.localizedDescription, sent: true)
        }
    }

    private func client(for serverID: String) async -> APIClient? {
        let (server, token) = Self.current()
        guard let server, let token, server.id == serverID else { return nil }
        if let r = lock.withLock({ route }), r.serverID == serverID, r.token == token, r.checked.timeIntervalSinceNow > -Self.trustFor {
            return r.client
        }
        guard let answer = await Reach.first(of: server.addresses, fingerprint: server.fingerprint, token: token, timeout: 5).answer else { return nil }
        let client = APIClient(address: answer.address, fingerprint: server.fingerprint, token: token)
        lock.withLock { route = Route(serverID: serverID, token: token, client: client, checked: .now) }
        return client
    }
}

/// Keeps the app running in the background until it's ended or the system
/// has no more time to give.
@MainActor
private final class BackgroundTime {
    private var id = UIBackgroundTaskIdentifier.invalid

    init() {
        id = UIApplication.shared.beginBackgroundTask { [weak self] in
            MainActor.assumeIsolated { self?.end() }
        }
    }

    func end() {
        guard id != .invalid else { return }
        UIApplication.shared.endBackgroundTask(id)
        id = .invalid
    }
}
