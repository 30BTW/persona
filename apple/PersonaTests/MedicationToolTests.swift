import Foundation
import HealthKit
import Testing
@testable import Persona
import PersonaWire

/// `phone_medications` over a fake store: nothing here reads HealthKit (the objects it returns cannot be created by an app).
@MainActor
struct MedicationToolTests {
    private let now = Date(timeIntervalSince1970: 1_793_700_000)
    private let calendar = Calendar.current

    nonisolated final class FakeStore: MedicationStore, @unchecked Sendable {
        var medications: [MedicationRecord]
        var doses: [DoseRecord]
        var failure: (any Error)?
        var dosesFailure: (any Error)?
        private(set) var asked: (start: Date, end: Date)?
        private(set) var medicationsAsked = 0

        init(medications: [MedicationRecord] = [], doses: [DoseRecord] = []) {
            self.medications = medications
            self.doses = doses
        }

        func sharedMedications() async throws -> [MedicationRecord] {
            medicationsAsked += 1
            if let failure { throw failure }
            return medications
        }

        func doses(from start: Date, to end: Date) async throws -> [DoseRecord] {
            asked = (start, end)
            if let dosesFailure { throw dosesFailure }
            return doses
        }
    }

    private let a = MedicationRecord(id: "aaaa", name: "Medication A", form: "tablet", hasSchedule: true, archived: false)
    private let b = MedicationRecord(id: "bbbb", name: "Medication B", form: "injection", hasSchedule: false, archived: false)

    private func dose(_ medication: String, hoursAgo: Double, status: DoseStatus = .taken, kind: DoseKind = .scheduled, quantity: Double? = 1) -> DoseRecord {
        let time = now.addingTimeInterval(-hoursAgo * 3600)
        return DoseRecord(
            medicationID: medication,
            time: time,
            status: status,
            kind: kind,
            scheduledTime: kind == .scheduled ? time.addingTimeInterval(-300) : nil,
            dose: quantity,
            scheduledDose: kind == .scheduled ? quantity : nil,
            unit: "mg"
        )
    }

    private func call(_ store: FakeStore, _ args: [String: JSONValue] = [:]) async throws -> JSONValue {
        let content = try await MedicationTool.run(.object(args), store: store, isDataAvailable: { true }, now: now, calendar: calendar)
        let text = try #require(content.compactMap(\.text).first)
        return try JSONDecoder().decode(JSONValue.self, from: Data(text.utf8))
    }

    private func rows(_ value: JSONValue, _ key: String) -> [JSONValue] { value[key]?.array ?? [] }

    // MARK: - Output

    @Test func listsTheSharedMedicationsAndTheirTakenDosesNewestFirst() async throws {
        let store = FakeStore(medications: [a, b], doses: [
            dose("aaaa", hoursAgo: 50),
            dose("bbbb", hoursAgo: 2, kind: .asNeeded, quantity: 0.5),
            dose("aaaa", hoursAgo: 26),
        ])
        let result = try await call(store)

        let medications = rows(result, "medications")
        try #require(medications.count == 2)
        #expect(medications[0]["id"]?.string == "aaaa")
        #expect(medications[0]["name"]?.string == "Medication A")
        #expect(medications[0]["form"]?.string == "tablet")
        #expect(medications[0]["has_schedule"]?.bool == true)
        #expect(medications[0]["archived"]?.bool == false)

        let doses = rows(result, "doses")
        try #require(doses.count == 3)
        #expect(doses.map { $0["medication_id"]?.string } == ["bbbb", "aaaa", "aaaa"])
        #expect(doses.map { $0["time"]?.string } == [2, 26, 50].map { ToolDate.string(now.addingTimeInterval(-Double($0) * 3600)) })
        #expect(result["doses_total"]?.int == 3)
        #expect(result["truncated"] == nil)
        #expect(result["note"] == nil)

        let asNeeded = doses[0]
        #expect(asNeeded["name"]?.string == "Medication B")
        #expect(asNeeded["status"]?.string == "taken")
        #expect(asNeeded["kind"]?.string == "as_needed")
        #expect(asNeeded["dose"]?.double == 0.5)
        #expect(asNeeded["unit"]?.string == "mg")
        #expect(asNeeded["scheduled_time"] == nil && asNeeded["scheduled_dose"] == nil, "an as-needed dose has no schedule")

        let scheduled = doses[1]
        #expect(scheduled["kind"]?.string == "scheduled")
        #expect(scheduled["scheduled_time"]?.string == ToolDate.string(now.addingTimeInterval(-26 * 3600 - 300)))
        #expect(scheduled["scheduled_dose"]?.double == 1)
    }

    @Test func archivedAndUnscheduledMedicationsAreListedWithTheirFlags() async throws {
        var old = a
        old.archived = true
        old.form = nil
        let result = try await call(FakeStore(medications: [old, b]))
        let medications = rows(result, "medications")
        try #require(medications.count == 2)
        #expect(medications[0]["archived"]?.bool == true)
        #expect(medications[0]["form"] == nil, "a form Health does not know is left out")
        #expect(medications[1]["has_schedule"]?.bool == false)
    }

    // MARK: - Arguments

    @Test func daysDefaultToThirtyAndStayBetweenOneAndAYear() async throws {
        func start(_ days: Int) -> Date {
            calendar.startOfDay(for: calendar.date(byAdding: .day, value: -(days - 1), to: now)!)
        }
        let cases: [(JSONValue?, Int)] = [(nil, 30), (.number(1), 1), (.number(30), 30), (.number(365), 365), (.number(0), 1), (.number(-4), 1), (.number(366), 365), (.number(10_000), 365)]
        for (given, days) in cases {
            let store = FakeStore(medications: [a])
            let result = try await call(store, given.map { ["days": $0] } ?? [:])
            #expect(result["days"]?.int == days, "asked \(String(describing: given))")
            #expect(store.asked?.start == start(days), "asked \(String(describing: given))")
            #expect(store.asked?.end == now)
            #expect(result["start"]?.string == ToolDate.string(start(days)))
        }
    }

    @Test func theWindowStartsAtLocalMidnightOfTheFirstDayAndEndsNow() async throws {
        let today = calendar.startOfDay(for: now)
        let one = FakeStore(medications: [a])
        _ = try await call(one, ["days": .number(1)])
        #expect(one.asked?.start == today, "one day is today alone")
        let thirty = FakeStore(medications: [a])
        _ = try await call(thirty)
        #expect(thirty.asked?.start == calendar.date(byAdding: .day, value: -29, to: today), "today and the 29 days before it")
        #expect(thirty.asked?.end == now)
    }

    @Test func onlyTakenDosesUnlessSkippedOnesAreAskedFor() async throws {
        let doses = [
            dose("aaaa", hoursAgo: 1, status: .taken),
            dose("aaaa", hoursAgo: 2, status: .skipped),
            dose("aaaa", hoursAgo: 3, status: .noResponse),
            dose("aaaa", hoursAgo: 4, status: .reminderNotSent),
            dose("aaaa", hoursAgo: 5, status: .other),
        ]
        let plain = try await call(FakeStore(medications: [a], doses: doses))
        #expect(rows(plain, "doses").map { $0["status"]?.string } == ["taken"])
        #expect(plain["include_skipped"]?.bool == false)

        let all = try await call(FakeStore(medications: [a], doses: doses), ["include_skipped": .bool(true)])
        #expect(rows(all, "doses").map { $0["status"]?.string } == ["taken", "skipped", "no_response", "reminder_not_sent"], "snoozed and cleared entries are never reported")
        #expect(all["doses_total"]?.int == 4)
    }

    // MARK: - Nothing shared

    @Test func nothingSharedGivesEmptyListsAndSaysWhereToShare() async throws {
        let store = FakeStore(medications: [], doses: [dose("aaaa", hoursAgo: 1)])
        let result = try await call(store)
        #expect(rows(result, "medications").isEmpty)
        #expect(rows(result, "doses").isEmpty)
        #expect(result["doses_total"]?.int == 0)
        let note = try #require(result["note"]?.string)
        #expect(note.contains("Settings › General & Features › Health › Choose Medications to Share"))
        // iOS shows its list once: someone who turned everything off again needs the way in Settings.
        #expect(note.contains("Settings › Privacy & Security › Health › Persona › Medications"))
        #expect(store.asked == nil, "no dose is read when no medication is shared")
    }

    // MARK: - Limits and failures

    @Test func onlyTheNewestDosesComeBackAndTheCountSaysHowManyThereWere() async throws {
        let total = MedicationTool.maxDoses + 50
        let many = (0..<total).map { dose("aaaa", hoursAgo: Double($0) + 1) }
        let result = try await call(FakeStore(medications: [a], doses: many.shuffled()))
        let doses = rows(result, "doses")
        #expect(doses.count == MedicationTool.maxDoses)
        #expect(doses.first?["time"]?.string == ToolDate.string(now.addingTimeInterval(-3600)))
        #expect(doses.last?["time"]?.string == ToolDate.string(now.addingTimeInterval(-Double(MedicationTool.maxDoses) * 3600)))
        #expect(result["doses_total"]?.int == total)
        #expect(result["truncated"]?.bool == true)
    }

    @Test func aFailingStoreIsAnErrorNotAnEmptyAnswer() async {
        let store = FakeStore(medications: [a])
        store.failure = ToolFailure(.unavailable, "no store")
        await #expect(throws: ToolFailure.self) { _ = try await call(store) }
    }

    @Test func aFailingDoseReadIsAnErrorToo() async {
        let store = FakeStore(medications: [a])
        store.dosesFailure = ToolFailure(.unavailable, "no doses")
        await #expect(throws: ToolFailure.self) { _ = try await call(store) }
    }

    @Test func aLockedPhoneAnswersThatItIsLockedAndReadsNothing() async {
        let store = FakeStore(medications: [a])
        do {
            _ = try await MedicationTool.run(.object([:]), store: store, isDataAvailable: { false }, now: now, calendar: calendar)
            Issue.record("a locked phone must not answer")
        } catch {
            #expect(ToolErrors.describe(error) == MedicationTool.deviceLockedMessage)
        }
        #expect(store.medicationsAsked == 0)
    }

    @Test func aPhoneLockedDuringTheReadAnswersTheSame() async {
        let store = FakeStore(medications: [a])
        store.dosesFailure = HKError(.errorDatabaseInaccessible)
        do {
            _ = try await call(store)
            Issue.record("a locked phone must not answer")
        } catch {
            #expect(ToolErrors.describe(error) == MedicationTool.deviceLockedMessage)
        }
    }

    @Test func aDoseOfAMedicationNotInTheListKeepsItsIdAndHasNoName() async throws {
        let result = try await call(FakeStore(medications: [a], doses: [dose("zzzz", hoursAgo: 1)]))
        let doses = rows(result, "doses")
        try #require(doses.count == 1)
        #expect(doses[0]["medication_id"]?.string == "zzzz")
        #expect(doses[0]["name"] == nil)
    }

    @Test func dosesAtTheSameMomentComeInTheOrderOfTheirMedicationIds() async throws {
        let result = try await call(FakeStore(medications: [a, b], doses: [dose("bbbb", hoursAgo: 3), dose("aaaa", hoursAgo: 3)]))
        #expect(rows(result, "doses").map { $0["medication_id"]?.string } == ["aaaa", "bbbb"])
    }

    // MARK: - HealthKit's values

    @available(iOS 26.0, *)
    @Test func noAnswerBecauseNothingIsSharedIsNotAFailure() {
        #expect(HealthKitMedicationStore.meansNothingShared(HKError(.errorAuthorizationNotDetermined)))
        #expect(HealthKitMedicationStore.meansNothingShared(HKError(.errorAuthorizationDenied)))
        #expect(!HealthKitMedicationStore.meansNothingShared(HKError(.errorDatabaseInaccessible)))
        #expect(!HealthKitMedicationStore.meansNothingShared(ToolFailure(.unavailable, "other")))
    }

    @available(iOS 26.0, *)
    @Test func healthKitStatusesAndFormsBecomeTheToolsWords() throws {
        #expect(HealthKitMedicationStore.status(.taken) == .taken)
        #expect(HealthKitMedicationStore.status(.skipped) == .skipped)
        #expect(HealthKitMedicationStore.status(.notInteracted) == .noResponse)
        #expect(HealthKitMedicationStore.status(.notificationNotSent) == .reminderNotSent)
        for other in [HKMedicationDoseEvent.LogStatus.snoozed, .notLogged] {
            #expect(HealthKitMedicationStore.status(other) == .other)
        }
        for (symbol, expected) in HealthKitMedicationStore.formSymbols {
            let rawValue = try #require(
                HealthKitMedicationStore.healthKitStringConstant(symbol),
                "HealthKit exports \(symbol) on iOS 26+"
            )
            #expect(HealthKitMedicationStore.form(HKMedicationGeneralForm(rawValue: rawValue)) == expected)
        }
        let unknown = try #require(HealthKitMedicationStore.healthKitStringConstant("HKMedicationGeneralFormUnknown"))
        #expect(HealthKitMedicationStore.form(HKMedicationGeneralForm(rawValue: unknown)) == nil)
        #expect(HealthKitMedicationStore.form(HKMedicationGeneralForm(rawValue: "not-a-known-form")) == nil)
    }

    @available(iOS 26.0, *)
    @Test func medicationFormTableMapsEveryKnownFormAndSkipsMissingSymbols() {
        let expectedNames = [
            "capsule", "cream", "device", "drops", "foam", "gel",
            "inhaler", "injection", "liquid", "lotion", "ointment",
            "patch", "powder", "spray", "suppository", "tablet",
            "topical",
        ]
        #expect(HealthKitMedicationStore.formSymbols.map(\.name) == expectedNames)
        #expect(HealthKitMedicationStore.formSymbols.allSatisfy { $0.symbol.hasPrefix("HKMedicationGeneralForm") })

        let full = HealthKitMedicationStore.formTable { "raw:\($0)" }
        #expect(full.count == expectedNames.count)
        for (symbol, name) in HealthKitMedicationStore.formSymbols {
            #expect(full["raw:\(symbol)"] == name)
        }

        let partial = HealthKitMedicationStore.formTable { $0 == "HKMedicationGeneralFormTablet" ? "raw-tablet" : nil }
        #expect(partial == ["raw-tablet": "tablet"])
        #expect(HealthKitMedicationStore.formTable { _ in nil }.isEmpty)
    }

    @Test func aMedicationIsCalledByItsNicknameElseItsNameInHealth() {
        #expect(MedicationRecord.name(nickname: "Morning one", displayText: "Medication A") == "Morning one")
        #expect(MedicationRecord.name(nickname: nil, displayText: "Medication A") == "Medication A")
        #expect(MedicationRecord.name(nickname: "  ", displayText: "Medication A") == "Medication A")
    }

    // MARK: - Choosing what to share

    @Test func aRequestIOSAnswersAtOnceShowedNoList() async throws {
        #expect(try await MedicationAccess.chooseShared { .init(success: true, error: nil) } == .notShown)
        #expect(MedicationAccess.answer(success: true, after: .milliseconds(5)) == .notShown)
        #expect(MedicationAccess.answer(success: true, after: .seconds(1)) == .closed, "the user had the time to close it")
        #expect(MedicationAccess.answer(success: true, after: .seconds(90)) == .closed)
    }

    @Test func closingTheListWithoutChoosingIsNoFailureAndAnErrorIsThrown() async throws {
        #expect(try await MedicationAccess.chooseShared { .init(success: false, error: nil) } == .closed)
        await #expect(throws: ToolFailure.self) {
            _ = try await MedicationAccess.chooseShared { .init(success: false, error: ToolFailure(.unavailable, "no list")) }
        }
    }

    // MARK: - The tool as the phone offers it

    @available(iOS 26.0, *)
    @Test func isAReadOnlyHealthToolWithTheTwoDocumentedArguments() throws {
        let tool = try #require(PhoneToolRegistry.all.first { $0.spec.name == "phone_medications" })
        #expect(tool.source == .health)
        #expect(tool.confirmation == nil, "reading asks nothing on the phone")
        let properties = try #require(tool.spec.inputSchema["properties"]?.object)
        #expect(Set(properties.keys) == ["days", "include_skipped"])
        #expect(properties["days"]?["maximum"]?.int == 365)
        #expect(properties["days"]?["minimum"]?.int == 1)
        #expect(tool.spec.inputSchema["required"] == nil)
        for status in [DoseStatus.taken, .skipped, .noResponse, .reminderNotSent] {
            #expect(tool.spec.description.contains(status.rawValue), "the model is told what \(status.rawValue) means")
        }
    }
}
