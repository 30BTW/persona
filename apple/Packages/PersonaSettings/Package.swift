// swift-tools-version: 6.2
import PackageDescription

let package = Package(
    name: "PersonaSettings",
    platforms: [.iOS(.v18), .macOS(.v15), .visionOS(.v26)],
    products: [.library(name: "PersonaSettings", targets: ["PersonaSettings"])],
    dependencies: [.package(path: "../PersonaWire")],
    targets: [
        .target(name: "PersonaSettings", dependencies: [
            .product(name: "PersonaExtensionWire", package: "PersonaWire"),
        ]),
        .testTarget(name: "PersonaSettingsTests", dependencies: [
            "PersonaSettings",
            .product(name: "PersonaExtensionWire", package: "PersonaWire"),
        ]),
    ]
)
