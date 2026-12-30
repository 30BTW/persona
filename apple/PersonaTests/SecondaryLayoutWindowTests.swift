import SwiftUI
import Testing
@testable import Persona

@MainActor
struct SecondaryLayoutWindowTests {
    @Test func tasksPageHidesListControlsOnCompactWindow() {
        let regions = SecondaryLayoutWindow.visibleRegions(
            in: .tasks,
            horizontalSizeClass: .compact,
            duoRegularWindow: false
        )
        #expect(!regions.contains(.taskList))
        #expect(regions.contains(.taskBoard))
        #expect(regions.contains(.taskDetail))
        #expect(SecondaryLayoutWindow.visibleRows(
            in: .taskList,
            horizontalSizeClass: .compact,
            duoRegularWindow: false
        ).isEmpty)
    }

    @Test func tasksPageListsListControlsOnRegularWindow() {
        let regions = SecondaryLayoutWindow.visibleRegions(
            in: .tasks,
            horizontalSizeClass: .regular,
            duoRegularWindow: false
        )
        #expect(regions.contains(.taskList))
        let rows = SecondaryLayoutWindow.visibleRows(
            in: .taskList,
            horizontalSizeClass: .regular,
            duoRegularWindow: false
        )
        #expect(Set(rows.map(\.id.rawValue)) == [
            "core/tasks.list-complete",
            "core/tasks.list-delete",
            "core/tasks.list-open",
        ])
    }

    @Test func unfoldedDuoListsListControlsEvenWhenLocalClassIsCompact() {
        let regions = SecondaryLayoutWindow.visibleRegions(
            in: .tasks,
            horizontalSizeClass: .compact,
            duoRegularWindow: true
        )
        #expect(regions.contains(.taskList))
        #expect(!SecondaryLayoutWindow.visibleRows(
            in: .taskList,
            horizontalSizeClass: .compact,
            duoRegularWindow: true
        ).isEmpty)
    }

    @Test func pagesWithoutRegularOnlyRowsKeepEveryRegion() {
        for page in SecondaryLayoutPage.allCases where page != .tasks {
            let compact = SecondaryLayoutWindow.visibleRegions(
                in: page,
                horizontalSizeClass: .compact,
                duoRegularWindow: false
            )
            #expect(compact == page.regions, "\(page) lost a region on a compact window")
        }
    }
}
