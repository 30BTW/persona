import Foundation
import os
#if os(iOS) && canImport(Sentry)
@preconcurrency import Sentry
import MetricKit
import QuartzCore
import UIKit
#endif

/// One hub message's synchronous work on the main thread, begun by `SDKOperations.beginLanding`: only the outermost of
/// nested landings is recorded.
nonisolated struct SDKLandingToken: Sendable {
    let source: String
    let land: String
    let start: Date
    let t0: Double
    let outer: Bool
}

/// Where the app tells `SDKOperations` what happens (#40918). Each is a no-op unless the SDK runs (iOS); none reads more
/// than a count, a flag, a code-chosen name or which conversation it is about (compared, never recorded).
nonisolated extension SDKOperations {
    /// The page in front, as `SDKTelemetry.screen` hears it (`DevMode.current`: a tab's name, or a chat's), closed to
    /// `values["page"]`.
    private static let page = OSAllocatedUnfairLock<String>(initialState: "other")

    static func screen(_ name: String) {
        let p = normalizedPage(name)
        page.withLock { $0 = p }
    }

    static var currentPage: String { page.withLock { $0 } }

    /// The stores a message of each kind changes when it lands (a read passes its own).
    static let landStores: [String: Set<String>] = [
        "sessions": ["sessions"], "assistant_feed": ["feed"], "task_plan": ["feed"], "interaction": ["interactions"],
        "counts": ["counts"], "todos": [], "inbox": [], "hello": [], "items": [], "live": [], "machines": [],
    ]

    /// The menu a composer's text calls up, from its shape only: a leading `/` (`slash`), or an `@` word at its end
    /// (`tail`: its last few characters).
    static func menu(slash: Bool, tail: String) -> String {
        if slash { return "slash" }
        if let at = tail.lastIndex(of: "@"), !tail[at...].contains(where: \.isWhitespace) { return "mention" }
        return "none"
    }

    @MainActor static func started() {
        #if os(iOS) && canImport(Sentry)
        #if DEBUG
        // `-telemetryOperations NO`: the same build without these, to measure what they cost (#40918).
        // (a launch argument's `NO` arrives as the string "NO": `bool(forKey:)` reads it, `as? Bool` does not)
        let defaults = UserDefaults.standard
        if defaults.object(forKey: "telemetryOperations") != nil, !defaults.bool(forKey: "telemetryOperations") { return }
        #endif
        guard Live.shared == nil else { return }
        let live = Live()
        Live.shared = live
        live.start()
        #endif
    }

    @MainActor static func stopped() {
        #if os(iOS) && canImport(Sentry)
        Live.shared?.stop()
        Live.shared = nil
        #endif
    }

    /// A hub message (`source` `ws`) or a read's answer (`read`) starts landing on the main thread.
    @MainActor static func beginLanding(_ source: String, _ land: String) -> SDKLandingToken? {
        #if os(iOS) && canImport(Sentry)
        return Live.shared?.beginLanding(source, land)
        #else
        return nil
        #endif
    }

    /// The landing `token` began has done its synchronous work; `changed`: the stores it changed (else its kind's).
    @MainActor static func endLanding(_ token: SDKLandingToken?, changed: Set<String>? = nil, rows: Int = 0) {
        #if os(iOS) && canImport(Sentry)
        guard let token else { return }
        Live.shared?.endLanding(token, changed: changed ?? landStores[token.land] ?? [], rows: rows)
        #endif
    }

    /// Queues a threshold-exceeding slow operation (`cache.load`, `storage.write`, `render.markdown`) into `app.data`'s
    /// minute window on the main actor. Safe to call from any thread; no-op when the SDK is disabled.
    static func enqueueSlowOp(_ op: SlowOp) {
        #if os(iOS) && canImport(Sentry)
        guard SentrySDK.isEnabled, slowOps.contains(op.op), op.end >= op.start else { return }
        Task { @MainActor in Live.shared?.takeSlowOp(op) }
        #else
        _ = op
        #endif
    }

    /// The conversation `key` is being opened (`kind`: `assistant` or `agent`). The assistant's current conversation also
    /// changes with the hub's refreshes on other tabs: only while its page is in front is that someone opening it.
    @MainActor static func chatSwitchBegan(_ key: SessionKey, kind: String) {
        #if os(iOS) && canImport(Sentry)
        if kind == "assistant", currentPage != "assistant" { return }
        Live.shared?.switchBegan(key.sessionID, kind: kind)
        #endif
    }

    /// The next conversation opened comes from a link or a notification.
    @MainActor static func switchInput(_ input: String) {
        #if os(iOS) && canImport(Sentry)
        Live.shared?.inputHint = (input, CACurrentMediaTime())
        #endif
    }

    /// `key`'s chat on screen has its lines (`count` of them).
    @MainActor static func chatLinesReady(_ key: SessionKey, _ count: Int) {
        #if os(iOS) && canImport(Sentry)
        Live.shared?.linesReady(key.sessionID, count)
        #endif
    }

    /// `key`'s chat has its first rows on screen.
    @MainActor static func chatDrawn(_ key: SessionKey, lines: Int, streaming: Bool) {
        #if os(iOS) && canImport(Sentry)
        Live.shared?.drawn(key.sessionID, lines: lines, streaming: streaming)
        #endif
    }

    /// The transcript's scrolling: a finger on it (`dragging`), or still (`idle`).
    @MainActor static func chatScroll(dragging: Bool, idle: Bool, lines: Int, streaming: Bool) {
        #if os(iOS) && canImport(Sentry)
        Live.shared?.scroll(dragging: dragging, idle: idle, lines: lines, streaming: streaming)
        #endif
    }

    /// Older history was asked for while scrolling.
    @MainActor static func olderLoaded() {
        #if os(iOS) && canImport(Sentry)
        Live.shared?.older = true
        #endif
    }

    /// An action bar appeared (+1) or went (-1).
    @MainActor static func barShown(_ delta: Int) {
        #if os(iOS) && canImport(Sentry)
        if let live = Live.shared { live.bars = max(0, live.bars + delta) }
        #endif
    }
}

#if os(iOS) && canImport(Sentry)
extension SDKOperations {
    /// The recorder while the SDK runs, on the main actor.
    @MainActor final class Live: NSObject, MXMetricManagerSubscriber {
        static var shared: Live?

        /// An operation (`chat.switch`, `chat.scroll`, `composer.input`) in progress: its live transaction (so the SDK
        /// counts its frames and profiles it) and what it gathered.
        final class Op {
            let name: String
            let tx: any Span
            let t0: Double
            let generation: Int
            var data: [String: Any] = [:]
            var intervals: [Double] = []
            var keys: [Double] = []
            var pendingKey: Double?
            init(name: String, tx: any Span, t0: Double, generation: Int) {
                self.name = name; self.tx = tx; self.t0 = t0; self.generation = generation
            }
        }

        private var switching: Op?
        private var switchingID = ""
        private var scrolling: Op?
        private var typing: Op?
        private var typingEnd: DispatchWorkItem?
        private var typingMenu = "none"
        /// Until when keys belong to a stretch the minute's budget left out (counted once, not per key).
        private var typingHeldUntil: Double = 0
        private var generation = 0
        var inputHint: (String, Double)?
        var older = false
        var bars = 0
        /// When the recording started: with the hub's hello, so the first seconds are the launch's.
        private let startedAt = CACurrentMediaTime()

        private var depth = 0
        private var pending: [(SDKLandingToken, Double, Double, Set<String>, Int)] = []
        private var collector = Collector()
        /// The window start a close is armed for.
        private var armedFor: Date?
        private var observer: CFRunLoopObserver?
        private var link: CADisplayLink?
        private var lastFrame: Double?
        /// Each operation's recordings in the current minute, and how many were left out.
        private var budget: [String: (minute: Int, recorded: Int, skipped: Int)] = [:]
        private static let perMinute = ["chat.switch": 30, "chat.scroll": 10, "composer.input": 10]

        func start() {
            let obs = CFRunLoopObserverCreateWithHandler(kCFAllocatorDefault, CFRunLoopActivity.beforeWaiting.rawValue, true,
                                                         2_100_000) { [weak self] _, _ in
                MainActor.assumeIsolated { self?.idle() }
            }
            if let obs { CFRunLoopAddObserver(CFRunLoopGetMain(), obs, .commonModes); observer = obs }
            // UIKit posts both on the main thread, which calls these at once.
            NotificationCenter.default.addObserver(self, selector: #selector(textChanged(_:)),
                                                   name: UITextView.textDidChangeNotification, object: nil)
            NotificationCenter.default.addObserver(self, selector: #selector(wentToBackground(_:)),
                                                   name: UIApplication.didEnterBackgroundNotification, object: nil)
            MXMetricManager.shared.add(self)
        }

        func stop() {
            background()
            if let observer { CFRunLoopRemoveObserver(CFRunLoopGetMain(), observer, .commonModes) }
            observer = nil
            NotificationCenter.default.removeObserver(self)
            MXMetricManager.shared.remove(self)
        }

        @objc private func textChanged(_ note: Notification) {
            guard let view = note.object as? ComposerTextView else { return }
            // Constant work per key: the length in UTF-16 units and the first and last few characters, never a copy of
            // the draft (`mutableString` is the storage itself).
            let storage = view.textStorage
            let length = storage.length
            let text: NSString = storage.mutableString
            let slash = length > 0 && text.character(at: 0) == 0x2F
            let tail = length > 0 ? text.substring(from: max(0, length - 32)) : ""
            key(length: length, slash: slash, tail: tail)
        }

        @objc private func wentToBackground(_ note: Notification) { background() }

        // MARK: Operations

        /// Whether `name` may record now; when not, one more left out.
        private func allowed(_ name: String) -> Int? {
            let minute = Int(CACurrentMediaTime() / 60)
            var b = budget[name] ?? (minute, 0, 0)
            if b.minute != minute { b = (minute, 0, b.skipped) }
            guard b.recorded < (Self.perMinute[name] ?? 10) else { b.skipped += 1; budget[name] = b; return nil }
            let skipped = b.skipped
            budget[name] = (minute, b.recorded + 1, 0)
            return skipped
        }

        private func begin(_ name: String, frames counted: Bool) -> Op? {
            guard let skipped = allowed(name) else { return nil }
            generation += 1
            let op = Op(name: name, tx: SentrySDK.startTransaction(name: name, operation: "ui.action"), t0: CACurrentMediaTime(),
                        generation: generation)
            op.data["page"] = SDKOperations.currentPage
            if skipped > 0 { op.data["skipped"] = skipped }
            if counted { frames(on: true) }
            return op
        }

        private func finish(_ op: Op, cancelled: Bool = false) {
            var data = op.data
            data["status"] = cancelled ? "cancelled" : "ok"
            for (k, v) in SDKOperations.frameStats(op.intervals) { data[k] = v }
            if op.name == "composer.input" { for (k, v) in SDKOperations.keyStats(op.keys) { data[k] = v } }
            // Sentry writes each finished transaction (and its profile) to disk before sending it, on the thread that
            // finishes it: finished here, that write ran on the main thread as every scroll came to rest and every switch
            // drew its rows (`SentryFileIOTracker` frames in the chat.scroll profile). Ended on a utility queue as `send(_:)`
            // ends `app.data`, at the time it ended here.
            nonisolated(unsafe) let fields = SDKOperations.sanitized(op.name, data)
            nonisolated(unsafe) let tx = op.tx
            let end = Date()
            let ok = !cancelled
            DispatchQueue.global(qos: .utility).async {
                for (k, v) in fields { tx.setData(value: v, key: k) }
                tx.timestamp = end
                tx.finish(status: ok ? .ok : .cancelled)
            }
            frames(on: switching != nil || scrolling != nil)
        }

        /// Ends `op` as cancelled after `seconds` unless it ended or was replaced first.
        private func cap(_ op: Op, _ seconds: Double, _ current: @escaping @MainActor (Live) -> Op?, _ clear: @escaping @MainActor (Live) -> Void) {
            let g = op.generation
            DispatchQueue.main.asyncAfter(deadline: .now() + seconds) { [weak self] in
                MainActor.assumeIsolated {
                    guard let self, let open = current(self), open.generation == g else { return }
                    clear(self)
                    self.finish(open, cancelled: true)
                }
            }
        }

        func switchBegan(_ id: String, kind: String) {
            if let open = switching { switching = nil; finish(open, cancelled: true) }
            guard let op = begin("chat.switch", frames: true) else { return }
            let now = CACurrentMediaTime()
            let hinted = inputHint.flatMap { now - $0.1 < 3 ? $0.0 : nil }
            inputHint = nil
            op.data["input"] = hinted ?? (now - startedAt < 10 ? "restore" : "tap")
            op.data["kind"] = kind
            op.data["conv_bucket"] = SDKOperations.bucket(AppModel.shared.sessionsNow.count, SDKOperations.conversationEdges)
            switching = op
            switchingID = id
            cap(op, 10, { $0.switching }, { $0.switching = nil }) // a chat that never draws a row (an empty one) ends it
        }

        func linesReady(_ id: String, _ count: Int) {
            guard let op = switching, id == switchingID, op.data["t.data"] == nil, count > 0 else { return }
            let ms = (CACurrentMediaTime() - op.t0) * 1000
            op.data["t.data"] = ms
            op.data["cached"] = ms <= 100 // there before a read could have come back: what the app held
        }

        func drawn(_ id: String, lines: Int, streaming: Bool) {
            guard let op = switching, id == switchingID else { return }
            op.data["t.paint"] = (CACurrentMediaTime() - op.t0) * 1000
            op.data["lines_bucket"] = SDKOperations.bucket(lines, SDKOperations.lineEdges)
            op.data["streaming"] = streaming
            switching = nil
            finish(op)
        }

        func scroll(dragging: Bool, idle: Bool, lines: Int, streaming: Bool) {
            if dragging, scrolling == nil, let op = begin("chat.scroll", frames: true) {
                older = false
                op.data["streaming"] = streaming
                scrolling = op
                cap(op, 10, { $0.scrolling }, { $0.scrolling = nil }) // a view gone mid-glide never says idle
            }
            if idle, let op = scrolling {
                op.data["lines_bucket"] = SDKOperations.bucket(lines, SDKOperations.lineEdges)
                op.data["older"] = older
                scrolling = nil
                finish(op)
            }
        }

        private func key(length: Int, slash: Bool, tail: String) {
            let now = CACurrentMediaTime()
            if typing == nil {
                if now < typingHeldUntil { typingHeldUntil = now + 1; return } // the same left-out stretch
                guard let op = begin("composer.input", frames: false) else { typingHeldUntil = now + 1; return }
                typing = op
                typingMenu = "none"
            }
            guard let op = typing else { return }
            op.pendingKey = now
            let menu = SDKOperations.menu(slash: slash, tail: tail)
            if menu == "slash" || (menu == "mention" && typingMenu == "none") { typingMenu = menu }
            op.data["menu"] = typingMenu
            op.data["len_bucket"] = SDKOperations.bucket(length, SDKOperations.lengthEdges)
            typingEnd?.cancel()
            let end = DispatchWorkItem { [weak self] in MainActor.assumeIsolated { self?.endTyping() } }
            typingEnd = end
            DispatchQueue.main.asyncAfter(deadline: .now() + 1, execute: end)
            if now - op.t0 > 60 { endTyping() }
        }

        private func endTyping() {
            typingEnd?.cancel()
            typingEnd = nil
            guard let op = typing else { return }
            typing = nil
            finish(op)
        }

        private func background() {
            if let op = switching { switching = nil; finish(op, cancelled: true) }
            if let op = scrolling { scrolling = nil; finish(op, cancelled: true) }
            endTyping()
            closeWindow()
        }

        // MARK: Frames (only while a switch or a scroll runs; typing has its keys' latencies and the SDK's counts)

        private func frames(on: Bool) {
            if on, link == nil {
                let l = CADisplayLink(target: self, selector: #selector(frame(_:)))
                l.add(to: .main, forMode: .common)
                link = l
                lastFrame = nil
            } else if !on, let l = link {
                l.invalidate()
                link = nil
            }
        }

        @objc private func frame(_ link: CADisplayLink) {
            let t = link.timestamp
            if let last = lastFrame {
                let ms = (t - last) * 1000
                for op in [switching, scrolling].compactMap({ $0 }) where op.intervals.count < 2000 { op.intervals.append(ms) }
            }
            lastFrame = t
        }

        // MARK: Data landing

        func beginLanding(_ source: String, _ land: String) -> SDKLandingToken {
            defer { depth += 1 }
            return SDKLandingToken(source: source, land: land, start: .now, t0: CACurrentMediaTime(), outer: depth == 0)
        }

        func endLanding(_ token: SDKLandingToken, changed: Set<String>, rows: Int) {
            depth = max(0, depth - 1)
            guard token.outer else { return }
            let end = CACurrentMediaTime()
            pending.append((token, (end - token.t0) * 1000, end, changed, rows))
        }

        /// The main thread is about to wait: after the commit of what the landings and keys changed. The commit (and the
        /// SwiftUI update before it) is written on the last landing of the pass, whole: while the main thread stays busy
        /// for a few seconds, every landing meanwhile is in that pass, and only their own work (`mainMS`) is theirs.
        private func idle() {
            let now = CACurrentMediaTime()
            if let op = typing, let k = op.pendingKey { op.keys.append((now - k) * 1000); op.pendingKey = nil }
            guard !pending.isEmpty else { return }
            let landed = pending
            pending = []
            let inOperation = switching != nil || scrolling != nil || typing != nil
            for (i, (token, mainMS, end, changed, rows)) in landed.enumerated() {
                let render = i == landed.count - 1 ? (now - end) * 1000 : 0
                let l = Landing(source: token.source, land: token.land, changed: changed, rows: rows, start: token.start,
                                mainMS: mainMS, renderMS: render, page: SDKOperations.currentPage, bar: bars > 0,
                                inOperation: inOperation)
                if let window = collector.take(l) { send(window) }
            }
            armWindow()
        }

        /// Closes the open window a minute after its first landing (a later landing may close it first and open the next).
        private func armWindow() {
            guard let start = collector.start, armedFor != start else { return }
            armedFor = start
            let wait = max(0, SDKOperations.collectFor - Date.now.timeIntervalSince(start))
            DispatchQueue.main.asyncAfter(deadline: .now() + wait) { [weak self] in
                MainActor.assumeIsolated {
                    guard let self, self.armedFor == start else { return }
                    self.armedFor = nil
                    if self.collector.start == start { self.closeWindow() }
                    self.armWindow()
                }
            }
        }

        func takeSlowOp(_ op: SlowOp) {
            if let window = collector.take(op) { send(window) }
            armWindow()
        }

        private func closeWindow() {
            if let window = collector.close(at: .now) { send(window) }
        }

        /// The window as one `app.data` transaction made after the fact, with its landings and slow ops as child spans:
        /// built off the main thread. It holds no transaction open meanwhile, but like every root transaction (the request
        /// batches, every 20 s while requests go, too) it starts the SDK's continuous profiler (lifecycle `trace`) for the
        /// rest of its 60 s chunk; the measured cost, with and without the recording, includes that.
        private func send(_ window: Collected) {
            DispatchQueue.global(qos: .utility).async { Self.transmit(window) }
        }

        nonisolated private static func transmit(_ window: Collected) {
            let tx = SentrySDK.startTransaction(name: "app.data", operation: "app.data", bindToScope: false)
            tx.startTimestamp = window.start
            for child in window.children {
                let s = tx.startChild(operation: "push.land", description: SDKOperations.closed("land", child.land) ?? "other")
                s.startTimestamp = child.start
                for (k, v) in child.data { s.setData(value: v, key: k) }
                s.timestamp = child.start.addingTimeInterval((child.mainMS + child.renderMS) / 1000)
                s.finish(status: .ok)
            }
            for op in window.slowOps {
                let desc = SDKOperations.slowOpDescriptions[op.op] ?? op.op
                let s = tx.startChild(operation: op.op, description: desc)
                s.startTimestamp = op.start
                for (k, v) in op.data { s.setData(value: v, key: k) }
                s.timestamp = op.end
                s.finish(status: op.failed ? .internalError : .ok)
            }
            for (k, v) in window.data { tx.setData(value: v, key: k) }
            tx.timestamp = window.end
            tx.finish(status: .ok)
        }

        // MARK: MetricKit's daily metrics

        nonisolated func didReceive(_ payloads: [MXMetricPayload]) {
            guard SentrySDK.isEnabled else { return }
            for p in payloads {
                guard let d = Self.daily(p) else { continue }
                let tx = SentrySDK.startTransaction(name: "metrickit.daily", operation: "metrickit", bindToScope: false)
                tx.startTimestamp = p.timeStampBegin
                for (k, v) in d { tx.setData(value: v, key: k) }
                tx.timestamp = p.timeStampEnd
                tx.finish(status: .ok)
            }
        }

        /// A day's metrics as counts and durations: the scroll hitch ratio, the hangs (how many, how long, how many over a
        /// second), the launch's time to first draw and the resume time; nil when the payload has no real window or no
        /// measured signal.
        nonisolated static func daily(_ p: MXMetricPayload) -> [String: Any]? {
            // Already milliseconds a second: MetricKit's unit for it is "ms per s" (the header's "Dimensionless" only says
            // it cannot be converted). Do not multiply by 1000.
            let scroll = p.animationMetrics?.scrollHitchTimeRatio.value
            let hangs = p.applicationResponsivenessMetrics.map { buckets($0.histogrammedApplicationHangTime) }
            let launch = p.applicationLaunchMetrics.map { buckets($0.histogrammedTimeToFirstDraw) }
            let resume = p.applicationLaunchMetrics.map { buckets($0.histogrammedApplicationResumeTime) }
            return SDKOperations.dailyMetrics(
                begin: p.timeStampBegin,
                end: p.timeStampEnd,
                scrollHitchMSPerS: scroll,
                hangBuckets: hangs,
                launchBuckets: launch,
                resumeBuckets: resume
            )
        }

        nonisolated private static func buckets(_ h: MXHistogram<UnitDuration>) -> [SDKOperations.MetricBucket] {
            var out: [SDKOperations.MetricBucket] = []
            for case let b as MXHistogramBucket<UnitDuration> in h.bucketEnumerator {
                out.append(SDKOperations.MetricBucket(
                    low: b.bucketStart.converted(to: .milliseconds).value,
                    high: b.bucketEnd.converted(to: .milliseconds).value,
                    count: b.bucketCount
                ))
            }
            return out.sorted { $0.low < $1.low }
        }
    }
}
#endif
