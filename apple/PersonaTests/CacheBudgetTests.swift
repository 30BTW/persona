import Foundation
import Testing
@testable import Persona

struct CacheBudgetTests {
    /// A folder with `count` files of `kb` KiB each, the first the oldest.
    private func folder(count: Int, kb: Int) throws -> (URL, [URL]) {
        let dir = FileManager.default.temporaryDirectory.appendingPathComponent(UUID().uuidString, isDirectory: true)
        try FileManager.default.createDirectory(at: dir, withIntermediateDirectories: true)
        var files: [URL] = []
        for i in 0..<count {
            let f = dir.appending(path: "f\(i)")
            try Data(repeating: UInt8(i), count: kb << 10).write(to: f)
            let date = Date(timeIntervalSince1970: 1_000_000 + Double(i) * 60)
            try FileManager.default.setAttributes([.modificationDate: date], ofItemAtPath: f.path)
            files.append(f)
        }
        return (dir, files)
    }

    private func left(_ files: [URL]) -> [Int] {
        files.indices.filter { FileManager.default.fileExists(atPath: files[$0].path) }
    }

    @Test func underTheLimitNothingIsRemoved() throws {
        let (dir, files) = try folder(count: 4, kb: 64)
        defer { try? FileManager.default.removeItem(at: dir) }
        let total = StorageUsage.size(of: dir)
        #expect(CacheBudget.trim(dir, limit: total, target: 0) == 0)
        #expect(left(files) == [0, 1, 2, 3])
    }

    @Test func overTheLimitTheOldestGoUntilTheTargetIsMet() throws {
        let (dir, files) = try folder(count: 10, kb: 64)
        defer { try? FileManager.default.removeItem(at: dir) }
        let one = StorageUsage.size(of: files[0])
        let total = StorageUsage.size(of: dir)
        let removed = CacheBudget.trim(dir, limit: total - 1, target: one * 6)
        #expect(left(files) == [4, 5, 6, 7, 8, 9]) // the four oldest went, the newest six fit the target
        #expect(removed == one * 4)
        #expect(StorageUsage.size(of: dir) <= one * 6)
    }

    @Test func aMissingFolderIsNotAnError() {
        let dir = FileManager.default.temporaryDirectory.appendingPathComponent(UUID().uuidString, isDirectory: true)
        #expect(CacheBudget.trim(dir, limit: 0, target: 0) == 0)
    }

    @Test func budgetsLeaveRoomBetweenLimitAndTarget() {
        for f in CacheBudget.folders { #expect(f.target < f.limit) }
        #expect(CacheBudget.webLimit > 0)
        let t0 = Date(timeIntervalSince1970: 1_000_000)
        #expect(CacheBudget.shouldTrim(last: nil, now: t0, minInterval: CacheBudget.defaultInterval))
        #expect(!CacheBudget.shouldTrim(last: t0, now: t0.addingTimeInterval(60), minInterval: CacheBudget.defaultInterval))
        #expect(CacheBudget.shouldTrim(last: t0, now: t0.addingTimeInterval(CacheBudget.defaultInterval), minInterval: CacheBudget.defaultInterval))
    }

    @Test func thumbnailAndMarkdownCachesHaveExplicitDiskBudgets() {
        let byName = Dictionary(uniqueKeysWithValues: CacheBudget.folders.map { ($0.name, $0) })
        #expect(byName["file-thumbnails"]?.limit == 100 << 20)
        #expect(byName["file-thumbnails"]?.target == 75 << 20)
        #expect(byName["markdown-render"]?.limit == 50 << 20)
        #expect(byName["markdown-render"]?.target == 35 << 20)
    }

    @Test func trimExpiredLarkTempRemovesOnlyStaleLarkEntries() throws {
        let root = FileManager.default.temporaryDirectory.appendingPathComponent(UUID().uuidString, isDirectory: true)
        try FileManager.default.createDirectory(at: root, withIntermediateDirectories: true)
        defer { try? FileManager.default.removeItem(at: root) }

        let now = Date(timeIntervalSince1970: 2_000_000)
        let staleDate = now.addingTimeInterval(-(CacheBudget.larkTempMaxAge + 60))
        let freshDate = now.addingTimeInterval(-60)

        let staleDir = root.appending(path: "lark-stale", directoryHint: .isDirectory)
        let staleFile = staleDir.appending(path: "doc.pdf")
        try FileManager.default.createDirectory(at: staleDir, withIntermediateDirectories: true)
        try Data(repeating: 1, count: 16 << 10).write(to: staleFile)
        try FileManager.default.setAttributes([.modificationDate: staleDate], ofItemAtPath: staleFile.path)
        try FileManager.default.setAttributes([.modificationDate: staleDate], ofItemAtPath: staleDir.path)

        let freshChildDir = root.appending(path: "lark-fresh-child", directoryHint: .isDirectory)
        let freshChildFile = freshChildDir.appending(path: "report.pdf")
        try FileManager.default.createDirectory(at: freshChildDir, withIntermediateDirectories: true)
        try Data(repeating: 2, count: 16 << 10).write(to: freshChildFile)
        try FileManager.default.setAttributes([.modificationDate: freshDate], ofItemAtPath: freshChildFile.path)
        try FileManager.default.setAttributes([.modificationDate: staleDate], ofItemAtPath: freshChildDir.path)

        let freshDir = root.appending(path: "lark-fresh", directoryHint: .isDirectory)
        let freshFile = freshDir.appending(path: "notes.txt")
        try FileManager.default.createDirectory(at: freshDir, withIntermediateDirectories: true)
        try Data(repeating: 3, count: 8 << 10).write(to: freshFile)
        try FileManager.default.setAttributes([.modificationDate: freshDate], ofItemAtPath: freshFile.path)
        try FileManager.default.setAttributes([.modificationDate: freshDate], ofItemAtPath: freshDir.path)

        let unrelatedDir = root.appending(path: "other-temp", directoryHint: .isDirectory)
        let unrelatedFile = unrelatedDir.appending(path: "keep.bin")
        try FileManager.default.createDirectory(at: unrelatedDir, withIntermediateDirectories: true)
        try Data(repeating: 4, count: 8 << 10).write(to: unrelatedFile)
        try FileManager.default.setAttributes([.modificationDate: staleDate], ofItemAtPath: unrelatedFile.path)
        try FileManager.default.setAttributes([.modificationDate: staleDate], ofItemAtPath: unrelatedDir.path)

        let expectedRemoved = StorageUsage.size(of: staleDir)
        let removed = CacheBudget.trimExpiredLarkTemp(in: root, now: now)
        #expect(removed == expectedRemoved)
        #expect(!FileManager.default.fileExists(atPath: staleDir.path))
        #expect(FileManager.default.fileExists(atPath: freshChildDir.path))
        #expect(FileManager.default.fileExists(atPath: freshDir.path))
        #expect(FileManager.default.fileExists(atPath: unrelatedDir.path))
    }
}
