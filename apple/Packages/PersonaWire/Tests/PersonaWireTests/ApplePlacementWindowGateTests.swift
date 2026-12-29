import Testing
@testable import PersonaWire

struct ApplePlacementWindowGateTests {
    private let regularOnly: Set<String> = [
        "core/tasks.list-complete",
        "core/tasks.rename",
        "core/conversation.find",
        "core/conversation.context-details",
    ]

    @Test func regularOnlyRowsAreHiddenOnCompactWindow() {
        #expect(!ApplePlacementWindowGate.shows(
            id: "core/tasks.list-complete", regularOnlyIDs: regularOnly,
            localHorizontalSizeClassRegular: false, duoRegularWindow: false))
        #expect(!ApplePlacementWindowGate.shows(
            id: "core/tasks.rename", regularOnlyIDs: regularOnly,
            localHorizontalSizeClassRegular: false, duoRegularWindow: false))
    }

    @Test func regularOnlyRowsAreShownOnRegularWindow() {
        #expect(ApplePlacementWindowGate.shows(
            id: "core/tasks.list-complete", regularOnlyIDs: regularOnly,
            localHorizontalSizeClassRegular: true, duoRegularWindow: false))
    }

    @Test func unfoldedDuoRegularWindowShowsRowsEvenWhenLocalClassIsCompact() {
        #expect(ApplePlacementWindowGate.shows(
            id: "core/conversation.find", regularOnlyIDs: regularOnly,
            localHorizontalSizeClassRegular: false, duoRegularWindow: true))
        #expect(ApplePlacementWindowGate.shows(
            id: "core/conversation.context-details", regularOnlyIDs: regularOnly,
            localHorizontalSizeClassRegular: false, duoRegularWindow: true))
    }

    @Test func nonRegularOnlyRowsAreAlwaysListed() {
        #expect(ApplePlacementWindowGate.shows(
            id: "core/navigation.conversation-delete", regularOnlyIDs: regularOnly,
            localHorizontalSizeClassRegular: false, duoRegularWindow: false))
    }
}
