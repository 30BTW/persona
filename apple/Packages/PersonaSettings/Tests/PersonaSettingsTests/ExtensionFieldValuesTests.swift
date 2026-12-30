import Foundation
import PersonaSettings
import Testing

/// Field values are strings in the page's time zone, independent of the test machine's clock.
struct ExtensionFieldValuesTests {
    private let zone = TimeZone(identifier: "Asia/Shanghai")!
    private let day = Date(timeIntervalSince1970: 1_794_333_600) // 2026-11-10 18:00 UTC, Nov 11 in Shanghai

    @Test func datesAndTimesRoundTrip() throws {
        for (kind, s) in [("date", "2026-11-11"), ("time", "07:30"), ("datetime", "2026-11-11T07:30")] {
            let d = try #require(ExtensionFieldValues.date(s, kind: kind, zone: zone, day: day), "\(kind) \(s)")
            #expect(ExtensionFieldValues.text(d, kind: kind, zone: zone) == s)
        }
        #expect(ExtensionFieldValues.date("2026-13-40", kind: "date", zone: zone, day: day) == nil, "not a date")
        #expect(ExtensionFieldValues.date("7:30pm", kind: "time", zone: zone, day: day) == nil, "24 hours, as the wire writes it")
        #expect(ExtensionFieldValues.date("", kind: "date", zone: zone, day: day) == nil)
        #expect(ExtensionFieldValues.date("x", kind: "text", zone: zone, day: day) == nil)
        #expect(ExtensionFieldValues.text(day, kind: "text", zone: zone).isEmpty)
    }

    @Test func aTimeIsOnTheGivenDay() throws {
        let t = try #require(ExtensionFieldValues.date("23:15", kind: "time", zone: zone, day: day))
        #expect(ExtensionFieldValues.text(t, kind: "datetime", zone: zone) == "2026-11-11T23:15")
        let utc = try #require(ExtensionFieldValues.date("23:15", kind: "time", zone: .gmt, day: day))
        #expect(ExtensionFieldValues.text(utc, kind: "datetime", zone: .gmt) == "2026-11-10T23:15")
        #expect(ExtensionFieldValues.text(utc, kind: "datetime", zone: zone) == "2026-11-11T07:15")
    }

    @Test func theRangeHoldsADate() throws {
        let r = ExtensionFieldValues.range(earliest: "2026-11-01", latest: "2026-11-30", kind: "date", zone: zone, day: day)
        let early = try #require(ExtensionFieldValues.date("2026-10-01", kind: "date", zone: zone, day: day))
        let late = try #require(ExtensionFieldValues.date("2026-12-01", kind: "date", zone: zone, day: day))
        #expect(ExtensionFieldValues.text(ExtensionFieldValues.clamp(early, r), kind: "date", zone: zone) == "2026-11-01")
        #expect(ExtensionFieldValues.text(ExtensionFieldValues.clamp(late, r), kind: "date", zone: zone) == "2026-11-30")
        #expect(ExtensionFieldValues.clamp(day, r) == day)
        let backwards = ExtensionFieldValues.range(earliest: "2026-11-30", latest: "2026-11-01", kind: "date", zone: zone, day: day)
        #expect(backwards.from == nil && backwards.to == nil, "the wrong way round allows any")
    }

    @Test func timeBoundsUseTheSameLocalDayAsTheValue() {
        let r = ExtensionFieldValues.range(earliest: "07:30", latest: nil, kind: "time", zone: zone, day: day)
        #expect(r.to == nil)
        #expect(ExtensionFieldValues.text(ExtensionFieldValues.clamp(day, r), kind: "datetime", zone: zone) == "2026-11-11T07:30")
    }

    @Test func severalChoices() {
        #expect(ExtensionFieldValues.chosen(#"["b","a"]"#) == ["b", "a"])
        #expect(ExtensionFieldValues.chosen("b,a").isEmpty && ExtensionFieldValues.chosen(nil).isEmpty, "only a JSON array")
        #expect(ExtensionFieldValues.multichoice(["c", "a"], order: ["a", "b", "c"]) == #"["a","c"]"#, "in the choices' order")
        #expect(ExtensionFieldValues.multichoice([], order: ["a"]) == "[]")
        #expect(ExtensionFieldValues.multichoice(["a/b"], order: ["a/b"]) == #"["a/b"]"#)
    }
}
