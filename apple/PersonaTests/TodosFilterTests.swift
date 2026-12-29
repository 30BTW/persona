import Foundation
import Testing
@testable import Persona

/// Where the owner is in To-dos (#10465): each place's list is put back where it last rested, written only from an
/// active scene; a page that still draws today's list is known until it is gone, so the drawer's number follows it.
@MainActor
struct TodoWorkspaceTests {
    @Test func whereAListRestedIsKeptFromAnActiveSceneOnly() {
        let scene = TodoSceneFlag()
        let workspace = TodoWorkspace(active: { scene.active })
        workspace.rested("all", at: "/t05", shown: true)
        #expect(workspace.scrolled(in: "all") == "/t05")
        workspace.rested("all", at: "/t11", shown: false)
        scene.active = false
        workspace.rested("all", at: "/t11", shown: true)
        #expect(workspace.scrolled(in: "all") == "/t05", "a tree on its way out, or a scene going away, moves nothing")
    }

    @Test func aPageOnTodaysListIsKnownUntilItIsGone() {
        let workspace = TodoWorkspace(active: { true })
        let a = UUID(), b = UUID()
        workspace.todayPage(a, open: true)
        workspace.todayPage(b, open: true)
        workspace.todayPage(a, open: false)
        #expect(workspace.holdsToday)
        workspace.todayPage(b, open: false)
        #expect(!workspace.holdsToday)
    }
}

/// Whether the test's scene is active, as the workspace asks it.
@MainActor private final class TodoSceneFlag {
    var active = true
}
