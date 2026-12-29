// swift-tools-version: 6.2
import PackageDescription

// The app, share extensions and widgets report their own bundle, not the package's.
let package = Package(
    name: "PersonaClientInfo",
    platforms: [.iOS(.v18), .macOS(.v15), .visionOS(.v26), .watchOS(.v10)],
    products: [.library(name: "PersonaClientInfo", targets: ["PersonaClientInfo"])],
    targets: [
        .target(name: "PersonaClientInfo"),
        .testTarget(name: "PersonaClientInfoTests", dependencies: ["PersonaClientInfo"]),
    ]
)
