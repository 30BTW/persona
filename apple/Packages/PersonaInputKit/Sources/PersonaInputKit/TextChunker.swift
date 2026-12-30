import Foundation

/// Splits text into UTF-16 code-unit chunks that never split a surrogate pair.
/// The helper types text through `CGEvent.keyboardSetUnicodeString`, which has a
/// practical per-call buffer limit; long fill secrets must not be truncated.
public enum TextChunker {
    public static let defaultMaxUnits = 20

    public static func chunkUTF16(_ text: String, maxUnits: Int = defaultMaxUnits) -> [String] {
        let units = Array(text.utf16)
        guard !units.isEmpty else { return [] }
        let size = max(2, maxUnits)
        var chunks: [String] = []
        var start = 0
        while start < units.count {
            var end = min(start + size, units.count)
            // If the boundary lands right after a high surrogate, keep it with its low surrogate
            // in the next chunk instead of emitting an orphaned high surrogate.
            if end < units.count, isHighSurrogate(units[end - 1]) {
                end -= 1
            }
            if end <= start { end = min(start + 2, units.count) }
            let slice = Array(units[start..<end])
            let chunk = String(utf16CodeUnits: slice, count: slice.count)
            chunks.append(chunk)
            start = end
        }
        return chunks
    }

    static func isHighSurrogate(_ unit: UInt16) -> Bool {
        (0xD800...0xDBFF).contains(unit)
    }
}
