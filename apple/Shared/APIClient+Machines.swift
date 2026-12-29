import Foundation
import PersonaWire

// MARK: Machines, launchers, computer/browser/iPhone control & metrics

nonisolated extension APIClient {
    struct MachinesResponse: Decodable { var machines: [Machine] }
    /// A machine's launchers and what runs with none picked (`default`, #2455; nil from an older hub). With
    /// `purpose=assistant` (#5033) it also carries `unavailable`: launchers and providers that can't run the main chat;
    /// for New Agent (`agent.new`, #8109) the Persona-managed providers left out there by their own-service rule.
    struct LaunchersResponse: Decodable, Sendable {
        var launchers: [Launcher]
        var `default`: LauncherDefault?
        var unavailable: [UnavailableLauncher]?
        /// New Agent's presets from the model profile in use; nil from an older hub or when none apply here.
        var tiers: [AgentPreset]? = nil
        var tiersProfile: AgentPresetProfile? = nil
        enum CodingKeys: String, CodingKey {
            case launchers, `default`, unavailable, tiers
            case tiersProfile = "tiers_profile"
        }
    }
    func machines() async throws -> [Machine] {
        stamp(try await get("/api/v1/machines", as: MachinesResponse.self).machines)
    }

    func removeMachine(_ id: String) async throws -> MachineRemoveResult {
        let path = "/api/v1/machines/\(TodosLogic.pathComponent(id))"
        let answer = try await request("DELETE", path)
        struct Response: Decodable {
            struct Restart: Decodable { let required: Bool }
            let ok: Bool
            let restart: Restart?
        }
        guard let reply = try? JSON.decoder.decode(Response.self, from: answer), reply.ok else {
            throw RemovalError.unconfirmed
        }
        return MachineRemoveResult(restartRequired: reply.restart?.required == true)
    }
    func setEngine(machine: String, engine: MachineEngine) async throws -> Machine {
        struct Body: Encodable { var engine: String }
        // No terminal engine is the empty host set, which a single engine cannot say (docs/integrations/engines.md "Host sets").
        struct Hosts: Encodable { var hosts: [String] }
        let body: any Encodable = engine == .noEngine ? Hosts(hosts: []) : Body(engine: engine.rawValue)
        var m: Machine = try await put("/api/v1/machines/\(machine)/engine", body: body)
        m.group = group
        return m
    }
    /// The computer's engine set as it is with a new default (#17052): a pick inside a set set up on the web keeps the
    /// others, even on a hub that reads a single engine as a set of one (docs/protocol/protocol.md "Engines").
    func setEngineHosts(machine: String, hosts: [String], default first: String) async throws -> Machine {
        struct Body: Encodable { var hosts: [String]; var `default`: String }
        var m: Machine = try await put("/api/v1/machines/\(machine)/engine", body: Body(hosts: hosts, default: first))
        m.group = group
        return m
    }

    /// Also Show botmux Sessions (#2575): whether the machine lists botmux's sessions beside its engine's. 404 on an older hub.
    func botmux(machine: String) async throws -> Bool {
        struct State: Decodable { var on: Bool }
        return try await get("/api/v1/machines/\(machine)/botmux", as: State.self).on
    }
    func setBotmux(machine: String, on: Bool) async throws -> Bool {
        struct Body: Encodable { var on: Bool }
        struct State: Decodable { var on: Bool }
        return try await put("/api/v1/machines/\(machine)/botmux", body: Body(on: on), as: State.self).on
    }

    /// Settings › Session Triage (docs/assistant/agent-work.md「Switches」): the four switches, all off until the user turns them on. 404 on a hub
    /// without the triage, 503 while its assistant is not connected.
    func agentTriage() async throws -> TriageSwitches { try await get("/api/v1/agents/triage", as: TriageSwitches.self) }
    func setAgentTriage(_ switches: TriageSwitches) async throws -> TriageSwitches {
        try await put("/api/v1/agents/triage", body: switches)
    }

    /// What the machine has of Cua Driver now (its node is asked); 404 while the hub's plugin cua is off.
    /// A Linux computer's own desktop over VNC (#18142): its node is asked again, so a server started since it connected
    /// shows up; 404 while the hub's screen-share module is off or it is not Linux.
    func desktop(machine: String) async throws -> MachineDesktop {
        try await get("/api/v1/machines/\(machine)/desktop")
    }
    func computer(machine: String) async throws -> MachineComputer {
        try await get("/api/v1/machines/\(machine)/computer")
    }
    /// The machine page's Control Computer switch.
    func setComputer(machine: String, enabled: Bool) async throws -> MachineComputer {
        struct Body: Encodable { var enabled: Bool }
        return try await put("/api/v1/machines/\(machine)/computer", body: Body(enabled: enabled))
    }
    /// 「扩展开着时不自动锁屏」 for this Mac (#1507 b2; asked on the phone first).
    func setComputerNoAutoLock(machine: String, _ on: Bool) async throws -> MachineComputer {
        struct Body: Encodable { var no_auto_lock: Bool }
        return try await put("/api/v1/machines/\(machine)/computer", body: Body(no_auto_lock: on))
    }

    /// x264 for this Mac's live screen (#8859; the plugin's screen_x264, asked on the phone first).
    func setComputerScreenX264(machine: String, _ on: Bool) async throws -> MachineComputer {
        struct Body: Encodable { var screen_x264: Bool }
        return try await put("/api/v1/machines/\(machine)/computer", body: Body(screen_x264: on))
    }

    /// The machine page's Install Cua Driver, Grant Access and Cancel: `install`, `grant`, `cancel`.
    func computerJob(machine: String, _ action: String) async throws -> MachineComputer {
        try await post("/api/v1/machines/\(machine)/computer/\(action)", omitEmptyBody: true)
    }
    /// The Mac's clipboard through its node (#1343: text RFB's own cannot carry), read and set.
    func computerClipboard(machine: String) async throws -> String {
        struct Out: Decodable { var text: String }
        return try await get("/api/v1/machines/\(machine)/computer/clipboard", as: Out.self).text
    }
    func setComputerClipboard(machine: String, _ text: String) async throws {
        struct Body: Encodable { var text: String }
        _ = try await request("POST", "/api/v1/machines/\(machine)/computer/clipboard", body: Body(text: text))
    }
    /// Phone Screen (#9314, docs/protocol/protocol.md): start / windows / place / stop for the live screen whose RFB
    /// stream carries `pair`. A refusal keeps the node's code (`APIError.code`: busy, permission, not_signed_in…).
    func phoneScreen(machine: String, _ body: PhoneScreenRequest) async throws -> PhoneScreenReply {
        try await post("/api/v1/machines/\(machine)/computer/phone-screen", body: body)
    }
    /// The apps always allowed for the assistant on this Mac (#1507), and taking one back (asked again next time).
    func computerApps(machine: String) async throws -> [ComputerApp] {
        struct Out: Decodable { var apps: [ComputerApp] }
        return try await get("/api/v1/machines/\(machine)/computer/apps", as: Out.self).apps
    }
    func removeComputerApp(machine: String, bundleID: String) async throws -> [ComputerApp] {
        struct Out: Decodable { var apps: [ComputerApp] }
        let id = HubPath.segment(bundleID)
        return try await delete("/api/v1/machines/\(machine)/computer/apps/\(id)", as: Out.self).apps
    }

    /// What the Mac has of ego lite now; 404 while the hub's plugin ego is off.
    func browser(machine: String) async throws -> MachineBrowser {
        try await get("/api/v1/machines/\(machine)/browser")
    }
    /// The machine page's Let the Assistant Use This Browser.
    func setBrowser(machine: String, enabled: Bool) async throws -> MachineBrowser {
        struct Body: Encodable { var enabled: Bool }
        return try await put("/api/v1/machines/\(machine)/browser", body: Body(enabled: enabled))
    }
    /// Install ego lite, Open ego lite, Cancel: `install`, `open`, `cancel`.
    func browserJob(machine: String, _ action: String) async throws -> MachineBrowser {
        try await post("/api/v1/machines/\(machine)/browser/\(action)", omitEmptyBody: true)
    }

    /// The iPhones a computer reaches for the assistant (the extension iphone, docs/extensions/iphone.md).
    func iphone(machine: String) async throws -> MachineIPhone {
        try await get("/api/v1/machines/\(machine)/iphone", timeout: 60)
    }
    /// The machine page's Allow the Assistant to Operate iPhones Through This Computer.
    func setIPhone(machine: String, enabled: Bool) async throws -> MachineIPhone {
        struct Body: Encodable { var enabled: Bool }
        return try await put("/api/v1/machines/\(machine)/iphone", body: Body(enabled: enabled), timeout: 60)
    }
    /// Pair (an iPhone plugged into the computer), Forget, Cancel, Install (the bridge), Prepare: `pair`, `forget`,
    /// `cancel`, `install`, `prepare`.
    func iphoneJob(machine: String, _ action: String, device: String?) async throws -> MachineIPhone {
        struct Body: Encodable { var device: String? }
        return try await post("/api/v1/machines/\(machine)/iphone/\(action)", body: Body(device: device), timeout: 60)
    }
    /// The guided setup's Try It (#8199): a screenshot of this iPhone and Weather opened, without the model.
    func tryIPhone(device: String) async throws -> IPhoneTryResult {
        struct Body: Encodable { var device: String }
        return try await post("/api/v1/iphone/try", body: Body(device: device), timeout: 120)
    }
    /// Every iPhone the computers reach, for this iPhone to find itself among them.
    func iphones() async throws -> IPhoneList {
        try await get("/api/v1/iphone", timeout: 60)
    }
    /// This iPhone's own Allow the Assistant to Operate This iPhone.
    /// With it goes this app's own bundle id and name, read from the bundle (never written down here): the hub keeps them
    /// so the assistant never operates Persona itself on the phone, where its approval cards show.
    func setIPhoneConsent(device: String, allowed: Bool) async throws -> IPhoneSeen {
        struct App: Encodable { var bundleID: String?; var name: String?
            enum CodingKeys: String, CodingKey { case bundleID = "bundle_id", name } }
        struct Body: Encodable { var device: String; var allowed: Bool; var app: App }
        let info = Bundle.main.infoDictionary
        let app = App(bundleID: Bundle.main.bundleIdentifier,
                      name: info?["CFBundleDisplayName"] as? String ?? info?["CFBundleName"] as? String)
        return try await put("/api/v1/iphone/consent", body: Body(device: device, allowed: allowed, app: app))
    }

    /// Browser Sign-ins (#1304): the sites with cookies in the Mac's ego lite; only the user's own apps may ask.
    func browserCookies(machine: String) async throws -> BrowserCookies {
        try await get("/api/v1/machines/\(machine)/browser/cookies", timeout: 150)
    }
    /// Imports the cookies the user ticked; the hub passes them on and keeps nothing.
    func importBrowserCookies(machine: String, _ cookies: [BrowserCookie]) async throws -> BrowserCookies {
        struct Body: Encodable { var cookies: [BrowserCookie] }
        return try await post("/api/v1/machines/\(machine)/browser/cookies", body: Body(cookies: cookies), timeout: 150)
    }
    /// Clears these sites' sign-ins in one call (`?site=a&site=b`), or (nil) all of them.
    func clearBrowserCookies(machine: String, sites: [String]?) async throws -> BrowserCookies {
        let path = "/api/v1/machines/\(machine)/browser/cookies"
        guard let sites else { return try await delete(path, query: ["all": "1"], timeout: 150) }
        let named = sites.map { URLQueryItem(name: "site", value: $0) }
        return try await delete(path, repeated: named, timeout: 150)
    }
    /// The independent main-chat binding; callers retain the shared eligibility catalog.
    func mainAssistantLaunchers(machine: String) async throws -> LaunchersResponse {
        try await launcherList(machine: machine, purpose: "assistant.main")
    }

    func launcherList(machine: String, purpose: String? = nil) async throws -> LaunchersResponse {
        let client = purpose == "assistant" ? currentAssistantSettings() : self
        return try await client.get("/api/v1/machines/\(machine)/launchers",
                                    query: purpose.map { ["purpose": $0] } ?? [:], as: LaunchersResponse.self)
    }

    /// Reads the hub's four-dimension execution catalog (`GET /api/v1/execution/catalog`).
    /// Returns nil when an older hub responds 404.
    func executionCatalog(machine: String? = nil, purpose: String? = nil) async throws -> ExecutionCatalog? {
        var query: [String: String] = [:]
        if let machine, !machine.isEmpty { query["machine"] = machine }
        if let purpose, !purpose.isEmpty { query["purpose"] = purpose }
        let client = purpose == "assistant" ? currentAssistantSettings() : self
        do {
            return try await client.get("/api/v1/execution/catalog", query: query, as: ExecutionCatalog.self)
        } catch let error as APIError where error.status == 404 {
            return nil
        }
    }
    /// Built-in catalog prices for the ids a turn used (`POST /api/v1/launchers/catalog`, #5426). An id the catalog
    /// leaves out is absent; a known id with no price is present and nil. Empty in, empty out.
    func catalogPrices(_ ids: [String]) async throws -> [String: ModelPrice?] {
        if ids.isEmpty { return [:] }
        struct Query: Encodable { var ids: [String] }
        struct Row: Decodable { var id: String; var price: ModelPrice? }
        struct List: Decodable { var models: [Row] }
        let list: List = try await post("/api/v1/launchers/catalog", body: Query(ids: ids))
        var out: [String: ModelPrice?] = [:]
        for row in list.models where !row.id.isEmpty { out[row.id] = row.price }
        return out
    }
    /// The models the launcher's agent lists in its /model menu (New Agent's model picker). The node starts the CLI to
    /// ask (a few seconds, kept 10 minutes); refresh asks it again. Assistant purpose asks the shell launcher's list,
    /// even when the computer's Agent engine has a provider of the same name.
    func launcherModels(machine: String, launcher: String, refresh: Bool = false, purpose: String? = nil, host: String? = nil) async throws -> LauncherModels {
        let path = "/api/v1/machines/\(machine)/launchers/\(HubPath.segment(launcher))/models"
        var query = refresh ? ["refresh": "1"] : [:]
        if let purpose { query["purpose"] = purpose }
        if let host, !host.isEmpty { query["host"] = host }
        let client = purpose == "assistant" ? currentAssistantSettings() : self
        return try await client.get(path, query: query, timeout: 75)
    }
    /// Forgets one model ID typed for this launcher on this computer (#1644, the list's Forget): the hub stops listing
    /// it (`custom: true`). Forgetting one it doesn't remember is fine too.
    func forgetCustomModel(machine: String, launcher: String, model: String) async throws {
        let path = "/api/v1/machines/\(machine)/launchers/\(HubPath.segment(launcher))/models/custom"
        _ = try await request("DELETE", path, query: ["model": model])
    }
    /// Model Settings' list for a launcher provider (`launcher.<name>`, #943), asked on a machine that has the launcher (its
    /// `machine`); nil: an older hub, or a provider without a list (a plugin brings its own, an API has none).
    /// `machine`: the purpose's own (a task, Lark /agent run there), so the list is that machine's launcher.
    func providerModels(_ provider: String, refresh: Bool = false, machine: String? = nil) async throws -> LauncherModels? {
        let path = "/api/v1/model-config/providers/\(HubPath.segment(provider))/models"
        var query: [String: String] = [:]
        if refresh { query["refresh"] = "1" }
        if let machine, !machine.isEmpty { query["machine"] = machine }
        do {
            return try await get(path, query: query, timeout: 75)
        } catch let e as APIError where e.status == 404 {
            return nil
        }
    }
    func dirs(machine: String, path: String) async throws -> DirList {
        try await get("/api/v1/machines/\(machine)/dirs", query: ["path": path])
    }
    func reconnect(machine: String) async throws { try await post("/api/v1/machines/\(machine)/reconnect") }
    /// Renames the computer (hubs with feature `machine_rename`, docs/protocol/protocol.md "Renaming a computer"): "" is its id
    /// again; returns the name the hub calls it now. Every client gets it from the next `machines` push.
    func renameMachine(_ machine: String, to name: String) async throws -> String {
        struct Body: Encodable { var name: String }
        struct Renamed: Decodable { var name: String }
        return try await put("/api/v1/machines/\(machine)/name", body: Body(name: name), as: Renamed.self).name
    }
    /// The hub installs its own personad build on the machine and reconnects; progress comes with the machine list.
    func deploy(machine: String) async throws { try await post("/api/v1/machines/\(machine)/deploy") }
    /// Starts the one confirmed switch from SSH to Persona Link (#10662). The accepted state is immediate; the machine
    /// list then carries every later phase. Callers never repeat this request when its answer is uncertain.
    func startLinkSwitch(machine: String) async throws -> MachineLinkSwitch {
        nonisolated struct R: Decodable, Sendable {
            var linkSwitch: MachineLinkSwitch
            enum CodingKeys: String, CodingKey { case linkSwitch = "link_switch" }
        }
        let id = HubPath.segment(machine)
        return try await post("/api/v1/machines/\(id)/link-switch", as: R.self).linkSwitch
    }

    /// Every machine's latest sample and its last hour by minute (docs/server/machines.md).
    func metricsOverview() async throws -> [MachineMetrics] {
        struct R: Decodable { var machines: [MachineMetrics] }
        return try await get("/api/v1/metrics", as: R.self).machines
    }
    /// The subscription accounts and their rate-limit windows (docs/server/usage-windows.md); [] from a hub before them (404).
    func usageWindows() async throws -> [UsageAccount] {
        struct R: Decodable { var accounts: [UsageAccount]? }
        do {
            return try await get("/api/v1/usage/windows", as: R.self).accounts ?? []
        } catch let e as APIError where e.status == 404 {
            return []
        }
    }
    func machineMetrics(_ machine: String, range: MetricRange) async throws -> MachineMetrics {
        nonisolated struct R: Decodable, Sendable { var metrics: MachineMetrics }
        let response = try await getDecodedOffMain("/api/v1/machines/\(machine)/metrics", query: ["range": range.rawValue], as: R.self)
        try Task.checkCancellation()
        return response.metrics
    }
    /// A machine's token usage over a range (docs/server/machines.md "Token usage"); model / launcher nil: all ("" is the
    /// unknown launcher, sent as "-"). 404 from a hub before it.
    func machineUsage(_ machine: String, range: UsageRange, model: String? = nil, launcher: String? = nil) async throws -> MachineUsageSeries {
        struct R: Decodable { var usage: MachineUsageSeries }
        var query = ["range": range.rawValue]
        if let model { query["model"] = model }
        if let launcher { query["launcher"] = launcher.isEmpty ? "-" : launcher }
        var usage = try await get("/api/v1/machines/\(machine)/usage", query: query, as: R.self).usage
        usage.receivedAt = Date() // the step under way has run until now (#9205)
        return usage
    }
    /// It's Mine: the computer waiting to be confirmed is confirmed (it gets the keys, it can run agents).
    func confirmMachine(_ id: String) async throws { _ = try await post("/api/v1/machines/\(id)/confirm") }
    /// Not Mine: the hub removes the computer waiting to be confirmed and revokes its credential.
    func rejectMachine(_ id: String) async throws { _ = try await post("/api/v1/machines/\(id)/reject") }
    /// Renames a herdr workspace; the hub carries pins / mutes over to the new name.
    func renameSpace(machine: String, workspaceID: String, name: String) async throws {
        try await post("/api/v1/machines/\(machine)/spaces/\(workspaceID)/rename", body: ["name": name])
    }
}
