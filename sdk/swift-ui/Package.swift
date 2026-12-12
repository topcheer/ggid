// swift-tools-version:6.0
import PackageDescription

// SwiftUI kit on top of the core SDK: ready-made sign-in screens with
// configurable themes. Observation (@Observable) needs iOS 17 / macOS 15, which
// is why this is a separate package from `sdk/swift` (iOS 15 / macOS 13): apps
// that only need the client - Veridica, for one - depend on the core alone.
let package = Package(
    name: "GGIDClientUI",
    platforms: [
        .iOS(.v17),
        .macOS(.v15),
    ],
    products: [
        // Ready-made SwiftUI screens on top of GGIDClient with configurable
        // themes: sign-in, MFA, consent, sign-up and profile.
        .library(name: "GGIDClientUI", targets: ["GGIDClientUI"]),
    ],
    dependencies: [
        .package(path: "../swift"),
    ],
    targets: [
        .target(
            name: "GGIDClientUI",
            dependencies: [
                .product(name: "GGIDClient", package: "swift"),
                .product(name: "GGIDTheme", package: "swift"),
            ]
        ),
        .testTarget(
            name: "GGIDClientUITests",
            dependencies: [
                "GGIDClientUI",
                .product(name: "GGIDClient", package: "swift"),
                .product(name: "GGIDTheme", package: "swift"),
            ]
        ),
        // Demo app (`swift run VirtualCourtDemo`). "Demo" mode replays scripted
        // server responses so every state can be shown without a deployment;
        // "live" mode talks to GGID_E2E_ISSUER.
        .executableTarget(
            name: "VirtualCourtDemo",
            dependencies: [
                "GGIDClientUI",
                .product(name: "GGIDClient", package: "swift"),
                .product(name: "GGIDTheme", package: "swift"),
            ],
            path: "Examples/VirtualCourtDemo/Sources/VirtualCourtDemo"
        ),
    ],
    swiftLanguageModes: [.v6]
)
