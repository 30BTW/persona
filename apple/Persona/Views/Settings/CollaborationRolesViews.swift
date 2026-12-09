import PersonaWire
import SwiftUI

/// The role catalog belongs to the current assistant and is only mounted while the Labs trial is on.
struct CollaborationRolesSection: View {
    var roles: ModelRolesModel
    var providers: [ModelProvider]
    var onChanged: () async -> Void

    @Environment(AppModel.self) private var app
    @State private var rows: [CollaborationRoleRow] = []
    @State private var editing: CollaborationRoleEditSession?

    private var requestScope: AssistantSettingsRequestScope {
        AssistantSettingsRequestScope(group: app.hub?.group ?? "", manager: app.assistantManagerID ?? app.assistantConfig?.manager)
    }

    var body: some View {
        Section {
            if roles.catalog != nil {
                ForEach(rows) { row in
                    Button {
                        edit(row.id)
                    } label: {
                        roleLabel(row)
                    }
                    .buttonStyle(.plain)
                    .disabled(roles.isWriting)
                    .accessibilityIdentifier("collaboration-role-\(row.id)")
                }
                Button {
                    edit(nil)
                } label: {
                    Label("Add role", systemImage: Theme.Icon.add).lineLimit(1)
                }
                .disabled(!roles.canAdd || roles.isWriting)
                .accessibilityIdentifier("collaboration-role-add")
            }
            if let error = roles.error {
                LoadProblem(text: error)
                Button("Retry [Components b8784c]") {
                    Task { await roles.load(force: true) }
                }
                .lineLimit(1)
                .disabled(roles.isLoading || roles.isWriting)
            } else if roles.catalog == nil {
                ProgressView().frame(maxWidth: .infinity)
            }
        } header: {
            Text("Collaboration roles (@role)")
        } footer: {
            if roles.catalog?.canAdd == false {
                Text("Up to \(ModelRole.customLimit) custom roles. The built-in @supervise role has its own slot.")
            }
        }
        .task(id: requestScope) { await roles.load() }
        .onChange(of: requestScope) { _, _ in editing = nil }
        .onChange(of: roles.catalog, initial: true) { _, _ in updateRows() }
        .onChange(of: providers) { _, _ in updateRows() }
        .sheet(item: $editing) { session in
            CollaborationRoleEditor(
                session: session,
                roles: roles,
                providers: providers,
                api: requestScope.api(app),
                onClose: { editing = nil },
                onChanged: {
                    editing = nil
                    await onChanged()
                }
            )
        }
    }

    private func updateRows() {
        rows = roles.catalog.map { catalog in
            catalog.roles
                .map { CollaborationRoleRow(id: $0.key, role: $0.value, providers: providers) }
                .sorted { lhs, rhs in
                    lhs.builtIn == rhs.builtIn ? lhs.id < rhs.id : lhs.builtIn
                }
        } ?? []
    }

    private func edit(_ id: String?) {
        guard let catalog = roles.catalog, !roles.isWriting else { return }
        let role = id.flatMap { catalog.roles[$0] }
        guard id == nil ? roles.canAdd : role != nil else { return }
        roles.clearWriteError()
        editing = CollaborationRoleEditSession(
            originalID: id,
            role: role,
            revision: catalog.revision,
            reservedHandles: Set(catalog.roles.keys).union(catalog.roles.values.flatMap(\.aliases))
        )
    }

    private func roleLabel(_ row: CollaborationRoleRow) -> some View {
        HStack(spacing: Theme.Space.m) {
            VStack(alignment: .leading, spacing: Theme.Space.xxs) {
                Text(row.handle).font(Theme.Font.bodyStrong)
                if let name = row.name {
                    Text(name).font(Theme.Font.label)
                }
                if row.builtIn {
                    Text("Built-in · Background supervision")
                        .font(Theme.Font.caption)
                        .foregroundStyle(.secondary)
                }
                if let description = row.description {
                    Text(description).font(Theme.Font.label).foregroundStyle(.secondary).lineLimit(2)
                }
                if !row.modelSummary.isEmpty {
                    Text(row.modelSummary).font(Theme.Font.caption).foregroundStyle(.secondary).lineLimit(2)
                }
            }
            Spacer(minLength: Theme.Space.s)
            ThemedIcon(Theme.Icon.disclosure)
                .font(Theme.Font.caption)
                .foregroundStyle(.tertiary)
                .accessibilityHidden(true)
        }
        .padding(.vertical, Theme.Space.xxs)
        .tapTargetHeight()
        .contentShape(.rect)
        .accessibilityElement(children: .combine)
    }
}

private struct CollaborationRoleRow: Identifiable {
    var id: String
    var handle: String
    var builtIn: Bool
    var name: String?
    var description: String?
    var modelSummary: String

    init(id: String, role: ModelRole, providers: [ModelProvider]) {
        self.id = id
        handle = "@\(id)"
        builtIn = role.isBuiltIn(id: id)
        name = role.displayName == id ? nil : ModelProfilesLogic.trim(role.displayName)
        description = ModelProfilesLogic.trim(role.description)
        let binding = role.primary
        let resolved = role.effectiveResolved
        modelSummary = [
            ModelProfilesLogic.trim(resolved?.providerName)
                ?? ModelProfilesLogic.trim(binding.launcher).map { ModelProfilesLogic.launcherDisplayName($0, providers: providers) },
            ModelProfilesLogic.trim(resolved?.modelName) ?? ModelProfilesLogic.trim(resolved?.model) ?? ModelProfilesLogic.trim(binding.model),
            ModelConfigurationModel.resolvedEffortDisplay(resolved?.effort ?? binding.effort),
            binding.speed.isEmpty || binding.speed == "standard" ? nil : ModelProfilesLogic.tierSpeedLabel(binding.speed),
        ].compactMap { $0 }.joined(separator: " · ")
    }
}

private struct CollaborationRoleEditSession: Identifiable {
    var originalID: String?
    var role: ModelRole?
    var revision: Int64
    var reservedHandles: Set<String>

    var id: String { originalID ?? "" }
    var builtIn: Bool { role?.isBuiltIn(id: id) == true }
}

private struct CollaborationRoleEditor: View {
    let session: CollaborationRoleEditSession
    let roles: ModelRolesModel
    let providers: [ModelProvider]
    let api: APIClient?
    let onClose: () -> Void
    let onChanged: () async -> Void

    @State private var draft: CollaborationRoleDraft
    @State private var fallbacksOpen = false
    @State private var confirmingDelete = false
    @State private var problem: CollaborationRoleDraft.Problem?
    @Environment(\.accessibilityReduceMotion) private var reduceMotion

    init(
        session: CollaborationRoleEditSession, roles: ModelRolesModel, providers: [ModelProvider], api: APIClient?,
        onClose: @escaping () -> Void, onChanged: @escaping () async -> Void
    ) {
        self.session = session
        self.roles = roles
        self.providers = providers
        self.api = api
        self.onClose = onClose
        self.onChanged = onChanged
        _draft = State(initialValue: CollaborationRoleDraft(id: session.originalID, role: session.role))
    }

    private var stale: Bool { roles.catalog?.revision != session.revision }
    private var disabled: Bool { roles.isWriting || stale }

    var body: some View {
        NavigationStack {
            SettingsForm {
                notices
                identityFields
                Section("Usage description") {
                    TextField("When to use this role", text: $draft.description)
                        .accessibilityIdentifier("collaboration-role-description")
                }
                executionFields
                Section("Role instructions (optional)") {
                    TextField("Instructions for this role", text: $draft.prompt, axis: .vertical)
                        .lineLimit(2...5)
                        .accessibilityIdentifier("collaboration-role-prompt")
                }
                if !session.builtIn, session.originalID != nil {
                    Section {
                        Button("Delete role", systemImage: Theme.Icon.delete, role: .destructive) {
                            confirmingDelete = true
                        }
                        .lineLimit(1)
                        .accessibilityIdentifier("collaboration-role-delete")
                    }
                }
            }
            .disabled(disabled)
            .themedPage()
            .detailTitle(session.originalID == nil ? String(localized: "Add role") : String(localized: "Edit role"))
            .navigationBarTitleDisplayMode(.inline)
            .pageToolbar {
                SheetClose(disabled: roles.isWriting, action: onClose)
                SheetConfirm(id: "collaboration-role-save", name: String(localized: "Save"), disabled: disabled, busy: roles.isWriting) {
                    save()
                }
            }
            .accessibleConfirmationDialog(
                "Delete @\(session.id)?",
                isPresented: $confirmingDelete,
                titleVisibility: .visible
            ) {
                Button("Delete role", role: .destructive) { delete() }
            }
        }
        .interactiveDismissDisabled(roles.isWriting)
    }

    @ViewBuilder
    private var notices: some View {
        if let error = stale ? ModelRolesModel.conflictMessage : problem?.text ?? roles.writeError {
            Section { LoadProblem(text: error).accessibilityIdentifier("collaboration-role-error") }
        }
    }

    private var identityFields: some View {
        Section("Role name") {
            TextField("@handle", text: $draft.handle)
                .font(Theme.Font.body.monospaced())
                .textInputAutocapitalization(.never)
                .autocorrectionDisabled()
                .disabled(session.builtIn)
                .accessibilityIdentifier("collaboration-role-handle")
            TextField("Display name (optional)", text: $draft.displayName)
                .accessibilityIdentifier("collaboration-role-display-name")
        }
    }

    private var executionFields: some View {
        Section("Model setup") {
            if session.builtIn {
                Toggle("Follow background supervision defaults", isOn: $draft.inherit)
                    .accessibilityIdentifier("collaboration-role-inherit")
            }
            if !draft.inherit {
                CollaborationRoleBindingFields(
                    candidate: $draft.primary,
                    providers: providers,
                    resolved: session.role?.effectiveResolved,
                    api: api,
                    identifier: "collaboration-role-primary"
                )
                if !draft.fallbacks.isEmpty {
                    DisclosureSection(isExpanded: $fallbacksOpen) {
                        ForEach($draft.fallbacks) { $fallback in
                            if let index = draft.fallbacks.firstIndex(where: { $0.id == fallback.id }) {
                                fallbackHeading(fallback.id, at: index)
                                CollaborationRoleBindingFields(
                                    candidate: $fallback.candidate,
                                    providers: providers,
                                    api: api,
                                    identifier: "collaboration-role-fallback-\(index)"
                                )
                            }
                        }
                    } label: {
                        Text("Fallback models").tapTargetHeight()
                            .accessibilityIdentifier("collaboration-role-fallbacks")
                    }
                    .transaction { if reduceMotion { $0.disablesAnimations = true } }
                }
                Button {
                    draft.fallbacks.append(.init(candidate: ModelExecutionCandidate()))
                    fallbacksOpen = true
                } label: {
                    Label("Add fallback", systemImage: Theme.Icon.add).lineLimit(1)
                }
                .disabled(draft.fallbacks.count >= CollaborationRoleDraft.maxFallbacks)
                .accessibilityIdentifier("collaboration-role-add-fallback")
            }
        }
    }

    private func fallbackHeading(_ id: UUID, at index: Int) -> some View {
        HStack {
            Text("Fallback \(index + 1)").font(Theme.Font.labelStrong)
            Spacer()
            Menu {
                Button("Move Up", systemImage: Theme.Icon.up) { draft.moveFallback(id, by: -1) }
                    .disabled(index == 0)
                Button("Move Down", systemImage: Theme.Icon.down) { draft.moveFallback(id, by: 1) }
                    .disabled(index + 1 == draft.fallbacks.count)
                Button("Delete", systemImage: Theme.Icon.delete, role: .destructive) {
                    draft.fallbacks.removeAll { $0.id == id }
                }
            } label: {
                Label("Edit fallback \(index + 1)", systemImage: Theme.Icon.moreMenu)
                    .labelStyle(.iconOnly)
                    .tapTargetFrame()
            }
        }
    }

    private func save() {
        guard !disabled else { return }
        problem = draft.validate(originalID: session.originalID, role: session.role, reservedHandles: session.reservedHandles)
        guard problem == nil else { return }
        let id = draft.cleanedHandle
        let update = draft.update(revision: session.revision, originalID: session.originalID)
        Task {
            if await roles.save(id: id, input: update) {
                Haptics.success()
                await onChanged()
            } else {
                Haptics.error()
            }
        }
    }

    private func delete() {
        guard !disabled, !session.builtIn, let id = session.originalID else { return }
        problem = nil
        Task {
            if await roles.delete(id: id, revision: session.revision) {
                Haptics.success()
                await onChanged()
            } else {
                Haptics.error()
            }
        }
    }
}

private struct CollaborationRoleBindingFields: View {
    @Binding var candidate: ModelExecutionCandidate
    var providers: [ModelProvider]
    var resolved: ResolvedBinding?
    var api: APIClient?
    var identifier: String

    @State private var modelList: LauncherModels?
    @State private var listFor: String?
    @State private var loading = false
    @State private var loadError: String?
    @State private var listRequest: UUID?

    private var providerID: String { candidate.launcher.isEmpty ? "" : "launcher.\(candidate.launcher)" }

    var body: some View {
        let choices = providers.filter {
            $0.kind == "launcher" && $0.id.hasPrefix("launcher.") && ($0.hidden != true || $0.id == providerID)
        }
        let provider = choices.first { $0.id == providerID }
        let resolution = resolved?.provider == providerID ? resolved : nil
        let inheritedModel = provider?.model ?? resolution?.model ?? ""
        let list = listFor == providerID ? modelList : nil
        let agent = ModelProfilesLogic.effortAgent(providerID: providerID, provider: provider, catalog: list)
        let effortModel = candidate.model.isEmpty ? inheritedModel : candidate.model

        Picker("Runtime", selection: Binding(
            get: { candidate.launcher },
            set: { launcher in
                guard candidate.launcher != launcher else { return }
                candidate = ModelExecutionCandidate(launcher: launcher)
            }
        )) {
            Text("Choose a runtime").tag("")
            ForEach(choices) { provider in
                Text(provider.name).tag(String(provider.id.dropFirst("launcher.".count)))
            }
            if !candidate.launcher.isEmpty, provider == nil {
                Text(candidate.launcher).tag(candidate.launcher)
            }
        }
        .lineLimit(1)
        .accessibilityIdentifier("\(identifier)-runtime")
        .task(id: providerID) { await loadList(for: providerID) }

        if !providerID.isEmpty {
            SettingsLauncherModelField(
                list: list,
                loading: listFor != providerID || loading,
                error: listFor == providerID ? loadError : nil,
                model: Binding(
                    get: { candidate.model },
                    set: { model in
                        candidate.model = model
                        if OrchestratorModelLogic.isOrchestratorModelID(model) {
                            candidate.effort = ""
                        } else if !model.isEmpty {
                            candidate.orchestrator = nil
                        }
                    }
                ),
                inheritedModel: inheritedModel,
                defaultLabel: String(localized: "Follow default [Model Profiles]"),
                accessibilityPrefix: "\(identifier)-model",
                refresh: { await loadList(for: providerID, refresh: true) }
            )
            if !OrchestratorModelLogic.isOrchestratorModelID(effortModel) {
                let efforts = ModelConfigurationModel.filteredEffortLevels(
                    for: effortModel, in: list, resolved: resolution, currentEffort: candidate.effort,
                    fallbackEfforts: ModelProfilesLogic.defaultEffortLevels(agent: agent)
                )
                let defaultEffort = ModelConfigurationModel.resolvedDefaultEffort(for: effortModel, in: list, resolved: resolution)
                Picker("Thinking Effort", selection: $candidate.effort) {
                    Text(ModelConfigurationModel.followDefaultEffortLabel(defaultEffort)).tag("")
                    ForEach(efforts, id: \.self) { effort in
                        Text(ModelConfigurationModel.resolvedEffortDisplay(effort) ?? effort).tag(effort)
                    }
                }
                .lineLimit(1)
                .accessibilityIdentifier("\(identifier)-effort")
            }
            Picker("Speed [Model Profiles]", selection: Binding(
                get: { candidate.speed == "standard" ? "" : candidate.speed },
                set: { candidate.speed = $0 }
            )) {
                ForEach(ModelProfileRules.tierSpeeds, id: \.self) { speed in
                    Text(ModelProfilesLogic.tierSpeedLabel(speed)).tag(speed)
                }
            }
            .lineLimit(1)
            .accessibilityIdentifier("\(identifier)-speed")
        }
    }

    private func loadList(for provider: String, refresh: Bool = false) async {
        let request = UUID()
        listRequest = request
        guard !provider.isEmpty, let api else {
            listFor = provider
            modelList = nil
            loadError = nil
            loading = false
            return
        }
        if listFor != provider { modelList = nil }
        listFor = provider
        loadError = nil
        loading = true
        defer { if listRequest == request { loading = false } }
        do {
            let list = try await api.providerModels(provider, refresh: refresh)
            guard !Task.isCancelled, listRequest == request, providerID == provider else { return }
            modelList = list
        } catch {
            guard !Task.isCancelled, listRequest == request, providerID == provider else { return }
            loadError = error.shown ?? String(localized: "Can't reach the hub")
        }
    }
}
