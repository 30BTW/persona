import Foundation

public nonisolated enum HubPath {
    private static let unreserved = CharacterSet(charactersIn: "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-._~")

    /// Encodes one URL path segment using RFC 3986 unreserved characters (`A-Za-z0-9-._~`),
    /// escaping literal dot segments (`.` -> `%2E`, `..` -> `%2E%2E`) so Go's mux does not clean them.
    public static func segment(_ id: String) -> String {
        // Go's mux cleans literal dot segments before matching the route.
        if id == "." { return "%2E" }
        if id == ".." { return "%2E%2E" }
        return id.addingPercentEncoding(withAllowedCharacters: unreserved)!
    }

    /// Strict path-segment encoding that rejects empty strings and literal dot segments (`.` / `..`).
    public static func validatedSegment(_ id: String) -> String? {
        guard !id.isEmpty, id != ".", id != ".." else { return nil }
        return segment(id)
    }
}
