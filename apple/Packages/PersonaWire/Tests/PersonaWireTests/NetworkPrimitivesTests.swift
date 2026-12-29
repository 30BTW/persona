import Foundation
#if canImport(os)
import os
#endif
import Testing
@testable import PersonaWire

@Suite("ExponentialBackoff, WebSocketKeepAlive, and CursorPager")
struct NetworkPrimitivesTests {
    // MARK: - ExponentialBackoff

    @Test func backoffDoublesRespectsCapJitterAndOverflow() {
        var exact = ExponentialBackoff(base: 1, cap: 15, factor: 2, jitter: 0)
        #expect(exact.next() == 1)
        #expect(exact.next() == 2)
        #expect(exact.next() == 4)
        #expect(exact.next() == 8)
        #expect(exact.next() == 15)
        #expect(exact.next() == 15)
        exact.reset()
        #expect(exact.attempt == 0)
        #expect(exact.next() == 1)

        // Overflow safety for large attempts
        #expect(exact.delay(forAttempt: 10_000) == 15)

        // Symmetric jitter (±20%) matches [0.8, 1.2] multiplier bounds
        let jittered = ExponentialBackoff(base: 1, cap: 20, factor: 2, jitter: 0.2)
        #expect(abs(jittered.delay(forAttempt: 0, randomUnit: 0.0) - 0.8) < 1e-9)
        #expect(abs(jittered.delay(forAttempt: 0, randomUnit: 0.5) - 1.0) < 1e-9)
        #expect(abs(jittered.delay(forAttempt: 0, randomUnit: 1.0) - 1.2) < 1e-9)
        #expect(abs(jittered.delay(forAttempt: 10, randomUnit: 1.0) - 24.0) < 1e-9)
    }

    // MARK: - WebSocketKeepAlive

    @Test func webSocketSchemeConversionIsCaseInsensitive() throws {
        #expect(WebSocketKeepAlive.scheme(for: "https") == "wss")
        #expect(WebSocketKeepAlive.scheme(for: "HTTPS") == "wss")
        #expect(WebSocketKeepAlive.scheme(for: "Https") == "wss")
        #expect(WebSocketKeepAlive.scheme(for: "wss") == "wss")
        #expect(WebSocketKeepAlive.scheme(for: "WSS") == "wss")
        #expect(WebSocketKeepAlive.scheme(for: "http") == "ws")
        #expect(WebSocketKeepAlive.scheme(for: "HTTP") == "ws")
        #expect(WebSocketKeepAlive.scheme(for: "ws") == "ws")
        #expect(WebSocketKeepAlive.scheme(for: nil) == "ws")

        let upperHTTPS = try #require(URL(string: "HTTPS://hub.example.com:8443/sub/"))
        let wsURL = try #require(WebSocketKeepAlive.webSocketURL(
            from: upperHTTPS,
            percentEncodedPathSuffix: "/api/v1/machines/m%2F1/preview/connect",
            queryItems: [URLQueryItem(name: "port", value: "3000")]
        ))
        #expect(wsURL.absoluteString == "wss://hub.example.com:8443/sub/api/v1/machines/m%2F1/preview/connect?port=3000")

        let upperHTTP = try #require(URL(string: "HTTP://127.0.0.1:18660"))
        let plainWS = try #require(WebSocketKeepAlive.webSocketURL(from: upperHTTP, percentEncodedPathSuffix: "/api/v1/ws"))
        #expect(plainWS.absoluteString == "ws://127.0.0.1:18660/api/v1/ws")
    }

    @Test func keepAliveDetectsMissingPongAndTransportErrors() async throws {
        struct FakePingError: LocalizedError {
            var errorDescription: String? { "ping failed" }
        }

        // Case 1: unanswered ping triggers "no pong" on the next interval
        let noPongReason: String = await withCheckedContinuation { continuation in
            #if canImport(os)
            let resumed = OSAllocatedUnfairLock(initialState: false)
            #else
            let resumed = LinuxStateLock(initialState: false)
            #endif
            _ = WebSocketKeepAlive.start(
                interval: .milliseconds(15),
                isClosed: { false },
                sendPing: { _ in /* intentionally drop pong */ },
                onFailure: { reason in
                    let first = resumed.withLock { done -> Bool in
                        defer { done = true }
                        return !done
                    }
                    if first { continuation.resume(returning: reason) }
                }
            )
        }
        #expect(noPongReason == "no pong")

        // Case 2: transport error on sendPing surfaces error description
        let errReason: String = await withCheckedContinuation { continuation in
            #if canImport(os)
            let resumed = OSAllocatedUnfairLock(initialState: false)
            #else
            let resumed = LinuxStateLock(initialState: false)
            #endif
            _ = WebSocketKeepAlive.start(
                interval: .milliseconds(15),
                isClosed: { false },
                sendPing: { completion in completion(FakePingError()) },
                onFailure: { reason in
                    let first = resumed.withLock { done -> Bool in
                        defer { done = true }
                        return !done
                    }
                    if first { continuation.resume(returning: reason) }
                }
            )
        }
        #expect(errReason == "ping failed")
    }

    // MARK: - CursorPager

    @Test func cursorPagerPreventsOneCycleTwoCycleAndThreeCycleLoops() {
        // 1-cycle: A -> A
        var oneCycle = CursorPager()
        #expect(oneCycle.advance(nextCursor: "c1") == .next("c1"))
        #expect(oneCycle.advance(nextCursor: "c1") == .cycle("c1"))

        // 2-cycle: A -> B -> A (would infinite-loop with `next != prev` check)
        var twoCycle = CursorPager()
        #expect(twoCycle.advance(nextCursor: "A") == .next("A"))
        #expect(twoCycle.advance(nextCursor: "B") == .next("B"))
        #expect(twoCycle.advance(nextCursor: "A") == .cycle("A"))

        // 3-cycle with whitespace normalization: " A " -> "B" -> "C" -> "A"
        var threeCycle = CursorPager()
        #expect(threeCycle.advance(nextCursor: "  A ") == .next("A"))
        #expect(threeCycle.advance(nextCursor: "B") == .next("B"))
        #expect(threeCycle.advance(nextCursor: "C") == .next("C"))
        #expect(threeCycle.advance(nextCursor: "A") == .cycle("A"))

        // Interactive markVisited + reset
        var interactive = CursorPager()
        #expect(interactive.markVisited("A") == true)
        #expect(interactive.markVisited("B") == true)
        #expect(interactive.markVisited("A") == false)
        #expect(interactive.markVisited("   ") == false)
        interactive.reset()
        #expect(interactive.markVisited("A") == true)
    }

    @Test func cursorPagerCollectAllEnforcesCycleAndPageLimit() async throws {
        enum PagerError: Error, Equatable {
            case cycle(String)
            case limit
        }

        // Clean multi-page drain
        let cleanPages = try await CursorPager.collectAll(maxPages: 10) { cursor -> (Int, String?) in
            switch cursor {
            case nil: return (1, "p2")
            case "p2": return (2, "p3")
            default: return (3, "  ")
            }
        }
        #expect(cleanPages == [1, 2, 3])

        // 2-cycle detection in collectAll
        await #expect(throws: PagerError.cycle("A")) {
            _ = try await CursorPager.collectAll(
                maxPages: 10,
                fetch: { cursor -> (Int, String?) in
                    switch cursor {
                    case nil: return (1, "A")
                    case "A": return (2, "B")
                    default: return (3, "A")
                    }
                },
                onCycle: { PagerError.cycle($0) }
            )
        }

        // Page limit enforcement
        await #expect(throws: PagerError.limit) {
            _ = try await CursorPager.collectAll(
                maxPages: 2,
                fetch: { cursor -> (Int, String?) in
                    let n = (cursor.flatMap(Int.init) ?? 0) + 1
                    return (n, "\(n)")
                },
                onPageLimit: { PagerError.limit }
            )
        }
    }

    @Test func cursorPagerAdvancePageLimitDoesNotPolluteSeenCursors() {
        var pager = CursorPager(maxPages: 2)
        #expect(pager.advance(nextCursor: "c1") == .next("c1"))
        #expect(pager.pagesLoaded == 1)
        #expect(pager.seenCursors == ["c1"])

        // Reaching maxPages stops before inserting the unfetched nextCursor into seenCursors.
        #expect(pager.advance(nextCursor: "c2") == .pageLimitReached)
        #expect(pager.pagesLoaded == 2)
        #expect(pager.currentCursor == nil)
        #expect(pager.seenCursors == ["c1"])
        #expect(pager.hasVisited("c2") == false)

        // Finishing on the exact maxPages boundary with no next cursor still reports `.finished`.
        var exactFinish = CursorPager(maxPages: 1)
        #expect(exactFinish.advance(nextCursor: "   ") == .finished)
        #expect(exactFinish.pagesLoaded == 1)
        #expect(exactFinish.seenCursors.isEmpty)

        // Checking maxPages before seenCursors returns `.pageLimitReached` on the limit boundary.
        var limitOnRepeat = CursorPager(maxPages: 2)
        #expect(limitOnRepeat.advance(nextCursor: "c1") == .next("c1"))
        #expect(limitOnRepeat.advance(nextCursor: "c1") == .pageLimitReached)
        #expect(limitOnRepeat.seenCursors == ["c1"])
    }
}
