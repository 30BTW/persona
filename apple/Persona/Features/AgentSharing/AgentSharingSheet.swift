import SwiftUI

/// Native Agent conversation sharing sheet aligned with `web/src/sharing/SharingDialog.tsx`.
struct AgentSharingSheet: View {
    @Environment(\.dismiss) private var dismiss
    @Environment(AppModel.self) private var appModel

    let session: Session

    @State private var model = AgentSharingModel()
    @State private var scopeSnapshot: AgentSharingScopeSnapshot?
    @State private var authorityGate: AgentSharingAuthorityGate?
    @State private var confirmSave = false
    @State private var confirmRevoke = false

    var body: some View {
        NavigationStack {
            ScrollView {
                VStack(alignment: .leading, spacing: Theme.Space.block) {
                    Text("Anyone with the link can read the messages you choose. This doesn't give access to your account. [Agent Sharing]")
                        .font(Theme.Font.secondary)
                        .foregroundStyle(.secondary)

                    if let errorCode = model.errorCode {
                        errorSection(errorCode)
                    }

                    if model.busy {
                        HStack(spacing: Theme.Space.s) {
                            ProgressView()
                            Text("Loading… [Agent Sharing]")
                                .font(Theme.Font.secondary)
                                .foregroundStyle(.secondary)
                        }
                        .frame(maxWidth: .infinity, alignment: .leading)
                        .accessibilityIdentifier("agentSharing.busy")
                    }

                    switch model.stage {
                    case .list:
                        AgentSharingListView(model: model)
                    case .create, .edit:
                        AgentSharingFormView(
                            model: model,
                            onRequestSaveConfirmation: { confirmSave = true },
                            onRequestRevokeConfirmation: { confirmRevoke = true }
                        )
                    case .created:
                        AgentSharingCreatedView(model: model)
                    }
                }
                .padding(.horizontal, Theme.Space.page)
                .padding(.vertical, Theme.Space.l)
            }
            .themedGroupedPage()
            .navigationTitle(Text("Share conversation [Agent Sharing]"))
            .navigationBarTitleDisplayMode(.inline)
            .toolbar {
                SheetClose(id: "agentSharing.close", disabled: model.busy) {
                    closeSheet()
                }
            }
            .accessibleConfirmationDialog(
                String(localized: "Save these changes? [Agent Sharing]"),
                isPresented: $confirmSave,
                titleVisibility: .visible,
                hasCancel: true
            ) {
                Button(String(localized: "Save changes [Agent Sharing]")) {
                    Task { await model.save() }
                }
                .disabled(model.busy || !model.canSave)
                Button(String(localized: "Cancel [Agent Sharing]"), role: .cancel) {}
            } message: {
                Text("This changes what everyone with the link can read. Already downloaded content can't be recalled. [Agent Sharing]")
            }
            .accessibleConfirmationDialog(
                String(localized: "Revoke this link? [Agent Sharing]"),
                isPresented: $confirmRevoke,
                titleVisibility: .visible,
                hasCancel: true
            ) {
                Button(String(localized: "Revoke link [Agent Sharing]"), role: .destructive) {
                    Task { await model.revoke() }
                }
                .disabled(model.busy)
                Button(String(localized: "Cancel [Agent Sharing]"), role: .cancel) {}
            } message: {
                Text("The link stops working. Already downloaded content can't be recalled. This can't be undone. [Agent Sharing]")
            }
        }
        .interactiveDismissDisabled(model.busy)
        .background {
            AgentSharingScopeWatcher(sessionKey: session.key, snapshot: scopeSnapshot) {
                authorityGate?.invalidate()
                model.dispose()
                dismiss()
            }
        }
        .task(id: session.key) {
            await startSession()
        }
        .task(id: model.nextExpiryDeadline) {
            guard let deadline = model.nextExpiryDeadline else { return }
            let remaining = deadline.timeIntervalSinceNow
            guard remaining > 0 else {
                model.markExpiryTick()
                return
            }
            try? await Task.sleep(for: .seconds(min(remaining + 1, 86_400)))
            if !Task.isCancelled { model.markExpiryTick() }
        }
        .onDisappear {
            model.dispose()
        }
        .accessibilityIdentifier("agentSharing.sheet")
    }

    @ViewBuilder private func errorSection(_ code: String) -> some View {
        if let guidance = AgentSharingGuidance.forCode(code) {
            AgentSharingOwnershipGuidanceCard(
                guidance: guidance,
                isAlert: true,
                extensionSlot: .none,
                busy: model.busy
            ) {
                retryCurrentStage()
            }
        } else {
            let reloadClaimPreview = model.stage == .create
                && model.isClaimingCandidate
                && (code == "source_changed" || code == "inspection_changed")
            NoticeBanner(
                text: AgentSharingGuidance.errorText(for: code),
                tone: .danger,
                lineLimit: nil
            ) {
                if reloadClaimPreview {
                    Button("Refresh preview [Agent Sharing]") {
                        Task { await model.loadClaimPreview() }
                    }
                    .disabled(model.busy)
                } else {
                    Button("Refresh [Agent Sharing]") {
                        retryCurrentStage()
                    }
                    .disabled(model.busy)
                }
            }
            .accessibilityIdentifier("agentSharing.errorBanner")
        }
    }

    private func startSession() async {
        guard !session.assistant else {
            model.setConfigurationError("source_unsupported")
            return
        }
        guard let captured = AgentSharingScopeSnapshot.capture(session: session, model: appModel) else {
            model.setConfigurationError("authority_unavailable")
            return
        }
        let gate = AgentSharingAuthorityGate()
        authorityGate = gate
        scopeSnapshot = captured.snapshot
        let sessionKey = session.key
        let snapshot = captured.snapshot
        let client = HTTPAgentSharingClient(
            api: captured.api,
            manager: captured.manager,
            machineID: session.machineID,
            sessionID: session.sessionID,
            isAssistant: session.assistant,
            scopeValid: { gate.isValid }
        )
        model.configure(
            transport: client,
            isAssistant: session.assistant,
            mainActorScopeCheck: { [appModel] in
                AgentSharingScopeSnapshot.isCurrent(snapshot, sessionKey: sessionKey, model: appModel)
            },
            onInvalidateAuthority: { gate.invalidate() }
        )
        #if DEBUG
        switch UserDefaults.standard.string(forKey: "agentSharingDebugStep") {
        case "create":
            await model.beginCreate()
            return
        case "claim":
            await model.beginCreate()
            return
        case "claimPreview":
            await model.beginCreate()
            await model.loadClaimPreview()
            return
        case "claimPreviewChecked":
            await model.beginCreate()
            await model.loadClaimPreview()
            model.setClaimAcknowledged(true)
            return
        case "claimConfirmed":
            await model.beginCreate()
            await model.loadClaimPreview()
            model.setClaimAcknowledged(true)
            await model.confirmClaim()
            return
        case "preview":
            await model.beginCreate()
            await model.loadPreview()
            return
        case "created":
            await model.beginCreate()
            await model.loadPreview()
            model.setAcknowledged(true)
            await model.save()
            return
        default:
            break
        }
        #endif
        await model.list()
    }

    private func retryCurrentStage() {
        Task {
            switch model.stage {
            case .edit:
                if let shareID = model.target?.shareID {
                    await model.edit(shareID: shareID)
                } else {
                    await model.list()
                }
            case .create:
                await model.refreshCatalog()
            case .list, .created:
                await model.list()
            }
        }
    }

    private func closeSheet() {
        guard !model.busy else { return }
        model.dispose()
        dismiss()
    }
}

/// Narrow observer that retires the sheet if hub credentials, roster, or session authority change (P5).
private struct AgentSharingScopeWatcher: View {
    @Environment(AppModel.self) private var appModel
    let sessionKey: SessionKey
    let snapshot: AgentSharingScopeSnapshot?
    let onRetire: () -> Void

    var body: some View {
        let token = scopeToken
        Color.clear
            .onChange(of: token) { _, _ in
                guard let snapshot else { return }
                if !AgentSharingScopeSnapshot.isCurrent(snapshot, sessionKey: sessionKey, model: appModel) {
                    onRetire()
                }
            }
    }

    private var scopeToken: String {
        let group = sessionKey.group
        let rosterDefault = appModel.managerRosters[group]?.defaultID ?? ""
        let kept = appModel.rostersKept.contains(group)
        let hubURL = appModel.link(group)?.config.url.absoluteString ?? ""
        let sessionMgr = appModel.session(sessionKey)?.manager ?? ""
        return "\(hubURL)|\(rosterDefault)|\(kept)|\(sessionMgr)"
    }
}
