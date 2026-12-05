// swift-tools-version: 6.2
import PackageDescription

let package = Package(
    name: "TasksKernel",
    platforms: [.iOS(.v18), .macOS(.v15)],
    products: [
        .library(name: "TasksKernel", targets: ["TasksKernel"]),
        .library(name: "PersonalTodos", targets: ["PersonalTodos"]),
    ],
    dependencies: [.package(path: "../PersonaWire")],
    targets: [
        .target(name: "TasksKernel", dependencies: ["PersonaWire"]),
        .target(name: "PersonalTodos", dependencies: ["TasksKernel", "PersonaWire"]),
        .testTarget(name: "TasksKernelTests", dependencies: ["TasksKernel", "PersonalTodos", "PersonaWire"]),
    ]
)
