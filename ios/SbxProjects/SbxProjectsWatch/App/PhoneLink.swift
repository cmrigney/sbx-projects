import Foundation
import WatchConnectivity

/// A request that got no answer. What it was for may have happened all the
/// same, unless it was never sent, so it's never repeated without asking.
nonisolated enum LinkError: LocalizedError {
    case notSent(String)
    case uncertain(String)

    var errorDescription: String? {
        switch self {
        case .notSent(let message), .uncertain(let message): message
        }
    }
}

/// The watch's side of WatchConnectivity. Asking the iPhone something wakes
/// its app in the background.
nonisolated final class PhoneLink: NSObject, WCSessionDelegate, @unchecked Sendable {
    /// Called, on any thread, when the iPhone says which Mac it shows.
    var onContext: (@Sendable (WatchLink.Context) -> Void)?

    func start() {
        WCSession.default.delegate = self
        WCSession.default.activate()
    }

    var reachable: Bool {
        WCSession.default.activationState == .activated && WCSession.default.isReachable
    }

    /// Asks the iPhone for the Mac it shows and the token for it.
    func credentials() async throws -> (server: PairedServer, token: String)? {
        try await ask(WatchLink.credentialsRequest, timeout: 10) { WatchLink.parse(credentials: $0) }
    }

    /// Has the iPhone send a request to the Mac.
    func send(_ request: WatchLink.Request) async throws -> (status: Int, data: Data) {
        // The iPhone may first have to find the Mac.
        let answer = try await ask(request.message, timeout: request.timeout + 10) { WatchLink.Response(message: $0) }
        switch answer {
        case .answer(let status, let data): return (status, data)
        case .failed(let why, let sent): throw sent ? LinkError.uncertain(why) : LinkError.notSent(why)
        }
    }

    private func ask<T: Sendable>(_ message: [String: Any], timeout: TimeInterval, parse: @escaping @Sendable ([String: Any]) -> T) async throws -> T {
        guard reachable else { throw LinkError.notSent("Your iPhone isn't in reach.") }
        let once = Once()
        let waiting = Waiting<T>()
        return try await withTaskCancellationHandler {
            try await withCheckedThrowingContinuation { cont in
                waiting.set(cont)
                WCSession.default.sendMessage(message) { reply in
                    let answer = parse(reply)
                    once.run { cont.resume(returning: answer) }
                } errorHandler: { error in
                    let unsent = (error as? WCError)?.code == .notReachable
                    once.run { cont.resume(throwing: unsent ? LinkError.notSent("Your iPhone isn't in reach.") : LinkError.uncertain("Your iPhone didn't answer.")) }
                }
                // WatchConnectivity's own wait is long, and can't be cancelled.
                DispatchQueue.global().asyncAfter(deadline: .now() + timeout) {
                    once.run { cont.resume(throwing: LinkError.uncertain("Your iPhone didn't answer.")) }
                }
                if Task.isCancelled {
                    once.run { cont.resume(throwing: CancellationError()) }
                }
            }
        } onCancel: {
            if let cont = waiting.get() {
                once.run { cont.resume(throwing: CancellationError()) }
            }
        }
    }

    /// The continuation, for the cancellation handler to find.
    private final class Waiting<T: Sendable>: @unchecked Sendable {
        private let lock = NSLock()
        private var cont: CheckedContinuation<T, Error>?
        func set(_ c: CheckedContinuation<T, Error>) { lock.withLock { cont = c } }
        func get() -> CheckedContinuation<T, Error>? { lock.withLock { cont } }
    }

    // MARK: WCSessionDelegate

    func session(_ session: WCSession, activationDidCompleteWith state: WCSessionActivationState, error: Error?) {
        onContext?(WatchLink.parse(context: session.receivedApplicationContext))
    }

    func session(_ session: WCSession, didReceiveApplicationContext context: [String: Any]) {
        onContext?(WatchLink.parse(context: context))
    }
}
