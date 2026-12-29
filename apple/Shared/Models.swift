import Foundation
import PersonaWire

// Wire types mirroring docs/protocol/protocol.md. Explicit CodingKeys everywhere: key strategies would also rewrite
// arbitrary JSON keys inside tool inputs and answer dictionaries.

nonisolated struct Machine: Codable, Identifiable, Hashable, Sendable {
    var id: String
    var name: String
    var kind: String
    var icon: String?
    var sshHost: String?
    var online: Bool
    var error: String?
    var hostname: String?
    var os: String?
    var arch: String?
    var home: String?
    var herdrVersion: String?
    var claudeVersion: String?
    var lastSeen: Date?
    /// The machine's personad is not from the hub's build (newer hubs): some answers may be refused until it is deployed.
    var nodeMismatch: Bool?
    /// The machine's personad build.
    var nodeVersion: String?
    /// The hub is installing its own build there (Redeploy); deployError: why the last try did not work.
    var deploying: Bool?
    var deployError: String?
    /// The hub's own answer on updating the node from here (newer hubs): whether it can (`can_deploy`), why not
    /// (`deploy_reason`, in the request's language), and the stage of a deploy that is running (`deploy_phase`:
    /// waiting_idle, transferring, restarting or confirming). nil from older hubs.
    var canDeploy: Bool? = nil
    var deployReason: String? = nil
    var deployPhase: String? = nil
    /// Switching this SSH computer to Persona Link (#10662); nil from older hubs and managers.
    var linkSwitch: MachineLinkSwitch? = nil
    /// OS and hardware (docs/server/machines.md); nil from hubs before machine monitoring, or a machine never connected.
    var system: MachineSystem?
    var engine: MachineEngine = .herdr
    var engines: [DetectedEngine] = []
    /// The set of engine hosts the computer runs (docs/integrations/engines.md "Host sets"); nil from a hub before sets.
    /// `[]` is no terminal engine: `engine` still says herdr then, for older clients.
    var engineHosts: [String]? = nil
    /// The host for a start without an explicit workspace host when the machine has a host set.
    var engineDefault: String? = nil
    /// Its own desktop over VNC (#18142); nil unless it is a Linux computer and the hub's screen-share module is on.
    var desktop: MachineDesktop? = nil
    /// Operating it through Cua Driver; nil while the hub's plugin cua is off or it is not a Mac.
    var computer: MachineComputer? = nil
    /// Its ego lite for the assistant; nil while the hub's plugin ego is off or it is not a Mac.
    var browser: MachineBrowser? = nil
    /// The iPhones paired with it the assistant may operate; nil while the hub's extension iphone is off or it can't reach iPhones.
    var iphone: MachineIPhone? = nil
    /// Sharing its clipboard with the phone (#3064); nil from hubs before it.
    var clipboard: MachineClipboard? = nil
    /// Hub mesh (docs/archive/operations/plan-hub-mesh.md 2.6): the hub that owns the computer in its group, its name, the computer's own
    /// id across hubs, and how the hub reaches it. nil from hubs before the mesh.
    var hubID: String? = nil
    var hubName: String? = nil
    var machineUID: String? = nil
    var route: MachineHubRoute? = nil
    /// The group of paired hubs this machine came from (docs/protocol/multi-hub.md); nil for the default group. The app's own,
    /// never sent by a hub.
    var hubGroup: String? = nil
    /// With several groups, the group's name, for lists to say where a machine is (`title`); nil with one group.
    var groupLabel: String? = nil
    /// `pending` while it waits for the user's It's Mine (feature machine_trust); nil = confirmed. Kept as the hub's
    /// word: another value reads as confirmed.
    var trust: String? = nil
    /// What kind of trouble `error` is (node_service_down, link_offline, never_connected, node_outdated, or a word this
    /// app does not know, which shows `error`); `error` keeps the hub's own words.
    var errorCode: String? = nil
    /// The manager it belongs to (docs/protocol/protocol.md "Per-manager routing"); nil from a hub before managers. While
    /// that manager is offline the computer is too, and only comes back with it (`ManagerRoster.offlineManager`).
    var manager: String? = nil

    enum CodingKeys: String, CodingKey {
        case id, name, kind, icon, online, error, hostname, os, arch, home, system, engine, engines, desktop, computer, browser, iphone, clipboard, route, trust, manager
        case engineHosts = "engine_hosts", engineDefault = "engine_default"
        case errorCode = "error_code"
        case sshHost = "ssh_host", herdrVersion = "herdr_version", claudeVersion = "claude_version", lastSeen = "last_seen"
        case nodeMismatch = "node_mismatch", nodeVersion = "node_version", deploying, deployError = "deploy_error"
        case canDeploy = "can_deploy", deployReason = "deploy_reason", deployPhase = "deploy_phase"
        case linkSwitch = "link_switch"
        case hubID = "hub_id", hubName = "hub_name", machineUID = "machine_uid", hubGroup = "app_hub_group",
             groupLabel = "app_group_label"
    }

    var symbol: String {
        switch icon {
        case "server": Theme.Icon.server
        case "desktop": Theme.Icon.machine
        default: Theme.Icon.laptop
        }
    }
}

/// An SSH computer's eligibility for, or progress through, the hub-owned switch to Persona Link (#10662).
/// `phase` and the reason/error codes stay as wire words so newer hubs remain decodable; clients localize them.
nonisolated struct MachineLinkSwitch: Codable, Hashable, Sendable {
    var available: Bool
    var reason: String?
    var phase: String?
    var error: String?
    var rollbackUnconfirmed: Bool?
    var at: Date?

    init(available: Bool, reason: String? = nil, phase: String? = nil, error: String? = nil,
         rollbackUnconfirmed: Bool? = nil, at: Date? = nil) {
        self.available = available
        self.reason = reason
        self.phase = phase
        self.error = error
        self.rollbackUnconfirmed = rollbackUnconfirmed
        self.at = at
    }

    enum CodingKeys: String, CodingKey {
        case available, reason, phase, error, at
        case rollbackUnconfirmed = "rollback_unconfirmed"
    }
}

// Keep memberwise construction while decoding older hubs and future engines safely.
extension Machine {
    nonisolated init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        id = try c.decode(String.self, forKey: .id)
        name = try c.decode(String.self, forKey: .name)
        kind = try c.decode(String.self, forKey: .kind)
        icon = try c.decodeIfPresent(String.self, forKey: .icon)
        sshHost = try c.decodeIfPresent(String.self, forKey: .sshHost)
        online = try c.decode(Bool.self, forKey: .online)
        error = try c.decodeIfPresent(String.self, forKey: .error)
        hostname = try c.decodeIfPresent(String.self, forKey: .hostname)
        os = try c.decodeIfPresent(String.self, forKey: .os)
        arch = try c.decodeIfPresent(String.self, forKey: .arch)
        home = try c.decodeIfPresent(String.self, forKey: .home)
        herdrVersion = try c.decodeIfPresent(String.self, forKey: .herdrVersion)
        claudeVersion = try c.decodeIfPresent(String.self, forKey: .claudeVersion)
        lastSeen = try c.decodeIfPresent(Date.self, forKey: .lastSeen)
        nodeMismatch = try c.decodeIfPresent(Bool.self, forKey: .nodeMismatch)
        nodeVersion = try c.decodeIfPresent(String.self, forKey: .nodeVersion)
        deploying = try c.decodeIfPresent(Bool.self, forKey: .deploying)
        deployError = try c.decodeIfPresent(String.self, forKey: .deployError)
        canDeploy = try c.decodeIfPresent(Bool.self, forKey: .canDeploy)
        deployReason = try c.decodeIfPresent(String.self, forKey: .deployReason)
        deployPhase = try c.decodeIfPresent(String.self, forKey: .deployPhase)
        linkSwitch = c.decodeLossyIfPresent(MachineLinkSwitch.self, forKey: .linkSwitch)
        system = try c.decodeIfPresent(MachineSystem.self, forKey: .system)
        engine = try c.decodeIfPresent(MachineEngine.self, forKey: .engine) ?? .herdr
        engines = try c.decodeIfPresent([DetectedEngine].self, forKey: .engines) ?? []
        engineHosts = c.decodeLossyIfPresent([String].self, forKey: .engineHosts)
        engineDefault = c.decodeLossyIfPresent(String.self, forKey: .engineDefault)
        desktop = c.decodeLossyIfPresent(MachineDesktop.self, forKey: .desktop)
        computer = c.decodeLossyIfPresent(MachineComputer.self, forKey: .computer)
        browser = c.decodeLossyIfPresent(MachineBrowser.self, forKey: .browser)
        iphone = c.decodeLossyIfPresent(MachineIPhone.self, forKey: .iphone)
        clipboard = c.decodeLossyIfPresent(MachineClipboard.self, forKey: .clipboard)
        hubID = c.decodeLossyIfPresent(String.self, forKey: .hubID)
        hubName = c.decodeLossyIfPresent(String.self, forKey: .hubName)
        machineUID = c.decodeLossyIfPresent(String.self, forKey: .machineUID)
        route = c.decodeLossyIfPresent(MachineHubRoute.self, forKey: .route)
        hubGroup = try c.decodeIfPresent(String.self, forKey: .hubGroup)
        groupLabel = c.decodeLossyIfPresent(String.self, forKey: .groupLabel)
        trust = c.decodeLossyIfPresent(String.self, forKey: .trust)
        errorCode = c.decodeLossyIfPresent(String.self, forKey: .errorCode)
        manager = c.decodeLossyIfPresent(String.self, forKey: .manager)
    }
}

/// How the hub the app is connected to reaches a machine (docs/archive/operations/plan-hub-mesh.md 2.6): directly (`local`, `ssh`,
/// `tailcat`, `link`) or through another hub of its group (`peer`, `hops` links away).
nonisolated struct MachineHubRoute: Codable, Hashable, Sendable {
    var via: String
    var hops: Int = 0
    var rttMS: Int? = nil

    enum CodingKeys: String, CodingKey {
        case via, hops
        case rttMS = "rtt_ms"
    }

    init(via: String, hops: Int = 0, rttMS: Int? = nil) {
        self.via = via
        self.hops = hops
        self.rttMS = rttMS
    }

    init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        via = c.decodeLossy(String.self, forKey: .via, default: "")
        hops = c.decodeLossy(Int.self, forKey: .hops, default: 0)
        rttMS = c.decodeLossyIfPresent(Int.self, forKey: .rttMS)
    }
}

nonisolated extension Machine {
    /// The group it came from ("" = the default group).
    var group: String {
        get { hubGroup ?? "" }
        set { hubGroup = newValue.isEmpty ? nil : newValue }
    }
    /// Which machine across groups: the same machine id can be in two groups.
    var ref: MachineRef { MachineRef(group: group, id: id) }
    /// What lists call it: its name, and with several groups the group's ("MacBook · Work").
    var title: String { groupLabel.map { "\(name) · \($0)" } ?? name }
    /// Waiting for the user to say it is theirs: no agents, no keys, not offered where a computer is picked.
    var isPending: Bool { trust == "pending" }
    /// Added but never online once (`never_connected`, or waiting with no `last_seen`): not Offline, it was never there.
    var neverConnected: Bool {
        !online && (errorCode == "never_connected" || (isPending && (lastSeen?.timeIntervalSince1970 ?? 0) <= 0))
    }
    /// Its disconnect is expected while the hub moves it from SSH to Persona Link, not a new connection failure.
    var linkSwitchRunning: Bool {
        switch linkSwitch?.phase {
        case "checking", "installing", "connecting", "rolling_back": true
        default: false
        }
    }
}

/// A machine across groups of hubs (docs/protocol/multi-hub.md): its group and the id its hub gives it.
nonisolated struct MachineRef: Hashable, Sendable, Codable {
    var group: String
    var id: String

    init(group: String = "", id: String) {
        self.group = group
        self.id = id
    }

    /// The machine id, or "group|machine id" for another group: what pickers and filters remember.
    var path: String { group.isEmpty ? id : group + "|" + id }

    init(path: String) {
        if let bar = path.firstIndex(of: "|") {
            self.init(group: String(path[..<bar]), id: String(path[path.index(after: bar)...]))
        } else {
            self.init(id: path)
        }
    }
}


nonisolated struct MachineEngine: RawRepresentable, Codable, Hashable, CaseIterable, Identifiable, Sendable {
    var rawValue: String
    init(rawValue: String) { self.rawValue = rawValue }
    static let herdr = Self(rawValue: "herdr")
    static let herdrApp = Self(rawValue: "herdr-core")
    static let herdrBoth = Self(rawValue: "herdr-both")
    static let orca = Self(rawValue: "orca")
    /// Tern's terminals (docs/integrations/engines.md): its sessions are spaces, its tabs slots, its blocks panes
    /// (`tern:<block id>`).
    static let tern = Self(rawValue: "tern")
    /// Rex's terminals (docs/integrations/engines.md): its sessions are spaces, its windows slots, its blocks panes
    /// (`rex:<block id>`).
    static let rex = Self(rawValue: "rex")
    /// Paseo's agents (docs/integrations/paseo.md): no terminal; the node runs a bridge to the Paseo daemon.
    static let paseo = Self(rawValue: "paseo")
    /// Cindy's agents (docs/integrations/engines.md): no terminal; the node runs a bridge to Cindy.
    static let cindy = Self(rawValue: "cindy")
    /// T3 Code's threads (docs/integrations/engines.md "T3 Code"): no terminal; the node runs a bridge to T3 Code's server.
    static let t3code = Self(rawValue: "t3code")
    /// No terminal engine: the empty host set (docs/integrations/engines.md "Host sets"), for a computer whose sessions
    /// are only the desktop apps' (#3302). Not a hub engine id: saved as `{"hosts": []}`, and not in `allCases`.
    static let noEngine = Self(rawValue: "none")
    static let allCases: [Self] = [.herdr, .herdrApp, .herdrBoth, .orca, .tern, .rex, .paseo, .cindy, .t3code]
    var id: String { rawValue }
    var name: String {
        switch self {
        case .herdr: "herdr"
        case .herdrApp: "Herdr App"
        case .herdrBoth: "herdr + Herdr App"
        case .orca: "Orca"
        case .tern: "Tern"
        case .rex: "Rex"
        case .paseo: "Paseo"
        case .cindy: "Cindy"
        case .t3code: "T3 Code"
        case .noEngine: String(localized: "No Terminal Engine")
        default: rawValue
        }
    }
    var detail: String? {
        switch self {
        case .herdr: String(localized: "herdr in a terminal")
        case .herdrApp: String(localized: "Terminals in the desktop app")
        case .herdrBoth: String(localized: "Sessions from both the terminal and the desktop app")
        case .orca: String(localized: "Terminals and chats in Orca")
        case .tern: String(localized: "Terminals in Tern")
        case .rex: String(localized: "Terminals in Rex")
        case .paseo: String(localized: "Agents in Paseo")
        case .cindy: String(localized: "Agents in Cindy")
        case .t3code: String(localized: "Agents in T3 Code")
        case .noEngine: String(localized: "Sessions of the desktop apps only")
        default: nil
        }
    }

    /// The hosts a single engine stands for, as the hub's `EngineHostsOf`: herdr and Herdr App for herdr + Herdr App,
    /// else itself.
    static func hosts(of engine: Self) -> [String] {
        engine == .herdrBoth ? [Self.herdr.rawValue, Self.herdrApp.rawValue] : [engine.rawValue]
    }

    /// The default host a single engine stands for: herdr for herdr + Herdr App, else itself.
    static func defaultHost(of engine: Self) -> String { engine == .herdrBoth ? Self.herdr.rawValue : engine.rawValue }

    /// An engine's or a terminal host's name as people see it ("Orca", "Herdr App"), never its raw id: host badges and
    /// the words that name a session's engine (#17056, the web's `engineName`). A host this app does not know keeps its id.
    static func displayName(_ id: String) -> String {
        guard !id.isEmpty, id != Self.noEngine.rawValue else { return id }
        return Self(rawValue: id).name
    }

    init(from decoder: Decoder) throws {
        rawValue = try decoder.singleValueContainer().decode(String.self)
    }

    func encode(to encoder: Encoder) throws {
        var c = encoder.singleValueContainer()
        try c.encode(rawValue)
    }
}

nonisolated struct DetectedEngine: Codable, Hashable, Identifiable, Sendable {
    var id: String
    var name: String
    var available: Bool
    var version: String?
    var note: String?
    var state: String? = nil
}

/// What a Mac can do for the live-screen hardware video channel (#3954, docs/extensions/computer-use.md "Live screen
/// video"): the capture-and-encode helper Persona Screen is present (`version` > 0), which codecs it can encode, and
/// whether Screen Recording is granted for it. Absent from a Mac without the helper or from an older node, so the app
/// simply keeps showing RFB. `advertised` is the test the Picture / Quality switcher uses: the node offers the channel
/// at all, so there is a control worth showing.
nonisolated struct MachineScreenVideo: Codable, Hashable, Sendable {
    /// The wire protocol version the helper speaks; 0 or absent means no video.
    var version = 0
    /// The codecs the helper can encode, in preference order ("hevc", "h264").
    var codecs: [String] = []
    /// Screen Recording for Persona Screen: granted | missing | unknown. Missing keeps the phone on RFB.
    var permission: String? = nil
    /// The node has asked macOS for this helper version's grant (once), so Persona Screen is in System Settings' list;
    /// false while macOS's alert is still to come.
    var asked = false
    /// The ffmpeg with libx264 the user installed on the Mac, as its node found and tested it ("ffmpeg 9.0.2", #8859):
    /// x264 can be turned on for the Mac's live screen. Nil: none, or an older node.
    var x264: String? = nil

    enum CodingKeys: String, CodingKey { case version, codecs, permission, asked, x264 }

    init(version: Int = 0, codecs: [String] = [], permission: String? = nil, asked: Bool = false, x264: String? = nil) {
        self.version = version
        self.codecs = codecs
        self.permission = permission
        self.asked = asked
        self.x264 = x264
    }

    init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        version = try c.decodeIfPresent(Int.self, forKey: .version) ?? 0
        codecs = c.decodeLossy([String].self, forKey: .codecs, default: [])
        permission = try c.decodeIfPresent(String.self, forKey: .permission)
        asked = c.decodeLossy(Bool.self, forKey: .asked, default: false)
        x264 = c.decodeLossyIfPresent(String.self, forKey: .x264)
    }

    /// The node offers the video channel at all: the Picture / Quality switcher appears only then (#3954).
    var advertised: Bool { version > 0 }
}

/// What a Mac can do for pixel scrolling (#7775, docs/extensions/computer-use.md "Pixel scrolling"): its node takes the
/// live screen's scroll records out of the RFB stream for Persona Input (`version`: the record's version it reads), and
/// whether that helper may post events (Accessibility). Absent from a Mac without the helper or from an older node: the
/// phone then scrolls by wheel notches only and never sends a record.
nonisolated struct MachineScreenInput: Codable, Hashable, Sendable {
    /// The record's version the node reads; 0 or absent: none.
    var version = 0
    /// Accessibility (posting events) for Persona Input: granted | missing | unknown.
    var permission: String? = nil
    /// The node has asked macOS for this helper version's permission (once), so Persona Input is in System Settings' list.
    var asked = false

    enum CodingKeys: String, CodingKey { case version, permission, asked }

    init(version: Int = 0, permission: String? = nil, asked: Bool = false) {
        self.version = version
        self.permission = permission
        self.asked = asked
    }

    init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        version = try c.decodeIfPresent(Int.self, forKey: .version) ?? 0
        permission = try c.decodeIfPresent(String.self, forKey: .permission)
        asked = c.decodeLossy(Bool.self, forKey: .asked, default: false)
    }

    /// The node reads this phone's records (version 1).
    var reads: Bool { version >= 1 }
    /// Scroll records may go: the node reads them and the helper may post them.
    var granted: Bool { reads && permission == "granted" }
}

/// What a Mac can do for the live screen's Phone Screen mode (#9314, docs/extensions/computer-use.md "Phone Screen"): its
/// node's Persona Input can show one window on a portrait virtual display (`version`, the request set it speaks), and
/// whether that helper may move windows (Accessibility). Absent from a Mac without it or an older node: no mode offered.
nonisolated struct MachinePhoneScreen: Codable, Hashable, Sendable {
    var version = 0
    /// Accessibility (moving windows) for Persona Input: granted | missing.
    var permission: String? = nil

    var offered: Bool { version > 0 }
    var granted: Bool { permission == "granted" }
}

/// A request for Phone Screen (#9314): `op` start (`width` × `height`, the picture in points), windows, place (`pid`,
/// `window`) or stop, for the live screen whose RFB stream carries `pair`.
nonisolated struct PhoneScreenRequest: Encodable, Sendable {
    var pair: String
    var op: String
    var width: Double? = nil
    var height: Double? = nil
    var pid: Int32? = nil
    var window: UInt32? = nil
}

/// What the Mac answered: the virtual display and every display (start), the windows, the one placed.
nonisolated struct PhoneScreenReply: Decodable, Sendable {
    var display: MachineDisplay?
    var displays: [MachineDisplay]?
    var windows: [PhoneScreenWindow]?
    var placed: PhoneScreenWindow?
}

/// One of the Mac's windows for Phone Screen: its app, title, and whether it is on the phone's display now.
nonisolated struct PhoneScreenWindow: Decodable, Hashable, Sendable, Identifiable {
    var pid: Int32
    var window: UInt32
    var app: String
    var bundle: String?
    var title: String
    var minimized: Bool?
    var placed: Bool?

    var id: String { "\(pid)/\(window)" }
}

/// Nonisolated namespace for `Models.swift` wire structs that use property wrappers under
/// `-default-isolation MainActor` without tripping Swift's mutable-property isolation check.
nonisolated enum ModelsWireScope {
    /// A Mac the assistant may operate through Cua Driver (the hub's plugin cua, docs/extensions/computer-use.md). `enabled`: the user
    /// turned it on for this machine; the rest is what its node found when last asked, and only for an enabled one.
    /// A Linux computer's own desktop over VNC (#18142, the hub's proto.Desktop): what its node read of the RFB handshake on
    /// its loopback, before any sign-in. `vnc` says a server greeted; whether a sign-in or the first frame works is only
    /// known once the live screen connects.
    struct MachineDesktop: Codable, Hashable, Sendable {
        @DefaultFalse var vnc: Bool = false
        /// The loopback port it greeted on (configurable on the computer; 5900 by default and from a hub that sends none).
        @LossyOptional var port: Int? = nil
        /// Its greeting ("RFB 003.008").
        @LossyOptional var version: String? = nil
        /// The RFB security types it offered (1 None, 2 VNC Authentication, 19 VeNCrypt, 30 Apple Remote Desktop…).
        @DefaultEmpty var securityTypes: [Int] = []
        /// The live-screen hardware video channel this computer's node advertises (a Windows node with Persona Screen).
        @LossyOptional var screenVideo: MachineScreenVideo? = nil

        enum CodingKeys: String, CodingKey {
            case vnc, port, version
            case securityTypes = "security_types"
            case screenVideo = "screen_video"
        }

        /// The port the live screen's relay opens (…/ports/{port}/connect): the reported one when it is a port, else 5900.
        var vncPort: Int {
            guard let port, (1...65535).contains(port) else { return Self.defaultPort }
            return port
        }

        static let defaultPort = 5900

        /// The RFB security types the live screen's client signs in with (the screen-share module's RFBAuth.preferred;
        /// RFBAuthTests keeps the two the same): None, VNC Authentication, VeNCrypt's Plain, Apple Remote Desktop.
        static let signInTypes: Set<Int> = [1, 2, 19, 30]

        /// The app can sign in to it: it offered one of signInTypes, or offered none the node read (a refusal, or a server
        /// the handshake did not get that far with), which the live screen then explains itself.
        var signsIn: Bool { securityTypes.isEmpty || securityTypes.contains(where: Self.signInTypes.contains) }
    }

    struct MachineComputer: Codable, Hashable, Sendable {
        @DefaultFalse var enabled: Bool = false
        @DefaultFalse var installed: Bool = false
        @LossyOptional var version: String? = nil
        @DefaultFalse var daemon: Bool = false
        /// granted | missing | unknown
        @LossyOptional var accessibility: String? = nil
        @LossyOptional var screenRecording: String? = nil
        /// active | locked | away
        @LossyOptional var desktop: String? = nil
        @DefaultFalse var ready: Bool = false
        /// What is missing and what to do, in Chinese.
        @LossyOptional var note: String? = nil
        /// Installing Cua Driver or asking for its permissions (the page's buttons): the running one, or the last.
        @LossyOptional var job: ComputerJob? = nil
        /// macOS's Screen Sharing answers on the Mac: its live screen can be shown (VNC).
        @DefaultFalse var screenSharing: Bool = false
        /// 「扩展开着时不自动锁屏」 is on for it (#1507 b2).
        @DefaultFalse var noAutoLock: Bool = false
        /// x264 is on for its live screen (#8859; the plugin's screen_x264): its own ffmpeg encodes on a direct LAN route.
        @DefaultFalse var screenX264: Bool = false
        /// cua or lcu. Nil from a hub that only knows Cua Driver.
        @LossyOptional var backend: String? = nil
        /// The official ChatGPT desktop app is installed (LCU's runtime).
        @DefaultFalse var chatgpt: Bool = false
        /// The Mac's displays as arranged in its System Settings, read with `screenSharing` (empty from an older node).
        @DefaultEmpty var displays: [MachineDisplay] = []
        /// The live-screen hardware video channel this Mac can carry (#3954); nil from a Mac without the helper or an older node.
        @LossyOptional var screenVideo: MachineScreenVideo? = nil
        /// Pixel scrolling (#7775); nil from a Mac without Persona Input or an older node.
        @LossyOptional var screenInput: MachineScreenInput? = nil
        /// Phone Screen (#9314); nil from a node or helper without it.
        @LossyOptional var phoneScreen: MachinePhoneScreen? = nil

        enum CodingKeys: String, CodingKey {
            case enabled, installed, version, daemon, accessibility, desktop, ready, note, job, backend, chatgpt, displays
            case screenRecording = "screen_recording", screenSharing = "screen_sharing", noAutoLock = "no_auto_lock", screenVideo = "screen_video"
            case screenInput = "screen_input", screenX264 = "screen_x264", phoneScreen = "phone_screen"
        }

        /// The node has said how it is (a never-asked one has neither a verdict nor a note).
        var checked: Bool { ready || !(note ?? "").isEmpty }

        /// The macOS permissions it still lacks, by their names in System Settings.
        var missingPermissions: [String] {
            [(accessibility, String(localized: "Accessibility", comment: "macOS privacy setting name")), (screenRecording, String(localized: "Screen Recording", comment: "macOS privacy setting name"))].compactMap { $0.0 == "missing" ? $0.1 : nil }
        }
    }

    /// A Mac's ego lite, the browser the assistant drives (the hub's plugin ego, docs/plans/plan-ego-browser.md). `enabled`: the
    /// user turned it on for this machine; the rest is what its node found when last asked.
    struct MachineBrowser: Codable, Hashable, Sendable {
        @DefaultFalse var enabled: Bool = false
        @DefaultFalse var installed: Bool = false
        @LossyOptional var version: String? = nil
        /// Its first-run setup is done; `imported`, that setup took another browser's data.
        @DefaultFalse var setUp: Bool = false
        @DefaultFalse var imported: Bool = false
        /// Chromium's usage statistics: on | off | unknown.
        @LossyOptional var analytics: String? = nil
        @DefaultFalse var ready: Bool = false
        @LossyOptional var note: String? = nil
        @DefaultFalse var screenSharing: Bool = false
        @LossyOptional var job: ComputerJob? = nil
        /// As `MachineComputer.displays`.
        @DefaultEmpty var displays: [MachineDisplay] = []
        /// As `MachineComputer.screenVideo` (#3954): a Mac the plugin ego is on for shares the same live screen and helper.
        @LossyOptional var screenVideo: MachineScreenVideo? = nil
        /// As `MachineComputer.screenInput` (#7775).
        @LossyOptional var screenInput: MachineScreenInput? = nil
        /// Phone Screen (#9314), as for the computer.
        @LossyOptional var phoneScreen: MachinePhoneScreen? = nil

        enum CodingKeys: String, CodingKey {
            case enabled, installed, version, imported, analytics, ready, note, job, displays
            case setUp = "set_up", screenSharing = "screen_sharing", screenVideo = "screen_video", screenInput = "screen_input"
            case phoneScreen = "phone_screen"
        }

        /// The node has said how it is.
        var checked: Bool { ready || installed || !(note ?? "").isEmpty }
    }

    struct Launcher: Codable, Identifiable, Hashable, Sendable {
        var name: String
        /// What people call it where it has a name of its own: a Persona-managed provider's name, or the label a runtime
        /// gives its provider (Paseo's "Grok" for `grok`, #8261); nil for the others, which go by `name` (`title`).
        @LossyOptional var displayName: String? = nil
        var baseURL: String? = nil
        var model: String? = nil
        /// "codex" for plain codex or an alias running it (docs/integrations/codex.md「Starting from the phone」); nil: Claude Code.
        var agent: String? = nil
        /// The configured runtime kind, when the hub supplies one (claude, codex, or another runtime).
        @LossyOptional var agentType: String? = nil
        /// An agent runtime's launcher that can run the Persona assistant (DSH's, docs/integrations/runtimes.md「Assistant」).
        var assistant: Bool? = nil
        /// The runtime accepts manager-owned supervision instructions on a dedicated, per-session policy channel.
        var supervisionPolicy: Bool? = nil
        /// How its last check or start went on the computer the list is for (`GET …/machines/{id}/launchers`,
        /// docs/server/launcher-health.md); nil: never checked, a failure too old to count, or an older hub.
        @LossyOptional var health: LauncherHealth? = nil
        /// A Codex launcher the computer also starts with no first message (docs/integrations/codex.md「Starting without a
        /// first message」); nil from an older computer, whose Codex starts need one.
        var promptOptional: Bool? = nil
        /// Where the computer has it: zshrc, path, persona, a runtime's id, `claude_desktop` (`claudeDesktopSource`) or
        /// `codex_app` (`codexAppSource`).
        var source: String? = nil
        /// A Codex launcher the computer starts in a shell pane the user picked (Run Agent Here) and keeps that pane when the
        /// start fails (#5504); nil from an older computer, where Run Agent Here offers Claude Code only.
        var runHere: Bool? = nil
        /// The permission modes a start on it takes when its agent is not Claude Code (#8261, the node's `permission_modes`:
        /// Paseo's Grok, OpenCode or Codex): `default`, its own approval, sent as no mode, and `bypassPermissions` where it
        /// has an Allow Everything (`StartModes.listed`). Nil for Claude Code's launchers, which take its five, for the
        /// others, which take none, and from an older computer.
        @LossyOptional var permissionModes: [String]? = nil
        /// Agy launchers the node tracks by profile: which Antigravity account/profile this launcher runs under, if any.
        /// Older nodes and non-Agy launchers leave this out; a bare "agy" launcher also has no profile id.
        var profileID: String? = nil
        /// Where this Agy launcher keeps its OAuth credentials ("file" or "keychain"); nil from older nodes.
        var isolationMode: String? = nil
        /// Running Agy sessions this launcher has (quota consumption, health records, cross-account gating); nil from older nodes.
        var activeSessions: Int? = nil
        /// Optional driver capability descriptor for this launcher's family (`proto.Launcher.Driver`).
        /// Nil from older hubs; clients fall back to built-in brand and capability tables.
        @LossyOptional var driver: DriverDescriptorWire? = nil
        var id: String { name }
        /// Resolved driver facts with descriptor priority and built-in/static fallback.
        var resolvedDriver: ResolvedDriver {
            resolveDriver(descriptor: driver, agent: runtimeAgent, defaultToClaudeWhenEmpty: false)
        }
        /// Stack-light family resolution for hot predicates.
        var resolvedFamily: DriverFamily {
            resolveDriverFamily(descriptor: driver, agent: runtimeAgent, defaultToClaudeWhenEmpty: false)
        }
        /// What the pickers show: its display name, the driver descriptor's or built-in CLI's name, or its startup name.
        var title: String {
            let trimmed = displayName?.trimmingCharacters(in: .whitespacesAndNewlines)
            let label = trimmed?.isEmpty == false ? trimmed : nil
            return Self.traeCLITitle(name: name, source: source, agent: runtimeAgent, baseURL: baseURL, displayName: label)
                ?? Self.builtinTitle(name: name, displayName: label, driver: driver)
        }
        /// Canonical product titles shown for built-in launchers when no explicit custom `display_name` is set.
        static let builtinTitles: [String: String] = [
            "claude": DriverDescriptorBuiltins.claude.effectiveDisplayName ?? "Claude Code",
            "codex": DriverDescriptorBuiltins.codex.effectiveDisplayName ?? "Codex",
            "claude-desktop": "Claude Desktop",
            "codex-app": "Codex App",
            "traex": DriverDescriptorBuiltins.traex.effectiveDisplayName ?? Session.traeCLIName,
            "traecli": DriverDescriptorBuiltins.traex.effectiveDisplayName ?? Session.traeCLIName,
            "trae-cli": DriverDescriptorBuiltins.traex.effectiveDisplayName ?? Session.traeCLIName,
            "agy": "Antigravity CLI",
            "omp": "Oh My Pi",
            "cursor": "Cursor",
            "gemini": "Gemini CLI",
        ]
        static func builtinTitle(name: String, displayName: String? = nil, driver: DriverDescriptorWire? = nil) -> String {
            let trimmed = displayName?.trimmingCharacters(in: .whitespacesAndNewlines)
            let label = trimmed?.isEmpty == false ? trimmed : nil
            if let label, label.caseInsensitiveCompare(name) != .orderedSame {
                return label
            }
            if let driver, let driverName = driver.effectiveDisplayName, driver.matchesIdentity(name) {
                return driverName
            }
            return builtinTitles[name.lowercased()] ?? label ?? name
        }
        /// Older hubs and runtime providers can supply a legacy label. Keep other labels chosen by the user.
        static func traeCLITitle(name: String, source: String?, agent: String?, baseURL: String?, displayName: String?) -> String? {
            guard DriverDescriptorBuiltins.traex.matchesIdentity(name),
                  displayName.map(Session.isTraeCLIName) ?? true else { return nil }
            if agent == MachineEngine.paseo.rawValue { return Session.traeCLIName }
            guard isMachineSource(source),
                  DriverDescriptorBuiltins.traex.matchesIdentity(agent) || baseURL == "(traex)"
            else { return nil }
            return Session.traeCLIName
        }
        /// The launcher that starts the session in Claude's desktop app (docs/integrations/claude-integration.md「New sessions
        /// in the desktop app」): with no folder it runs in the app's scratch folder, and a new folder is made for it.
        var startsInDesktopApp: Bool { source == Self.claudeDesktopSource || source == Self.codexAppSource }
        static let claudeDesktopSource = "claude_desktop"
        /// The launcher that starts the chat in the Codex App (#5726, docs/integrations/codex.md):
        /// a Codex launcher (`agent` codex) whose chat with no folder goes among the App's chats in no project.
        static let codexAppSource = "codex_app"
        /// A Codex start sends its first message with it and waits for the thread Codex makes.
        var isCodex: Bool { resolvedFamily == .codex }
        /// A TRAE CLI launcher, resolved via descriptor first and alias-folded fallback.
        var isTraex: Bool { resolvedFamily == .traex }
        /// Claude Code (or an older launcher that does not name an agent).
        var isClaude: Bool {
            if let family = driver?.family, family.isKnown || !family.rawValue.isEmpty {
                return family == .claude
            }
            let kind = runtimeAgent?.trimmingCharacters(in: .whitespacesAndNewlines) ?? ""
            return kind.isEmpty || resolvedFamily == .claude
        }
        /// A CLI launcher discovered on the computer, including the source-less responses of older hubs.
        var isMachineLauncher: Bool { Self.isMachineSource(source) }
        private static func isMachineSource(_ source: String?) -> Bool {
            source == nil || source == "" || source == "zshrc" || source == "path" || source == "builtin"
        }
        /// The node starts Oh My Pi only under its own launcher name.
        var startsOmp: Bool {
            guard name == "omp", isMachineLauncher else { return false }
            guard let kind = runtimeAgent, !kind.isEmpty else { return true }
            return kind == "omp"
        }
        /// The hub's configured kind wins when present; an empty or missing value falls back to the node's agent.
        var runtimeAgent: String? { agentType?.isEmpty == false ? agentType : agent }
        /// Starting it needs a first message: a Codex on a computer that cannot open it without one.
        var needsFirstMessage: Bool {
            if let promptOptional { return isCodex && !promptOptional }
            if driver?.behaviors?.firstMessageDirectStart == true { return false }
            return isCodex
        }

        enum CodingKeys: String, CodingKey {
            case name, model, agent, assistant, health, source, driver
            case displayName = "display_name", agentType = "agent_type", supervisionPolicy = "supervision_policy"
            case baseURL = "base_url"
            case promptOptional = "prompt_optional"
            case runHere = "run_here"
            case permissionModes = "permission_modes"
            case profileID = "profile_id"
            case isolationMode = "isolation_mode"
            case activeSessions = "active_sessions"
        }
    }
}

typealias MachineDesktop = ModelsWireScope.MachineDesktop
typealias MachineComputer = ModelsWireScope.MachineComputer
typealias MachineBrowser = ModelsWireScope.MachineBrowser
typealias Launcher = ModelsWireScope.Launcher

/// One of a Mac's displays, as its node read it (docs/extensions/computer-use.md "Displays"): the frame in points in the
/// global display space (origin at the top-left corner of the main display, y down); `id` is macOS's display number.
nonisolated struct MachineDisplay: Codable, Hashable, Sendable {
    var id: Int
    var x: Double
    var y: Double
    var width: Double
    var height: Double
    var main: Bool = false
    /// Pixels per point (2 for Retina, #9314): Screen Sharing draws each display at its own pixels. 0 from an older node.
    var scale: Double = 0

    init(id: Int, x: Double, y: Double, width: Double, height: Double, main: Bool = false, scale: Double = 0) {
        self.id = id
        self.x = x
        self.y = y
        self.width = width
        self.height = height
        self.main = main
        self.scale = scale
    }

    init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        id = try c.decode(Int.self, forKey: .id)
        x = try c.decode(Double.self, forKey: .x)
        y = try c.decode(Double.self, forKey: .y)
        width = try c.decode(Double.self, forKey: .width)
        height = try c.decode(Double.self, forKey: .height)
        main = try c.decodeIfPresent(Bool.self, forKey: .main) ?? false
        scale = c.decodeLossy(Double.self, forKey: .scale, default: 0)
    }

    var frame: CGRect { CGRect(x: x, y: y, width: width, height: height) }
}

/// One install or grant the node runs for the machine page (docs/extensions/computer-use.md「One-tap installation」).
/// An app the user always allowed the assistant to operate on a Mac (docs/extensions/computer-use.md「Locking, preventing sleep and per-App approval」c).
nonisolated struct ComputerApp: Codable, Hashable, Sendable, Identifiable {
    var bundleID: String
    var name: String
    var id: String { bundleID }

    enum CodingKeys: String, CodingKey {
        case bundleID = "bundle_id", name
    }
}

nonisolated struct ComputerJob: Codable, Hashable, Sendable {
    /// install | grant (Cua, ego); pair | forget | install | prepare (an iPhone's, #8199)
    var kind: String
    /// running | done | failed | cancelled
    var state: String
    var step: String? = nil
    var error: String? = nil
    /// An iPhone job's code: while it runs, what it waits for at the phone (trust_pending, locked); once failed, why.
    var code: String? = nil
    /// An iPhone job's iPhone.
    var device: String? = nil
    /// The computer's start time, shared by every status for this job.
    var started: Date? = nil

    var running: Bool { state == "running" }
}

extension Machine {
    nonisolated var engineName: String {
        engineHosts?.isEmpty == true ? MachineEngine.noEngine.name : engines.first { $0.id == engine.rawValue }?.name ?? engine.name
    }

    /// An engine's name on this computer: the node's own words, else this app's (`MachineEngine.displayName`).
    nonisolated func engineName(_ id: String) -> String {
        if let named = engines.first(where: { $0.id == id })?.name, !named.isEmpty { return named }
        return MachineEngine.displayName(id)
    }

    /// The computer enables several engines that no single choice stands for (herdr, Orca and Paseo checked on the web,
    /// #17052): Choose Engine can show only one, so it names the set, points to the web to edit it, and a pick inside it
    /// only moves the default (`EngineSelectionModel.saveOf`). herdr with Herdr App and herdr the default is the
    /// herdr + Herdr App choice, not a set. The same rule as Android's `Engines.isSet`.
    nonisolated var isEngineSet: Bool {
        guard let hosts = engineHosts, hosts.count >= 2 else { return false }
        let fallback = engine.rawValue
        let chosen = engineDefault.flatMap { $0.isEmpty ? nil : $0 } ?? fallback
        return Set(hosts) != Set(MachineEngine.hosts(of: engine)) || chosen != MachineEngine.defaultHost(of: engine)
    }

    /// A set's default engine, where new sessions from the phone start; the computer's engine from a hub that sent none.
    nonisolated var engineSetDefault: String {
        if let engineDefault, !engineDefault.isEmpty, engineHosts?.contains(engineDefault) == true { return engineDefault }
        return engine.rawValue.isEmpty ? MachineEngine.herdr.rawValue : engine.rawValue
    }

    /// A set's engines by name, in the hub's order: "herdr + Orca + Paseo".
    nonisolated var engineSetNames: String { (engineHosts ?? []).map { engineName($0) }.joined(separator: " + ") }

    /// What the machine page says the computer runs: the whole set when no single choice stands for it, else its engine.
    nonisolated var engineSummary: String { isEngineSet ? engineSetNames : engineName }

    /// The engines the computer enables: its host set, else the set its single engine stands for (an older hub).
    nonisolated var enabledHosts: [String] { engineHosts ?? MachineEngine.hosts(of: engine) }

    /// The engine its new sessions start in, by name, for words that say where to start one ("in Orca on this machine");
    /// herdr for a computer with no terminal engine, as Android says it.
    nonisolated var startEngineName: String {
        guard engineHosts?.isEmpty != true else { return MachineEngine.herdr.name }
        return engineName(isEngineSet ? engineSetDefault : (defaultStartHost ?? engine.rawValue))
    }

    /// The host a new session uses without a workspace. Older hubs report only the legacy engine.
    nonisolated var defaultStartHost: String? {
        guard engineHosts?.isEmpty != true else { return nil }
        if let engineDefault, !engineDefault.isEmpty { return engineDefault }
        return engine == .herdrBoth ? MachineEngine.herdr.rawValue : engine.rawValue
    }

    /// An explicit workspace host wins over the machine default, provided the machine enables it.
    nonisolated func supportsOmpStartModel(host: String?) -> Bool {
        let herdr = MachineEngine.herdr.rawValue
        let orca = MachineEngine.orca.rawValue
        let target: String? = if let host, !host.isEmpty { host } else { defaultStartHost }
        guard let target, target == herdr || target == orca else { return false }
        if let engineHosts { return engineHosts.contains(target) }
        if target == herdr { return engine == .herdr || engine == .herdrBoth }
        return engine == .orca
    }
}

/// A launcher's health on one computer (#1643): the hub's record of its latest check or Agent start there, within the
/// hours a failure counts. `state` ok / failing / repairing / blocked; `kind` the failure's class (not_in_terminal,
/// auth, model_route, cli_outdated, timeout, other); `error` the redacted raw text.
nonisolated struct LauncherHealth: Codable, Hashable, Sendable {
    var state: String
    var kind: String? = nil
    var error: String? = nil
    var checkedAt: Date? = nil

    enum CodingKeys: String, CodingKey {
        case state, kind, error
        case checkedAt = "checked_at"
    }

    static let blockedState = "blocked"
    /// A start's new terminal tab could not run the launcher or its claude, though the login shell can (#1642).
    static let notInTerminalKind = "not_in_terminal"
}

extension Launcher {
    /// Runs Claude Code or Codex, or is an agent runtime's launcher that says it can: what the Persona assistant can
    /// use (headless `claude -p`, `codex app-server`, the runtime). Mirrors the hub's assistant catalog and the web's
    /// `runsAssistant` (#12569): native Claude Code/Codex launchers, Persona-managed providers of those engines,
    /// managed Codex included, and runtimes that advertise the assistant. Other agents (TRAE CLI…) are left out; the
    /// node refuses them with a reason too.
    var runsAssistant: Bool {
        if let assistant { return assistant }
        if let uses = driver?.uses { return uses.hostedAssistant }
        guard baseURL != "(traex)" else { return false }
        // Older hubs can ignore purpose=assistant. A runtime's provider is not a shell command; keep the shell fallback
        // for hubs without capabilities. The hub's configured kind wins over the node's agent (`runtimeAgent`).
        let managed = source == "persona" || source == LegacyNames.product
        guard isMachineLauncher || managed else { return false }
        return isClaude || isCodex
    }
}

/// The launcher / model / effort (and optional 4D runtime/channel route) picked for one of the assistant's conversations,
/// which its next messages run on (#5033, `model_pick` on the session; docs/assistant/model-config.md "A conversation's own
/// model"). Absent: the conversation follows its default rule or keeps what it started with.
/// Stored behind an immutable copy-on-write box so `Session` stays lean on Debug stacks (`MainPagesStackTests`).
nonisolated struct ModelPick: Codable, Hashable, Sendable {
    private final class Storage: Hashable, Sendable {
        let launcher: String
        let model: String?
        let effort: String?
        let runtime: String?
        let channel: String?
        let pinned: Bool?

        init(launcher: String, model: String?, effort: String?, runtime: String?, channel: String?, pinned: Bool?) {
            self.launcher = launcher
            self.model = model
            self.effort = effort
            self.runtime = runtime
            self.channel = channel
            self.pinned = pinned
        }

        static func == (lhs: Storage, rhs: Storage) -> Bool {
            lhs === rhs || (
                lhs.launcher == rhs.launcher &&
                lhs.model == rhs.model &&
                lhs.effort == rhs.effort &&
                lhs.runtime == rhs.runtime &&
                lhs.channel == rhs.channel &&
                lhs.pinned == rhs.pinned
            )
        }

        func hash(into hasher: inout Hasher) {
            hasher.combine(launcher)
            hasher.combine(model)
            hasher.combine(effort)
            hasher.combine(runtime)
            hasher.combine(channel)
            hasher.combine(pinned)
        }
    }

    private var storage: Storage

    var launcher: String {
        get { storage.launcher }
        set { storage = Storage(launcher: newValue, model: model, effort: effort, runtime: runtime, channel: channel, pinned: pinned) }
    }
    var model: String? {
        get { storage.model }
        set { storage = Storage(launcher: launcher, model: newValue, effort: effort, runtime: runtime, channel: channel, pinned: pinned) }
    }
    var effort: String? {
        get { storage.effort }
        set { storage = Storage(launcher: launcher, model: model, effort: newValue, runtime: runtime, channel: channel, pinned: pinned) }
    }
    var runtime: String? {
        get { storage.runtime }
        set { storage = Storage(launcher: launcher, model: model, effort: effort, runtime: newValue, channel: channel, pinned: pinned) }
    }
    var channel: String? {
        get { storage.channel }
        set { storage = Storage(launcher: launcher, model: model, effort: effort, runtime: runtime, channel: newValue, pinned: pinned) }
    }
    /// True when the conversation's own pick is pinned so Switch all models leaves it alone (#31884).
    var pinned: Bool? {
        get { storage.pinned }
        set { storage = Storage(launcher: launcher, model: model, effort: effort, runtime: runtime, channel: channel, pinned: newValue) }
    }

    var isPinned: Bool { pinned == true }

    init(launcher: String, model: String? = nil, effort: String? = nil,
         runtime: String? = nil, channel: String? = nil, pinned: Bool? = nil) {
        storage = Storage(launcher: launcher, model: model, effort: effort, runtime: runtime, channel: channel, pinned: pinned)
    }

    enum CodingKeys: String, CodingKey { case launcher, model, effort, runtime, channel, pinned }

    init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        let launcher = try c.decode(String.self, forKey: .launcher)
        let model = try c.decodeIfPresent(String.self, forKey: .model)
        let effort = try c.decodeIfPresent(String.self, forKey: .effort)
        let runtime = try c.decodeIfPresent(String.self, forKey: .runtime)
        let channel = try c.decodeIfPresent(String.self, forKey: .channel)
        let pinned = try c.decodeIfPresent(Bool.self, forKey: .pinned)
        storage = Storage(launcher: launcher, model: model, effort: effort, runtime: runtime, channel: channel, pinned: pinned)
    }

    func encode(to encoder: Encoder) throws {
        var c = encoder.container(keyedBy: CodingKeys.self)
        try c.encode(launcher, forKey: .launcher)
        try c.encodeIfPresent(model, forKey: .model)
        try c.encodeIfPresent(effort, forKey: .effort)
        try c.encodeIfPresent(runtime, forKey: .runtime)
        try c.encodeIfPresent(channel, forKey: .channel)
        try c.encodeIfPresent(pinned, forKey: .pinned)
    }

    /// True when the pick names either a concrete launcher or an explicit execution route dimension.
    var hasSelection: Bool {
        !launcher.isEmpty || !(runtime ?? "").isEmpty || !(channel ?? "").isEmpty
    }
}

/// A model picked while the Agent worked, waiting for its turn to end (`pending_model`, docs/protocol/protocol.md "Queuing
/// a model change", #38346): the model, the effort to run it with, and why it was dropped when switching failed
/// (`error`; a failed pick is only shown). A reference, so `Session` stays lean on Debug stacks (`MainPagesStackTests`).
nonisolated final class QueuedModel: Codable, Hashable, Sendable {
    let model: String
    let effort: String?
    let error: String?

    init(model: String, effort: String? = nil, error: String? = nil) {
        self.model = model
        self.effort = effort.flatMap { $0.isEmpty ? nil : $0 }
        self.error = error.flatMap { $0.isEmpty ? nil : $0 }
    }

    enum CodingKeys: String, CodingKey { case model, effort, error }

    convenience init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        let model = try c.decode(String.self, forKey: .model)
        guard !model.isEmpty else { throw DecodingError.dataCorruptedError(forKey: .model, in: c, debugDescription: "empty model") }
        self.init(model: model, effort: try? c.decodeIfPresent(String.self, forKey: .effort), error: try? c.decodeIfPresent(String.self, forKey: .error))
    }

    func encode(to encoder: Encoder) throws {
        var c = encoder.container(keyedBy: CodingKeys.self)
        try c.encode(model, forKey: .model)
        try c.encodeIfPresent(effort, forKey: .effort)
        try c.encodeIfPresent(error, forKey: .error)
    }

    static func == (lhs: QueuedModel, rhs: QueuedModel) -> Bool {
        lhs === rhs || (lhs.model == rhs.model && lhs.effort == rhs.effort && lhs.error == rhs.error)
    }

    func hash(into hasher: inout Hasher) {
        hasher.combine(model)
        hasher.combine(effort)
        hasher.combine(error)
    }
}

/// Four-dimension execution spec (`server/internal/proto/execspec.go`). Empty dimensions are inherited.
nonisolated struct ExecutionSpec: Codable, Hashable, Sendable {
    var runtime: String? = nil
    var channel: String? = nil
    var model: String? = nil
    var effort: String? = nil
}

/// One runtime declaration from `GET /api/v1/execution/catalog`.
nonisolated struct ExecutionRuntimeCapability: Decodable, Hashable, Sendable {
    var runtime: String
    var protocols: [String]? = nil
    var efforts: [String]? = nil
    var managed: Bool? = nil
}

/// One protocol edge declared on a managed channel model.
nonisolated struct ExecutionChannelEdge: Decodable, Hashable, Sendable {
    var `protocol`: String
    var tier: String
}

/// One model entry offered by a channel in `ExecutionCatalog`.
nonisolated struct ExecutionChannelModel: Decodable, Hashable, Sendable {
    var canonical: String
    var name: String? = nil
    var efforts: [String]? = nil
    var defaultEffort: String? = nil
    var edges: [ExecutionChannelEdge]? = nil

    enum CodingKeys: String, CodingKey {
        case canonical, name, efforts, edges
        case defaultEffort = "default_effort"
    }
}

/// Model-selection policy on a channel (`fixed` vs `passthrough`).
nonisolated struct ExecutionModelPolicy: Decodable, Hashable, Sendable {
    var mode: String
}

/// One channel supply from `GET /api/v1/execution/catalog`.
nonisolated struct ExecutionChannelSupply: Decodable, Hashable, Sendable {
    var name: String
    var displayName: String? = nil
    var kind: String
    var runtime: String? = nil
    var runtimes: [String]? = nil
    var models: [ExecutionChannelModel]? = nil
    var modelPolicy: ExecutionModelPolicy? = nil

    enum CodingKeys: String, CodingKey {
        case name, kind, runtime, runtimes, models
        case displayName = "display_name", modelPolicy = "model_policy"
    }
}

/// Machine readiness entry in `ExecutionCatalog`.
nonisolated struct ExecutionMachineReadiness: Decodable, Hashable, Sendable {
    var machine: String
    var name: String? = nil
    var online: Bool
    var known: Bool
    var runtimes: [String]? = nil
    var channels: [String]? = nil
}

/// Verdict for a `(runtime, channel, model, effort)` combination on a machine.
nonisolated struct ExecutionCombinationVerdict: Decodable, Hashable, Sendable {
    var spec: ExecutionSpec
    var level: String
    var tier: String? = nil
    var recommended: Bool? = nil
}

/// `GET /api/v1/execution/catalog` response (`server/internal/proto/execspec.go`).
nonisolated struct ExecutionCatalog: Decodable, Hashable, Sendable {
    var runtimes: [ExecutionRuntimeCapability]
    var channels: [ExecutionChannelSupply]
    var machines: [ExecutionMachineReadiness]
    var verdicts: [ExecutionCombinationVerdict]? = nil
}

/// A launcher or provider the main chat can't run on a machine, and why in the hub's words
/// (`unavailable` of `GET …/machines/{id}/launchers?purpose=assistant`, #5033). New Agent's list (`agent.new`) has
/// the same shape for the Persona-managed providers whose own-service rule leaves them out there (#8109).
nonisolated struct UnavailableLauncher: Codable, Identifiable, Hashable, Sendable {
    var name: String
    var displayName: String?
    /// launcher | api
    var kind: String?
    var agent: String?
    /// A direct API provider's protocol: messages | responses | chat.
    var api: String?
    /// The hub's machine-readable refusal code (`launcher_out_of_scope`, `api_protocol`…).
    var code: String?
    /// The refusal, in the request's language.
    var reason: String
    var id: String { name }

    enum CodingKeys: String, CodingKey {
        case name, kind, agent, code, reason
        case displayName = "display_name", api
    }
}

/// Server catalog defaults for an Antigravity Orchestrator model (`orchestrator` on `AgentModel`).
nonisolated struct OrchestratorSpec: Codable, Hashable, Sendable {
    var defaultPlanner: String? = nil
    var defaultExecutor: String? = nil

    enum CodingKeys: String, CodingKey {
        case defaultPlanner = "default_planner"
        case defaultExecutor = "default_executor"
    }
}

/// Selected planner and executor sub-models for an Antigravity Orchestrator model (`orchestrator` wire object).
nonisolated struct OrchestratorConfig: Codable, Hashable, Sendable {
    var planner: String? = nil
    var executor: String? = nil

    enum CodingKeys: String, CodingKey {
        case planner, executor
    }

    init(planner: String? = nil, executor: String? = nil) {
        self.planner = planner
        self.executor = executor
    }

    var isEmpty: Bool { Self.clean(planner) == nil && Self.clean(executor) == nil }

    func normalized() -> OrchestratorConfig? {
        let p = Self.clean(planner)
        let e = Self.clean(executor)
        guard p != nil || e != nil else { return nil }
        return OrchestratorConfig(planner: p, executor: e)
    }

    func encode(to encoder: any Encoder) throws {
        var c = encoder.container(keyedBy: CodingKeys.self)
        if let planner = Self.clean(planner) { try c.encode(planner, forKey: .planner) }
        if let executor = Self.clean(executor) { try c.encode(executor, forKey: .executor) }
    }

    private static func clean(_ value: String?) -> String? {
        guard let trimmed = value?.trimmingCharacters(in: .whitespacesAndNewlines), !trimmed.isEmpty else { return nil }
        return trimmed
    }
}

/// Local CLI configuration defaults reported for an unmanaged launcher without exposing host paths.
nonisolated struct LocalCLIDefault: Codable, Hashable, Sendable {
    var model: String?
    var modelName: String?
    var effort: String?
    var orchestrator: OrchestratorConfig? = nil
    var originFile: String?
    var settingsTarget: String?
    var warning: String?
    var ignoredModel: String?
    var suggestedModel: String?

    enum CodingKeys: String, CodingKey {
        case model, effort, orchestrator, warning
        case modelName = "model_name"
        case originFile = "origin_file"
        case settingsTarget = "settings_target"
        case ignoredModel = "ignored_model"
        case suggestedModel = "suggested_model"
    }
}

/// One server-supplied thinking effort choice on an `AgentModel`, in display order (weakest first).
/// When picking this effort maps to a distinct concrete model ID, `model` names it; nil means the row's own ID is used.
nonisolated struct ModelEffortOption: Codable, Hashable, Sendable, Identifiable {
    var id: String
    var model: String? = nil

    init(id: String, model: String? = nil) {
        self.id = id
        self.model = model
    }
}

/// What a launcher's agent offers in its own /model menu (`GET /api/v1/machines/{id}/launchers/{name}/models`,
/// docs/assistant/model-config.md「Choosing a model for a new Agent」): Claude Code's aliases and its gateway's models, or Codex's model/list.
nonisolated struct LauncherModels: Codable, Hashable, Sendable {
    /// What the launcher runs: claude, codex, traex, a runtime's.
    var agent: String
    /// Empty: its agent has no list to ask for.
    var models: [AgentModel]
    /// Why a picked model would not reach the agent (the launcher passes its own --model); nil: it would.
    var locked: String?
    /// Model Settings' list (#943): the machine whose CLI answered.
    var machine: String? = nil

    /// The node confirms this launcher and host can honor a model for this start. Absent on older nodes.
    var supportsStartModel: Bool? = nil
    var localDefault: LocalCLIDefault? = nil
    /// How the launcher's channel treats a model it does not list (#26266): "fixed" takes only its own, "passthrough"
    /// any ID. Absent (or empty) from an older hub: `isFixedModelPolicy` then decides from `locked` and the agent.
    var modelPolicy: String? = nil
    /// Server-declared effort rule ("any", "listed", or "none"). Optional; nil falls back to legacy client rules.
    var effortRule: String? = nil

    enum CodingKeys: String, CodingKey {
        case agent, models, locked, machine
        case supportsStartModel = "supports_start_model"
        case localDefault = "local_default"
        case modelPolicy = "model_policy"
        case effortRule = "effort_rule"
    }

    /// The agent takes a model ID typed by hand (#1644): Claude Code's `--model` / `/model` and Codex's `--model` take any
    /// string, and so does a work agent started in herdr (`pi`, the Cursor CLI, the Antigravity CLI: `workagent.go`).
    /// New Agent separately supports a typed ID for a native Oh My Pi start.
    static func takesTypedModel(agent: String) -> Bool {
        agent == "claude" || agent == "codex" || agent == "pi" || agent == "cursor" || agent == "agy"
    }

    /// The shared model settings can take a typed ID and the launcher does not pass its own --model.
    var takesTypedModel: Bool { locked == nil && Self.takesTypedModel(agent: agent) }

    /// Only the listed models can be picked (the web's `isFixedModelPolicy`): the launcher passes its own model, the
    /// channel says it is fixed, or an older hub says nothing and the agent takes no typed ID.
    var isFixedModelPolicy: Bool {
        locked?.isEmpty == false || modelPolicy == "fixed"
            || ((modelPolicy ?? "").isEmpty && !Self.takesTypedModel(agent: agent))
    }
}

nonisolated struct AgentModel: Codable, Hashable, Sendable, Identifiable {
    /// What a start sends as `model` (Claude's aliases too: opus, sonnet…).
    var id: String
    var name: String
    var description: String?
    /// The model an alias stands for with this launcher's settings (opus → its model id).
    var resolved: String?
    /// What the agent runs when no model is given: picking it is picking none.
    var isDefault: Bool = false
    /// The thinking efforts it takes, weakest first; nil or empty: none.
    var efforts: [String]?
    var defaultEffort: String?
    /// Server-supplied ordered thinking effort choices, each optionally naming the concrete target model ID.
    /// When present, clients render these verbatim without deriving per-agent effort rules.
    var effortOptions: [ModelEffortOption]? = nil
    /// An ID the user typed before that ran, remembered on the hub for this computer and launcher (#1644); listed after
    /// the agent's own, most recent first, with no efforts (not known). It can be forgotten.
    var custom = false
    /// Other spellings the hub folded into this row because they run the same model and context window (#10365).
    /// Absent from an older hub, which lists every spelling as its own row.
    var aliases: [String]?
    /// Map of effort level -> effort-suffixed model ID for launchers like Antigravity.
    var effortModels: [String: String]? = nil
    /// Default planner/executor role models reported for Antigravity Orchestrator catalog entries.
    var orchestrator: OrchestratorSpec? = nil
    /// The model's native context window in tokens, as the upstream catalog row says it. 0 or nil: unknown
    /// (older runtimes and some gateways leave this out; Claude Code defaults to 200K when unknown).
    var contextWindow: Int? = nil

    enum CodingKeys: String, CodingKey {
        case id, name, description, resolved, efforts, custom, aliases, orchestrator
        case isDefault = "default", defaultEffort = "default_effort", effortOptions = "effort_options", effortModels = "effort_models"
        case contextWindow = "context_window"
    }

    init(id: String, name: String, description: String? = nil, resolved: String? = nil, isDefault: Bool = false,
         efforts: [String]? = nil, defaultEffort: String? = nil, custom: Bool = false, aliases: [String]? = nil,
         effortModels: [String: String]? = nil, orchestrator: OrchestratorSpec? = nil,
         effortOptions: [ModelEffortOption]? = nil, contextWindow: Int? = nil) {
        self.id = id
        self.name = name
        self.description = description
        self.resolved = resolved
        self.isDefault = isDefault
        self.efforts = efforts
        self.defaultEffort = defaultEffort
        self.effortOptions = effortOptions
        self.custom = custom
        self.aliases = aliases
        self.effortModels = effortModels
        self.orchestrator = orchestrator
        self.contextWindow = contextWindow
    }

    init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        id = try c.decode(String.self, forKey: .id)
        name = try c.decodeIfPresent(String.self, forKey: .name) ?? id
        description = try c.decodeIfPresent(String.self, forKey: .description)
        resolved = try c.decodeIfPresent(String.self, forKey: .resolved)
        isDefault = try c.decodeIfPresent(Bool.self, forKey: .isDefault) ?? false
        efforts = try c.decodeIfPresent([String].self, forKey: .efforts)
        defaultEffort = try c.decodeIfPresent(String.self, forKey: .defaultEffort)
        effortOptions = try c.decodeIfPresent([ModelEffortOption].self, forKey: .effortOptions)
        custom = try c.decodeIfPresent(Bool.self, forKey: .custom) ?? false
        aliases = try c.decodeIfPresent([String].self, forKey: .aliases)
        effortModels = try c.decodeIfPresent([String: String].self, forKey: .effortModels)
        orchestrator = try c.decodeIfPresent(OrchestratorSpec.self, forKey: .orchestrator)
        contextWindow = c.decodeLossyIfPresent(Int.self, forKey: .contextWindow)
    }

    /// Selectable effort IDs: server-supplied `effortOptions` verbatim when present, else `efforts`.
    var selectableEfforts: [String]? {
        if let effortOptions { return effortOptions.map(\.id) }
        return efforts
    }

    /// Concrete model ID run when `effort` is selected on this row, falling back to `effortModels` or `id`.
    func modelID(forEffort effort: String) -> String {
        if let opt = effortOptions?.first(where: { $0.id == effort }) {
            return opt.model ?? id
        }
        return effortModels?[effort] ?? id
    }
}

nonisolated struct DirEntry: Codable, Hashable, Sendable, Identifiable {
    var name: String
    var path: String
    var isGit: Bool
    var id: String { path }
    enum CodingKeys: String, CodingKey { case name, path; case isGit = "is_git" }
}

nonisolated struct RecentDir: Codable, Hashable, Sendable, Identifiable {
    var path: String
    var name: String
    var lastUsed: Date?
    var id: String { path }
    enum CodingKeys: String, CodingKey { case path, name; case lastUsed = "last_used" }
}

nonisolated struct DirList: Codable, Sendable {
    var path: String
    var parent: String?
    var entries: [DirEntry]
    var recent: [RecentDir]?
}

/// A text key a newer hub added to a card: another type, or an empty string, reads as none and never drops the card.
nonisolated struct LenientText: Codable, Hashable, Sendable {
    var value: String?

    init(_ value: String?) { self.value = value }

    init(from decoder: Decoder) throws {
        value = (try? decoder.singleValueContainer().decode(String.self)).flatMap { $0.isEmpty ? nil : $0 }
    }

    func encode(to encoder: Encoder) throws {
        var c = encoder.singleValueContainer()
        if let value { try c.encode(value) } else { try c.encodeNil() }
    }
}

/// A session across groups of hubs (docs/protocol/multi-hub.md): group, machine id, session id. The default group ("") has no
/// group in its JSON or its string forms, so everything keyed by its sessions stays byte for byte what it was.
nonisolated struct SessionKey: Hashable, Sendable, Codable {
    var machineID: String
    var sessionID: String
    /// nil for the default group.
    var hubGroup: String?

    init(group: String = "", machineID: String, sessionID: String) {
        self.machineID = machineID
        self.sessionID = sessionID
        hubGroup = group.isEmpty ? nil : group
    }

    var group: String {
        get { hubGroup ?? "" }
        set { hubGroup = newValue.isEmpty ? nil : newValue }
    }
    var machineRef: MachineRef { MachineRef(group: group, id: machineID) }
    /// A terminal addressed by its pane (`pane:<id>`, docs/integrations/terminal.md section 19): a plain terminal of the
    /// Terminals page or Open Terminal Here, with no session row of its own.
    var isPane: Bool { sessionID.hasPrefix("pane:") }

    /// "machine/session", or "group|machine/session" for another group: what launch arguments, remembered chats and
    /// deep links write.
    var path: String { (hubGroup.map { $0 + "|" } ?? "") + machineID + "/" + sessionID }

    /// Reads `path` back (also the old "machine/session").
    init?(path: String) {
        var rest = Substring(path)
        var group = ""
        if let bar = rest.firstIndex(of: "|"), rest[..<bar].firstIndex(of: "/") == nil {
            group = String(rest[..<bar])
            rest = rest[rest.index(after: bar)...]
        }
        guard let slash = rest.firstIndex(of: "/") else { return nil }
        let machine = String(rest[..<slash]), session = String(rest[rest.index(after: slash)...])
        guard !machine.isEmpty, !session.isEmpty else { return nil }
        self.init(group: group, machineID: machine, sessionID: session)
    }
}

/// A lazy picture's ref: its chat's `SessionKey.path` and its item id, "<machine>/<session>/<item id>", or
/// "<group>|<machine>/<session>/<item id>" for a chat on another group of hubs. The group says which hub has the bytes:
/// asked of the current group's hub, a chat on another group's pictures never came (#1555).
nonisolated enum ImageRef {
    static func make(_ key: SessionKey, item: String) -> String { key.path + "/" + item }

    /// The group whose hub has it, and the "<machine>/<session>/<item id>" that hub's `APIClient.image(ref:)` takes.
    static func split(_ ref: String) -> (group: String, ref: String) {
        guard let bar = ref.firstIndex(of: "|"), ref[..<bar].firstIndex(of: "/") == nil else { return ("", ref) }
        return (String(ref[..<bar]), String(ref[ref.index(after: bar)...]))
    }

    /// The chat it is from.
    static func session(_ ref: String) -> SessionKey? {
        let (group, rest) = split(ref)
        let parts = rest.split(separator: "/", maxSplits: 2).map(String.init)
        guard parts.count == 3 else { return nil }
        return SessionKey(group: group, machineID: parts[0], sessionID: parts[1])
    }
}

nonisolated struct ImagePayload: Codable, Hashable, Sendable {
    var mime: String
    /// Base64; empty when `lazy`: history pages leave the bytes out and each image is fetched when it is shown.
    var data: String
    var lazy: Bool? = nil
    var size: Int? = nil
    var width: Int? = nil
    var height: Int? = nil
    /// Where a lazy image lives: "<machine>/<session>/<item id>", "<group>|…" for another group of hubs (`ImageRef`,
    /// filled in by ChatStore).
    var ref: String? = nil

    init(mime: String, data: String) {
        self.mime = mime
        self.data = data
    }

    /// Tells images apart without comparing megabytes of base64.
    var identity: String { ref ?? (String(data.prefix(64)) + String(data.count)) }

    /// Width / height, when the hub told us (lazy images): lets a placeholder take the image's shape.
    var aspect: CGFloat? {
        guard let width, let height, width > 0, height > 0 else { return nil }
        return CGFloat(width) / CGFloat(height)
    }
}

nonisolated enum ItemKind: String, Codable, UnknownFallbackEnum {
    case text, thinking, toolUse = "tool_use", toolResult = "tool_result", notice, image, recap, fold
    /// Codex's duration row. Counted in the turn's usage, never drawn (#5426).
    case turnDuration = "turn_duration"
    /// An HTML page the reply shows (`ReplyPage`, #41217).
    case visualization
    case unknown

    /// Kinds of assistant item that count as an answer (text and HTML pages, #41874).
    /// Shared by turn building, folding, read marks, summaries, child results and actions so new answer kinds land once.
    static let answerKinds: Set<ItemKind> = [.text, .visualization]

    static func unknownFallback(_ rawValue: String) -> Self { .unknown }
}

/// An HTML page a reply shows (docs/protocol/protocol.md "Pages in a reply (`visualizations`)", #41217): its file on the
/// session's computer, or the bare file name of an Orca chat's. The item never carries the page: its card reads it
/// (`APIClient.replyPage(ref:)`). A field of an unexpected type is left unread rather than dropping the item it came with.
nonisolated struct ReplyPage: Codable, Hashable, Sendable {
    var path: String
    var title: String?
    /// "wide", or nil for a page of the usual width.
    var mode: String?
    /// Where the page is read, as a lazy picture's (`ImagePayload.ref`; filled in by ChatStore).
    var ref: String?

    private enum CodingKeys: String, CodingKey { case path, title, mode, ref }

    init(path: String, title: String? = nil, mode: String? = nil, ref: String? = nil) {
        self.path = path
        self.title = title
        self.mode = mode
        self.ref = ref
    }

    init(from decoder: Decoder) {
        let c = try? decoder.container(keyedBy: CodingKeys.self)
        path = (try? c?.decode(String.self, forKey: .path)) ?? ""
        title = try? c?.decode(String.self, forKey: .title)
        mode = try? c?.decode(String.self, forKey: .mode)
        ref = try? c?.decode(String.self, forKey: .ref)
    }

    var wide: Bool { mode == "wide" }

    /// What the page is called: its title on one line, else its file's name; "" when it has neither.
    var name: String {
        let words = (title ?? "").split(whereSeparator: \.isWhitespace).joined(separator: " ")
        return words.isEmpty ? path.split(whereSeparator: { $0 == "/" || $0 == "\\" }).last.map(String.init) ?? "" : words
    }

    /// What the page is called on screen: its title or file name, else the localized "Page".
    var displayName: String {
        let label = name
        return label.isEmpty ? String(localized: "Page [Reply Page]") : label
    }

    /// Plain-text placeholder (`[Page: <name>]`) for copy, share, forward, quote and watch.
    var plainLabel: String { Self.label(name) }

    /// Plain-text placeholder for a page with `name` (empty falls back to the localized "Page").
    static func label(_ name: String) -> String {
        let shown = name.isEmpty ? String(localized: "Page [Reply Page]") : name
        return String(localized: "[Page: \(shown)]", comment: "Plain-text placeholder for an HTML page a reply shows; its title")
    }

    /// Every HTML page shown by `reply` (same role and sequence number), each on its own line (`[Page: <name>]`),
    /// matching Android `ReplyPageCard.kt` (`pageNames`).
    static func pageNames(for reply: Item, in items: [Item], format: (String) -> String = { Self.label($0) }) -> String {
        items.compactMap { item -> String? in
            guard item.kind == .visualization, item.role == reply.role, item.seq == reply.seq else { return nil }
            return format(item.pageDisplayName)
        }.joined(separator: "\n")
    }

    /// `words` of `reply` followed by its companion HTML pages after a blank line (Android `withPageNames`, #41602).
    /// Leaves replies without companion pages untouched, trims only trailing whitespace when appending pages (keeping
    /// leading indentation), and never duplicates a page-only item's own label.
    static func withPageNames(_ words: String, reply: Item?, in items: [Item],
                              format: (String) -> String = { Self.label($0) }) -> String {
        guard let reply else { return words }
        if reply.kind == .visualization {
            let trimmed = trimTrailingWhitespace(words)
            return trimmed.isEmpty ? format(reply.pageDisplayName) : trimmed
        }
        let pages = pageNames(for: reply, in: items, format: format)
        guard !pages.isEmpty else { return words }
        let body = trimTrailingWhitespace(words)
        return body.isEmpty ? pages : body + "\n\n" + pages
    }

    private static func trimTrailingWhitespace(_ text: String) -> String {
        var end = text.endIndex
        while end > text.startIndex {
            let prev = text.index(before: end)
            guard text[prev].isWhitespace else { break }
            end = prev
        }
        return String(text[..<end])
    }
}

/// One model's request on an item (`usage` / `fold.usage`, docs/protocol/protocol.md "Token usage on items").
/// An entry with an `id` is a subagent or workflow report and is counted once. Counts are tokens; prices are elsewhere.
nonisolated struct TokenUsage: Codable, Hashable, Sendable {
    var id: String?
    var model: String?
    var input: Int64
    var output: Int64
    var cacheRead: Int64
    var cacheWrite: Int64
    var cacheWrite1h: Int64
    var fast: Bool

    /// A report (a subagent or a workflow), counted once per model and speed.
    var report: Bool { !(id ?? "").isEmpty }

    enum CodingKeys: String, CodingKey {
        case id, model, fast
        case input = "in", output = "out"
        case cacheRead = "cache_read", cacheWrite = "cache_write", cacheWrite1h = "cache_write_1h"
    }

    init(id: String? = nil, model: String? = nil, input: Int64 = 0, output: Int64 = 0, cacheRead: Int64 = 0,
         cacheWrite: Int64 = 0, cacheWrite1h: Int64 = 0, fast: Bool = false) {
        self.id = id
        self.model = model
        self.input = input
        self.output = output
        self.cacheRead = cacheRead
        self.cacheWrite = cacheWrite
        self.cacheWrite1h = cacheWrite1h
        self.fast = fast
    }

    init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        id = try c.decodeIfPresent(String.self, forKey: .id)
        model = try c.decodeIfPresent(String.self, forKey: .model)
        input = try c.decodeIfPresent(Int64.self, forKey: .input) ?? 0
        output = try c.decodeIfPresent(Int64.self, forKey: .output) ?? 0
        cacheRead = try c.decodeIfPresent(Int64.self, forKey: .cacheRead) ?? 0
        cacheWrite = try c.decodeIfPresent(Int64.self, forKey: .cacheWrite) ?? 0
        cacheWrite1h = try c.decodeIfPresent(Int64.self, forKey: .cacheWrite1h) ?? 0
        fast = try c.decodeIfPresent(Bool.self, forKey: .fast) ?? false
    }
}

/// A built-in catalog price, USD per million tokens (`POST /api/v1/launchers/catalog`). A missing kind has no price.
nonisolated struct ModelPrice: Codable, Hashable, Sendable {
    var input: Double?
    var output: Double?
    var cacheRead: Double?
    var cacheWrite: Double?
    var cacheWrite1h: Double?

    enum CodingKeys: String, CodingKey {
        case input, output
        case cacheRead = "cache_read", cacheWrite = "cache_write", cacheWrite1h = "cache_write_1h"
    }

    init(input: Double? = nil, output: Double? = nil, cacheRead: Double? = nil, cacheWrite: Double? = nil,
         cacheWrite1h: Double? = nil) {
        self.input = input
        self.output = output
        self.cacheRead = cacheRead
        self.cacheWrite = cacheWrite
        self.cacheWrite1h = cacheWrite1h
    }
}

/// What a fold stands for (`fold.scope`, docs/protocol/protocol.md): a run of work a page left out (`"work"`), or a
/// server-side cross-turn background summary (`"background"`, Phase 4A). A missing scope from an older hub reads as
/// `"work"`; an unknown value from a newer hub is kept verbatim and behaves like work.
nonisolated enum FoldScope: Hashable, Sendable {
    case work
    case background
    case unknown(String)

    init(rawValue: String?) {
        let trimmed = rawValue?.trimmingCharacters(in: .whitespacesAndNewlines)
        switch trimmed {
        case "background": self = .background
        case "work", nil, "": self = .work
        case let other?: self = .unknown(other)
        }
    }

    var rawValue: String {
        switch self {
        case .work: "work"
        case .background: "background"
        case .unknown(let value): value
        }
    }
}

/// One category count of a server background fold (`fold.categories`: `[{kind, count}]`). Unknown kinds from a newer
/// hub are kept as strings and grouped under the notice category by the UI.
nonisolated struct FoldCategoryCount: Codable, Hashable, Sendable {
    var kind: String
    var count: Int

    init(kind: String, count: Int) {
        self.kind = kind
        self.count = count
    }

    init(from decoder: any Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        kind = c.decodeLossy(String.self, forKey: .kind, default: "")
        count = c.decodeLossy(Int.self, forKey: .count, default: 0)
    }

    enum CodingKeys: String, CodingKey { case kind, count }
}

/// A run of the agent's work a page left out (`Item.fold`; docs/protocol/protocol.md「Folded work」): its counts for the folded
/// work line, and its range for fetching it when the line is opened.
nonisolated struct Fold: Codable, Hashable, Sendable {
    var items: Int
    var tools: Int
    var thoughts: Int
    var until: Date?
    var throughSeq: Int
    var throughID: String
    /// `fold.scope`: `"work"` from older hubs when absent; `"background"` for a server background summary.
    var scope: String? = nil
    /// `fold.rounds`: the number of background rounds a server fold stands for (absent from older hubs).
    var rounds: Int? = nil
    /// `fold.categories`: per-category round counts of a server background fold (absent from older hubs).
    var categories: [FoldCategoryCount]? = nil
    /// The images the run's calls looked at (docs/protocol/protocol.md「Images viewed this turn」): its turn shows them before the answer
    /// while the run stays folded.
    var images: [FoldImage]? = nil
    /// The task lists the run's calls left (docs/protocol/protocol.md「Folded work」 `fold.tasks`), in order: the chat's plan
    /// while its TodoWrite is folded away (`ChatPlan.latest`, #5602).
    var tasks: [FoldTasks]? = nil
    /// The full plan as of the last result in the fold that changed it.
    var planSnapshot: PlanSnapshot? = nil
    /// The earlier start to fetch when an overlapping, shorter fold was replaced by this plan-bearing fold.
    var retainedFromSeq: Int? = nil
    /// The hub proved this supervision round is user-visible, even while its visibility tools are folded away.
    var supervisionUser: Bool? = nil
    /// The files the run's successful edits changed (docs/protocol/protocol.md「Folded work」 `fold.changes`):
    /// always a list from hubs that compute it (empty when the run edited nothing); nil from older hubs.
    var changes: [FoldChange]? = nil
    /// What the folded items used (#5426). Omitted when none of them carried usage, and from older nodes.
    var usage: [TokenUsage]? = nil
    /// Declarative UI views returned out-of-band by folded tool results (`Fold.toolViews`, UI version 12).
    var toolViews: [FoldToolView]? = nil
    /// Successful BotMux replies retained while their sending calls are folded away.
    var botmux: [BotmuxMessage]? = nil

    enum CodingKeys: String, CodingKey {
        case items, tools, thoughts, until, images, tasks, changes, usage, botmux, calls, scope, rounds, categories
        case toolViews = "tool_views"
        case planSnapshot = "plan_snapshot"
        case retainedFromSeq = "retained_from_seq"
        case supervisionUser = "supervision_user"
        case throughSeq = "through_seq", throughID = "through_id"
    }

    init(items: Int, tools: Int, thoughts: Int, until: Date? = nil, throughSeq: Int, throughID: String,
         images: [FoldImage]? = nil, tasks: [FoldTasks]? = nil, supervisionUser: Bool? = nil,
         changes: [FoldChange]? = nil, usage: [TokenUsage]? = nil, toolViews: [FoldToolView]? = nil,
         botmux: [BotmuxMessage]? = nil, planSnapshot: PlanSnapshot? = nil,
         scope: String? = nil, rounds: Int? = nil, categories: [FoldCategoryCount]? = nil) {
        self.items = items
        self.tools = tools
        self.thoughts = thoughts
        self.until = until
        self.throughSeq = throughSeq
        self.throughID = throughID
        self.scope = scope
        self.rounds = rounds
        self.categories = categories
        self.images = images
        self.tasks = tasks
        self.planSnapshot = planSnapshot
        self.supervisionUser = supervisionUser
        self.changes = changes
        self.usage = usage
        self.toolViews = toolViews
        self.botmux = botmux
    }

    init(from decoder: any Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        let calls = c.decodeLossy(Int.self, forKey: .calls, default: 0)
        items = c.decodeLossy(Int.self, forKey: .items, default: calls)
        tools = c.decodeLossy(Int.self, forKey: .tools, default: calls)
        thoughts = c.decodeLossy(Int.self, forKey: .thoughts, default: 0)
        until = c.decodeLossyIfPresent(Date.self, forKey: .until)
        throughSeq = c.decodeLossy(Int.self, forKey: .throughSeq, default: 0)
        throughID = c.decodeLossy(String.self, forKey: .throughID, default: "")
        scope = c.decodeLossyIfPresent(String.self, forKey: .scope)
        rounds = c.decodeLossyIfPresent(Int.self, forKey: .rounds)
        categories = c.decodeLossyIfPresent([FoldCategoryCount].self, forKey: .categories)?.filter { !$0.kind.isEmpty }
        images = c.decodeLossyIfPresent([FoldImage].self, forKey: .images)
        tasks = c.decodeLossyIfPresent([FoldTasks].self, forKey: .tasks)
        planSnapshot = try c.decodeIfPresent(PlanSnapshot.self, forKey: .planSnapshot)
        retainedFromSeq = try c.decodeIfPresent(Int.self, forKey: .retainedFromSeq)
        supervisionUser = c.decodeLossyIfPresent(Bool.self, forKey: .supervisionUser)
        changes = c.decodeLossyIfPresent([FoldChange].self, forKey: .changes)
        usage = c.decodeLossyIfPresent([TokenUsage].self, forKey: .usage)
        toolViews = c.decodeLossyIfPresent([FoldToolView].self, forKey: .toolViews)
        botmux = c.decodeLossyIfPresent([BotmuxMessage].self, forKey: .botmux)
    }

    func encode(to encoder: any Encoder) throws {
        var c = encoder.container(keyedBy: CodingKeys.self)
        try c.encode(items, forKey: .items)
        try c.encode(tools, forKey: .tools)
        try c.encode(thoughts, forKey: .thoughts)
        try c.encodeIfPresent(until, forKey: .until)
        try c.encode(throughSeq, forKey: .throughSeq)
        try c.encode(throughID, forKey: .throughID)
        try c.encodeIfPresent(scope, forKey: .scope)
        try c.encodeIfPresent(rounds, forKey: .rounds)
        try c.encodeIfPresent(categories, forKey: .categories)
        try c.encodeIfPresent(images, forKey: .images)
        try c.encodeIfPresent(tasks, forKey: .tasks)
        try c.encodeIfPresent(planSnapshot, forKey: .planSnapshot)
        try c.encodeIfPresent(retainedFromSeq, forKey: .retainedFromSeq)
        try c.encodeIfPresent(supervisionUser, forKey: .supervisionUser)
        try c.encodeIfPresent(changes, forKey: .changes)
        try c.encodeIfPresent(usage, forKey: .usage)
        try c.encodeIfPresent(toolViews, forKey: .toolViews)
        try c.encodeIfPresent(botmux, forKey: .botmux)
    }
}

nonisolated extension Fold {
    /// What kind of fold this is; a missing scope from an older hub reads as work.
    var foldScope: FoldScope { FoldScope(rawValue: scope) }
    var isBackground: Bool { foldScope == .background }
    /// Rounds a server background fold represents, falling back to its category counts and then one.
    var roundCount: Int {
        if let rounds, rounds > 0 { return rounds }
        let sum = (categories ?? []).reduce(0) { $0 + max(0, $1.count) }
        return sum > 0 ? sum : 1
    }
}

/// One file a folded run's successful edits changed (`Fold.changes`, docs/protocol/protocol.md「Folded work」):
/// the lines added and removed summed over the run's edits of that path. `exact` is false when an edit's input was
/// clipped for good.
nonisolated struct FoldChange: Codable, Hashable, Sendable {
    var path: String
    var add: Int
    var del: Int
    var exact: Bool

    init(path: String, add: Int, del: Int, exact: Bool = true) {
        self.path = path
        self.add = add
        self.del = del
        self.exact = exact
    }

    init(from decoder: any Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        path = try c.decode(String.self, forKey: .path)
        add = try c.decodeIfPresent(Int.self, forKey: .add) ?? 0
        del = try c.decodeIfPresent(Int.self, forKey: .del) ?? 0
        exact = try c.decodeIfPresent(Bool.self, forKey: .exact) ?? true
    }

    enum CodingKeys: String, CodingKey {
        case path, add, del, exact
    }
}

/// One declarative UI view returned out-of-band by a folded run's tool_result (`Fold.toolViews`, UI version 12).
nonisolated struct FoldToolView: Codable, Hashable, Sendable {
    var itemID: String?
    var toolUseID: String
    var tool: String
    var view: ExtensionView

    enum CodingKeys: String, CodingKey {
        case tool, view
        case itemID = "item_id", toolUseID = "tool_use_id"
    }
}

/// A task list a folded run's call left (`Fold.tasks`): a TodoWrite's whole list (`replace` "todo") or a task tool's.
nonisolated struct FoldTasks: Codable, Hashable, Sendable {
    nonisolated struct Entry: Codable, Hashable, Sendable {
        var id: String
        var subject: String?
        var description: String?
        /// pending, in_progress, completed, unknown or deleted.
        var status: String?
    }

    var replace: String?
    var entries: [Entry]
    /// The call's item.
    var sourceItemID: String

    enum CodingKeys: String, CodingKey {
        case replace, entries
        case sourceItemID = "source_item_id"
    }
}

/// An image a folded run's call looked at (`Fold.images`): one its result carried (`itemID`), or a picture file Read
/// opened whose result carried none (only `path`).
nonisolated struct FoldImage: Codable, Hashable, Sendable {
    var itemID: String?
    var toolUseID: String
    var tool: String
    /// read, screenshot, browser, mcp or tool.
    var source: String
    var path: String?
    /// The machine a screenshot's or a browser's call named (an id or a name).
    var machine: String?
    var mime: String?
    var size: Int?
    var width: Int?
    var height: Int?
    /// Where its bytes are, like `ImagePayload.ref` (`ImageRef`, filled in by ChatStore).
    var ref: String? = nil

    enum CodingKeys: String, CodingKey {
        case tool, source, path, machine, mime, size, width, height, ref
        case itemID = "item_id", toolUseID = "tool_use_id"
    }
}

/// Where Claude Code compacted the context (`Item.compact`): from the transcript's compact_boundary line (`trigger`:
/// manual for /compact, auto otherwise; idle when the app saw the note of an idle compaction after it), and the notes
/// that came with it, shown when the divider is tapped.
nonisolated struct Compaction: Codable, Hashable, Sendable {
    var trigger: String?
    var preTokens: Int?
    /// The notices folded into the divider (the app's, never sent): 「上下文已压缩」「已从压缩的上下文继续」, the idle note.
    var notes: [String]?

    enum CodingKeys: String, CodingKey {
        case trigger, notes
        case preTokens = "pre_tokens"
    }

    /// Manual / Auto / While idle, for the divider; nil when the hub did not say.
    var source: String? {
        switch trigger {
        case "manual": String(localized: "Manual [Models 962f41]", comment: "How a compaction started")
        case "auto": String(localized: "Auto", comment: "How a compaction started")
        case "idle": String(localized: "While idle", comment: "How a compaction started")
        default: nil
        }
    }
}

/// A background task reporting back (`Item.task` on a notice): a command run in the background, a Monitor's event or
/// end, a subagent. The hub reads it from the notification (decoded); `TaskIndex` finds the call it came from.
nonisolated struct TaskNote: Codable, Hashable, Sendable {
    var kind: String // shell | monitor | agent | task
    var status: String?
    var title: String
    var taskID: String?
    var toolUseID: String?
    var exitCode: Int?
    var outputFile: String?
    /// A Monitor's event, a subagent's result, or the whole command when the title is its first line.
    var detail: String?

    enum CodingKeys: String, CodingKey {
        case kind, status, title, detail
        case taskID = "task_id", toolUseID = "tool_use_id", exitCode = "exit_code", outputFile = "output_file"
    }

    var failed: Bool { status == "failed" || (exitCode ?? 0) != 0 }
}

/// What a tool call came to (`outcome` on a tool_result, docs/protocol/protocol.md "Tool outcomes"), read by the node from
/// the runtime's own record so the app need not guess from the text. Only what the app draws is kept; every field is
/// optional, and a value of an unexpected type is left unread rather than dropping the item it came with.
nonisolated struct ToolOutcome: Codable, Hashable, Sendable {
    /// ok, failed, no_match, denied, blocked, interrupted, timed_out, background; or one a later node adds.
    var status: String?
    var exitCode: Int?
    /// The output's last lines, sent only when the page cut the result's text.
    var tail: String?

    enum CodingKeys: String, CodingKey { case status, tail; case exitCode = "exit_code" }

    init(status: String? = nil, exitCode: Int? = nil, tail: String? = nil) {
        self.status = status
        self.exitCode = exitCode
        self.tail = tail
    }

    init(from decoder: Decoder) {
        let c = try? decoder.container(keyedBy: CodingKeys.self)
        status = c?.decodeLossyIfPresent(String.self, forKey: .status)
        exitCode = c?.decodeLossyIfPresent(Int.self, forKey: .exitCode)
        tail = c?.decodeLossyIfPresent(String.self, forKey: .tail)
    }

    /// The call did not run, or was stopped partway: denied (by the user, a rule or a hook), blocked (refused before it
    /// ran), interrupted. Nothing it ran failed, so it is not drawn in red.
    var stopped: Bool { ["denied", "blocked", "interrupted"].contains(status) }
}

nonisolated struct Item: Codable, Identifiable, Hashable, Sendable {
    var id: String
    var seq: Int
    var ts: Date?
    var role: String
    var kind: ItemKind
    var text: String?
    var toolUseID: String?
    var toolName: String?
    var toolInput: JSONValue?
    var isError: Bool?
    /// The hub cut `text` for the page (it ends in a 「…（已截断，点开看全文，共 N 字节）」 line): the whole is this many bytes,
    /// `APIClient.fullItem` fetches it.
    var fullSize: Int?
    var image: ImagePayload?
    /// User input typed while the agent worked and absorbed mid-turn.
    var queued: Bool?
    /// Sent by another Claude session (cross-session messaging), not typed by the user: its name.
    var from: String?
    /// A background task's notice that woke the idle agent: new work after a finished turn.
    var wake: Bool?
    /// kind == .fold: the work this item stands for.
    var fold: Fold?
    /// kind == .notice or .toolResult: a background task reporting back.
    var task: TaskNote?
    /// The id the app sent the message this item came from with (`PendingMessage.id`): on every item of it — its text,
    /// its images, a queued copy, or the notice it became (`/compact`). Nil from older hubs, or when the node could not
    /// tie it to one.
    var clientMsgID: String?
    /// Claude Code took this message back before answering it (Esc, or the app's Interrupt, before any reply): the model
    /// never had it and its words went back into Claude's input box. Set by the node on every item of the message (its
    /// words, its pictures); nil from older hubs and on anything else, which reads as not withdrawn (`isWithdrawn`). Kept
    /// in the store, never drawn as a sent message and never the start of a turn (docs/protocol/protocol.md "Withdrawn
    /// messages", #24231).
    var withdrawn: Bool? = nil
    /// kind == .notice: the context was compacted here (the hub's `compact`, or recognized by the app,
    /// `ChatStore.compactions`). Drawn as a divider across the chat (`CompactDivider`).
    var compact: Compaction?
    /// User text Persona typed in for the model (a task's notice, a scheduled run…; docs/protocol/protocol.md「Messages injected by Persona」):
    /// drawn as one line, not a bubble. Set by the hub; nil from older hubs, which `Injected.of` reads off the text.
    var injected: Injected? = nil
    /// Client-retained evidence of user-visible supervision. Survives overlap replacing a promoted work fold and is
    /// encoded in the chat cache, not a request to change the hub's visibility.
    var supervisionUser: Bool? = nil
    /// Additive display provenance; kept as JSON so future kinds and malformed optional fields remain readable.
    var source: JSONValue? = nil
    /// kind == .toolResult: what the call came to. Nil from older nodes.
    var outcome: ToolOutcome? = nil
    /// The full plan as of this tool result, when the call changed it.
    var planSnapshot: PlanSnapshot? = nil
    /// kind == .notice: an upstream refusal, drawn as a line of its own after the exchange (#4489, `RefusalNotice`).
    var modelRefusal: ModelRefusal? = nil
    /// kind == .notice: a model switch recorded in the transcript (#26534), drawn as "Switched to …" on the next reply
    /// instead of a user `/model` message bubble. Older hubs omit this field.
    var modelSwitch: String? = nil
    var turnModel: String? = nil
    /// Text belonging to the work summary, including when the node sends it unfolded.
    var narration: Bool? = nil
    /// A generated heartbeat acknowledgement from a DONT_NOTIFY envelope.
    var codexHeartbeatQuiet: Bool? = nil
    /// What the model requests this item stands for used (#5426). Older hubs omit it.
    var usage: [TokenUsage]? = nil
    /// Raw record identity for a text item with a positional ID, stable before clipping. Older nodes omit it.
    var sourceFingerprint: String? = nil
    var stored: JSONValue? = nil
    /// Computed from this page's raw pairings, never serialized.
    var ambiguousReactionPair = false
    /// The model that wrote this assistant item, including tool work after the last words. Older hubs omit it.
    var model: String? = nil
    /// The language an assistant reply is written in, "zh", "ja" or "en" (`text_lang`, #21695): set by the hub, nil when
    /// it can't tell and from older hubs. A reply already in the interface language gets no Translate button
    /// (`ReplyLanguage.offersTranslation`).
    var textLang: String? = nil
    /// kind == .toolResult: out-of-band declarative UI views (maps, routes, search pins) drawn in the chat, never shown to models.
    var toolViews: [ExtensionView]? = nil
    /// kind == .visualization: the HTML page the reply shows.
    var visualization: ReplyPage? = nil
    /// Display-only BotMux metadata; text remains the original transcript.
    var botmux: BotmuxMessage? = nil
    /// True when this item precedes the last compaction boundary (`before_compact`, #18238).
    var beforeCompact: Bool? = nil
    /// True when this item belongs to a retired engine/host segment (`retired_segment`, #18238).
    var retiredSegment: Bool? = nil
    /// Version switcher metadata attached by the server on messages replaced by in-place edit (`branch_group`, #18238).
    var branchGroup: BranchGroup? = nil
    /// Present on `GET .../items/{iid}/full` when the requested item lives in an archived branch (`branch_ref`, #18238).
    var branchRef: BranchRef? = nil
    /// Optional U7 transcript causal sequence (`causal_seq`): when present it replaces `seq` as the item's effective
    /// causal sequence for chat timeline ordering; nil from older hubs.
    var causalSeq: Int? = nil
    /// Optional U7 transcript turn identity (`turn_id`) used by branch-rewind turn retirement; nil from older hubs.
    var turnID: String? = nil

    enum CodingKeys: String, CodingKey {
        case id, seq, ts, role, kind, text, image, queued, from, wake, fold, task, compact, injected, source, outcome, usage, model, botmux
        case visualization
        case withdrawn
        case modelRefusal = "model_refusal", modelSwitch = "model_switch", turnModel = "turn_model", narration, codexHeartbeatQuiet = "codex_heartbeat_quiet"
        case stored, sourceFingerprint = "source_fingerprint", textLang = "text_lang"
        case toolUseID = "tool_use_id", toolName = "tool_name", toolInput = "tool_input", isError = "is_error", fullSize = "full_size",
             clientMsgID = "client_msg_id", supervisionUser = "supervision_user"
        case toolViews = "tool_views"
        case planSnapshot = "plan_snapshot"
        case beforeCompact = "before_compact", retiredSegment = "retired_segment", branchGroup = "branch_group", branchRef = "branch_ref"
        case causalSeq = "causal_seq", turnID = "turn_id"
    }

    /// Effective U7 causal sequence of this transcript item: positive `causal_seq` when present, else positive `seq`, else 0.
    var effectiveCausalSeq: Int {
        if let causalSeq, causalSeq > 0 { return causalSeq }
        return seq > 0 ? seq : 0
    }

    /// Claude Code took the message back unanswered (`withdrawn`); absent reads as false.
    var isWithdrawn: Bool { withdrawn == true }

    /// A non-message `model_switch` transcript notice (#26534): rendered on the next reply instead of as a message.
    var isModelSwitch: Bool { role == "system" && kind == .notice && modelSwitch != nil }

    /// The text without the line the hub adds where it cut it (the app offers the whole text itself).
    var cutText: String {
        guard fullSize != nil, let text, let r = text.range(of: "\n…（已截断", options: .backwards) else { return text ?? "" } // i18n-ignore: matches the hub's text
        return String(text[..<r.lowerBound])
    }

    /// Whether this item is an assistant answer (`ItemKind.answerKinds`: text or HTML page, #41874).
    var isAnswer: Bool { role == "assistant" && ItemKind.answerKinds.contains(kind) }

    /// Whether this item carries answer content: non-blank assistant text, or an assistant HTML page.
    var hasAnswerContent: Bool {
        guard isAnswer else { return false }
        switch kind {
        case .text: return !(text ?? "").trimmingCharacters(in: .whitespacesAndNewlines).isEmpty
        case .visualization: return true
        default: return false
        }
    }

    /// Display title of a visualization item (its title or file name, else the localized "Page").
    var pageDisplayName: String {
        visualization?.displayName ?? String(localized: "Page [Reply Page]")
    }

    /// Plain-text placeholder of a visualization item (`[Page: <name>]` in the interface language).
    var pageLabel: String {
        ReplyPage.label(visualization?.name ?? "")
    }

    /// Short plain summary of an answer item: trimmed words for text, display title for an HTML page.
    var answerSummaryText: String {
        switch kind {
        case .visualization: return pageDisplayName
        default: return (text ?? "").trimmingCharacters(in: .whitespacesAndNewlines)
        }
    }

    /// Non-blank text written by the same reply (`role` and `seq`) when this item is an HTML page.
    func companionAnswerText(in items: [Item]) -> Item? {
        guard kind == .visualization else { return nil }
        return items.last { $0.kind == .text && $0.role == role && $0.seq == seq && $0.hasAnswerContent }
    }
}

/// Safe display metadata from the node. Unknown kinds remain decodable and fall back to the original transcript.
nonisolated struct BotmuxMessage: Codable, Hashable, Sendable {
    var kind: String
    var text: String
    var sender: String?
    var senderType: String?
    var quoted: Bool?
    var topicContext: Bool?
    var thread: Bool?
    var attachments: Int?
    var attachmentMeta: [Attachment]?
    var mentions: [String]?
    var source: String?
    var final: Bool?
    var voice: Bool?
    var truncated: Bool?

    var isInbound: Bool { kind == "message" || kind == "trigger" }

    enum CodingKeys: String, CodingKey {
        case kind, text, sender, quoted, thread, attachments, mentions, source, final, voice, truncated
        case senderType = "sender_type", topicContext = "topic_context", attachmentMeta = "attachment_meta"
    }

    nonisolated struct Attachment: Codable, Hashable, Sendable {
        var kind: String
        var name: String?
        var mimeType: String?

        enum CodingKeys: String, CodingKey {
            case kind, name
            case mimeType = "mime_type"
        }
    }
}

/// One device's push settings, kept by the hub per device (Settings › Notifications). The timings come back from the hub's
/// hub.json "notify" so the page can say what "long" means; they are not sent back.
/// Settings › Translation as the hub keeps it with a device's prefs.
nonisolated struct TranslatePrefsBody: Codable, Equatable, Sendable {
    var enabled: Bool
    var target: String
    var mail: Bool
}

/// A desktop the hub lists in its `desktops` event (docs/protocol/protocol.md): the Mac app connected to the hub, like WeChat's
/// "WeChat for Mac is logged in", or a computer where Persona Link reports you at it (`kind: "link"`, only sent to clients that declare
/// `desktops_link`). With Phone Muted on, the Mac app mutes "Needs you" and "Agent done"; Persona Link mutes only "Needs you".
nonisolated struct DesktopDevice: Codable, Hashable, Sendable, Identifiable {
    /// Its device token's id (what Sign Out revokes); empty when it connected with the pairing token, and for Persona Link.
    var device: String
    var name: String
    var since: Date?
    /// Absent for the Mac app.
    var kind: Kind?
    /// The hub's machine id, for a Persona Link entry.
    var machineID: String?

    enum CodingKeys: String, CodingKey { case device, name, since, kind, machineID = "machine_id" }

    /// `link` is Persona Link; a kind this build doesn't know reads as `unknown` and is left out of what the app shows (`shown`).
    nonisolated enum Kind: String, Codable, UnknownFallbackEnum {
        case link, unknown

        static func unknownFallback(_ rawValue: String) -> Self { .unknown }
    }

    /// The Mac app: only an entry without `kind`.
    var isApp: Bool { kind == nil }
    var isLink: Bool { kind == .link }
    /// Only a Mac app with its own device token can be signed out from the phone.
    var canSignOut: Bool { isApp && !device.isEmpty }

    /// The entries the banner and the sheet show: Mac apps and Persona Link. A kind this build doesn't know is dropped, since
    /// neither what it mutes nor how it identifies its computer is known.
    static func shown(_ list: [DesktopDevice]) -> [DesktopDevice] { list.filter { $0.isApp || $0.isLink } }

    /// A Persona Link entry and a Mac app on the same computer stay two entries.
    var id: String {
        if isLink { return "link:" + (machineID ?? name) }
        return device.isEmpty ? "name:" + name : device
    }

    /// The banner's line. Mac apps alone keep "Persona is signed in on your Mac" (a count when several); Persona Link names the computer
    /// you're at, or counts the computers once it adds one. The hub lists each machine's Persona Link once. A Mac app has no machine
    /// id, so Persona Link counts once with a Mac app of the same name: an approximation for this line only (two Macs sharing a
    /// name count once, a Mac whose app and Persona Link go by different names twice); ids and the sheet keep every entry.
    static func bannerTitle(_ list: [DesktopDevice]) -> String {
        let apps = list.filter(\.isApp)
        let appNames = Set(apps.map(\.name))
        let links = list.filter { $0.isLink && !appNames.contains($0.name) }
        guard let only = links.first else {
            return apps.count > 1 ? String(localized: "Persona is signed in on \(apps.count) Macs") : String(localized: "Persona is signed in on your Mac")
        }
        let computers = apps.count + links.count
        return computers > 1 ? String(localized: "Using \(computers) computers") : String(localized: "Using “\(only.name)”")
    }

    /// The footer under Phone Muted. With a Mac app online the hub mutes as for the Mac app ("Needs you" and "Agent done"); with
    /// only Persona Link it mutes "Needs you" until no listed computer is in use, which with several takes every one of them.
    static func muteNote(_ list: [DesktopDevice]) -> String {
        if list.isEmpty || list.contains(where: \.isApp) {
            return String(localized: "While Persona is online on a Mac, this iPhone stops sending “Needs you” and “Agent done” notifications and the Mac alerts you instead. Reminders you asked Persona to set still come through.")
        }
        return list.count == 1
            ? String(localized: "While you're using a computer with Persona Link, this iPhone stops sending “Needs you” notifications and Persona Link shows them there. “Agent done” and reminders you asked Persona to set still come to this iPhone. Lock that computer or quit Persona Link, and this iPhone sends “Needs you” again.")
            : String(localized: "While you're using a computer with Persona Link, this iPhone stops sending “Needs you” notifications and Persona Link shows them there. “Agent done” and reminders you asked Persona to set still come to this iPhone. Lock each of these computers or quit Persona Link on it, and this iPhone sends “Needs you” again.")
    }
}

/// The body that sets Phone Muted and nothing else (APIClient.setMuteWhileDesktop).
nonisolated struct MuteWhileDesktopPut: Encodable, Sendable {
    var on: Bool
    enum CodingKeys: String, CodingKey { case on = "mute_while_desktop" }
}

/// The Live Activity's persona alone, for the prefs PUT (it merges): FleetState.look.
nonisolated struct FleetLookPut: Encodable, Sendable {
    var look: FleetLook
}

/// Whether this device has Persona's Home Screen widgets, alone (the PUT merges): the hub wakes it for them (#5721).
nonisolated struct WidgetsPut: Encodable, Sendable {
    var widgets: Bool
}

/// The managers whose pushes this device doesn't want, alone (APIClient.setMutedManagers): a write of the whole prefs
/// never carries them, so a page that saved other choices can't bring back one muted elsewhere.
nonisolated struct MutedManagersPut: Encodable, Sendable {
    var ids: [String]
    enum CodingKeys: String, CodingKey { case ids = "muted_managers" }
}

/// Quiet hours alone (APIClient.setQuietHours).
nonisolated struct QuietHoursPut: Encodable, Sendable {
    var quiet: QuietHours
}

/// This device's quiet hours (the prefs' `quiet`, docs/protocol/protocol.md): no "Agent finished" inside the window, and
/// "Needs you" without a sound. Times are "HH:MM" in `tz` (an IANA zone; empty: the user's zone the hub knows); the
/// window may cross midnight, and start = end is no window.
nonisolated struct QuietHours: Codable, Equatable, Sendable {
    var enabled = false
    var start = "23:00"
    var end = "07:00"
    var tz: String?

    enum CodingKeys: String, CodingKey { case enabled, start, end, tz }

    init(enabled: Bool = false, start: String = "23:00", end: String = "07:00", tz: String? = nil) {
        self.enabled = enabled
        self.start = start
        self.end = end
        self.tz = tz
    }

    /// Empty times (never set) take the web's defaults, 23:00 to 07:00.
    init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        enabled = try c.decodeIfPresent(Bool.self, forKey: .enabled) ?? false
        start = (try c.decodeIfPresent(String.self, forKey: .start)).flatMap { $0.isEmpty ? nil : $0 } ?? "23:00"
        end = (try c.decodeIfPresent(String.self, forKey: .end)).flatMap { $0.isEmpty ? nil : $0 } ?? "07:00"
        tz = try c.decodeIfPresent(String.self, forKey: .tz)
    }

    /// "HH:MM" as minutes after midnight (nil: not a time).
    static func minutes(_ hhmm: String) -> Int? {
        let parts = hhmm.split(separator: ":")
        guard parts.count == 2, let h = Int(parts[0]), let m = Int(parts[1]), (0..<24).contains(h), (0..<60).contains(m) else { return nil }
        return h * 60 + m
    }

    /// Minutes after midnight as "HH:MM".
    static func clock(_ minutes: Int) -> String {
        let m = ((minutes % 1440) + 1440) % 1440
        return String(format: "%02d:%02d", m / 60, m % 60)
    }

    /// The name of the zone the times are in when it isn't `here` (they were set somewhere else); nil when it is, or
    /// when they have none.
    func elsewhere(here: TimeZone = .current, locale: Locale = .current) -> String? {
        guard let tz, !tz.isEmpty, let zone = TimeZone(identifier: tz), zone.identifier != here.identifier else { return nil }
        return zone.localizedName(for: .generic, locale: locale) ?? zone.identifier
    }

    /// Whether `date` is inside the window, read in `tz` or else in `fallback` (the hub's `activeAt`, quiethours.go):
    /// what a Mac's own banners follow while the hub sends it no pushes.
    func active(at date: Date, fallback: TimeZone = .current) -> Bool {
        guard enabled, let from = Self.minutes(start), let until = Self.minutes(end), from != until else { return false }
        var calendar = Calendar(identifier: .gregorian)
        calendar.timeZone = tz.flatMap { $0.isEmpty ? nil : TimeZone(identifier: $0) } ?? fallback
        let c = calendar.dateComponents([.hour, .minute], from: date)
        let now = (c.hour ?? 0) * 60 + (c.minute ?? 0)
        return from < until ? (from..<until).contains(now) : now >= from || now < until
    }
}

nonisolated struct NotifyPrefs: Codable, Equatable, Sendable {
    enum Done: String, Codable, CaseIterable, Sendable { case off, long, always }
    var input: Bool = true
    /// Phone Muted (WeChat's): no pushes to this phone while a desktop app is connected (hub/desktops.go).
    var muteWhileDesktop = false
    var done: Done = .long
    /// The Fleet Live Activity on the lock screen / Dynamic Island (docs/apple/live-activity.md).
    var liveActivity: Bool = true
    /// Agent names on the lock screen activity; off, only counts.
    var lockDetails: Bool = false
    /// The compact Dynamic Island's two sides (FleetState.swift).
    var island = IslandPrefs()
    /// Settings › Translation, so the hub translates new mail before it is opened (Translator.swift). Kept as the hub sent it.
    var translate: TranslatePrefsBody?
    var longTurnSeconds: Int?
    var doneDelaySeconds: Int?
    /// The managers whose pushes this device doesn't get (docs/assistant/managers.md "Clients"); nil from a hub before
    /// per-manager switches, which then shows none. Written alone (`MutedManagersPut`), never with the rest.
    var mutedManagers: [String]?
    /// Quiet hours; nil from a hub without them, which then shows none. Written alone (`QuietHoursPut`).
    var quiet: QuietHours?

    enum CodingKeys: String, CodingKey {
        case input, done, quiet
        case mutedManagers = "muted_managers"
        case liveActivity = "live_activity", lockDetails = "lock_details", island, translate
        case muteWhileDesktop = "mute_while_desktop"
        case longTurnSeconds = "long_turn_seconds", doneDelaySeconds = "done_delay_seconds"
    }

    init(input: Bool = true, done: Done = .long, liveActivity: Bool = true, lockDetails: Bool = false, island: IslandPrefs = IslandPrefs()) {
        self.input = input
        self.done = done
        self.liveActivity = liveActivity
        self.lockDetails = lockDetails
        self.island = island
    }

    init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        input = try c.decodeIfPresent(Bool.self, forKey: .input) ?? true
        done = c.decodeLossy(Done.self, forKey: .done, default: .long)
        liveActivity = try c.decodeIfPresent(Bool.self, forKey: .liveActivity) ?? true
        lockDetails = try c.decodeIfPresent(Bool.self, forKey: .lockDetails) ?? false
        island = c.decodeLossy(IslandPrefs.self, forKey: .island, default: IslandPrefs())
        longTurnSeconds = try c.decodeIfPresent(Int.self, forKey: .longTurnSeconds)
        doneDelaySeconds = try c.decodeIfPresent(Int.self, forKey: .doneDelaySeconds)
        muteWhileDesktop = try c.decodeIfPresent(Bool.self, forKey: .muteWhileDesktop) ?? false
        mutedManagers = c.decodeLossyIfPresent([String].self, forKey: .mutedManagers)
        quiet = c.decodeLossyIfPresent(QuietHours.self, forKey: .quiet)
    }

    func encode(to encoder: Encoder) throws {
        var c = encoder.container(keyedBy: CodingKeys.self)
        try c.encode(input, forKey: .input)
        try c.encode(done, forKey: .done)
        try c.encode(liveActivity, forKey: .liveActivity)
        try c.encode(lockDetails, forKey: .lockDetails)
        try c.encode(island, forKey: .island)
        // muteWhileDesktop, mutedManagers and quiet are not sent back: each is written alone (MuteWhileDesktopPut,
        // MutedManagersPut, QuietHoursPut).
    }

    /// Whether this device turned off the pushes of manager `id`; nil is the hub's own assistant (`assistant`), whose things
    /// the hub leaves unstamped.
    func mutes(manager id: String?) -> Bool {
        guard let muted = mutedManagers, !muted.isEmpty else { return false }
        return muted.contains(id ?? "assistant")
    }

    /// "1 min" / "90 s": how the page words a duration from the hub.
    static func duration(_ seconds: Int?) -> String {
        let s = seconds ?? 60
        if s >= 60, s % 60 == 0 { return String(localized: "\(s / 60) min [Task Views 135d12]") }
        return String(localized: "\(s) s")
    }
}

nonisolated struct ToolSpec: Codable, Sendable {
    var name: String
    var description: String
    var inputSchema: JSONValue

    enum CodingKeys: String, CodingKey { case name, description; case inputSchema = "input_schema" }
}

nonisolated struct ToolContent: Codable, Sendable {
    var type: String
    var text: String?
    var data: String?
    var mimeType: String?

    enum CodingKeys: String, CodingKey { case type, text, data; case mimeType = "mime_type" }

    static func text(_ s: String) -> ToolContent { ToolContent(type: "text", text: s) }
    static func image(_ data: Data, mime: String) -> ToolContent {
        ToolContent(type: "image", data: data.base64EncodedString(), mimeType: mime)
    }
}

// MARK: - Mail

nonisolated struct MailAddress: Codable, Hashable, Sendable {
    var name: String?
    var email: String

    var display: String { (name?.isEmpty == false ? name! : email) }
}

nonisolated struct MailAccount: Codable, Identifiable, Hashable, Sendable {
    var id: String
    var name: String?
    var email: String
    var provider: String?
    var auth: String?
    var username: String?
    var imapHost: String?
    var imapPort: Int?
    var smtpHost: String?
    var smtpPort: Int?
    var smtpSecurity: String?
    var status: String?
    var error: String?
    var webURL: String? = nil

    enum CodingKeys: String, CodingKey {
        case id, name, email, provider, auth, username, status, error
        case imapHost = "imap_host", imapPort = "imap_port", smtpHost = "smtp_host", smtpPort = "smtp_port",
             smtpSecurity = "smtp_security", webURL = "web_url"
    }
}

nonisolated struct MailSummary: Codable, Identifiable, Hashable, Sendable {
    var accountID: String
    var mailbox: String
    var uid: UInt32
    var messageID: String?
    var subject: String?
    var from: MailAddress?
    var to: [MailAddress]?
    var date: Date?
    var snippet: String?
    var seen: Bool
    var flagged: Bool
    var hasAttachments: Bool

    var id: String { "\(accountID)/\(mailbox)/\(uid)" }

    enum CodingKeys: String, CodingKey {
        case mailbox, uid, subject, from, to, date, snippet, seen, flagged
        case accountID = "account_id", messageID = "message_id", hasAttachments = "has_attachments"
    }

    init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        accountID = try c.decode(String.self, forKey: .accountID)
        mailbox = try c.decodeIfPresent(String.self, forKey: .mailbox) ?? "INBOX"
        uid = try c.decode(UInt32.self, forKey: .uid)
        messageID = try c.decodeIfPresent(String.self, forKey: .messageID)
        subject = try c.decodeIfPresent(String.self, forKey: .subject)
        from = try c.decodeIfPresent(MailAddress.self, forKey: .from)
        to = try c.decodeIfPresent([MailAddress].self, forKey: .to)
        date = try c.decodeIfPresent(Date.self, forKey: .date)
        snippet = try c.decodeIfPresent(String.self, forKey: .snippet)
        seen = try c.decodeIfPresent(Bool.self, forKey: .seen) ?? true
        flagged = try c.decodeIfPresent(Bool.self, forKey: .flagged) ?? false
        hasAttachments = try c.decodeIfPresent(Bool.self, forKey: .hasAttachments) ?? false
    }
}

nonisolated struct MailAttachment: Codable, Hashable, Sendable {
    var id: String? = nil
    var filename: String?
    var mime: String?
    var size: Int?
}

nonisolated struct MailMessage: Codable, Hashable, Sendable {
    var accountID: String
    var mailbox: String?
    var uid: UInt32
    var messageID: String?
    var subject: String?
    var from: MailAddress?
    var to: [MailAddress]?
    var cc: [MailAddress]?
    var date: Date?
    var text: String?
    var html: String?
    var attachments: [MailAttachment]?
    var inReplyTo: String?
    var references: [String]?
    var seen: Bool?
    var flagged: Bool?
    var openURL: String? = nil

    enum CodingKeys: String, CodingKey {
        case mailbox, uid, subject, from, to, cc, date, text, html, attachments, references, seen, flagged
        case accountID = "account_id", messageID = "message_id", inReplyTo = "in_reply_to", openURL = "open_url"
    }
}

nonisolated extension Int64 {
    /// "0 bytes", "30 bytes", 12 KB, 3.4 MB, 1.2 GB: every size the app shows goes through here, so an empty file reads like
    /// a small one (the default formatter says "Zero KB" for 0 but "30 bytes" for 30).
    var storageText: String {
        let f = ByteCountFormatter()
        f.countStyle = .file
        f.allowsNonnumericFormatting = false
        return f.string(fromByteCount: self)
    }
}
