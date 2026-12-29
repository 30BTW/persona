import Foundation

/// Bounded exponential backoff calculator with optional symmetric jitter.
/// Supports both deterministic attempt-indexed calculation (`delay(forAttempt:randomUnit:)`)
/// and stateful `next(randomUnit:)` / `reset()` stepping.
public nonisolated struct ExponentialBackoff: Equatable, Sendable {
    public var base: TimeInterval
    public var cap: TimeInterval
    public var factor: Double
    /// Symmetric jitter fraction in `[0, 1]` (e.g. `0.2` yields a multiplier in `[0.8, 1.2]`; `0` is exact).
    public var jitter: Double
    public private(set) var attempt: Int

    public init(base: TimeInterval, cap: TimeInterval, factor: Double = 2, jitter: Double = 0) {
        self.base = max(0, base)
        self.cap = max(self.base, cap)
        self.factor = max(1, factor)
        self.jitter = min(max(0, jitter), 1)
        self.attempt = 0
    }

    /// Computes the delay for a zero-based `attempt` index (`0` -> `base`, `1` -> `base * factor`, ... capped at `cap`).
    /// `randomUnit` is clamped to `[0, 1]` (defaults to `Double.random(in: 0..<1)` when `jitter > 0`).
    public func delay(forAttempt attempt: Int, randomUnit: Double? = nil) -> TimeInterval {
        let clampedAttempt = max(0, attempt)
        let raw: TimeInterval
        if factor <= 1 || clampedAttempt == 0 {
            raw = base
        } else {
            // Clamp exponent before pow to prevent overflow on very large attempt counts.
            let scaled = base * pow(factor, Double(min(clampedAttempt, 62)))
            raw = scaled.isFinite ? min(cap, scaled) : cap
        }
        guard jitter > 0 else { return raw }
        let unit = min(max(0, randomUnit ?? Double.random(in: 0..<1)), 1)
        let multiplier = (1 - jitter) + unit * (2 * jitter)
        return raw * multiplier
    }

    /// Computes the delay as a `Duration` for a zero-based `attempt` index.
    public func duration(forAttempt attempt: Int, randomUnit: Double? = nil) -> Duration {
        .seconds(delay(forAttempt: attempt, randomUnit: randomUnit))
    }

    /// Computes the delay for the current `attempt` and advances `attempt` by 1.
    public mutating func next(randomUnit: Double? = nil) -> TimeInterval {
        let value = delay(forAttempt: attempt, randomUnit: randomUnit)
        attempt += 1
        return value
    }

    /// Computes the next delay as a `Duration` and advances `attempt` by 1.
    public mutating func nextDuration(randomUnit: Double? = nil) -> Duration {
        .seconds(next(randomUnit: randomUnit))
    }

    /// Resets the attempt counter back to 0.
    public mutating func reset() {
        attempt = 0
    }
}
