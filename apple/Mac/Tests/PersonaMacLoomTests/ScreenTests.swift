import Foundation
import LoomCore
import LoomCompiler
import XCTest
import PersonaMacKit
@testable import PersonaMacLoom

/// Every screen compiles against the Persona profile, every string key it uses exists in all three languages,
/// and the JSON bridge round-trips hub payloads. The screens' behaviour tests (`*.test.loom`) run with
/// `loomc test --profile Sources/PersonaMacLoom/Profile` on macOS.
final class ScreenTests: XCTestCase {
    func testEveryScreenCompiles() throws {
        let profile = try PersonaProfile.bundled()
        XCTAssertGreaterThanOrEqual(profile.screens.count, 15)
        for screen in profile.screens {
            XCTAssertNoThrow(try profile.compile(screen), screen)
        }
    }

    func testStringTablesMatchAndCoverTheScreens() throws {
        let profile = try PersonaProfile.bundled()
        let english = Set((profile.strings["en"] ?? [:]).keys)
        for language in PersonaProfile.languages {
            XCTAssertEqual(Set((profile.strings[language] ?? [:]).keys), english, language)
        }
        let pattern = try NSRegularExpression(pattern: #"l10n\("([A-Za-z0-9_.]+)""#)
        for screen in profile.screens + ["../Profile/prelude"] {
            let url = profile.screensRoot.appendingPathComponent("\(screen).loom")
            let text = try String(contentsOf: url, encoding: .utf8)
            for match in pattern.matches(in: text, range: NSRange(text.startIndex..., in: text)) {
                guard let range = Range(match.range(at: 1), in: text) else { continue }
                let key = String(text[range])
                if key.hasSuffix(".") { continue }
                XCTAssertTrue(english.contains(key), "\(screen) uses missing key \(key)")
            }
        }
        for code in ["bad_path", "unreachable", "pin_mismatch", "unauthorized", "http", "bad_response"] {
            XCTAssertTrue(english.contains("Error.\(code)"), code)
        }
        for error in DictationError.allCases {
            XCTAssertTrue(english.contains("Dictation.Error.\(error.rawValue)"), error.rawValue)
        }
        for key in DictationKey.allCases {
            XCTAssertTrue(english.contains("Dictation.Key.\(key.rawValue)"), key.rawValue)
        }
        XCTAssertEqual(profile.errorCode("conflict"), "http")
        XCTAssertEqual(profile.errorCode("unreachable"), "unreachable")
    }

    func testLanguageFallback() throws {
        let profile = try PersonaProfile.bundled()
        XCTAssertEqual(profile.strings(for: ["zh-Hans-CN"])["Nav.Todos"], "待办")
        XCTAssertEqual(profile.strings(for: ["ja-JP"])["Nav.Settings"], "設定")
        XCTAssertEqual(profile.strings(for: ["fr"])["Nav.Settings"], "Settings")
    }

    func testJSONBridgeRoundTrips() throws {
        let json = #"{"a":1,"b":1.5,"c":true,"d":null,"e":["x",{"f":false}]}"#
        let value = try ValueJSON.value(data: Data(json.utf8))
        guard case let .record(r) = value else { return XCTFail("not a record") }
        XCTAssertEqual(r["a"], .int(1))
        XCTAssertEqual(r["b"], .double(1.5))
        XCTAssertEqual(r["c"], .bool(true))
        XCTAssertEqual(r["d"], .null)
        let back = try JSONSerialization.data(withJSONObject: ValueJSON.object(value), options: [.sortedKeys])
        XCTAssertEqual(try ValueJSON.value(data: back), value)
    }
}
