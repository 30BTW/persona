import Foundation
import LoomCore
import LoomCompiler

/// The Persona host profile: the prelude, the `hub` and `app` library declarations and the strings, all read from
/// this package's `Profile` folder — the same folder `loomc --profile` checks, tests and renders, so a screen that
/// passes `loomc test` compiles the same way in the app.
public final class PersonaProfile {
    public struct Failure: Error, CustomStringConvertible {
        public let description: String
    }

    public let root: URL
    public let screensRoot: URL
    public let prelude: String
    public let preludeDocs: String
    public let declarations: [LoomLibrary]
    public let strings: [String: [String: String]]

    public static let languages = ["en", "zh-Hans", "ja"]

    public init(root: URL, screensRoot: URL) throws {
        self.root = root
        self.screensRoot = screensRoot
        let config = try JSONDecoder().decode(ProfileFile.self, from: Data(contentsOf: root.appendingPathComponent("profile.json")))
        prelude = try String(contentsOf: root.appendingPathComponent(config.prelude), encoding: .utf8)
        preludeDocs = (try? String(contentsOf: root.appendingPathComponent(config.preludeDocs ?? "prelude.md"), encoding: .utf8)) ?? ""
        declarations = try config.libraries.map { try LibraryFile.load(root.appendingPathComponent($0)) }
        var strings: [String: [String: String]] = [:]
        for language in Self.languages {
            let file = root.appendingPathComponent("strings/\(language).json")
            strings[language] = try JSONDecoder().decode([String: String].self, from: Data(contentsOf: file))
        }
        self.strings = strings
    }

    /// The profile bundled with this package.
    public static func bundled() throws -> PersonaProfile {
        guard let bundle = resourceBundle(),
              let root = bundle.url(forResource: "Profile", withExtension: nil),
              let screens = bundle.url(forResource: "Screens", withExtension: nil) else {
            throw Failure(description: "the Profile or Screens folder is missing from the bundle")
        }
        return try PersonaProfile(root: root, screensRoot: screens)
    }

    /// SwiftPM's resource bundle for this target, found the way its generated `Bundle.module` finds it (next to the
    /// app's resources, next to this module, or beside the executable), without depending on that generated accessor.
    static func resourceBundle() -> Bundle? {
        let name = "PersonaMac_PersonaMacLoom.bundle"
        let places = [Bundle.main.resourceURL, Bundle(for: PersonaProfile.self).resourceURL, Bundle.main.bundleURL,
                      Bundle(for: PersonaProfile.self).bundleURL.deletingLastPathComponent()]
        for place in places.compactMap({ $0 }) {
            if let bundle = Bundle(url: place.appendingPathComponent(name)) { return bundle }
        }
        return nil
    }

    /// Declarations only (for compiling and for `LoomHostProfile`); the app adds the implementations.
    public func libraries() -> LoomLibraries {
        LoomLibraries.standard.merged(with: LoomLibraries(declarations))
    }

    public var hostProfile: LoomHostProfile {
        let prelude = self.prelude
        let docs = self.preludeDocs
        return LoomHostProfile(name: "Persona", prelude: { prelude }, preludeDocs: { docs }, libraries: { [weak self] in
            self?.libraries() ?? LoomLibraries.standard
        })
    }

    /// Screen names: every `Screens/<name>.loom` that is not a test.
    public var screens: [String] {
        let files = (try? FileManager.default.contentsOfDirectory(atPath: screensRoot.path)) ?? []
        return files.filter { $0.hasSuffix(".loom") && !$0.hasSuffix(".test.loom") }
            .map { String($0.dropLast(5)) }.sorted()
    }

    public func source(of screen: String) throws -> String {
        guard screens.contains(screen) else { throw Failure(description: "no screen \(screen)") }
        return try String(contentsOf: screensRoot.appendingPathComponent("\(screen).loom"), encoding: .utf8)
    }

    public func compile(_ screen: String, libraries: LoomLibraries? = nil) throws -> Document {
        try LoomCompiler.compile(try source(of: screen), prelude: prelude, libraries: libraries ?? self.libraries(),
                                 trust: .app, sourceID: "\(screen).loom")
    }

    /// The strings for a language, falling back key by key to English.
    public func strings(for preferred: [String]) -> [String: String] {
        let english = strings["en"] ?? [:]
        for language in preferred {
            let match = Self.languages.first { language == $0 || language.hasPrefix($0 + "-") || (language.hasPrefix("zh") && $0 == "zh-Hans") }
            if let match, let table = strings[match] { return english.merging(table) { _, new in new } }
        }
        return english
    }

    /// Keys every screen may use: `Error.<code>` is looked up from a code at run time.
    public func errorCode(_ code: String) -> String {
        let key = "Error.\(code)"
        return strings["en"]?[key] != nil ? code : "http"
    }
}

private struct ProfileFile: Decodable {
    let name: String
    let prelude: String
    let preludeDocs: String?
    let libraries: [String]
}

/// The library manifest format `loomc --library` reads.
enum LibraryFile {
    struct Manifest: Decodable {
        let name: String
        let summary: String
        let functions: [Function]
    }

    struct Function: Decodable {
        let name: String
        let parameters: [String]
        let optional: Int?
        let kind: String
        let access: String
        let summary: String
        let returnType: String?
        let examples: [String]?
    }

    static func load(_ file: URL) throws -> LoomLibrary {
        let manifest = try JSONDecoder().decode(Manifest.self, from: Data(contentsOf: file))
        let functions = try manifest.functions.map { f -> LoomFunction in
            let kinds: [String: LoomFunction.Kind] = ["pure": .pure, "action": .action, "async": .async, "source": .source]
            let accesses: [String: LoomAccess] = ["public": .public, "user": .user, "app": .app]
            guard let kind = kinds[f.kind], let access = accesses[f.access], f.name.hasPrefix(manifest.name + ".") else {
                throw PersonaProfile.Failure(description: "invalid declaration \(f.name) in \(file.lastPathComponent)")
            }
            return LoomFunction(f.name, f.parameters, optional: f.optional ?? 0, kind: kind, access: access,
                                returnType: f.returnType, example: f.examples?.first, summary: f.summary)
        }
        return LoomLibrary(name: manifest.name, summary: manifest.summary, functions: functions)
    }
}
