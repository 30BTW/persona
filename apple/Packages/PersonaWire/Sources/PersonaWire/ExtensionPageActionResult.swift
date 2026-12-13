import Foundation

/// The HTTP page boundary. Generated DTOs deliberately tolerate missing or malformed
/// fields for older views. Check the intent before that projection can lose a key,
/// a null, or a competing navigation instruction (including `pop: false`).
public nonisolated struct ExtensionPageActionResult: Decodable, Sendable {
    public let result: ExtensionActionResult

    public init(from decoder: Decoder) throws {
        let keys = try decoder.container(keyedBy: ExtensionActionResult.CodingKeys.self)
        if keys.contains(.conversation) {
            guard !keys.contains(.openUrl), !keys.contains(.push), !keys.contains(.pop) else {
                throw ExtensionStreamJSON.Failure.schema
            }
            let fields = try keys.decode([String: String].self, forKey: .conversation)
            try ExtensionStreamSchema.check(.object(fields.mapValues(ExtensionStreamJSON.string)),
                                            definition: "ConversationIntent", file: "workspace.schema.json")
        }
        result = try ExtensionActionResult(from: decoder)
    }
}
