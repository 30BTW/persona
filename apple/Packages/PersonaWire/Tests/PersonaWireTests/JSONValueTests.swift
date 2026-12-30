import Foundation
import Testing

@testable import PersonaWire

@Suite struct JSONValueTests {
    @Test func roundTripsKeepingKeys() throws {
        let raw = #"{"a_b":[1,"x",null,true],"c":{"d":2.5}}"#
        let value = try JSONDecoder().decode(JSONValue.self, from: Data(raw.utf8))
        #expect(value["a_b"]?.array?.count == 4)
        #expect(value["c"]?["d"]?.double == 2.5)
        let again = try JSONDecoder().decode(JSONValue.self, from: JSONEncoder().encode(value))
        #expect(again == value)
    }

    @Test func comparesOccurrenceTimesWithoutTruncatingNanoseconds() {
        #expect(JSON.compareOccurrenceTimes("2026-11-15T10:20:30.000000001Z", "2026-11-15T10:20:30.000000002Z") == .orderedAscending)
        #expect(JSON.compareOccurrenceTimes("2026-11-15T18:20:30.000000002+08:00", "2026-11-15T10:20:30.000000001Z") == .orderedDescending)
        #expect(JSON.compareOccurrenceTimes("2026-11-15T18:20:30.000000001+08:00", "2026-11-15T10:20:30.000000001Z") == .orderedSame)
        #expect(JSON.compareOccurrenceTimes("not a time", "2026-11-15T10:20:30Z") == nil)
    }

    @Test func decodesDatesBeyond32BitEpochRanges() throws {
        for (text, expected) in [
            ("1900-01-01T00:00:00Z", -2_208_988_800.0),
            ("2026-12-23T15:00:00.125+08:00", 1_798_009_200.125),
            ("2038-01-19T03:14:08Z", 2_147_483_648.0),
            ("9999-12-31T23:59:59Z", 253_402_300_799.0),
        ] {
            let date = Date(timeIntervalSince1970: expected)
            let data = try JSONEncoder().encode(text)
            #expect(try JSON.decoder.decode(Date.self, from: data) == date)
            #expect(JSON.internetDate(text) == date)
            #expect(JSON.parseStrictRFC3339Nano(text) == date)
        }
        #expect(JSON.parseStrictRFC3339Nano("2026-12-23T07:00:00.9999999999Z") == nil)
    }

    @Test func parsesStrictRFC3339NanoWithoutLosingPrecision() throws {
        let micro = try #require(JSON.parseStrictRFC3339Nano("2026-12-23T07:00:00.123456Z"))
        #expect(abs(micro.timeIntervalSince1970 - (1_798_009_200 + 0.123456)) < 0.000_001)
        let nano = try #require(JSON.parseStrictRFC3339Nano("2026-12-23T07:00:00.123456789Z"))
        #expect(abs(nano.timeIntervalSince1970 - (1_798_009_200 + 0.123456789)) < 0.000_001)
        let offset = try #require(JSON.parseStrictRFC3339Nano("2026-12-23T15:00:00.5+08:00"))
        #expect(abs(offset.timeIntervalSince1970 - 1_798_009_200.5) < 0.000_001)

        for invalid in [
            "2026-12-23T07:00:00",
            "2026-12-23T07:00:00.123456",
            "2026-13-23T07:00:00Z",
            "2026-12-23T07:00:00.1234567890Z",
            "2026-12-23T07:00:00+0000",
            "2026-12-23T07:00:00.Z",
            "",
            "not-a-date",
        ] {
            #expect(JSON.parseStrictRFC3339Nano(invalid) == nil, "\(invalid)")
        }
    }

    @Test func formatsISO8601MatchingFoundationAcrossTimeZonesAndBoundaries() {
        let plainRef = ISO8601DateFormatter()
        plainRef.formatOptions = [.withInternetDateTime]
        let fracRef = ISO8601DateFormatter()
        fracRef.formatOptions = [.withInternetDateTime, .withFractionalSeconds]

        let timestamps: [Double] = [
            -2_208_988_800, // 1900-01-01T00:00:00Z
            -86_400.25, -1.0, -0.5, -0.001,
            0.0, 0.499, 0.5, 0.9994, 0.9996,
            1_798_009_200.0, 1_798_009_200.123, 1_798_009_200.9999,
            1_709_251_199.999, // 2024-02-29T23:59:59.999Z
        ]
        for t in timestamps {
            let date = Date(timeIntervalSince1970: t)
            #expect(JSON.formatISO8601(date) == plainRef.string(from: date), "plain \(t)")
            #expect(JSON.formatISO8601(date, fractional: true) == fracRef.string(from: date), "frac \(t)")
        }

        let sample = Date(timeIntervalSince1970: 1_798_009_200.0)
        for seconds in [0, 8 * 3600, -5 * 3600 - 1800, 14 * 3600] {
            let tz = TimeZone(secondsFromGMT: seconds)!
            let ref = ISO8601DateFormatter()
            ref.formatOptions = [.withInternetDateTime]
            ref.timeZone = tz
            #expect(JSON.formatISO8601(sample, timeZone: tz) == ref.string(from: sample), "tz \(seconds)")
        }
    }

    @Test func strictDecoderRejectsBadDatesWhileAcceptingRFC3339Nano() throws {
        struct Envelope: Decodable { let at: Date }
        let ok = try JSON.strictDecoder.decode(Envelope.self, from: Data(#"{"at":"2026-12-23T07:00:00.123456789Z"}"#.utf8))
        #expect(ok.at == JSON.parseDate("2026-12-23T07:00:00.123456789Z"))

        #expect(throws: DecodingError.self) {
            _ = try JSON.strictDecoder.decode(Envelope.self, from: Data(#"{"at":"not-a-timestamp"}"#.utf8))
        }
    }
}
