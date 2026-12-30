// swift-tools-version: 6.2
import PackageDescription

let package = Package(
    name: "PersonaSettings",
    platforms: [.iOS(.v18), .macOS(.v15), .visionOS(.v26)],
    products: [.library(name: "PersonaSettings", targets: ["PersonaSettings"])],
    targets: [
        .target(name: "PersonaSettings"),
        .testTarget(name: "PersonaSettingsTests", dependencies: ["PersonaSettings"]),
    ]
)
