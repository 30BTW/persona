import Testing
import UIKit
@testable import Persona

@MainActor struct MessageMenuCopyTests {
    @Test func copyingWritesTheTextAndReplacesTheConfirmation() throws {
        let board = UIPasteboard.withUniqueName()
        defer { UIPasteboard.remove(withName: board.name) }
        let menu = MessageMenu()
        defer { menu.clearCopyToast() }

        menu.copy("A sample reply.", to: board)
        #expect(board.string == "A sample reply.")
        let first = try #require(menu.copyToast)
        #expect(first.message == String(localized: "Copied to clipboard"))
        #expect(first.style == .success)
        #expect(ToastCapsule.shown(first) == .milliseconds(1_200))

        menu.copy("sample", to: board)
        #expect(board.string == "sample")
        let second = try #require(menu.copyToast)
        #expect(second.id != first.id)

        menu.clearCopyToast()
        #expect(menu.copyToast == nil)
    }
}
