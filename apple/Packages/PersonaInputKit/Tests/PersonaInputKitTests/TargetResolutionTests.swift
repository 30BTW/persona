import XCTest
@testable import PersonaInputKit

final class TargetResolutionTests: XCTestCase {
    private let textEdit = RunningAppInfo(pid: 101, localizedName: "TextEdit",
                                          bundleIdentifier: "com.apple.TextEdit",
                                          isActive: false, isRegular: true)
    private let safari = RunningAppInfo(pid: 202, localizedName: "Safari",
                                        bundleIdentifier: "com.apple.Safari",
                                        isActive: true, isRegular: true)
    private let settings = RunningAppInfo(pid: 303, localizedName: "System Settings",
                                          bundleIdentifier: "com.apple.systempreferences",
                                          isActive: false, isRegular: true)

    private var apps: [RunningAppInfo] { [textEdit, safari, settings] }

    // MARK: Assertions

    private func assertResolved(_ resolution: TargetPolicy.Resolution, app: String, pid: Int,
                                file: StaticString = #filePath, line: UInt = #line) {
        switch resolution {
        case .resolved(let resolvedApp, let resolvedPID):
            XCTAssertEqual(resolvedApp, app, file: file, line: line)
            XCTAssertEqual(resolvedPID, pid, file: file, line: line)
            XCTAssertNil(resolution.refusalCode, file: file, line: line)
        default:
            XCTFail("expected resolved, got \(resolution)", file: file, line: line)
        }
    }

    private func assertProtected(_ resolution: TargetPolicy.Resolution,
                                 file: StaticString = #filePath, line: UInt = #line) {
        guard case .protected(let reason) = resolution else {
            XCTFail("expected protected, got \(resolution)", file: file, line: line)
            return
        }
        XCTAssertFalse(reason.isEmpty, file: file, line: line)
        XCTAssertEqual(resolution.refusalCode, InputArbiter.Code.protectedApp.rawValue,
                       file: file, line: line)
    }

    private func assertNotFound(_ resolution: TargetPolicy.Resolution,
                                file: StaticString = #filePath, line: UInt = #line) {
        guard case .notFound(let reason) = resolution else {
            XCTFail("expected notFound, got \(resolution)", file: file, line: line)
            return
        }
        XCTAssertFalse(reason.isEmpty, file: file, line: line)
        XCTAssertEqual(resolution.refusalCode, TargetPolicy.targetNotFoundCode,
                       file: file, line: line)
        XCTAssertNotEqual(resolution.refusalCode, InputArbiter.Code.protectedApp.rawValue,
                          file: file, line: line)
    }

    private func assertAmbiguous(_ resolution: TargetPolicy.Resolution, pids: [Int],
                                 file: StaticString = #filePath, line: UInt = #line) {
        guard case .ambiguous(let candidates, let reason) = resolution else {
            XCTFail("expected ambiguous, got \(resolution)", file: file, line: line)
            return
        }
        XCTAssertEqual(candidates.map(\.pid), pids, file: file, line: line)
        XCTAssertEqual(resolution.refusalCode, TargetPolicy.ambiguousTargetCode,
                       file: file, line: line)
        XCTAssertEqual(resolution.refusalCode, "ambiguous_target", file: file, line: line)
        XCTAssertNotEqual(resolution.refusalCode, InputArbiter.Code.protectedApp.rawValue,
                          file: file, line: line)
        XCTAssertNotEqual(resolution.refusalCode, TargetPolicy.targetNotFoundCode,
                          file: file, line: line)
        XCTAssertTrue(reason.contains("\(candidates.count) running processes match"),
                      "missing match count in \(reason)", file: file, line: line)
        XCTAssertTrue(reason.contains("call again with pid or window_id"),
                      "missing retry hint in \(reason)", file: file, line: line)
        for candidate in candidates {
            XCTAssertTrue(reason.contains("pid=\(candidate.pid)"),
                          "missing pid in \(reason)", file: file, line: line)
            XCTAssertTrue(reason.contains("app=\"\(candidate.localizedName ?? "")\""),
                          "missing app in \(reason)", file: file, line: line)
            XCTAssertTrue(reason.contains("bundle=\"\(candidate.bundleIdentifier ?? "")\""),
                          "missing bundle in \(reason)", file: file, line: line)
            XCTAssertTrue(reason.contains("active=\(candidate.isActive)"),
                          "missing active in \(reason)", file: file, line: line)
            XCTAssertTrue(reason.contains("regular=\(candidate.isRegular)"),
                          "missing regular in \(reason)", file: file, line: line)
        }
        XCTAssertTrue(reason.allSatisfy { $0.isASCII },
                      "reason is not pure ASCII: \(reason)", file: file, line: line)
    }

    // MARK: Explicit pid

    func testExplicitPidResolvesRunningApp() {
        let resolution = TargetPolicy.resolve(app: nil, pid: 101, runningApps: apps, frontmost: safari)
        assertResolved(resolution, app: "TextEdit", pid: 101)
    }

    func testExplicitPidKeepsSuppliedAppName() {
        let resolution = TargetPolicy.resolve(app: "My TextEdit", pid: 101,
                                              runningApps: apps, frontmost: safari)
        assertResolved(resolution, app: "My TextEdit", pid: 101)
    }

    func testExplicitPidFallsBackToBundleIdentifierWhenNamesMissing() {
        let nameless = RunningAppInfo(pid: 404, localizedName: nil,
                                      bundleIdentifier: "com.example.nameless",
                                      isActive: false, isRegular: true)
        let resolution = TargetPolicy.resolve(app: nil, pid: 404,
                                              runningApps: [nameless], frontmost: safari)
        assertResolved(resolution, app: "com.example.nameless", pid: 404)
    }

    func testExplicitPidMissingFromRunningAppsFailsClosed() {
        let resolution = TargetPolicy.resolve(app: "TextEdit", pid: 999,
                                              runningApps: apps, frontmost: safari)
        assertNotFound(resolution)
    }

    func testExplicitNegativePidFailsClosed() {
        let resolution = TargetPolicy.resolve(app: "TextEdit", pid: -1,
                                              runningApps: apps, frontmost: safari)
        assertNotFound(resolution)
    }

    func testExplicitPidFailsClosedWithNoRunningApps() {
        let resolution = TargetPolicy.resolve(app: "TextEdit", pid: 101,
                                              runningApps: [], frontmost: safari)
        assertNotFound(resolution)
    }

    func testExplicitPidSuppliedProtectedNameRefused() {
        let resolution = TargetPolicy.resolve(app: "System Settings", pid: 101,
                                              runningApps: apps, frontmost: safari)
        assertProtected(resolution)
    }

    func testExplicitPidResolvedProtectedLocalizedNameRefused() {
        let resolution = TargetPolicy.resolve(app: nil, pid: 303,
                                              runningApps: apps, frontmost: safari)
        assertProtected(resolution)
    }

    func testExplicitPidResolvedProtectedBundleIdentifierRefused() {
        let vault = RunningAppInfo(pid: 505, localizedName: "Vault",
                                   bundleIdentifier: "com.apple.systempreferences",
                                   isActive: false, isRegular: true)
        let resolution = TargetPolicy.resolve(app: nil, pid: 505,
                                              runningApps: [vault], frontmost: safari)
        assertProtected(resolution)
    }

    // MARK: App-only targets

    func testAppOnlyResolvesByBundleIdentifierCaseInsensitive() {
        let resolution = TargetPolicy.resolve(app: "COM.APPLE.TEXTEDIT", pid: 0,
                                              runningApps: apps, frontmost: safari)
        assertResolved(resolution, app: "TextEdit", pid: 101)
    }

    func testAppOnlyResolvesByLocalizedNameCaseInsensitive() {
        let resolution = TargetPolicy.resolve(app: "textedit", pid: nil,
                                              runningApps: apps, frontmost: safari)
        assertResolved(resolution, app: "TextEdit", pid: 101)
    }

    func testAppOnlyTrimsSurroundingWhitespace() {
        let resolution = TargetPolicy.resolve(app: "  Safari  ", pid: 0,
                                              runningApps: apps, frontmost: textEdit)
        assertResolved(resolution, app: "Safari", pid: 202)
    }

    func testAppOnlyProtectedSuppliedNameRefused() {
        let resolution = TargetPolicy.resolve(app: "System Settings", pid: 0,
                                              runningApps: apps, frontmost: safari)
        assertProtected(resolution)
    }

    func testAppOnlyMatchedProtectedLocalizedNameRefused() {
        let sneaky = RunningAppInfo(pid: 606, localizedName: "System Settings",
                                    bundleIdentifier: "com.example.settings",
                                    isActive: false, isRegular: true)
        let resolution = TargetPolicy.resolve(app: "com.example.settings", pid: 0,
                                              runningApps: [sneaky], frontmost: safari)
        assertProtected(resolution)
    }

    func testAppOnlyMatchedProtectedBundleIdentifierRefused() {
        let vault = RunningAppInfo(pid: 707, localizedName: "Vault",
                                   bundleIdentifier: "com.apple.systempreferences",
                                   isActive: false, isRegular: true)
        let resolution = TargetPolicy.resolve(app: "Vault", pid: 0,
                                              runningApps: [vault], frontmost: safari)
        assertProtected(resolution)
    }

    func testAppOnlyNotRunningFailsClosedWithoutFrontmostFallback() {
        let resolution = TargetPolicy.resolve(app: "Notes", pid: 0,
                                              runningApps: apps, frontmost: safari)
        assertNotFound(resolution)
    }

    func testAppOnlyBundleMatchPreferredOverLocalizedNameMatch() {
        let nameMatch = RunningAppInfo(pid: 1, localizedName: "Safari",
                                       bundleIdentifier: "com.example.other",
                                       isActive: true, isRegular: true)
        let bundleMatch = RunningAppInfo(pid: 2, localizedName: "Other",
                                         bundleIdentifier: "Safari",
                                         isActive: false, isRegular: true)
        let resolution = TargetPolicy.resolve(app: "Safari", pid: 0,
                                              runningApps: [nameMatch, bundleMatch], frontmost: nil)
        assertResolved(resolution, app: "Other", pid: 2)
    }

    func testAppOnlyAmbiguousCandidatesSortActiveFirst() {
        let inactive = RunningAppInfo(pid: 10, localizedName: "Notes",
                                      bundleIdentifier: "com.apple.Notes",
                                      isActive: false, isRegular: true)
        let active = RunningAppInfo(pid: 20, localizedName: "Notes",
                                    bundleIdentifier: "com.apple.Notes",
                                    isActive: true, isRegular: true)
        let resolution = TargetPolicy.resolve(app: "Notes", pid: 0,
                                              runningApps: [inactive, active], frontmost: nil)
        assertAmbiguous(resolution, pids: [20, 10])
    }

    func testAppOnlyAmbiguousCandidatesSortActiveBeforeRegular() {
        let activeNonRegular = RunningAppInfo(pid: 9, localizedName: "Notes",
                                              bundleIdentifier: "com.apple.Notes",
                                              isActive: true, isRegular: false)
        let inactiveRegular = RunningAppInfo(pid: 3, localizedName: "Notes",
                                             bundleIdentifier: "com.apple.Notes",
                                             isActive: false, isRegular: true)
        let resolution = TargetPolicy.resolve(app: "Notes", pid: 0,
                                              runningApps: [inactiveRegular, activeNonRegular],
                                              frontmost: nil)
        assertAmbiguous(resolution, pids: [9, 3])
    }

    func testAppOnlyAmbiguousCandidatesSortRegularBeforeNonRegular() {
        let nonRegular = RunningAppInfo(pid: 5, localizedName: "Notes",
                                        bundleIdentifier: "com.apple.Notes",
                                        isActive: false, isRegular: false)
        let regular = RunningAppInfo(pid: 10, localizedName: "Notes",
                                     bundleIdentifier: "com.apple.Notes",
                                     isActive: false, isRegular: true)
        let resolution = TargetPolicy.resolve(app: "Notes", pid: 0,
                                              runningApps: [nonRegular, regular], frontmost: nil)
        assertAmbiguous(resolution, pids: [10, 5])
    }

    func testAppOnlyAmbiguousCandidatesSortLowestPidFirst() {
        let higher = RunningAppInfo(pid: 20, localizedName: "Notes",
                                    bundleIdentifier: "com.apple.Notes",
                                    isActive: false, isRegular: true)
        let lower = RunningAppInfo(pid: 11, localizedName: "Notes",
                                   bundleIdentifier: "com.apple.Notes",
                                   isActive: false, isRegular: true)
        let resolution = TargetPolicy.resolve(app: "Notes", pid: 0,
                                              runningApps: [higher, lower], frontmost: nil)
        assertAmbiguous(resolution, pids: [11, 20])
    }

    func testAppOnlySeveralProcessesMatchReturnsAmbiguousNeverResolvesOne() {
        let active = RunningAppInfo(pid: 101, localizedName: "Google Chrome",
                                    bundleIdentifier: "com.google.Chrome",
                                    isActive: true, isRegular: true)
        let other = RunningAppInfo(pid: 202, localizedName: "Google Chrome",
                                   bundleIdentifier: "com.google.Chrome",
                                   isActive: false, isRegular: true)
        let resolution = TargetPolicy.resolve(app: "Google Chrome", pid: 0,
                                              runningApps: [other, active], frontmost: safari)
        assertAmbiguous(resolution, pids: [101, 202])
    }

    func testAppOnlyAmbiguousCandidatesSortDeterministicallyAcrossAllFields() {
        let third = RunningAppInfo(pid: 300, localizedName: "Notes",
                                   bundleIdentifier: "com.apple.Notes",
                                   isActive: false, isRegular: true)
        let second = RunningAppInfo(pid: 200, localizedName: "Notes",
                                    bundleIdentifier: "com.apple.Notes",
                                    isActive: true, isRegular: false)
        let first = RunningAppInfo(pid: 100, localizedName: "Notes",
                                   bundleIdentifier: "com.apple.Notes",
                                   isActive: true, isRegular: true)
        let resolution = TargetPolicy.resolve(app: "Notes", pid: 0,
                                              runningApps: [third, second, first], frontmost: nil)
        assertAmbiguous(resolution, pids: [100, 200, 300])
    }

    func testAppOnlyAmbiguousByLocalizedNameWhenBundlesDiffer() {
        let one = RunningAppInfo(pid: 10, localizedName: "Notes",
                                 bundleIdentifier: "com.example.notes.one",
                                 isActive: false, isRegular: true)
        let two = RunningAppInfo(pid: 20, localizedName: "Notes",
                                 bundleIdentifier: "com.example.notes.two",
                                 isActive: false, isRegular: true)
        let resolution = TargetPolicy.resolve(app: "notes", pid: 0,
                                              runningApps: [one, two], frontmost: nil)
        assertAmbiguous(resolution, pids: [10, 20])
    }

    func testAppOnlyDuplicateSamePIDRecordsMergeIntoResolvedTarget() {
        let first = RunningAppInfo(pid: 101, localizedName: nil,
                                   bundleIdentifier: "com.apple.TextEdit",
                                   isActive: false, isRegular: false)
        let second = RunningAppInfo(pid: 101, localizedName: "TextEdit",
                                    bundleIdentifier: "com.apple.TextEdit",
                                    isActive: true, isRegular: true)
        let resolution = TargetPolicy.resolve(app: "TextEdit", pid: 0,
                                              runningApps: [first, second], frontmost: nil)
        assertResolved(resolution, app: "TextEdit", pid: 101)
    }

    func testAppOnlyDuplicateSamePIDRecordsWithAnotherPIDRemainAmbiguous() {
        let first = RunningAppInfo(pid: 501, localizedName: "Google Chrome",
                                   bundleIdentifier: "com.google.Chrome",
                                   isActive: false, isRegular: false)
        let duplicate = RunningAppInfo(pid: 501, localizedName: "Google Chrome",
                                       bundleIdentifier: "com.google.Chrome",
                                       isActive: true, isRegular: true)
        let otherPID = RunningAppInfo(pid: 502, localizedName: "Google Chrome",
                                      bundleIdentifier: "com.google.Chrome",
                                      isActive: false, isRegular: true)
        let single = TargetPolicy.resolve(app: "Google Chrome", pid: 0,
                                          runningApps: [first, duplicate], frontmost: nil)
        assertResolved(single, app: "Google Chrome", pid: 501)
        let ambiguous = TargetPolicy.resolve(app: "Google Chrome", pid: 0,
                                             runningApps: [first, duplicate, otherPID],
                                             frontmost: nil)
        assertAmbiguous(ambiguous, pids: [501, 502])
    }

    func testAppOnlyDuplicateSamePIDMergeOrsFlagsAndKeepsFirstNonEmptyNames() {
        let first = RunningAppInfo(pid: 601, localizedName: nil, bundleIdentifier: "com.google.Chrome",
                                   isActive: false, isRegular: false)
        let named = RunningAppInfo(pid: 601, localizedName: "Google Chrome",
                                   bundleIdentifier: "com.google.Chrome",
                                   isActive: true, isRegular: false)
        let regular = RunningAppInfo(pid: 601, localizedName: "Other Name",
                                     bundleIdentifier: "com.google.Chrome",
                                     isActive: false, isRegular: true)
        let single = TargetPolicy.resolve(app: "com.google.chrome", pid: 0,
                                          runningApps: [first, named, regular], frontmost: nil)
        assertResolved(single, app: "Google Chrome", pid: 601)

        let otherPID = RunningAppInfo(pid: 602, localizedName: "Google Chrome",
                                      bundleIdentifier: "com.google.Chrome",
                                      isActive: false, isRegular: true)
        let ambiguous = TargetPolicy.resolve(app: "com.google.chrome", pid: 0,
                                             runningApps: [first, named, regular, otherPID],
                                             frontmost: nil)
        guard case .ambiguous(let candidates, _) = ambiguous else {
            XCTFail("expected ambiguous, got \(ambiguous)")
            return
        }
        XCTAssertEqual(candidates.map(\.pid), [601, 602])
        XCTAssertEqual(candidates[0].localizedName, "Google Chrome")
        XCTAssertEqual(candidates[0].bundleIdentifier, "com.google.Chrome")
        XCTAssertTrue(candidates[0].isActive)
        XCTAssertTrue(candidates[0].isRegular)
        XCTAssertFalse(candidates[1].isActive)
        XCTAssertTrue(candidates[1].isRegular)
    }

    func testAppOnlyProtectedCandidateFailsClosedBeforeAmbiguityWithoutLeakingPIDs() {
        let ordinary = RunningAppInfo(pid: 801, localizedName: "Vault",
                                      bundleIdentifier: "com.example.vault",
                                      isActive: true, isRegular: true)
        let protected = RunningAppInfo(pid: 802, localizedName: "System Settings",
                                       bundleIdentifier: "com.example.vault",
                                       isActive: false, isRegular: true)
        let resolution = TargetPolicy.resolve(app: "com.example.vault", pid: 0,
                                              runningApps: [ordinary, protected], frontmost: nil)
        assertProtected(resolution)
        if case .protected(let reason) = resolution {
            XCTAssertEqual(reason, "protected app")
            XCTAssertFalse(reason.contains("801"))
            XCTAssertFalse(reason.contains("802"))
            XCTAssertFalse(reason.contains("pid="))
        } else {
            XCTFail("expected protected, got \(resolution)")
        }
    }

    func testAppOnlyProtectedBundleCandidateFailsClosedBeforeAmbiguity() {
        let ordinary = RunningAppInfo(pid: 811, localizedName: "Vault",
                                      bundleIdentifier: "com.example.vault2",
                                      isActive: true, isRegular: true)
        let protected = RunningAppInfo(pid: 812, localizedName: "Vault",
                                       bundleIdentifier: "com.apple.systempreferences",
                                       isActive: false, isRegular: true)
        let resolution = TargetPolicy.resolve(app: "Vault", pid: 0,
                                              runningApps: [ordinary, protected], frontmost: nil)
        assertProtected(resolution)
    }

    func testAppOnlyAmbiguousExcludesTerminatedMatches() {
        let one = RunningAppInfo(pid: 10, localizedName: "Notes",
                                 bundleIdentifier: "com.apple.Notes",
                                 isActive: false, isRegular: true)
        let two = RunningAppInfo(pid: 20, localizedName: "Notes",
                                 bundleIdentifier: "com.apple.Notes",
                                 isActive: false, isRegular: true)
        let dead = RunningAppInfo(pid: 30, localizedName: "Notes",
                                  bundleIdentifier: "com.apple.Notes",
                                  isActive: true, isRegular: true, isTerminated: true)
        let resolution = TargetPolicy.resolve(app: "Notes", pid: 0,
                                              runningApps: [dead, one, two], frontmost: nil)
        assertAmbiguous(resolution, pids: [10, 20])
    }

    func testAppOnlyAmbiguousReasonEscapesNonASCIIAsPureASCII() {
        let one = RunningAppInfo(pid: 701, localizedName: "Caf\u{00E9}",
                                 bundleIdentifier: "com.example.cafe",
                                 isActive: false, isRegular: true)
        let two = RunningAppInfo(pid: 702, localizedName: "Caf\u{00E9}",
                                 bundleIdentifier: "com.example.cafe",
                                 isActive: false, isRegular: true)
        let resolution = TargetPolicy.resolve(app: "com.example.cafe", pid: 0,
                                              runningApps: [one, two], frontmost: nil)
        guard case .ambiguous(let candidates, let reason) = resolution else {
            XCTFail("expected ambiguous, got \(resolution)")
            return
        }
        XCTAssertEqual(candidates.map(\.pid), [701, 702])
        XCTAssertTrue(reason.allSatisfy { $0.isASCII }, "reason is not pure ASCII: \(reason)")
        XCTAssertTrue(reason.contains("\\u00E9"), "missing unicode escape in \(reason)")
    }

    func testAppOnlyIgnoresNonPositivePidEntries() {
        let invalid = RunningAppInfo(pid: 0, localizedName: "TextEdit",
                                     bundleIdentifier: "com.apple.TextEdit",
                                     isActive: true, isRegular: true)
        let valid = RunningAppInfo(pid: 12, localizedName: "TextEdit",
                                   bundleIdentifier: "com.apple.TextEdit",
                                   isActive: false, isRegular: true)
        let resolution = TargetPolicy.resolve(app: "TextEdit", pid: 0,
                                              runningApps: [invalid, valid], frontmost: nil)
        assertResolved(resolution, app: "TextEdit", pid: 12)
        let onlyInvalid = TargetPolicy.resolve(app: "TextEdit", pid: 0,
                                               runningApps: [invalid], frontmost: safari)
        assertNotFound(onlyInvalid)
    }

    // MARK: Frontmost target

    func testEmptyTargetResolvesFrontmost() {
        let resolution = TargetPolicy.resolve(app: nil, pid: 0,
                                              runningApps: apps, frontmost: safari)
        assertResolved(resolution, app: "Safari", pid: 202)
    }

    func testWhitespaceAppResolvesFrontmost() {
        let resolution = TargetPolicy.resolve(app: "   ", pid: 0,
                                              runningApps: apps, frontmost: safari)
        assertResolved(resolution, app: "Safari", pid: 202)
    }

    func testFrontmostNilFailsClosed() {
        let resolution = TargetPolicy.resolve(app: nil, pid: 0,
                                              runningApps: apps, frontmost: nil)
        assertNotFound(resolution)
    }

    func testFrontmostNonPositivePidFailsClosed() {
        let zero = RunningAppInfo(pid: 0, localizedName: "Safari",
                                  bundleIdentifier: "com.apple.Safari",
                                  isActive: true, isRegular: true)
        let negative = RunningAppInfo(pid: -5, localizedName: "Safari",
                                      bundleIdentifier: "com.apple.Safari",
                                      isActive: true, isRegular: true)
        assertNotFound(TargetPolicy.resolve(app: nil, pid: 0,
                                            runningApps: apps, frontmost: zero))
        assertNotFound(TargetPolicy.resolve(app: nil, pid: 0,
                                            runningApps: apps, frontmost: negative))
    }

    func testFrontmostProtectedLocalizedNameRefused() {
        let resolution = TargetPolicy.resolve(app: nil, pid: 0,
                                              runningApps: apps, frontmost: settings)
        assertProtected(resolution)
    }

    func testFrontmostProtectedBundleIdentifierRefused() {
        let vault = RunningAppInfo(pid: 808, localizedName: "Vault",
                                   bundleIdentifier: "com.apple.systempreferences",
                                   isActive: true, isRegular: true)
        let resolution = TargetPolicy.resolve(app: nil, pid: 0,
                                              runningApps: apps, frontmost: vault)
        assertProtected(resolution)
    }

    func testFrontmostWithoutNamesResolvesEmptyApp() {
        let nameless = RunningAppInfo(pid: 700, localizedName: nil,
                                      bundleIdentifier: nil,
                                      isActive: true, isRegular: true)
        let resolution = TargetPolicy.resolve(app: nil, pid: 0,
                                              runningApps: apps, frontmost: nameless)
        assertResolved(resolution, app: "", pid: 700)
    }

    // MARK: Terminated processes

    func testRunningAppInfoDefaultsToNotTerminated() {
        XCTAssertFalse(textEdit.isTerminated)
        XCTAssertFalse(RunningAppInfo(pid: 1).isTerminated)
    }

    func testExplicitPidTerminatedAppFailsClosed() {
        let terminating = RunningAppInfo(pid: 909, localizedName: "TextEdit",
                                         bundleIdentifier: "com.apple.TextEdit",
                                         isActive: true, isRegular: true, isTerminated: true)
        let resolution = TargetPolicy.resolve(app: "TextEdit", pid: 909,
                                              runningApps: [terminating, textEdit], frontmost: safari)
        assertNotFound(resolution)
    }

    func testExplicitPidTerminatedProtectedAppFailsClosedAsNotFound() {
        let terminating = RunningAppInfo(pid: 910, localizedName: "System Settings",
                                         bundleIdentifier: "com.apple.systempreferences",
                                         isActive: true, isRegular: true, isTerminated: true)
        let resolution = TargetPolicy.resolve(app: nil, pid: 910,
                                              runningApps: [terminating], frontmost: safari)
        assertNotFound(resolution)
    }

    func testAppOnlyTerminatedAppFailsClosedWithoutMatchOrFrontmostFallback() {
        let terminating = RunningAppInfo(pid: 911, localizedName: "Notes",
                                         bundleIdentifier: "com.apple.Notes",
                                         isActive: true, isRegular: true, isTerminated: true)
        let byName = TargetPolicy.resolve(app: "Notes", pid: 0,
                                          runningApps: [terminating], frontmost: safari)
        assertNotFound(byName)
        let byBundle = TargetPolicy.resolve(app: "com.apple.Notes", pid: 0,
                                            runningApps: [terminating], frontmost: safari)
        assertNotFound(byBundle)
    }

    func testAppOnlyTerminatedEntryIsIgnoredInFavorOfLiveMatch() {
        let terminating = RunningAppInfo(pid: 912, localizedName: "Notes",
                                         bundleIdentifier: "com.apple.Notes",
                                         isActive: true, isRegular: true, isTerminated: true)
        let live = RunningAppInfo(pid: 913, localizedName: "Notes",
                                  bundleIdentifier: "com.apple.Notes",
                                  isActive: false, isRegular: true)
        let resolution = TargetPolicy.resolve(app: "Notes", pid: 0,
                                              runningApps: [terminating, live], frontmost: safari)
        assertResolved(resolution, app: "Notes", pid: 913)
    }

    func testFrontmostTerminatedAppFailsClosed() {
        let terminating = RunningAppInfo(pid: 914, localizedName: "Safari",
                                         bundleIdentifier: "com.apple.Safari",
                                         isActive: true, isRegular: true, isTerminated: true)
        assertNotFound(TargetPolicy.resolve(app: nil, pid: 0,
                                            runningApps: apps, frontmost: terminating))
        assertNotFound(TargetPolicy.resolve(app: "   ", pid: 0,
                                            runningApps: apps, frontmost: terminating))
    }

    // MARK: Refusal codes

    func testRefusalCodesAreReservedPerOutcome() {
        XCTAssertNil(TargetPolicy.Resolution.resolved(app: "TextEdit", pid: 1).refusalCode)
        XCTAssertEqual(TargetPolicy.Resolution.protected(reason: "protected app").refusalCode,
                       "protected_app")
        XCTAssertEqual(TargetPolicy.Resolution.notFound(reason: "missing").refusalCode,
                       "target_not_found")
        XCTAssertEqual(TargetPolicy.Resolution.ambiguous(candidates: [], reason: "several").refusalCode,
                       "ambiguous_target")
        XCTAssertNotEqual(TargetPolicy.targetNotFoundCode, InputArbiter.Code.protectedApp.rawValue)
        XCTAssertNotEqual(TargetPolicy.ambiguousTargetCode, InputArbiter.Code.protectedApp.rawValue)
        XCTAssertNotEqual(TargetPolicy.ambiguousTargetCode, TargetPolicy.targetNotFoundCode)
    }
}
