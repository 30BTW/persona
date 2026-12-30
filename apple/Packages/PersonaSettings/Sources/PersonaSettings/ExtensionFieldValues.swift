import Foundation

/// Extension field values stay strings on the wire. Dates and times use the page's time zone;
/// multichoice values are JSON arrays in the order of the choices.
public nonisolated enum ExtensionFieldValues {
    private static let patterns = ["date": "yyyy-MM-dd", "time": "HH:mm", "datetime": "yyyy-MM-dd'T'HH:mm"]
    private static let formatters = patterns.mapValues { pattern in
        let f = DateFormatter()
        f.locale = Locale(identifier: "en_US_POSIX")
        f.calendar = Calendar(identifier: .gregorian)
        f.timeZone = .gmt
        f.dateFormat = pattern
        f.isLenient = false
        return f
    }

    // Reuse one formatter per kind. Setting its zone and converting must be a single operation.
    private static let formatterLock = NSLock()

    private static func withFormatter<T>(_ kind: String, zone: TimeZone, _ convert: (DateFormatter) -> T?) -> T? {
        guard let formatter = formatters[kind] else { return nil }
        return formatterLock.withLock {
            if formatter.timeZone != zone { formatter.timeZone = zone }
            return convert(formatter)
        }
    }

    /// Interpret a time on the given local day. Empty or invalid values have no date.
    public static func date(_ s: String?, kind: String, zone: TimeZone, day: Date) -> Date? {
        guard let s, !s.isEmpty, let d = withFormatter(kind, zone: zone, { $0.date(from: s) }) else { return nil }
        guard kind == "time" else { return d }
        var cal = Calendar(identifier: .gregorian)
        cal.timeZone = zone
        let hm = cal.dateComponents([.hour, .minute], from: d)
        return cal.date(bySettingHour: hm.hour ?? 0, minute: hm.minute ?? 0, second: 0, of: day)
    }

    /// A date as its kind's value.
    public static func text(_ d: Date, kind: String, zone: TimeZone) -> String {
        withFormatter(kind, zone: zone) { $0.string(from: d) } ?? ""
    }

    /// Either bound may be missing. A reversed pair leaves the value unrestricted.
    public static func range(earliest: String?, latest: String?, kind: String, zone: TimeZone, day: Date) -> (from: Date?, to: Date?) {
        let from = date(earliest, kind: kind, zone: zone, day: day)
        let to = date(latest, kind: kind, zone: zone, day: day)
        if let from, let to, from > to { return (nil, nil) }
        return (from, to)
    }

    /// Keep the date within the supplied bounds.
    public static func clamp(_ d: Date, _ r: (from: Date?, to: Date?)) -> Date {
        var out = d
        if let f = r.from, out < f { out = f }
        if let t = r.to, out > t { out = t }
        return out
    }

    /// Read the string entries of a multichoice array, or no choices for a missing or invalid array.
    public static func chosen(_ value: String?) -> [String] {
        guard let data = value?.data(using: .utf8), let a = try? JSONSerialization.jsonObject(with: data) as? [Any] else { return [] }
        return a.compactMap { $0 as? String }
    }

    /// The value a multichoice field sends: the chosen ones in the choices' order, as JSON.
    public static func multichoice(_ chosen: Set<String>, order: [String]) -> String {
        let picked = order.filter(chosen.contains)
        guard let data = try? JSONSerialization.data(withJSONObject: picked, options: .withoutEscapingSlashes), let s = String(data: data, encoding: .utf8) else { return "[]" }
        return s
    }
}
