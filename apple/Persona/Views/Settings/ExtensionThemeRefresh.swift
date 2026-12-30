import SwiftUI

/// Theme contributions refresh only in the foreground: on coming back and then once stale (`ExtensionDeclarations`). Once a contribution is disabled remotely the chosen theme goes back to the default, and a network failure keeps the offline colors.
private struct ExtensionThemeRefresh: ViewModifier {
    @Environment(AppModel.self) private var app
    @Environment(\.scenePhase) private var phase

    nonisolated private struct Source: Hashable, Sendable {
        var group: String
        var hub: String?
        var features: Set<String>
        var active: Bool
    }

    func body(content: Content) -> some View {
        content.tabActiveTask(id: Source(group: app.hub?.group ?? "", hub: app.api?.config.url.absoluteString,
                                         features: app.hubFeatures, active: phase == .active)) {
            guard phase == .active, !app.hubFeatures.isEmpty else { return }
            var asked = ExtensionDeclarations.stamp()
            var read = await ExtensionThemesModel.shared.refresh(api: app.api) ? asked : nil
            guard app.hubFeatures.contains("extensions") else { return }
            // Read again only once the copy is stale (`ExtensionDeclarations`, #41159), or the last read got no answer:
            // looked at every minute.
            while !Task.isCancelled {
                try? await Task.sleep(for: .seconds(60))
                guard !Task.isCancelled else { return }
                guard !ExtensionDeclarations.isFresh(read) else { continue }
                asked = ExtensionDeclarations.stamp()
                read = await ExtensionThemesModel.shared.refresh(api: app.api) ? asked : nil
            }
        }
    }
}

extension View {
    func extensionThemes() -> some View { modifier(ExtensionThemeRefresh()) }
}
