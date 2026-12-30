import XCTest
@testable import PersonaInputKit

final class TextChunkerTests: XCTestCase {
    func testShortTextOneChunk() {
        XCTAssertEqual(TextChunker.chunkUTF16("abc", maxUnits: 20), ["abc"])
        XCTAssertEqual(TextChunker.chunkUTF16("", maxUnits: 20), [])
    }

    func testExactBoundaryAndOverflow() {
        let twenty = String(repeating: "a", count: 20)
        XCTAssertEqual(TextChunker.chunkUTF16(twenty), [twenty])
        let twentyOne = String(repeating: "a", count: 21)
        let chunks = TextChunker.chunkUTF16(twentyOne)
        XCTAssertEqual(chunks.map(\.count), [20, 1])
        XCTAssertEqual(chunks.joined(), twentyOne)
        let forty = String(repeating: "b", count: 40)
        XCTAssertEqual(TextChunker.chunkUTF16(forty).map(\.count), [20, 20])
    }

    func testDoesNotSplitSurrogatePairAtBoundary() {
        // 19 ASCII units then an emoji (a high + low surrogate): the pair starts at index 19.
        let text = String(repeating: "a", count: 19) + "\u{1F600}"
        let chunks = TextChunker.chunkUTF16(text)
        XCTAssertEqual(chunks.count, 2)
        XCTAssertEqual(chunks[0].count, 19)
        XCTAssertEqual(chunks[1], "\u{1F600}")
        XCTAssertEqual(chunks.joined(), text)
        for chunk in chunks {
            XCTAssertFalse(chunk.contains("\u{FFFD}"), "surrogate pair was split")
        }
    }

    func testEmojiOnlyAndMixedLongText() {
        let text = String(repeating: "\u{1F600}", count: 15) // 30 UTF-16 units
        let chunks = TextChunker.chunkUTF16(text)
        XCTAssertEqual(chunks.joined(), text)
        XCTAssertTrue(chunks.allSatisfy { $0.contains("\u{1F600}") || $0.isEmpty })
        let mixed = "Hello \u{1F600} world " + String(repeating: "x", count: 30) + " \u{1F389} end"
        let roundTrip = TextChunker.chunkUTF16(mixed).joined()
        XCTAssertEqual(roundTrip, mixed)
    }
}
