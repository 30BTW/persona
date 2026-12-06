import PersonaWire
import SwiftUI
import XCTest
@testable import Persona

/// Which card the pinned card draws, what its count row says, and where the open card stops (#23000).
@MainActor
final class PinnedCardTests: XCTestCase {
    private func card(_ id: String, _ at: String, pin: ExtensionAssistantViewPin? = nil) -> ExtensionAssistantView {
        ExtensionAssistantView(id: id, conversation: "main", version: 1,
            view: ExtensionView(title: "While you were away", fallback: "While you were away\nUpdated 18:38\n\nIn progress: 2"),
            createdAt: at, updatedAt: at, pin: pin)
    }

    func testTheNewestPinnedCardIsTheOneDrawn() {
        let views = ["a": card("a", "2026-12-04T10:00:00Z", pin: .top), "b": card("b", "2026-12-04T11:00:00Z", pin: .top),
                     "c": card("c", "2026-12-04T12:00:00Z"), "d": card("d", "2026-12-04T13:00:00Z", pin: .unknown("side"))]
        XCTAssertEqual(pinnedAssistantView(views)?.id, "b")
        XCTAssertNil(pinnedAssistantView(["c": views["c"]!, "d": views["d"]!]), "a pin this app does not know is no pin")
    }

    /// The status under the title is the leading `status` section's words, never a line of the fallback; the open card
    /// leaves that section out.
    func testTheStatusIsTheLeadingStatusSection() {
        let status = ExtensionSection(key: "status", items: [.text(ExtensionTextComponent(text: "Updated 18:38", style: "caption"))])
        let working = ExtensionSection(key: "working", title: "In progress", items: [])
        let view = ExtensionView(title: "While you were away", sections: [status, working], fallback: "While you were away\nsomething else")
        XCTAssertEqual(pinnedCardStatus(view), "Updated 18:38")
        XCTAssertEqual(withoutLeadingStatus(view).sections.map(\.key), ["working"])
        let later = ExtensionView(title: "While you were away", sections: [working, status], fallback: "While you were away\nUpdated 18:38")
        XCTAssertEqual(pinnedCardStatus(later), "", "only a leading status section is the count row's, and the fallback is never read")
        XCTAssertEqual(withoutLeadingStatus(later).sections.map(\.key), ["working", "status"])
    }

    /// The counts are the hub's, as they come, in order.
    func testTheCountsComeFromTheCard() throws {
        let raw = #"{"title":"While you were away","fallback":"x","sections":[],"counts":[{"label":"Your call","count":1,"color":"blue"},{"label":"To sort","count":2,"color":"purple"}]}"#
        let view = try JSONDecoder().decode(ExtensionView.self, from: Data(raw.utf8))
        XCTAssertEqual(view.counts?.map(\.label), ["Your call", "To sort"])
        XCTAssertEqual(view.counts?.map(\.count), [1, 2])
        XCTAssertEqual(view.counts?.map(\.color), ["blue", "purple"])
        XCTAssertEqual(pinnedInk("gray"), .secondary, "gray reads as the quiet ink")
        XCTAssertEqual(pinnedInk("blue"), Theme.Hue.blue)
    }

    /// Open, the card takes all of its body when that fits; else it stops below the lowest block that fits, with half
    /// the gap under it, so no row is cut in half; with no block that fits, the most it may take.
    func testTheOpenCardStopsBetweenRows() {
        XCTAssertEqual(pinnedCardBodyHeight(content: 300, breaks: [100, 200, 290], most: 400, gap: 12), 300)
        XCTAssertEqual(pinnedCardBodyHeight(content: 600, breaks: [100, 200, 290, 420, 590], most: 400, gap: 12), 296)
        XCTAssertEqual(pinnedCardBodyHeight(content: 600, breaks: [500], most: 400, gap: 12), 400)
        XCTAssertEqual(pinnedCardBodyHeight(content: 600, breaks: [395], most: 400, gap: 12), 400, "a break whose gap does not fit is no stop")
    }

    /// Its own scroll rests with its top at the start or at a block's end, so no line is cut in half under the count row;
    /// the last stop is the first block end from which the rest fits (blank room under the end), or the plain end when
    /// that would leave more than half of the open card blank. A card that fits does not scroll.
    func testTheOpenCardRestsBetweenBlocks() {
        XCTAssertEqual(pinnedCardScrollStops(content: 600, breaks: [100, 200, 290, 420, 590], visible: 296), [0, 100, 200, 290, 420])
        XCTAssertEqual(pinnedCardScrollStops(content: 600, breaks: [100, 200, 290, 590], visible: 296), [0, 100, 200, 290, 304],
                       "the first block end past the plain end (304) is 590, more than half the open card blank")
        XCTAssertEqual(pinnedCardScrollStops(content: 300, breaks: [100, 200, 290], visible: 300), [])
    }
}
