import Foundation
import Testing
@testable import Persona
import PersonaWire

/// A row's second line in words (#10465): every key of spec/fixtures/todo-view/README.md "Line keys" is said in en,
/// zh-Hans and ja, never as the raw key; times become words; a key this build does not know draws no line.
struct TodoLineTextTests {
    private static let readme = URL(fileURLWithPath: #filePath).deletingLastPathComponent().deletingLastPathComponent()
        .deletingLastPathComponent().appending(path: "spec/fixtures/todo-view/README.md")
    private static let todoViewFixture = URL(fileURLWithPath: #filePath).deletingLastPathComponent().deletingLastPathComponent()
        .deletingLastPathComponent().appending(path: "spec/fixtures/todo-view/todo_view.json")
    private let now = Date(timeIntervalSince1970: 1_800_000_000)
    private let calendar = Calendar(identifier: .gregorian)

    /// The keys of the README's "Line keys" table.
    private static func readmeKeys() throws -> Set<String> {
        let text = try String(contentsOf: readme, encoding: .utf8)
        let section = try #require(text.components(separatedBy: "### Line keys").dropFirst().first)
            .components(separatedBy: "\n## ").first ?? ""
        let row = try NSRegularExpression(pattern: #"^\| `([a-z_]+)` \|"#, options: .anchorsMatchLines)
        return Set(row.matches(in: section, range: NSRange(section.startIndex..., in: section)).map {
            String(section[Range($0.range(at: 1), in: section)!])
        })
    }

    /// Every argument a key may take, so each key's fullest sentence is said.
    private func args(_ key: String) -> [String: String] {
        let at = "2026-11-17T09:00:00Z"
        return ["error": "Desk Mac is offline", "run": "Widget", "text": "Which ryokan?", "recommend": "Ryokan Hanami",
                "default_at": at, "reason": "A reviewer to merge", "until": at, "resets_at": at, "on": "agent", "at": at,
                "by": "auto", "todo_id": "todo_replacement", "todo_title": "Ship release"]
    }

    @Test func unknownLineAndArgumentsSurviveAnOlderReader() throws {
        let bytes = Data(#"{"key":"future_line","args":{"future_time":"one day"}}"#.utf8)
        let line = try JSONDecoder().decode(TodoLine.self, from: bytes)
        #expect(line.args?["future_time"] == "one day")
        #expect(TodoLineText.said(line, now: now) == nil)
        #expect(try JSONDecoder().decode(TodoLine.self, from: JSONEncoder().encode(line)) == line)
    }

    @Test func everyReadmeKeyIsSaid() throws {
        let keys = try Self.readmeKeys()
        #expect(keys.count > 20, "read the README's table")
        #expect(keys == Set(TodoLineText.keys.map(\.rawValue)), "the README and the app say the same keys")
    }

    @Test(arguments: ["en", "zh-Hans", "ja"]) func inEveryLanguage(_ language: String) throws {
        let words = TodoWords(locale: Locale(identifier: language))
        for line in TodoLineText.keys.sorted(by: { $0.rawValue < $1.rawValue }) {
            let key = line.rawValue
            let said = try #require(TodoLineText.said(TodoLine(key: key, args: args(key)), since: now.addingTimeInterval(-86_400 * 2),
                                                      now: now, words: words, calendar: calendar), "\(key)")
            let text = said.spoken(separator: words.listSeparator)
            #expect(!text.isEmpty, "\(key)")
            #expect(text != key && (!text.contains(key) || !key.contains("_")), "\(key) said as its raw key: \(text)")
            #expect(!text.contains("["), "\(key) kept its catalog context: \(text)")
            #expect(!text.contains("2026-11-17"), "\(key) said a time as written: \(text)")
            // The hub's own words (its error, a reason) stay as sent; ours are in the language.
            let ours = [said.lead, said.rest].compactMap { $0 }.filter { !args(key).values.contains($0) && $0 != "Persona" && $0 != "Widget" }
            if language != "en", let first = ours.first {
                #expect(first.unicodeScalars.contains { $0.value >= 0x3040 }, "\(key) in \(language): \(first)")
            }
        }
    }

    @Test func linesHaveTheirTones() {
        let say = { (key: String, args: [String: String]) in
            TodoLineText.said(TodoLine(key: key, args: args), now: self.now, words: TodoWords(locale: Locale(identifier: "en")),
                              calendar: self.calendar)
        }
        let decision = say("decision", ["text": "Which ryokan?", "recommend": "Ryokan Hanami"])
        #expect(decision == TodoLineText.Said(lead: "Which ryokan?", rest: "Ryokan Hanami recommended", tone: .needs))
        #expect(say("failed_start", ["error": "Desk Mac is offline"])?.tone == .danger)
        #expect(say("finished", [:])?.tone == .ready)
        #expect(say("stopped_unfinished", ["run": "Widget", "text": "the migration test"])
                    == TodoLineText.Said(lead: "Widget stopped before it finished", rest: "the migration test", tone: .needs),
                "said as an interrupted run, then what its closeout says")
        #expect(say("stopped_unfinished", ["run": "Widget"]) == say("interrupted", ["run": "Widget"]))
        #expect(say("persona_working", ["text": "writing part 2 of 3"]) == TodoLineText.Said(lead: "Persona", rest: "writing part 2 of 3"))
        #expect(say("decision", ["text": "Which of 3?", "step": "Ryokan"])?.lead == "Ryokan" + TodoTimeWords.separator + "Which of 3?",
                "a step's line names it")
        #expect(TodoTimeWords.separator == "\u{00A0}· ", "the dot stays with the word before it when a line wraps")
        #expect(say("no_such_key", [:]) == nil, "a key this build does not know is not said")
        #expect(TodoLineText.said(nil, now: now) == nil)
    }

    /// `superseded` consumes `args["todo_title"]`, falls back to `titleOf(todo_id)` when only `todo_id` is sent, and
    /// degrades smoothly to parameterless everyday copy on older hubs without leaking raw IDs (#21809).
    @Test func supersededLineConsumesTodoTitleLookupAndDegradesCleanly() throws {
        let en = TodoWords(locale: Locale(identifier: "en"))
        let zh = TodoWords(locale: Locale(identifier: "zh-Hans"))
        let ja = TodoWords(locale: Locale(identifier: "ja"))

        let withTitle = TodoLine(key: "superseded", args: ["todo_id": "todo_cover", "todo_title": "Ship release"])
        #expect(TodoLineText.said(withTitle, now: now, words: en, calendar: calendar)
                == TodoLineText.Said(lead: "Covered by “Ship release”", tone: .plain))
        #expect(TodoLineText.said(withTitle, now: now, words: zh, calendar: calendar)
                == TodoLineText.Said(lead: "已由「Ship release」覆盖", tone: .plain)) // i18n-ignore: locale assertion
        #expect(TodoLineText.said(withTitle, now: now, words: ja, calendar: calendar)
                == TodoLineText.Said(lead: "「Ship release」で対応済み", tone: .plain)) // i18n-ignore: locale assertion

        let idOnly = TodoLine(key: "superseded", args: ["todo_id": "todo_cover"])
        let lookedUp = TodoLineText.said(idOnly, now: now, words: en, calendar: calendar) {
            $0 == "todo_cover" ? "Fix login timeout" : nil
        }
        #expect(lookedUp == TodoLineText.Said(lead: "Covered by “Fix login timeout”", tone: .plain))

        let missingTitle = TodoLineText.said(idOnly, now: now, words: en, calendar: calendar) { _ in nil }
        #expect(missingTitle == TodoLineText.Said(lead: "Covered by another task", tone: .plain))
        #expect(missingTitle?.lead?.contains("todo_cover") == false)

        let legacy = TodoLine(key: "superseded")
        #expect(TodoLineText.said(legacy, now: now, words: en, calendar: calendar)
                == TodoLineText.Said(lead: "Covered by another task", tone: .plain))
        #expect(TodoLineText.said(legacy, now: now, words: zh, calendar: calendar)
                == TodoLineText.Said(lead: "已由其他任务覆盖", tone: .plain)) // i18n-ignore: locale assertion
        #expect(TodoLineText.said(legacy, now: now, words: ja, calendar: calendar)
                == TodoLineText.Said(lead: "別のタスクで対応済み", tone: .plain)) // i18n-ignore: locale assertion
    }

    /// Contract test against `spec/fixtures/todo-view/todo_view.json` `superseded_failed_start` (parameterless form)
    /// plus parameterized `todo_id` / `todo_title` wire payload across en/zh-Hans/ja (#21809).
    @Test func supersededFixtureContractMatchesEveryLanguage() throws {
        let data = try Data(contentsOf: Self.todoViewFixture)
        let root = try #require(try JSONSerialization.jsonObject(with: data) as? [String: Any])
        let cases = try #require(root["cases"] as? [[String: Any]])
        let fixtureCase = try #require(cases.first { ($0["name"] as? String) == "superseded_failed_start" })
        let expected = try #require(fixtureCase["expected"] as? [String: Any])
        let viewObj = try #require(expected["view"] as? [String: Any])
        let viewData = try JSONSerialization.data(withJSONObject: viewObj)
        let summary = try JSONDecoder().decode(TodoSummary.self, from: viewData)

        #expect(summary.isSuperseded)
        #expect(summary.reason == .superseded)
        #expect(summary.phase == .done)
        #expect(summary.line?.key == TodoLineKey.superseded.rawValue)

        let expectedFallback: [String: String] = [
            "en": "Covered by another task",
            "zh-Hans": "已由其他任务覆盖", // i18n-ignore: locale assertion
            "ja": "別のタスクで対応済み", // i18n-ignore: locale assertion
        ]
        for language in ["en", "zh-Hans", "ja"] {
            let words = TodoWords(locale: Locale(identifier: language))
            let said = try #require(TodoLineText.said(summary.line, now: now, words: words, calendar: calendar))
            #expect(said.tone == .plain)
            #expect(said.lead == expectedFallback[language], "\(language): \(String(describing: said.lead))")
        }

        // Parameterized wire view carrying `todo_id` and `todo_title` (#23051).
        let withArgsJSON = """
        {"phase":"done","section":"done","reason":"superseded","rank":0,
         "line":{"key":"superseded","args":{"todo_id":"todo_cover","todo_title":"Fix release pipeline"}}}
        """
        let withArgs = try JSONDecoder().decode(TodoSummary.self, from: Data(withArgsJSON.utf8))
        #expect(withArgs.isSuperseded)
        for language in ["en", "zh-Hans", "ja"] {
            let words = TodoWords(locale: Locale(identifier: language))
            let said = try #require(TodoLineText.said(withArgs.line, now: now, words: words, calendar: calendar))
            #expect(said.tone == .plain)
            let lead = try #require(said.lead)
            #expect(lead.contains("Fix release pipeline"), "\(language): \(lead)")
            #expect(!lead.contains("todo_cover"), "\(language) must not leak raw todo_id: \(lead)")
            #expect(!lead.contains("["), "\(language) kept catalog context: \(lead)")
            if language != "en" {
                #expect(lead.unicodeScalars.contains { $0.value >= 0x3040 }, "\(language): \(lead)")
            }
        }
    }

    /// Persona's own pick says when: "on" a day, "at" a time today (proposal 3.4: "… Hanami on Fri unless you answer").
    @Test func aDefaultSaysOnADayAndAtATime() {
        var utc = Calendar(identifier: .gregorian)
        utc.timeZone = TimeZone(identifier: "UTC")!
        let say = { (at: Date) in
            TodoLineText.said(TodoLine(key: "decision_default", args: ["recommend": "Ryokan Hanami", "default_at": at.formatted(.iso8601)]),
                              now: self.now, words: TodoWords(locale: Locale(identifier: "en_US")), calendar: utc)?.rest ?? ""
        }
        let later = say(now.addingTimeInterval(86_400 * 2))
        #expect(later.hasPrefix("Persona picks Ryokan Hanami on ") && later.hasSuffix(" unless you answer"), "\(later)")
        let today = say(now.addingTimeInterval(3600))
        #expect(today.hasPrefix("Persona picks Ryokan Hanami at ") && today.contains(":"), "\(today)")
    }

    /// Absolute times become words relative to now, in the model, never in a body: a line's today by the clock, the week
    /// by its day, further by its date; the row's end says what its time is ("Due Fri", "16m ago"), an age never a day.
    @Test func timesAreWords() {
        let words = TodoWords(locale: Locale(identifier: "en_US"))
        var utc = Calendar(identifier: .gregorian)
        utc.timeZone = TimeZone(identifier: "UTC")!
        let hour = TodoTimeWords.day(now.addingTimeInterval(-60), now: now, words: words, calendar: utc)
        #expect(hour.contains(":"))
        let weekday = TodoTimeWords.day(now.addingTimeInterval(-86_400 * 2), now: now, words: words, calendar: utc)
        #expect(weekday.count <= 4 && !weekday.contains(":"))
        #expect(TodoTimeWords.age(now.addingTimeInterval(-16 * 60), now: now, words: words, calendar: utc) == "16m ago")
        #expect(TodoTimeWords.age(now.addingTimeInterval(-3 * 3600), now: now, words: words, calendar: utc) == "3h ago")
        #expect(TodoTimeWords.age(now.addingTimeInterval(-86_400 * 2), now: now, words: words, calendar: utc) == "2d ago")
        #expect(TodoTimeWords.age(now.addingTimeInterval(-86_400 * 40), now: now, words: words, calendar: utc) == "40d ago")
        #expect(TodoTimeWords.due(now, now: now, words: words, calendar: utc) == "Due today")
        let friday = TodoTimeWords.due(now.addingTimeInterval(86_400 * 3), now: now, words: words, calendar: utc)
        #expect(friday.hasPrefix("Due ") && friday.count <= 7, "\(friday)")
        #expect(TodoTimeWords.due(now.addingTimeInterval(86_400 * 30), now: now, words: words, calendar: utc).hasPrefix("Due "))
        #expect(TodoTimeWords.spokenAge(now.addingTimeInterval(-86_400 * 2), now: now, words: words, calendar: utc) == "2 days ago")
    }

    /// The row's time words in every language: none keeps its catalog context, Chinese and Japanese say them in their
    /// own script.
    @Test(arguments: ["en", "zh-Hans", "ja"]) func theRowsTimesInEveryLanguage(_ language: String) {
        let words = TodoWords(locale: Locale(identifier: language))
        var utc = Calendar(identifier: .gregorian)
        utc.timeZone = TimeZone(identifier: "UTC")!
        let said = [TodoTimeWords.due(now, now: now, words: words, calendar: utc),
                    TodoTimeWords.due(now.addingTimeInterval(86_400 * 3), now: now, words: words, calendar: utc),
                    TodoTimeWords.age(now.addingTimeInterval(-16 * 60), now: now, words: words, calendar: utc),
                    TodoTimeWords.age(now.addingTimeInterval(-3 * 3600), now: now, words: words, calendar: utc),
                    TodoTimeWords.age(now.addingTimeInterval(-86_400 * 2), now: now, words: words, calendar: utc),
                    TodoTimeWords.spokenAge(now.addingTimeInterval(-86_400 * 2), now: now, words: words, calendar: utc)]
        for text in said {
            #expect(!text.contains("["), "\(language): \(text)")
            if language != "en" { #expect(text.unicodeScalars.contains { $0.value >= 0x3040 }, "\(language): \(text)") }
        }
        // A due day at a row's end never reads as a parked row's "until …" on line 2, a day's name or a date.
        for day in [now.addingTimeInterval(86_400 * 3), now.addingTimeInterval(86_400 * 30)] {
            let until = words("until \(TodoTimeWords.day(day, now: now, words: words, calendar: utc)) [To-dos Line]")
            #expect(TodoTimeWords.due(day, now: now, words: words, calendar: utc) != until, "\(language): \(until)")
        }
    }
}
