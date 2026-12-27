import SwiftUI
import PersonaWire

/// Local display preferences and custom subscription account aliases for the Quota popover & Resources quota cards
/// (mirrors Web `createUsageAliasStore` and `UsagePopover` scale/view toggles). Persisted through `StateCache` (P2).
@MainActor @Observable final class UsageDisplayPreferences {
    static let shared = UsageDisplayPreferences()

    private nonisolated struct Snapshot: Codable, Sendable, Equatable {
        var aliases: [String: String] = [:]
        var showRemaining = false
        var tableMode = false
    }

    private nonisolated static let cacheKey = "usage-display-prefs"

    private(set) var aliases: [String: String] = [:]
    var showRemaining = false { didSet { persist() } }
    var tableMode = false { didSet { persist() } }
    @ObservationIgnored private var loaded = false

    func ensureLoaded() {
        guard !loaded else { return }
        loaded = true
        Task.detached(priority: .utility) {
            guard let snap = StateCache.load(Self.cacheKey, as: Snapshot.self) else { return }
            await MainActor.run {
                self.aliases = snap.aliases
                self.showRemaining = snap.showRemaining
                self.tableMode = snap.tableMode
            }
        }
    }

    /// Display name for a subscription account: custom alias if set, otherwise the hub's account name.
    func displayName(for account: UsageAccount) -> String {
        if let custom = aliases[account.id]?.trimmingCharacters(in: .whitespacesAndNewlines), !custom.isEmpty {
            return custom
        }
        return account.name
    }

    /// Secondary subtitle label when a custom alias overrides the original account name.
    func secondaryLabel(for account: UsageAccount) -> String? {
        guard let custom = aliases[account.id]?.trimmingCharacters(in: .whitespacesAndNewlines),
              !custom.isEmpty, custom != account.name else { return nil }
        return account.name
    }

    func setAlias(_ raw: String, for accountID: String) {
        let trimmed = raw.trimmingCharacters(in: .whitespacesAndNewlines)
        if trimmed.isEmpty {
            aliases.removeValue(forKey: accountID)
        } else {
            aliases[accountID] = String(trimmed.prefix(48))
        }
        persist()
    }

    /// Formatted percentage respecting the user's Used vs Remaining scale toggle (`UsageWindows.remainingPercent`).
    func percentLabel(used: Double) -> String {
        if showRemaining {
            return UsageWindows.percentText(UsageWindows.remainingPercent(used))
        }
        return UsageWindows.percentText(used)
    }

    private func persist() {
        let snap = Snapshot(aliases: aliases, showRemaining: showRemaining, tableMode: tableMode)
        StateCache.saveIfChanged(Self.cacheKey, snap)
    }
}

#if os(iOS)
/// Web-aligned Subscription Quota popover / sheet opened directly from the sidebar footer or collapsed icon rail
/// without navigating away from the active conversation. Supports Used vs Remaining % scale, Cards vs Table view
/// (adaptive 2-column grid on wide screens), custom account aliases, manual refresh, and a link to Resources.
struct UsagePopoverSheet: View {
    @Environment(AppModel.self) private var model
    @Environment(\.dismiss) private var dismiss
    var onOpenResources: () -> Void

    private let store = UsageWindowsStore.shared
    @Bindable private var prefs = UsageDisplayPreferences.shared
    @State private var refreshing = false
    @State private var renamingAccount: UsageAccount?
    @State private var aliasDraft = ""

    var body: some View {
        NavigationStack {
            GeometryReader { geo in
                scrollBody(wide: geo.size.width >= Theme.Size.knowledgeMapTwoColumns)
            }
            .background(Theme.groupedPage.ignoresSafeArea())
            .navigationTitle(String(localized: "Subscription Usage"))
            .navigationBarTitleDisplayMode(.inline)
            .toolbar {
                SheetClose(id: "usage-popover-done") { dismiss() }
                ToolbarItem(placement: .topBarTrailing) {
                    Button {
                        Task { await refreshNow() }
                    } label: {
                        if refreshing {
                            ProgressView()
                        } else {
                            Label(String(localized: "Refresh"), systemImage: Theme.Icon.reload)
                        }
                    }
                    .disabled(refreshing)
                    .accessibilityIdentifier("usage-popover-refresh")
                }
            }
        }
        .task {
            prefs.ensureLoaded()
            await store.loadIfOld(model, maxAge: 60)
        }
        .alert(String(localized: "Rename Account Label"), isPresented: Binding(
            get: { renamingAccount != nil },
            set: { if !$0 { renamingAccount = nil } }
        ), presenting: renamingAccount) { account in
            TextField(account.name, text: $aliasDraft)
            Button(String(localized: "Save")) {
                prefs.setAlias(aliasDraft, for: account.id)
                renamingAccount = nil
            }
            Button(String(localized: "Reset [Account Alias]"), role: .destructive) {
                prefs.setAlias("", for: account.id)
                renamingAccount = nil
            }
            Button(String(localized: "Cancel"), role: .cancel) { renamingAccount = nil }
        } message: { account in
            Text(account.name)
        }
        .accessibilityIdentifier("usage-popover")
    }

    private func scrollBody(wide: Bool) -> some View {
        let live = UsageWindows.live(store.accounts)
        let groups = UsageWindows.groups(live)
        return ScrollView {
            VStack(alignment: .leading, spacing: Theme.Space.l) {
                controlsBar
                if groups.isEmpty {
                    emptyBody
                } else if prefs.tableMode {
                    tableSection(live)
                } else if wide && groups.count > 1 {
                    LazyVGrid(columns: [GridItem(.flexible(), spacing: Theme.Space.l, alignment: .top),
                                        GridItem(.flexible(), spacing: Theme.Space.l, alignment: .top)],
                              spacing: Theme.Space.l) {
                        ForEach(groups) { providerCard($0) }
                    }
                } else {
                    VStack(spacing: Theme.Space.l) {
                        ForEach(groups) { providerCard($0) }
                    }
                }
                machinesSummaryBar
            }
            .padding(Theme.Space.page)
        }
    }

    private var controlsBar: some View {
        HStack(spacing: Theme.Space.m) {
            Picker(String(localized: "Scale"), selection: $prefs.showRemaining) {
                Text(String(localized: "Used")).tag(false)
                Text(String(localized: "Remaining")).tag(true)
            }
            .pickerStyle(.segmented)
            .accessibilityIdentifier("usage-scale-picker")

            Picker(String(localized: "View"), selection: $prefs.tableMode) {
                Text(String(localized: "Cards")).tag(false)
                Text(String(localized: "Table")).tag(true)
            }
            .pickerStyle(.segmented)
            .accessibilityIdentifier("usage-view-picker")
        }
    }

    private func providerCard(_ group: UsageProviderGroup) -> some View {
        let now = Date.now
        return VStack(alignment: .leading, spacing: Theme.Space.m) {
            HStack(alignment: .firstTextBaseline, spacing: Theme.Space.s) {
                Text(UsageWindows.providerTitle(group.provider))
                    .font(Theme.Font.sectionHeader)
                    .foregroundStyle(Color.primary)
                    .lineLimit(1)
                Text("\(group.accounts.count)")
                    .font(Theme.Font.label)
                    .foregroundStyle(.secondary)
                    .monospacedDigit()
                Spacer(minLength: Theme.Space.s)
                Text(UsageWindows.sampleAge(group.sampledAt, now: now))
                    .font(Theme.Font.label.monospacedDigit())
                    .foregroundStyle(.tertiary)
                    .lineLimit(1)
            }
            ForEach(group.accounts) { account in
                if account.id != group.accounts.first?.id { Divider() }
                accountRow(account, now: now)
            }
        }
        .padding(Theme.Space.l)
        .surface(in: .rect(cornerRadius: Theme.Radius.card))
    }

    private func accountRow(_ account: UsageAccount, now: Date) -> some View {
        let display = prefs.displayName(for: account)
        let original = prefs.secondaryLabel(for: account)
        let plan = UsageWindows.planNote(account)
        return VStack(alignment: .leading, spacing: Theme.Space.s) {
            HStack(alignment: .firstTextBaseline, spacing: Theme.Space.s) {
                VStack(alignment: .leading, spacing: Theme.Space.xxs) {
                    Text(display).font(Theme.Font.secondaryStrong).foregroundStyle(Color.primary).lineLimit(1)
                    if let original {
                        Text(original).font(Theme.Font.label).foregroundStyle(.secondary).lineLimit(1)
                    } else if !plan.isEmpty {
                        Text(plan).font(Theme.Font.label).foregroundStyle(.secondary).lineLimit(1)
                    }
                }
                Spacer(minLength: Theme.Space.s)
                Button {
                    aliasDraft = prefs.aliases[account.id] ?? ""
                    renamingAccount = account
                } label: {
                    ThemedIcon(Theme.Icon.edit)
                        .font(Theme.Font.label)
                        .foregroundStyle(.secondary)
                }
                .buttonStyle(.plain)
                .accessibilityLabel(String(localized: "Edit Label"))
            }
            ForEach(UsageWindows.cardWindows(account), id: \.key) { window in
                let pctText = prefs.percentLabel(used: window.usedPercent)
                let reset = UsageWindows.resetLabel(window.resetsAt, now: now)
                VStack(alignment: .leading, spacing: Theme.Space.xs) {
                    HStack(alignment: .firstTextBaseline, spacing: Theme.Space.s) {
                        Text(window.label).font(Theme.Font.label).foregroundStyle(.secondary)
                            .scaledFrame(width: Theme.Size.wellXS, alignment: .leading)
                        Text(pctText).font(Theme.Font.labelStrong.monospacedDigit())
                            .foregroundStyle(UsageWindows.isWarn(window.usedPercent) ? Theme.cautionText : Color.primary)
                        Text(prefs.showRemaining ? String(localized: "left") : String(localized: "used"))
                            .font(Theme.Font.label)
                            .foregroundStyle(.tertiary)
                        Spacer(minLength: Theme.Space.s)
                        Text(reset).font(Theme.Font.label.monospacedDigit()).foregroundStyle(.tertiary).lineLimit(1)
                    }
                    UsageMeter(used: window.usedPercent, tall: true, protect: window.protectPercent)
                }
            }
        }
    }

    private func tableSection(_ accounts: [UsageAccount]) -> some View {
        let now = Date.now
        return VStack(alignment: .leading, spacing: Theme.Space.s) {
            HStack(spacing: Theme.Space.s) {
                Text(String(localized: "Account")).frame(maxWidth: .infinity, alignment: .leading)
                Text("5h").scaledFrame(width: Theme.Size.wellL, alignment: .trailing)
                Text("7d").scaledFrame(width: Theme.Size.wellL, alignment: .trailing)
                Text(String(localized: "Reset [Usage Table]")).scaledFrame(width: Theme.Size.wellXL, alignment: .trailing)
            }
            .font(Theme.Font.labelStrong)
            .foregroundStyle(.secondary)
            Divider()
            ForEach(accounts) { account in
                let w5 = account.windows.first { $0.label.lowercased().contains("5h") || $0.windowMinutes <= 360 }
                let w7 = account.windows.first { $0.label.lowercased().contains("7d") || $0.windowMinutes > 360 }
                let reset = (w5 ?? w7).map { UsageWindows.resetLabel($0.resetsAt, now: now) } ?? "—"
                HStack(spacing: Theme.Space.s) {
                    VStack(alignment: .leading, spacing: Theme.Space.xxs) {
                        Text(prefs.displayName(for: account)).font(Theme.Font.secondaryStrong).lineLimit(1)
                        Text(UsageWindows.providerTitle(account.provider)).font(Theme.Font.label).foregroundStyle(.secondary).lineLimit(1)
                    }
                    .frame(maxWidth: .infinity, alignment: .leading)
                    Text(w5.map { prefs.percentLabel(used: $0.usedPercent) } ?? "—")
                        .font(Theme.Font.labelStrong.monospacedDigit())
                        .foregroundStyle(w5.map { UsageWindows.isWarn($0.usedPercent) } == true ? Theme.cautionText : Color.primary)
                        .scaledFrame(width: Theme.Size.wellL, alignment: .trailing)
                    Text(w7.map { prefs.percentLabel(used: $0.usedPercent) } ?? "—")
                        .font(Theme.Font.labelStrong.monospacedDigit())
                        .foregroundStyle(w7.map { UsageWindows.isWarn($0.usedPercent) } == true ? Theme.cautionText : Color.primary)
                        .scaledFrame(width: Theme.Size.wellL, alignment: .trailing)
                    Text(reset)
                        .font(Theme.Font.label.monospacedDigit())
                        .foregroundStyle(.tertiary)
                        .lineLimit(1)
                        .scaledFrame(width: Theme.Size.wellXL, alignment: .trailing)
                }
                .padding(.vertical, Theme.Space.xs)
                if account.id != accounts.last?.id { Divider() }
            }
        }
        .padding(Theme.Space.l)
        .surface(in: .rect(cornerRadius: Theme.Radius.card))
    }

    private var emptyBody: some View {
        VStack(spacing: Theme.Space.s) {
            ThemedIcon(Theme.Icon.machines).font(Theme.Font.title).foregroundStyle(.secondary)
            Text(String(localized: "No subscription quota data yet."))
                .font(Theme.Font.secondary)
                .foregroundStyle(.secondary)
        }
        .frame(maxWidth: .infinity)
        .padding(Theme.Space.xxl)
        .surface(in: .rect(cornerRadius: Theme.Radius.card))
    }

    private var machinesSummaryBar: some View {
        let online = model.machines.filter(\.online).count
        let total = model.machines.count
        return Button {
            dismiss()
            onOpenResources()
        } label: {
            HStack(spacing: Theme.Space.s) {
                ThemedIcon(Theme.Icon.machines).foregroundStyle(Theme.Hue.indigo)
                Text(String(localized: "Resources & Computers"))
                    .font(Theme.Font.secondaryStrong)
                    .foregroundStyle(Color.primary)
                Spacer(minLength: Theme.Space.s)
                if total > 0 {
                    Text("\(online)/\(total)")
                        .font(Theme.Font.label.monospacedDigit())
                        .foregroundStyle(.secondary)
                }
                ThemedIcon(Theme.Icon.disclosure).font(Theme.Font.labelStrong).foregroundStyle(.tertiary)
            }
            .padding(Theme.Space.l)
            .surface(in: .rect(cornerRadius: Theme.Radius.card))
        }
        .buttonStyle(.plain)
        .accessibilityIdentifier("usage-popover-open-resources")
    }

    private func refreshNow() async {
        refreshing = true
        defer { refreshing = false }
        await store.load(model)
    }
}
#endif
