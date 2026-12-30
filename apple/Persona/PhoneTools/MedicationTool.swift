#if os(iOS)
import CryptoKit
import Darwin
import Foundation
import HealthKit
import PersonaWire
import UIKit

/// `phone_medications`: the medications the user shares with Persona (Health › Medications) and the doses they logged.
/// Read only: an app cannot create either object. Which medications an app sees is the user's pick in the system's list
/// (`MedicationAccess.chooseShared`, opened from Settings › Health); the doses of a shared medication come with it.
/// iPhone only: the page with that button is the iPhone's, and the hub never sends a Health call to an iPad.
///
/// The two medication types (`HKUserAnnotatedMedicationType`, `HKMedicationDoseEventType`) must never go into
/// `HealthTool.readTypes` or any other `requestAuthorization(toShare:read:)`: HealthKit raises an Objective-C exception
/// there (Swift cannot catch it) and the app exits. `PhoneToolsTests` pins that.
enum MedicationTool {
    static let defaultDays = 30
    static let maxDays = 365
    /// The newest doses one call returns: a year of several medications would not fit the model's context.
    static let maxDoses = 200

    static var tools: [PhoneTool] {
        guard #available(iOS 26.0, *), MedicationAccess.isSupported else { return [] } // HealthKit's medications came with iOS 26
        return [
            PhoneTool(
                spec: ToolSpec(
                    name: "phone_medications",
                    description: """
                    List the medications the user shares with Persona (kept in the Health app's Medications) and \
                    the doses they logged, newest first. A medication has id, name, form, has_schedule and archived; \
                    a dose has medication_id, name, time, status, kind (scheduled or as_needed), scheduled_time, \
                    dose, scheduled_dose and unit. Defaults to the last 30 days (at most 365, today counts as one) \
                    and to doses marked taken; include_skipped adds the statuses skipped, no_response (nobody answered the \
                    reminder) and reminder_not_sent (the system did not deliver the reminder, so the user was not \
                    reminded; it does not say whether the dose was taken). At most the 200 newest doses come back (doses_total says how many there were). Only the \
                    medications the user picked in Persona's Settings › Health are visible, and iOS never reports which were \
                    refused, so an empty list can also mean nothing is shared yet; the result then says where to \
                    share them. Read only: nothing is written to Health. When the iPhone is locked the app cannot \
                    read Apple Health: it answers a device_locked error.
                    """,
                    inputSchema: Schema.object([
                        "days": Schema.integer("How many days back from today, default 30, max 365.", min: 1, max: maxDays),
                        "include_skipped": Schema.boolean("Also list skipped doses, reminders nobody answered and reminders the system did not deliver. Default false: only taken doses."),
                    ])
                ),
                source: .health,
                run: { args in
                    try HealthAccess.requireAccess()
                    return try await run(args, store: HealthKitMedicationStore())
                }
            ),
        ]
    }

    /// Where the user shares medications, for the result's note when none are.
    static let shareHint = "No medications are shared with Persona yet, or none are logged in the Health app's Medications. "
        + "The user can pick them in Persona › Settings › General & Features › Health › Choose Medications to Share. "
        + "iOS shows that list only until they tap Allow or Don't Allow; after that they change it in the iPhone's Settings › "
        + "Privacy & Security › Health › Persona › Medications."

    /// A locked iPhone closes HealthKit's database, and doses have no on-device snapshot to answer from.
    static let deviceLockedMessage = "The iPhone is locked, so Apple Health cannot be read (device_locked). "
        + "Ask again after the user unlocks the phone."

    /// One call: the shared medications, then the doses of the last `days` days (local midnight of the first day up to `now`).
    static func run(
        _ args: JSONValue,
        store: any MedicationStore,
        isDataAvailable: () -> Bool = HealthDataLock.isProtectedDataAvailable,
        now: Date = Date(),
        calendar: Calendar = .current
    ) async throws -> [ToolContent] {
        guard isDataAvailable() else { throw ToolFailure(.unavailable, deviceLockedMessage) }
        do {
            return try await read(args, store: store, now: now, calendar: calendar)
        } catch where HealthTool.isDatabaseInaccessible(error) {
            throw ToolFailure(.unavailable, deviceLockedMessage) // locked between the check above and the query
        }
    }

    private static func read(_ args: JSONValue, store: any MedicationStore, now: Date, calendar: Calendar) async throws -> [ToolContent] {
        let days = ToolArgs.int(args, "days", fallback: defaultDays, min: 1, max: maxDays)
        let includeSkipped = ToolArgs.bool(args, "include_skipped") ?? false
        let start = calendar.startOfDay(for: calendar.date(byAdding: .day, value: -(days - 1), to: now) ?? now)

        let medications = try await store.sharedMedications()
        var result: [(String, JSONValue?)] = [
            ("start", .string(ToolDate.string(start))),
            ("end", .string(ToolDate.string(now))),
            ("days", .number(Double(days))),
            ("include_skipped", .bool(includeSkipped)),
            ("medications", .array(medications.map(medicationRow))),
        ]
        guard !medications.isEmpty else {
            result += [("doses", .array([])), ("doses_total", .number(0)), ("note", .string(shareHint))]
            return Output.json(Output.object(result))
        }

        let wanted: Set<DoseStatus> = includeSkipped ? [.taken, .skipped, .noResponse, .reminderNotSent] : [.taken]
        let doses = try await store.doses(from: start, to: now)
            .filter { wanted.contains($0.status) }
            .sorted { $0.time == $1.time ? $0.medicationID < $1.medicationID : $0.time > $1.time }
        let names = Dictionary(medications.map { ($0.id, $0.name) }, uniquingKeysWith: { first, _ in first })
        result.append(("doses", .array(doses.prefix(maxDoses).map { doseRow($0, name: names[$0.medicationID]) })))
        result.append(("doses_total", .number(Double(doses.count))))
        if doses.count > maxDoses { result.append(("truncated", .bool(true))) }
        return Output.json(Output.object(result))
    }

    private static func medicationRow(_ medication: MedicationRecord) -> JSONValue {
        Output.object([
            ("id", .string(medication.id)),
            ("name", .string(medication.name)),
            ("form", Output.opt(medication.form)),
            ("has_schedule", .bool(medication.hasSchedule)),
            ("archived", .bool(medication.archived)),
        ])
    }

    private static func doseRow(_ dose: DoseRecord, name: String?) -> JSONValue {
        Output.object([
            ("medication_id", .string(dose.medicationID)),
            ("name", Output.opt(name)),
            ("time", .string(ToolDate.string(dose.time))),
            ("status", .string(dose.status.rawValue)),
            ("kind", .string(dose.kind.rawValue)),
            ("scheduled_time", dose.scheduledTime.map { JSONValue.string(ToolDate.string($0)) }),
            ("dose", Output.opt(dose.dose)),
            ("scheduled_dose", Output.opt(dose.scheduledDose)),
            ("unit", Output.opt(dose.unit)),
        ])
    }
}

// MARK: - What the tool needs from HealthKit

/// A medication the user shares with Persona.
nonisolated struct MedicationRecord: Equatable, Sendable {
    /// Links a dose to its medication; opaque (HealthKit's concept identifier has no text form of its own).
    var id: String
    /// The nickname the user gave it, else the name it has in Health.
    var name: String
    /// `tablet`, `injection`, … ; nil when Health does not know it.
    var form: String?
    var hasSchedule: Bool
    var archived: Bool

    /// What the user calls it: the nickname they gave it in Health, else the name it has there.
    static func name(nickname: String?, displayText: String) -> String {
        let nickname = nickname?.trimmingCharacters(in: .whitespacesAndNewlines) ?? ""
        return nickname.isEmpty ? displayText : nickname
    }
}

nonisolated enum DoseStatus: String, Sendable {
    case taken, skipped
    /// A scheduled reminder nobody answered.
    case noResponse = "no_response"
    /// The system did not deliver the scheduled reminder (notifications restricted, or a delivery problem): the user was
    /// not reminded, and nothing is known about the dose.
    case reminderNotSent = "reminder_not_sent"
    /// Snoozed (still open), a cleared entry: not a dose the tool reports.
    case other
}

nonisolated enum DoseKind: String, Sendable {
    case scheduled
    case asNeeded = "as_needed"
}

/// One logged dose.
nonisolated struct DoseRecord: Equatable, Sendable {
    var medicationID: String
    var time: Date
    var status: DoseStatus
    var kind: DoseKind
    var scheduledTime: Date?
    var dose: Double?
    var scheduledDose: Double?
    var unit: String?
}

/// The two HealthKit reads behind `phone_medications`, so tests can stand in a fake.
nonisolated protocol MedicationStore: Sendable {
    /// The medications shared with Persona (archived ones too); empty when none is.
    func sharedMedications() async throws -> [MedicationRecord]
    /// Every logged dose that overlaps `start`…`end`, of the shared medications, any status.
    func doses(from start: Date, to end: Date) async throws -> [DoseRecord]
}

// MARK: - HealthKit

@available(iOS 26.0, *)
nonisolated struct HealthKitMedicationStore: MedicationStore {
    func sharedMedications() async throws -> [MedicationRecord] {
        try await fetch().map { item in
            let concept = item.medication
            return MedicationRecord(
                id: Self.id(of: concept.identifier),
                name: MedicationRecord.name(nickname: item.nickname, displayText: concept.displayText),
                form: Self.form(concept.generalForm),
                hasSchedule: item.hasSchedule,
                archived: item.isArchived
            )
        }
    }

    func doses(from start: Date, to end: Date) async throws -> [DoseRecord] {
        // A dose finds its medication by the identifier object itself, which HealthKit compares; the text id is only its name.
        var ids: [HKHealthConceptIdentifier: String] = [:]
        for item in try await fetch() { ids[item.medication.identifier] = Self.id(of: item.medication.identifier) }

        let names = ids
        return try await HealthQueryExecution<[DoseRecord]>(store: HealthStoreShared.shared).result { gate in
            let predicate = HKQuery.predicateForSamples(withStart: start, end: end, options: [])
            return HKSampleQuery(sampleType: HKObjectType.medicationDoseEventType(), predicate: predicate, limit: HKObjectQueryNoLimit,
                                 sortDescriptors: nil) { @Sendable _, samples, error in
                if let error {
                    gate.fail(error)
                    return
                }
                gate.succeed((samples ?? []).compactMap { $0 as? HKMedicationDoseEvent }.map { event in
                    DoseRecord(
                        medicationID: names[event.medicationConceptIdentifier] ?? Self.id(of: event.medicationConceptIdentifier),
                        time: event.startDate,
                        status: Self.status(event.logStatus),
                        kind: event.scheduleType == .schedule ? .scheduled : .asNeeded,
                        scheduledTime: event.scheduledDate,
                        dose: event.doseQuantity,
                        scheduledDose: event.scheduledDoseQuantity,
                        unit: event.unit.unitString
                    )
                })
            }
        }
    }

    /// The medications HealthKit shows this app. Before the user ever opened the list, or when they refused all of it,
    /// HealthKit may answer with an authorization error instead of an empty list: either way nothing is shared.
    private func fetch() async throws -> [HKUserAnnotatedMedication] {
        do {
            return try await HKUserAnnotatedMedicationQueryDescriptor().result(for: HealthStoreShared.shared)
        } catch where Self.meansNothingShared(error) {
            return []
        }
    }

    static func meansNothingShared(_ error: any Error) -> Bool {
        guard let error = error as? HKError else { return false }
        return error.code == .errorAuthorizationNotDetermined || error.code == .errorAuthorizationDenied
    }

    /// A short stable text for a concept identifier, which is an opaque object: a hash of its secure-coded form.
    /// The same medication gives the same text in a medication and in its doses.
    static func id(of identifier: HKHealthConceptIdentifier) -> String {
        guard let data = try? NSKeyedArchiver.archivedData(withRootObject: identifier, requiringSecureCoding: true) else {
            return String(identifier.hash, radix: 16)
        }
        return SHA256.hash(data: data).prefix(8).map { String(format: "%02x", $0) }.joined()
    }

    static func status(_ status: HKMedicationDoseEvent.LogStatus) -> DoseStatus {
        switch status {
        case .taken: .taken
        case .skipped: .skipped
        case .notInteracted: .noResponse
        case .notificationNotSent: .reminderNotSent
        default: .other
        }
    }

    /// Every known manufactured form in `HKMedicationConcept.h`, paired with the tool's word.
    /// `HKMedicationGeneralFormUnknown` is omitted so unknown forms map to `nil`.
    ///
    /// Apple's `HKMedicationConcept.h` omits `API_AVAILABLE(ios(26.0), ...)` on `HKMedicationGeneralForm` and its
    /// `HK_EXTERN` constants, so referencing `.capsule` etc. emits non-weak `_HKMedicationGeneralForm*` references
    /// against `HealthKit.framework` and aborts launch on iOS 18 (`DYLD 4 Symbol missing`, #50041). Resolve the real
    /// `NSString` constants from `HealthKit.framework` at runtime instead.
    static let formSymbols: [(symbol: String, name: String)] = [
        ("HKMedicationGeneralFormCapsule", "capsule"), ("HKMedicationGeneralFormCream", "cream"),
        ("HKMedicationGeneralFormDevice", "device"), ("HKMedicationGeneralFormDrops", "drops"),
        ("HKMedicationGeneralFormFoam", "foam"), ("HKMedicationGeneralFormGel", "gel"),
        ("HKMedicationGeneralFormInhaler", "inhaler"), ("HKMedicationGeneralFormInjection", "injection"),
        ("HKMedicationGeneralFormLiquid", "liquid"), ("HKMedicationGeneralFormLotion", "lotion"),
        ("HKMedicationGeneralFormOintment", "ointment"), ("HKMedicationGeneralFormPatch", "patch"),
        ("HKMedicationGeneralFormPowder", "powder"), ("HKMedicationGeneralFormSpray", "spray"),
        ("HKMedicationGeneralFormSuppository", "suppository"), ("HKMedicationGeneralFormTablet", "tablet"),
        ("HKMedicationGeneralFormTopical", "topical"),
    ]

    private static let forms: [String: String] = withHealthKitHandle { handle in
        formTable { readStringConstant($0, from: handle) }
    }

    static func form(_ form: HKMedicationGeneralForm) -> String? {
        forms[form.rawValue]
    }

    static func formTable(lookup: (String) -> String?) -> [String: String] {
        var table: [String: String] = [:]
        table.reserveCapacity(formSymbols.count)
        for (symbol, name) in formSymbols {
            if let rawValue = lookup(symbol) {
                table[rawValue] = name
            }
        }
        return table
    }

    /// Reads one `HK_EXTERN NSString * const` constant from `HealthKit.framework` without emitting a load-time reference.
    static func healthKitStringConstant(_ symbol: String) -> String? {
        withHealthKitHandle { readStringConstant(symbol, from: $0) }
    }

    private static func withHealthKitHandle<T>(_ body: (UnsafeMutableRawPointer?) -> T) -> T {
        let handle = Bundle(for: HKHealthStore.self).executablePath.flatMap { dlopen($0, RTLD_LAZY | RTLD_NOLOAD) }
        defer { if let handle { dlclose(handle) } }
        return body(handle)
    }

    private static func readStringConstant(_ symbol: String, from handle: UnsafeMutableRawPointer?) -> String? {
        let rtldDefault = UnsafeMutableRawPointer(bitPattern: -2) // RTLD_DEFAULT
        guard let pointer = dlsym(handle ?? rtldDefault, symbol) ?? (handle == nil ? nil : dlsym(rtldDefault, symbol)) else {
            return nil
        }
        return pointer.load(as: Unmanaged<NSString>?.self)?.takeUnretainedValue() as String?
    }
}

// MARK: - Choosing what to share

enum MedicationAccess {
    /// Whether this device has medications to share: an iPhone with iOS 26. Whether it has Health data is the Health source's own state.
    static var isSupported: Bool {
        guard #available(iOS 26.0, *) else { return false }
        return UIDevice.current.userInterfaceIdiom == .phone
    }

    /// What came of asking iOS for its list of medications to share.
    enum Answer: Equatable {
        /// The list was on screen and the user closed it, whatever they picked: iOS does not tell the app what.
        case closed
        /// iOS answered without showing the list.
        case notShown
    }

    /// The answer of one request, as its handler gets it.
    nonisolated struct Reply: Sendable {
        var success: Bool
        var error: (any Error)?
    }

    /// No one reads the list, picks and closes it faster than this; iOS answers without it within milliseconds.
    static let quickestClose: Duration = .seconds(1)

    /// Asks iOS for its list of medications to share with Persona, each switched on or off by the user. It has to be on
    /// screen in the foreground, so only the settings button calls this, never a tool.
    ///
    /// Apple documents that the list is shown on every request. On iOS 27.2 it is not: once the user has tapped Allow or
    /// Don't Allow, the request succeeds at once and shows nothing, in the same process or a new one, also after they turned
    /// every medication off or added another in Health (#70). They change the choice in Settings › Privacy & Security ›
    /// Health › Persona › Medications. The two answers look alike but for the time they take, which is what `notShown` goes by.
    ///
    /// Closing the list without choosing is no failure: the handler then says "not completed" with no error, which the async
    /// form of this call would turn into a thrown error.
    static func chooseShared(ask: () async -> Reply = askHealthKit) async throws -> Answer {
        let clock = ContinuousClock()
        let start = clock.now
        let reply = await ask()
        if let error = reply.error { throw error }
        return answer(success: reply.success, after: start.duration(to: clock.now))
    }

    static func answer(success: Bool, after time: Duration) -> Answer {
        success && time < quickestClose ? .notShown : .closed
    }

    private static func askHealthKit() async -> Reply {
        guard #available(iOS 26.0, *), HKHealthStore.isHealthDataAvailable() else {
            return Reply(success: false, error: ToolFailure(.unavailable, "Medications are not available on this device"))
        }
        let store = HealthStoreShared.shared
        let reply = await withCheckedContinuation { continuation in
            store.requestPerObjectReadAuthorization(for: HKObjectType.userAnnotatedMedicationType(), predicate: nil) { success, error in
                continuation.resume(returning: Reply(success: success, error: error))
            }
        }
        withExtendedLifetime(store) {}
        return reply
    }

    static func wasCancelled(_ error: any Error) -> Bool {
        (error as? HKError)?.code == .errorUserCanceled
    }
}
#endif
