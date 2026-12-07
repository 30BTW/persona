#if os(iOS)
import SwiftUI

/// Read-only catalog while the repository editor is being built.
struct RepositoriesCatalogPage: View {
    @State private var model = RepositoriesModel()

    var body: some View {
        SettingsForm {
            if let error = model.loadError {
                Section {
                    EmptyStateView(symbol: Theme.Icon.gitRepository, title: String(localized: "Couldn't Load Repositories"),
                                   message: error, action: (String(localized: "Try Again"), { Task { await model.load() } }))
                }
            }
            if let repositories = model.repositories {
                Section {
                    if repositories.isEmpty && model.loadError == nil {
                        Text("No Repositories Yet")
                    }
                    ForEach(repositories) { repository in
                        Text(repository.title)
                    }
                }
            } else if model.isLoading {
                Section { ProgressView("Loading…") }
            }
        }
        .themedPage()
        .detailTitle(String(localized: "Repositories"))
        .task { await model.load() }
        .refreshable { await model.load() }
    }
}
#endif
