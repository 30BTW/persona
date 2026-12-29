import PersonaModuleAPI
import PersonaWire
import Testing

@testable import PersonaModuleAPI

/// The #45619 Apple registry-final controls keep their shipped position until the owner chooses a
/// visibility. The same four states are checked for every newly managed iOS entry.
struct AppleRegistryFinalPlacementsTests {
    private struct Case {
        let region: SecondaryPlacementRegion
        let action: any SecondaryPlacementAction
        let native: UIPlacementVisibility
    }

    private let cases: [Case] = [
        .init(region: .headerActions, action: HeaderActionPlacement.screen, native: .more),
        .init(region: .headerOverflow, action: HeaderOverflowPlacement.panelRemoveTask, native: .more),
        .init(region: .headerOverflow, action: HeaderOverflowPlacement.botmuxDisplayMode, native: .more),
        .init(region: .conversationChrome, action: ConversationChromePlacement.goalBar, native: .pinned),
        .init(region: .sidebarFooter, action: SidebarFooterPlacement.newSpace, native: .pinned),
    ]

    private func projection(
        _ testCase: Case,
        scope: AppleUIPlacementScope,
        overrides: [UIPlacementBucket] = [],
        baselineScope: UIPlacementScope = .init("global"),
        baselineHosts: [String] = ["ios"],
        baselineVisibility: UIPlacementVisibility = .hidden
    ) throws -> UIPlacementProjection {
        let region = try #require(SecondaryPlacementRegion.registrations(on: scope).first {
            $0.id == testCase.region.id
        })
        let baseline = UIPlacementBucket(
            scope: baselineScope,
            regionId: region.id,
            entries: [UIPlacementEntry(
                id: testCase.action.id,
                binding: .init(hosts: baselineHosts),
                visibility: baselineVisibility
            )]
        )
        return UIPlacementProjection(
            layout: .init(baseline: [baseline], overrides: overrides),
            recommendation: .init(baseline: [baseline]),
            scope: scope,
            region: region
        )
    }

    @Test func shippedNativePositionsAreThePreAdoptionMounts() {
        #expect(HeaderActionPlacement.screen.nativeVisibility == .more)
        #expect(HeaderOverflowPlacement.panelRemoveTask.nativeVisibility == .more)
        #expect(HeaderOverflowPlacement.botmuxDisplayMode.nativeVisibility == .more)
        #expect(ConversationChromePlacement.goalBar.nativeVisibility == .pinned)
        #expect(SidebarFooterPlacement.newSpace.nativeVisibility == .pinned)
    }

    @Test(arguments: [AppleUIPlacementScope.iPhone, .iPad])
    func everyNewIOSEntryKeepsNativeVisibilityUntilChosen(_ scope: AppleUIPlacementScope) throws {
        for testCase in cases {
            #expect(testCase.action.defaultVisibility == .hidden)
            #expect(testCase.action.visibility(in: nil, native: testCase.native) != .hidden)

            let adoptedHidden = try projection(testCase, scope: scope)
            #expect(testCase.action.visibility(in: adoptedHidden, native: testCase.native) == testCase.native)

            let hiddenBucket = UIPlacementBucket(
                scope: .init(scope.rawValue),
                regionId: testCase.region.id,
                entries: [.init(id: testCase.action.id, visibility: .hidden)]
            )
            let hidden = try projection(testCase, scope: scope, overrides: [hiddenBucket])
            #expect(testCase.action.visibility(in: hidden, native: testCase.native) == .hidden)

            let restored = try projection(testCase, scope: scope)
            #expect(testCase.action.visibility(in: restored, native: testCase.native) == testCase.native)

            let webOnly = UIPlacementBucket(
                scope: .init("web:regular"),
                regionId: testCase.region.id,
                entries: [.init(id: testCase.action.id, binding: .init(hosts: ["web"]), visibility: .hidden)]
            )
            let otherPlatform = try projection(
                testCase,
                scope: scope,
                overrides: [webOnly],
                baselineScope: .init("web:regular"),
                baselineHosts: ["web"]
            )
            #expect(testCase.action.visibility(in: otherPlatform, native: testCase.native) == testCase.native)
        }
    }
}
