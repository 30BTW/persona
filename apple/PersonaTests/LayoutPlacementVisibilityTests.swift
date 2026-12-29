import Foundation
import PersonaWire
import Testing
@testable import Persona

struct LayoutPlacementVisibilityTests {
    @Test func adoptedHiddenBaselineWithoutDeviceChoiceShowsNativePosition() {
        let value = LayoutPlacementRow.displayVisibility(
            nativePosition: .more,
            hasOverride: false,
            showsDeviceChoice: false,
            editorVisibility: .hidden,
            defaultVisibility: .hidden
        )
        #expect(value == .more)
    }

    @Test func explicitDeviceChoiceWinsOverNativePosition() {
        let value = LayoutPlacementRow.displayVisibility(
            nativePosition: .more,
            hasOverride: true,
            showsDeviceChoice: false,
            editorVisibility: .hidden,
            defaultVisibility: .hidden
        )
        #expect(value == .hidden)
    }

    @Test func ordinaryRowsKeepEditorOrDefaultValue() {
        let value = LayoutPlacementRow.displayVisibility(
            nativePosition: nil,
            hasOverride: false,
            showsDeviceChoice: false,
            editorVisibility: .pinned,
            defaultVisibility: .more
        )
        #expect(value == .pinned)
    }
}
