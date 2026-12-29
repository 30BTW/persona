import Foundation
import Testing
@testable import Persona
import PersonaWire

/// Pure To-dos search matching (`TodoSearch`): matches titles and notes across open and closed items off the main actor.
struct TodoSearchTests {
    private let now = Date(timeIntervalSince1970: 1_800_000_000)

    /// The title first, so a row found by its name keeps its own line 2; else the sentence of the notes that holds the
    /// words, on one line, every match in it marked (UTF-16, as the chat search's hits); case, accents and width aside.
    @Test func aTitleThenTheSentenceOfTheNotes() throws {
        #expect(TodoSearch.hit(TodoItem(id: "a", title: "Plan the Kyoto trip", notes: "Kyoto in April"), words: "kyoto")
                == TodoSearchHit(), "found by its name")
        let item = TodoItem(id: "b", title: "Book a room", notes: "Two of us.\nRyokan near Gion, under ¥60k a night. Call first.")
        let found = try #require(TodoSearch.hit(item, words: "gion")?.found)
        #expect(found.text == "Ryokan near Gion, under ¥60k a night.")
        #expect(found.marks == [[12, 16]])
        #expect(TodoSearch.hit(item, words: "passport") == nil)
        // Accents and case aside; every match in the sentence, and only that sentence.
        let accents = try #require(TodoSearch.sentence(in: "Kyōto first, then kyoto again. Not here.", matching: "KYOTO"))
        #expect(accents.text == "Kyōto first, then kyoto again.")
        #expect(accents.marks == [[0, 5], [18, 23]])
        // Offsets in UTF-16, past a character outside the basic plane.
        let emoji = try #require(TodoSearch.sentence(in: "🎉 Party near Gion.", matching: "gion"))
        #expect(emoji.marks == [[14, 18]] && (emoji.text as NSString).substring(with: NSRange(location: 14, length: 4)) == "Gion")
        // Words that run over a sentence's end keep both sentences.
        let across = try #require(TodoSearch.sentence(in: "One. Two three. Four.", matching: "Two three. Four"))
        #expect(across.text == "Two three. Four.")
        #expect(TodoSearch.hits(["a": item, "b": TodoItem(id: "b", title: "Taxes")], words: "gion").keys.sorted() == ["a"])
        #expect(TodoSearch.hits(["a": item], words: "").isEmpty)
    }

    /// 2,000 to-dos with notes searched off the main actor: timed and bounded well above slow debug runs.
    @Test func twoThousandToDosWithNotes() async {
        let topics = ["ryokan", "passport", "dentist", "newsletter", "garden gate", "insurance", "photos", "widget"]
        var items: [String: TodoItem] = [:]
        for n in 0..<2_000 {
            let id = "t\(n)", topic = topics[n % topics.count]
            let notes = "Notes for \(topic) number \(n). Call them before Friday and keep the receipt. "
                + "Ask about the price, the dates and what is included; write it down here."
            items[id] = TodoItem(id: id, title: "To-do \(n) about \(topic)", notes: notes,
                                 doneAt: n % 5 == 0 ? now.addingTimeInterval(Double(-n * 600)) : nil)
        }
        let clock = ContinuousClock()
        var found: [String: TodoSearchHit] = [:]
        var times: [Duration] = []
        for query in ["receipt", "ryokan", "nothing like it"] {
            times.append(clock.measure { found = TodoSearch.hits(items, words: query) })
        }
        let start = clock.now
        let off = await TodoSearch.find(items, words: "receipt")
        let offMain = clock.now - start
        #expect(off.count == 2_000)
        #expect(found.isEmpty)
        let hits = TodoSearch.hits(items, words: "receipt")
        #expect(hits.count == 2_000 && hits.values.allSatisfy { $0.found?.text.contains("receipt") == true })
        #expect(times.allSatisfy { $0 < .seconds(5) } && offMain < .seconds(5))
    }
}
