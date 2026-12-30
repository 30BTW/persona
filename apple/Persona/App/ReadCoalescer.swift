import Foundation

/// Reads asked within `window` of the last one go as one more read at the end of it (#41159): a burst of pushes reads
/// twice, not once per push. A caller that waits gets back once a read that started after it asked has finished.
final class ReadCoalescer {
    let window: Duration
    private var started: ContinuousClock.Instant?
    private var trailing: Task<Void, Never>?
    private var next: (() async -> Void)?
    private let now: () -> ContinuousClock.Instant
    private let sleep: (ContinuousClock.Instant) async -> Void

    init(window: Duration, now: @escaping () -> ContinuousClock.Instant = { .now },
         sleep: @escaping (ContinuousClock.Instant) async -> Void = { try? await Task.sleep(until: $0, clock: .continuous) }) {
        self.window = window
        self.now = now
        self.sleep = sleep
    }

    /// Runs `read` now when no read started within the window, else once at the window's end with the last `read` asked.
    func run(_ read: @escaping () async -> Void) async {
        let at = now()
        if trailing == nil, started.map({ at - $0 >= window }) ?? true {
            started = at
            await read()
            return
        }
        next = read
        if trailing == nil {
            let due = (started ?? at) + window
            trailing = Task { [weak self] in
                await self?.sleep(due)
                guard let self else { return }
                self.trailing = nil
                self.started = self.now()
                let read = self.next
                self.next = nil
                await read?()
            }
        }
        let waiting = trailing
        await waiting?.value
    }
}
