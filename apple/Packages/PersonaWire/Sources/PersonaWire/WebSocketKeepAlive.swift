import Foundation
#if canImport(FoundationNetworking)
import FoundationNetworking
#endif
#if canImport(os)
import os
#endif

/// Shared WebSocket scheme conversion and ping/pong keep-alive helper.
public nonisolated enum WebSocketKeepAlive {
    /// Converts an `http`/`https`/`ws`/`wss` scheme (case-insensitively) to `"wss"` or `"ws"`.
    public static func scheme(for rawScheme: String?) -> String {
        switch rawScheme?.lowercased() {
        case "https", "wss":
            return "wss"
        default:
            return "ws"
        }
    }

    /// Builds a WebSocket URL (`ws` or `wss`, case-insensitive on the input scheme) from an HTTP(S)/WS(S) URL.
    /// When `percentEncodedPathSuffix` is provided, it is appended directly onto the base URL's `percentEncodedPath`
    /// after stripping any trailing `/` from the base path.
    public static func webSocketURL(
        from baseURL: URL,
        percentEncodedPathSuffix: String? = nil,
        queryItems: [URLQueryItem]? = nil
    ) -> URL? {
        guard var comps = URLComponents(url: baseURL, resolvingAgainstBaseURL: false) else { return nil }
        comps.scheme = scheme(for: comps.scheme)
        if let suffix = percentEncodedPathSuffix {
            var base = comps.percentEncodedPath
            while base.hasSuffix("/") { base.removeLast() }
            let normalized = suffix.hasPrefix("/") ? suffix : "/" + suffix
            comps.percentEncodedPath = base + normalized
        }
        if let queryItems {
            comps.queryItems = queryItems.isEmpty ? nil : queryItems
        }
        return comps.url
    }

    /// Starts a periodic WebSocket ping loop that detects unanswered pings (no pong within one interval)
    /// and transport errors, invoking `onFailure` and terminating.
    public static func start(
        interval: Duration,
        isClosed: @escaping @Sendable () -> Bool,
        sendPing: @escaping @Sendable (@escaping @Sendable ((any Error)?) -> Void) -> Void,
        onFailure: @escaping @Sendable (String) -> Void
    ) -> Task<Void, Never> {
        #if canImport(os)
        let awaitingPong = OSAllocatedUnfairLock(initialState: false)
        #else
        let awaitingPong = LinuxStateLock(initialState: false)
        #endif
        return Task {
            while !Task.isCancelled {
                do {
                    try await Task.sleep(for: interval)
                } catch {
                    return
                }
                guard !Task.isCancelled, !isClosed() else { return }
                let alreadyWaiting = awaitingPong.withLock { waiting -> Bool in
                    let wasWaiting = waiting
                    waiting = true
                    return wasWaiting
                }
                if alreadyWaiting {
                    onFailure("no pong")
                    return
                }
                sendPing { error in
                    if let error {
                        onFailure(error.localizedDescription)
                    } else {
                        awaitingPong.withLock { $0 = false }
                    }
                }
            }
        }
    }

    #if !canImport(FoundationNetworking)
    /// Convenience overload driving a `URLSessionWebSocketTask` directly.
    public static func start(
        task: URLSessionWebSocketTask,
        interval: Duration,
        isClosed: @escaping @Sendable () -> Bool,
        onFailure: @escaping @Sendable (String) -> Void
    ) -> Task<Void, Never> {
        start(
            interval: interval,
            isClosed: isClosed,
            sendPing: { completion in
                task.sendPing(pongReceiveHandler: completion)
            },
            onFailure: onFailure
        )
    }
    #endif
}
