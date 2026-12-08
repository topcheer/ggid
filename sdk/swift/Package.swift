// swift-tools-version:6.0
import PackageDescription

let package = Package(
    name: "GGIDClient",
    platforms: [
        .iOS(.v17),
        .macOS(.v15),
    ],
    products: [
        // Native client authentication for end users (no browser): sign-in,
        // MFA, sign-up, session refresh / revocation and profile.
        .library(name: "GGIDClient", targets: ["GGIDClient"]),
    ],
    targets: [
        .target(name: "GGIDClient"),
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
