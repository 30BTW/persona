// swift-tools-version: 6.2
import PackageDescription

let package = Package(
    name: "PersonaNavigationSchedules",
    platforms: [.macOS(.v15), .iOS(.v18)],
    products: [.library(name: "PersonaNavigationSchedules", targets: ["PersonaNavigationSchedules"])],
    targets: [
        .target(name: "PersonaNavigationSchedules"),
        .testTarget(name: "PersonaNavigationSchedulesTests", dependencies: ["PersonaNavigationSchedules"])
    ]
)
