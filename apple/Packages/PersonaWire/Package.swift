// swift-tools-version: 6.2
import PackageDescription

// The wire layer every app target shares (#7895, stage 1 of #7891):
// - PersonaWire: core primitives (JSONValue, JSON date codec, StateCache, CursorPager, DecodingWrappers) and hub wire DTOs.
// - PersonaExtensionWire: generated extension protocol/view types (scripts/gen/extension_schema.py writes
//   Sources/PersonaExtensionWire/ExtensionWire.swift) plus stream/expression/binding helpers, split into its own target so
//   extension schema edits do not force recompilation of PersonaWire or its extension-free consumers.
// Foundation only, so the watch, the widgets and the notification extensions link it too; its tests run with `swift test`.
let package = Package(
    name: "PersonaWire",
    platforms: [.iOS(.v18), .macOS(.v15), .visionOS(.v26), .watchOS(.v10)],
    products: [
        .library(name: "PersonaWire", targets: ["PersonaWire"]),
        .library(name: "PersonaExtensionWire", targets: ["PersonaExtensionWire"]),
    ],
    targets: [
        .target(name: "PersonaWire"),
        .target(name: "PersonaExtensionWire", dependencies: ["PersonaWire"]),
        .testTarget(name: "PersonaWireTests", dependencies: ["PersonaWire", "PersonaExtensionWire"]),
    ]
)
