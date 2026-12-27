import Foundation
import Observation

/// One engine per machine, or none (the empty host set, #3302); a set of several that no single engine stands for is
/// named as it is and edited on the web (`Machine.isEngineSet`, #17052, #17056). Editing stays local until the hub
/// accepts the PUT. The same rules as Android's `Engines`.
@Observable final class EngineSelectionModel {
    struct Deps {
        var api: () -> APIClient?
        var updated: (Machine) -> Void
    }

    /// What Save sends (#17052).
    enum Save: Equatable {
        /// One engine, or no terminal engine: the set it stands for replaces the computer's.
        case engine(MachineEngine)
        /// The computer's set as it is, with `default` its default: a pick inside a set only moves the default.
        case setDefault(hosts: [String], default: String)
    }

    var selected: MachineEngine
    /// Multi-host editing state when the hub supports host sets (`machine.engineHosts != nil`, matching Web).
    var multiMode: Bool
    var selectedHosts: Set<String>
    var defaultHost: String
    private(set) var saving = false
    private(set) var error: String?
    private var edited = false
    /// The computer as last read: what Save keeps or replaces.
    @ObservationIgnored private var machine: Machine
    @ObservationIgnored private let pairing: Bool
    @ObservationIgnored private let deps: Deps

    init(machine: Machine, pairing: Bool, deps: Deps) {
        selected = Self.initialChoice(machine, pairing: pairing)
        multiMode = !pairing && machine.isEngineSet
        selectedHosts = Set(machine.engineHosts ?? MachineEngine.hosts(of: Self.initialChoice(machine, pairing: pairing)))
        defaultHost = machine.engineSetDefault.isEmpty
            ? MachineEngine.defaultHost(of: Self.initialChoice(machine, pairing: pairing))
            : machine.engineSetDefault
        self.machine = machine
        self.pairing = pairing
        self.deps = deps
    }

    static func pairingMachine(_ machines: [Machine]) -> Machine? {
        machines.first { $0.kind == "local" } ?? machines.first
    }

    /// The machine's current engine: herdr when it was never chosen (2026-11-01 user: an engine must be picked, herdr
    /// by default; no guessing from what happens to be detected). An empty host set is no terminal engine, though
    /// `engine` says herdr for it; a set of several is its default engine.
    static func initialChoice(_ machine: Machine, pairing: Bool) -> MachineEngine { current(machine) }

    /// The choice the computer has now: no terminal engine for the empty set, the default of a set of several, else its
    /// engine.
    static func current(_ machine: Machine) -> MachineEngine {
        if machine.engineHosts?.isEmpty == true { return .noEngine }
        if machine.isEngineSet { return MachineEngine(rawValue: machine.engineSetDefault) }
        return machine.engine
    }

    /// Older hubs and offline machines may not report detection; their known engines can still be configured. No
    /// terminal engine comes last, and only from a hub that reports host sets: an older one would refuse it.
    static func options(_ machine: Machine) -> [DetectedEngine] {
        var options = machine.engines.isEmpty
            ? MachineEngine.allCases.map { DetectedEngine(id: $0.rawValue, name: $0.name, available: false) }
            : machine.engines
        if offersNoEngine(machine) {
            options.append(.init(id: MachineEngine.noEngine.rawValue, name: MachineEngine.noEngine.name, available: true))
        }
        return options
    }

    static func offersNoEngine(_ machine: Machine) -> Bool { machine.engineHosts != nil }

    static func canSelect(_ engine: MachineEngine, on machine: Machine) -> Bool {
        if engine == .noEngine { return offersNoEngine(machine) }
        return MachineEngine.allCases.contains(engine) || machine.engines.contains { $0.id == engine.rawValue && $0.available }
    }

    /// Whether Save may send `engine`: one that can be chosen, and outside pairing only a change, so opening the page and
    /// tapping Save never rewrites what was set elsewhere (#17052). Pairing confirms the first choice even when it is the
    /// one shown.
    static func canSave(_ engine: MachineEngine, on machine: Machine, pairing: Bool) -> Bool {
        canSelect(engine, on: machine) && (pairing || engine != current(machine))
    }

    /// `engine` stays inside the computer's set of several (it only becomes the default there).
    static func keepsSet(_ engine: MachineEngine, on machine: Machine) -> Bool {
        guard engine != .noEngine, machine.isEngineSet, let hosts = machine.engineHosts else { return false }
        return MachineEngine.hosts(of: engine).allSatisfy { hosts.contains($0) }
    }

    /// What Save sends for `engine`: inside a set of several the same set with it as the default, so even a hub that reads
    /// one engine as a set of one keeps the others; any other pick is that engine alone, as before.
    static func saveOf(_ engine: MachineEngine, on machine: Machine) -> Save {
        guard keepsSet(engine, on: machine), let hosts = machine.engineHosts else { return .engine(engine) }
        return .setDefault(hosts: hosts, default: MachineEngine.defaultHost(of: engine))
    }

    /// The notice above the options for a set of several: which engines, the default, and that the web edits the set;
    /// nil otherwise.
    static func setNotice(_ machine: Machine) -> String? {
        guard machine.isEngineSet else { return nil }
        let names = machine.engineSetNames, first = machine.engineName(machine.engineSetDefault)
        return String(localized: "This computer uses \(names) together, with \(first) as the default. To change which engines it uses, open this computer in Persona on the web.")
    }

    /// The note under the options for the option `engine` (the computer's own until something else is picked). On a set
    /// of several it says where new sessions go when the pick stays inside it, and that the others are turned off when it
    /// does not.
    static func footer(_ machine: Machine, selected engine: MachineEngine) -> String {
        let online = machine.online
        let name = machine.engineName(engine.rawValue)
        if engine == .noEngine {
            return online ? String(localized: "Shows the desktop apps' sessions. Starting or continuing a session from your phone is off. You can change this anytime in Settings › Machines.") : String(localized: "The machine is offline; your choice takes effect once it connects. The desktop apps' sessions are shown, and starting or continuing a session from your phone is off.")
        }
        if keepsSet(engine, on: machine) {
            return online ? String(localized: "Sessions from every engine this computer uses are shown. New sessions from your phone open in \(name).") : String(localized: "The machine is offline; your choice takes effect once it connects. New sessions from your phone will open in \(name).")
        }
        if machine.isEngineSet {
            return online ? String(localized: "Only \(name) will be used: the other engines are turned off and only its sessions are shown.") : String(localized: "The machine is offline; your choice takes effect once it connects. Only \(name) will be used, and the other engines are turned off.")
        }
        if engine == .herdrBoth {
            return online ? String(localized: "Shows sessions from both herdr and Herdr App. Sessions you start from your phone still open in herdr. You can change this anytime in Settings › Machines.") : String(localized: "The machine is offline; your choice takes effect once it connects. Sessions from both engines are shown.")
        }
        return online ? String(localized: "Only sessions in the selected engine are shown. You can change this anytime in Settings › Machines.") : String(localized: "The machine is offline; your choice takes effect once it connects. Only sessions in the selected engine are shown.")
    }

    /// The line under an option saying whether the computer has it. Missing detection is not "Not found"; an installed
    /// Orca that is not running, and an incompatible one with its version (its note shows under it), say so (#17037).
    static func detection(_ engine: MachineEngine, on machine: Machine) -> String {
        guard machine.online else { return String(localized: "Offline, not detected yet") }
        guard let found = machine.engines.first(where: { $0.id == engine.rawValue }) else { return String(localized: "Not detected yet") }
        let version = found.version ?? ""
        if found.available {
            let status = String(localized: "Available [Engine Selection View 10dd90]")
            return version.isEmpty ? status : "\(status) · \(version)"
        }
        switch found.state ?? "" {
        case "stopped":
            let status = String(localized: "Installed, not running")
            return version.isEmpty ? status : "\(status) · \(version)"
        case "incompatible" where !version.isEmpty:
            return String(localized: "Not compatible · \(version)", comment: "An engine whose version this computer's Persona cannot use; its version follows")
        default:
            return String(localized: "Not found")
        }
    }

    /// Whether this machine supports editing a multi-host engine set directly on iOS (hub reports `engine_hosts`).
    static func supportsMultiHost(_ machine: Machine, pairing: Bool) -> Bool {
        !pairing && machine.engineHosts != nil
    }

    /// Individual concrete host engines selectable in multi-host mode (excludes compound `herdr-both` and `none`).
    static func multiHostOptions(_ machine: Machine) -> [DetectedEngine] {
        let base = machine.engines.isEmpty
            ? MachineEngine.allCases.map { DetectedEngine(id: $0.rawValue, name: $0.name, available: false) }
            : machine.engines
        return base.filter { $0.id != MachineEngine.herdrBoth.rawValue && $0.id != MachineEngine.noEngine.rawValue }
    }

    func setMultiMode(_ on: Bool) {
        multiMode = on
        edited = true
        error = nil
        if on && selectedHosts.isEmpty && selected != .noEngine {
            let hosts = MachineEngine.hosts(of: selected)
            selectedHosts = Set(hosts)
            defaultHost = MachineEngine.defaultHost(of: selected)
        }
    }

    func toggleHost(_ id: String) {
        edited = true
        error = nil
        if selectedHosts.contains(id) {
            selectedHosts.remove(id)
            if defaultHost == id {
                defaultHost = selectedHosts.sorted().first ?? ""
            }
        } else {
            selectedHosts.insert(id)
            if defaultHost.isEmpty || !selectedHosts.contains(defaultHost) {
                defaultHost = id
            }
        }
    }

    func setDefaultHost(_ id: String) {
        guard selectedHosts.contains(id) else { return }
        defaultHost = id
        edited = true
        error = nil
    }

    func canSaveMultiHost(on machine: Machine) -> Bool {
        let currentHosts = Set(machine.engineHosts ?? [])
        let currentDefault = currentHosts.isEmpty ? "" : machine.engineSetDefault
        let effectiveDefault = selectedHosts.isEmpty ? "" : (selectedHosts.contains(defaultHost) ? defaultHost : (selectedHosts.sorted().first ?? ""))
        return selectedHosts != currentHosts || effectiveDefault != currentDefault
    }

    /// Ordered host list matching the machine's detected order (with any extra hosts sorted after).
    func orderedSelectedHosts(on machine: Machine) -> [String] {
        let order = Self.multiHostOptions(machine).map(\.id)
        let known = order.filter { selectedHosts.contains($0) }
        let extra = selectedHosts.filter { !order.contains($0) }.sorted()
        return known + extra
    }

    func saveMultiHost(machineID: String) async -> Bool {
        guard !saving, canSaveMultiHost(on: machine) else { return false }
        saving = true
        error = nil
        defer { saving = false }
        let hosts = orderedSelectedHosts(on: machine)
        let chosenDefault = hosts.contains(defaultHost) ? defaultHost : (hosts.first ?? "")
        do {
            guard let api = deps.api() else { throw APIError(status: 0, message: String(localized: "Not connected to the hub yet")) }
            let saved: Machine = if hosts.isEmpty {
                try await api.setEngine(machine: machineID, engine: .noEngine)
            } else {
                try await api.setEngineHosts(machine: machineID, hosts: hosts, default: chosenDefault)
            }
            deps.updated(saved)
            machine = saved
            selected = Self.initialChoice(saved, pairing: false)
            selectedHosts = Set(saved.engineHosts ?? hosts)
            defaultHost = saved.engineSetDefault
            multiMode = saved.isEngineSet
            edited = false
            return true
        } catch {
            self.error = error.shown.map { String(localized: "Couldn't save: \($0) [Image Viewer fcc6eb]") }
                ?? String(localized: "Couldn't save: can't reach the hub, nothing was saved")
            return false
        }
    }

    func choose(_ engine: MachineEngine) {
        selected = engine
        edited = true
        error = nil
    }

    /// Live detection and current-engine changes refresh the picker until the user starts editing it.
    func synchronize(_ machine: Machine, pairing: Bool) {
        self.machine = machine
        guard !edited && !saving else { return }
        selected = Self.initialChoice(machine, pairing: pairing)
        multiMode = !pairing && machine.isEngineSet
        selectedHosts = Set(machine.engineHosts ?? MachineEngine.hosts(of: selected))
        defaultHost = machine.engineSetDefault.isEmpty ? MachineEngine.defaultHost(of: selected) : machine.engineSetDefault
    }

    func save(machineID: String) async -> Bool {
        guard !saving, Self.canSave(selected, on: machine, pairing: pairing) else { return false }
        saving = true
        error = nil
        defer { saving = false }
        do {
            guard let api = deps.api() else { throw APIError(status: 0, message: String(localized: "Not connected to the hub yet")) }
            let saved: Machine
            switch Self.saveOf(selected, on: machine) {
            case .engine(let engine):
                saved = try await api.setEngine(machine: machineID, engine: engine)
            case .setDefault(let hosts, let first):
                saved = try await api.setEngineHosts(machine: machineID, hosts: hosts, default: first)
            }
            deps.updated(saved)
            machine = saved
            selected = Self.initialChoice(saved, pairing: false)
            edited = false
            return true
        } catch {
            // Timeouts and no network get a calm line, not the raw URL error: the pairing step needs a reason to stay.
            self.error = error.shown.map { String(localized: "Couldn't save: \($0) [Image Viewer fcc6eb]") }
                ?? String(localized: "Couldn't save: can't reach the hub, nothing was saved")
            return false
        }
    }
}
