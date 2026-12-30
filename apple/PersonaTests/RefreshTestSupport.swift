import Testing

/// A bounded scheduler drain, not a wall-clock delay or an unbounded polling loop.
@MainActor
func waitForRefreshTest(_ condition: @MainActor () -> Bool) async throws {
    for _ in 0..<10_000 {
        if condition() { return }
        await Task.yield()
    }
    try #require(condition(), "The refresh did not reach its expected checkpoint")
}
