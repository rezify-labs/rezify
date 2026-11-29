// swift-tools-version: 5.9
import PackageDescription

// Linux builds everything that does not touch UIKit, so the rules and the client are tested
// without a Mac. macOS is listed for the same tests on a Mac's command line.
let package = Package(
    name: "Rezify",
    platforms: [.iOS(.v15), .macOS(.v12)],
    products: [
        .library(name: "Rezify", targets: ["Rezify"]),
        // Safe in app extensions: it does not use UIApplication.
        .library(name: "RezifyNotificationService", targets: ["RezifyNotificationService"]),
    ],
    targets: [
        .target(name: "Rezify", resources: [.copy("PrivacyInfo.xcprivacy")]),
        .target(name: "RezifyNotificationService"),
        .testTarget(name: "RezifyTests", dependencies: ["Rezify"]),
        .testTarget(name: "RezifyNotificationServiceTests", dependencies: ["RezifyNotificationService"]),
    ]
)
