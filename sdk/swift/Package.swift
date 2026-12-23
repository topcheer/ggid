// swift-tools-version:6.0
import PackageDescription

// Core SDK: no SwiftUI, Foundation + Security + CryptoKit only, so it builds
// for iOS 15 / macOS 13 (Veridica's app floor). The SwiftUI kit that needs
// Observation lives in the sibling package `sdk/swift-ui` (iOS 17 / macOS 15).
let package = Package(
    name: "GGIDClient",
    platforms: [
        .iOS(.v15),
        .macOS(.v13),
    ],
    products: [
        // Native client authentication for end users (no browser): sign-in,
        // MFA, sign-up, session refresh / revocation and profile.
        .library(name: "GGIDClient", targets: ["GGIDClient"]),
        // Theme definitions (color, typography, metrics) as plain values so an
        // AppKit / UIKit app can use them too.
        .library(name: "GGIDTheme", targets: ["GGIDTheme"]),
    ],
    targets: [
        .target(name: "GGIDClient"),
        .target(name: "GGIDTheme"),
        .testTarget(
            name: "GGIDClientTests",
            dependencies: ["GGIDClient"]
        ),
        // Live end-to-end tests. Skipped unless GGID_E2E_* environment
        // variables point them at a deployment (see README).
        .testTarget(
            name: "GGIDClientE2E",
            dependencies: ["GGIDClient"]
        ),
    ],
    swiftLanguageModes: [.v6]
)
