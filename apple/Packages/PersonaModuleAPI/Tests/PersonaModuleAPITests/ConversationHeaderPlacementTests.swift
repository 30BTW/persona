import PersonaModuleAPI
import PersonaWire
import Testing

struct ConversationHeaderPlacementTests {
    @Test func anUnacceptedLayoutUsesTheExistingNativePlacement() {
        let terminal = ConversationHeaderPlacement.terminal
        #expect(terminal.visibility(in: nil, on: .iPhone) == .more)
        #expect(terminal.visibility(in: nil, on: .iPad) == .more)
        #expect(terminal.visibility(in: nil, on: .mac) == .pinned)
    }

    @Test func onlyAcceptedVisibilityCanHideTheRegisteredTerminal() throws {
        let action = ConversationHeaderPlacement.terminal
        let region = ConversationHeaderPlacement.region
        let id = UIPlacementID(action.rawValue)
        let binding = UIPlacementBinding(hosts: ["ios", "macos"])
        let recommended = UIPlacementBucket(scope: UIPlacementScope("global"), regionId: region.id,
                                           entries: [UIPlacementEntry(id: id, binding: binding, visibility: .more)])
        let recommendation = UIPlacementRecommendation(baseline: [recommended])
        let hidden = UIPlacementBucket(scope: UIPlacementScope("ios:regular"), regionId: region.id,
                                      entries: [UIPlacementEntry(id: id, visibility: .hidden)])
        func shows(_ layout: UIPlacementLayout, _ scope: AppleUIPlacementScope) -> Bool {
            action.shows(in: UIPlacementProjection(layout: layout, recommendation: recommendation, scope: scope, region: region))
        }

        #expect(action.shows(in: nil))
        for scope in AppleUIPlacementScope.allCases {
            #expect(shows(UIPlacementLayout(), scope))
            #expect(shows(UIPlacementLayout(baseline: [recommended]), scope))
        }
        let changed = UIPlacementLayout(baseline: [recommended], overrides: [hidden])
        #expect(shows(changed, .iPhone))
        #expect(!shows(changed, .iPad))
        #expect(shows(changed, .mac))
    }
}
