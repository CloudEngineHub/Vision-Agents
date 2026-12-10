// swift-tools-version:6.0
import PackageDescription

// The Swift SDK, whose sources are in sdks/swift/core, sdks/swift/voice and sdks/swift/ui. The
// manifest is at the root of the repository because that is the only place SwiftPM looks for it:
// an app adds this repository's URL, and each `vX.Y.Z` tag of the repo is a release of it.
let package = Package(
    name: "stream-agents",
    defaultLocalization: "en",
    // iOS 15 is the floor. The session state is an ObservableObject rather than @Observable,
    // which would have made it iOS 17, and nothing else here or in the Stream SDKs needs more.
    // iOS only, because Stream Video is.
    platforms: [.iOS(.v15)],
    // Products of one package. `StreamAgentsCore` is every app's: the conversation comes off the
    // session socket, a text session's channel is read from Stream Chat over a connection of its
    // own as the user `setUser` named, and `AIAppearance` styles the views of the others. `StreamAgentsVoice` is for an app that
    // talks to an agent too: `VoiceSession` joins the agent's call on Stream Video, so only an
    // app that takes it links Stream Video, and the views that show a voice agent are there too.
    // `StreamAgentsUI` is the views, which show an `AgentSessionState`, and `StreamAgentsA2UI`
    // and `StreamAgentsOpenUI` show the UI an agent writes in those formats.
    products: [
        .library(name: "StreamAgentsCore", targets: ["StreamAgentsCore"]),
        .library(name: "StreamAgentsVoice", targets: ["StreamAgentsVoice"]),
        .library(name: "StreamAgentsUI", targets: ["StreamAgentsUI"]),
        .library(name: "StreamAgentsA2UI", targets: ["StreamAgentsA2UI"]),
        .library(name: "StreamAgentsOpenUI", targets: ["StreamAgentsOpenUI"]),
    ],
    // StreamCore is what Chat and Video stand on: the generated client runs on its runtime, as
    // theirs does, and `User`, `RawJSON` and `UserToken` are its own. `AIAppearance` and the views
    // stand on its StreamCoreUI. Stream Chat is not a dependency: core reads a conversation's
    // channel with a client of its own (`ChatConnection`).
    dependencies: [
        .package(url: "https://github.com/GetStream/stream-core-swift.git", from: "0.18.0"),
        .package(url: "https://github.com/GetStream/stream-video-swift", from: "1.54.0"),
    ],
    targets: [
        .target(
            name: "StreamAgentsCore",
            dependencies: [
                .product(name: "StreamCore", package: "stream-core-swift"),
                .product(name: "StreamCoreUI", package: "stream-core-swift"),
            ],
            path: "sdks/swift/core/Sources/StreamAgentsCore",
            resources: [.process("Resources")]
        ),
        .target(
            name: "StreamAgentsVoice",
            dependencies: [
                "StreamAgentsCore",
                .product(name: "StreamVideo", package: "stream-video-swift"),
            ],
            path: "sdks/swift/voice/Sources/StreamAgentsVoice"
        ),
        .target(
            name: "StreamAgentsUI",
            dependencies: [
                "StreamAgentsCore",
                "StreamAgentsCMark",
                .product(name: "StreamCore", package: "stream-core-swift"),
                .product(name: "StreamCoreUI", package: "stream-core-swift"),
            ],
            path: "sdks/swift/ui/Sources/StreamAgentsUI"
        ),
        .target(name: "StreamAgentsCMark", path: "sdks/swift/ui/Sources/StreamAgentsCMark"),
        .target(
            name: "StreamAgentsA2UI",
            dependencies: ["StreamAgentsUI"],
            path: "sdks/swift/ui/Sources/StreamAgentsA2UI"
        ),
        .target(
            name: "StreamAgentsOpenUI",
            dependencies: ["StreamAgentsUI"],
            path: "sdks/swift/ui/Sources/StreamAgentsOpenUI",
            resources: [.process("Resources")]
        ),
        // One test target for core and voice: the voice tests stand on the fake router and
        // fixtures the core tests define.
        .testTarget(
            name: "StreamAgentsTests",
            dependencies: ["StreamAgentsCore", "StreamAgentsVoice", "StreamAgentsUI", "StreamAgentsA2UI", "StreamAgentsOpenUI"],
            path: "sdks/swift/core/Tests/StreamAgentsTests"
        ),
    ]
)
