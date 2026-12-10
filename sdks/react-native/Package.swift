// swift-tools-version: 6.0

import Foundation
import PackageDescription

// Swift Package Manager manifest, for apps that React Native 0.88+ builds with SwiftPM
// (`npx react-native spm`). CocoaPods builds use stream-agents-react-native.podspec and never read it.
//
// React Native links this package through `<app>/ios/build/generated/autolinking/libs/StreamAgentsReactNative`,
// so the relative paths below point at the app's prebuilt React Native and codegen packages. The
// manifest is not in `ios/` because the podspec's `ios/**/*.swift` glob would compile it.

let packageName = "StreamAgentsReactNative"
let swiftTargetName = "StreamAgentsReactNativeSwift"

// SwiftPM cannot compile Swift and Objective-C++ in one target, so the Swift sources get their own
// target. The Objective-C++ modules reach the Swift classes through the Objective-C protocols in
// `ios/interfaces`, which the Swift classes conform to, instead of the generated Swift header.
let interfacesTargetName = "StreamAgentsNativeInterfaces"
let swiftSources = [
  "StreamAgentsAgentModule.swift",
  "StreamAgentsDictationModule.swift",
  "StreamAgentsShimmerView.swift",
]

// Dictation (the composer's speech-to-text) references the Speech framework, and App Store Connect
// requires a speech recognition usage description from every app whose binary does. It is therefore
// only compiled into apps that opt in, through any of (all also work with CocoaPods):
//   - `"stream-agents": { "enableDictation": true }` in the app's package.json
//   - `"stream-agents.enableDictation": "true"` in ios/Podfile.properties.json (set by the Expo plugin)
//   - the `STREAM_AGENTS_ENABLE_DICTATION=1` environment variable
// Xcode caches what this manifest decides, so after changing any of them, reset the package caches
// (File > Packages > Reset Package Caches, or delete the DerivedData folder) before building.

func json(at url: URL) -> [String: Any]? {
  guard let data = FileManager.default.contents(atPath: url.path) else { return nil }
  return try? JSONSerialization.jsonObject(with: data) as? [String: Any]
}

// Looks above this package for the app's opt-in: an ios/Podfile.properties.json that sets
// `stream-agents.enableDictation`, or the closest package.json with a `stream-agents` section.
func appEnablesDictation() -> Bool {
  var directory = URL(fileURLWithPath: Context.packageDirectory).standardizedFileURL
  while directory.path != "/" {
    if let properties = json(at: directory.appendingPathComponent("ios/Podfile.properties.json")),
      let value = properties["stream-agents.enableDictation"]
    {
      return "\(value)" == "true"
    }
    if let config = json(at: directory.appendingPathComponent("package.json"))?["stream-agents"]
      as? [String: Any]
    {
      return (config["enableDictation"] as? Bool) == true
    }
    directory = directory.deletingLastPathComponent()
  }
  return false
}

let dictationEnabled =
  ["1", "true"].contains(Context.environment["STREAM_AGENTS_ENABLE_DICTATION"]?.lowercased() ?? "")
  || appEnablesDictation()
let dictationSwiftSources = ["StreamAgentsDictationModule.swift"]
let dictationObjCSources = ["StreamAgentsDictation.h", "StreamAgentsDictation.mm"]

// The camera frames module reads the call's camera track from Stream Video's WebRTC
// (`@stream-io/react-native-webrtc`), which has no Swift package, so a SwiftPM build leaves it out
// and the agent is told the camera showed nothing.
let cameraFramesSources = ["StreamAgentsCameraFrames.h", "StreamAgentsCameraFrames.mm"]

let package = Package(
  name: packageName,
  platforms: [.iOS("15.1")],
  products: [
    .library(name: packageName, targets: [packageName]),
  ],
  dependencies: [
    .package(name: "ReactNative", path: "../../../../xcframeworks"),
    .package(name: "React-GeneratedCode", path: "../../../ios"),
  ],
  targets: [
    .target(
      name: interfacesTargetName,
      path: "ios/interfaces",
      publicHeadersPath: "include"
    ),
    .target(
      name: swiftTargetName,
      dependencies: [.target(name: interfacesTargetName)],
      path: "ios",
      sources: swiftSources.filter { dictationEnabled || !dictationSwiftSources.contains($0) },
      linkerSettings: [.linkedFramework("AuthenticationServices")]
        + (dictationEnabled ? [.linkedFramework("Speech")] : [])
    ),
    .target(
      name: packageName,
      dependencies: [
        .target(name: interfacesTargetName),
        .target(name: swiftTargetName),
        .product(name: "ReactHeaders", package: "ReactNative"),
        .product(name: "ReactNativeHeaders", package: "ReactNative"),
        .product(name: "ReactNativeDependenciesHeaders", package: "ReactNative"),
        .product(name: "ReactAppHeaders", package: "React-GeneratedCode"),
      ],
      path: "ios",
      exclude: ["interfaces"] + swiftSources + cameraFramesSources
        + (dictationEnabled ? [] : dictationObjCSources),
      // Nothing imports this module (React Native looks the modules up by class name), but SwiftPM
      // requires the public headers directory to exist.
      publicHeadersPath: ".",
      cSettings: [.define("RCT_NEW_ARCH_ENABLED", to: "1")],
      cxxSettings: [
        .define("RCT_NEW_ARCH_ENABLED", to: "1"),
        // Fabric C++ has to match the NDEBUG state of the prebuilt React framework.
        .define("DEBUG", .when(configuration: .debug)),
        .define("NDEBUG", .when(configuration: .release)),
      ],
      linkerSettings: [
        .linkedFramework("UIKit"),
        .linkedFramework("Foundation"),
      ]
    ),
  ],
  // The language mode CocoaPods compiles these sources with.
  swiftLanguageModes: [.v5],
  cxxLanguageStandard: .cxx20
)
