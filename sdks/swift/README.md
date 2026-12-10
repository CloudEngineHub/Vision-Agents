# Stream Agents Swift SDK

<p align="center">
  <a href="https://www.swift.org/package-manager/"><img src="https://img.shields.io/badge/SPM-compatible-green" alt="SPM compatible" /></a>
  <a href="https://getstream.io/agents/docs/"><img src="https://img.shields.io/badge/iOS-15%2B-lightblue" alt="iOS 15+" /></a>
  <a href="https://swift.org"><img src="https://img.shields.io/badge/Swift-6.0%2B-orange.svg" alt="Swift 6.0+" /></a>
  <a href="https://developer.apple.com/xcode/"><img src="https://img.shields.io/badge/Xcode-26%2B-blue" alt="Xcode 26+" /></a>
</p>

The official iOS SDK for [Stream Agents](https://getstream.io/agents/docs/). Build AI chat, voice and vision into a SwiftUI app: use the drop-in views, or build your own on the same state.

## Quick Links

- [Quickstart](https://getstream.io/agents/docs/quickstart/?client=swift&server=go-golang): build an agent and connect an iOS app to it
- [Documentation](https://getstream.io/agents/docs/): agents, sessions, tools, connectors and auth
- [State](https://getstream.io/agents/docs/state/?client=swift): a custom UI on `AgentSessionState` and `VoiceState`
- [UI and theming](https://getstream.io/agents/docs/ui/?client=swift): `AIAppearance` and the component factories
- Sample apps: [`swift_assistant`](../../examples/voice_agents/swift_assistant), a complete assistant, and [`swift_demo`](../../examples/voice_agents/swift_demo), a compact app with the backend that configures the agent
- [`stream-swift` agent skill](https://getstream.io/agent-skills/docs/skills/stream-swift/): teaches Claude Code, Cursor or Codex to build with this SDK. Add it with `getstream skills stream-swift`, or start from [getstream.io/SKILL.md](https://getstream.io/SKILL.md)
- [MCP server](https://getstream.io/cli/docs/mcp/): gives your coding agent access to your Stream apps

## Requirements

iOS 15 or later (iOS only), Swift 6.0 and Xcode 26 or later.

## Modules

Add only the products your app needs. An app that only chats never compiles or links Stream Video and WebRTC.

| Module | What it provides | Depends on |
| --- | --- | --- |
| `StreamAgentsCore` | The client (`StreamAgents`), sessions (`AgentSession`), the conversation state (`AgentSessionState`), tools (`AgentTool`) and theming (`AIAppearance`). No UI. | `StreamCore` |
| `StreamAgentsUI` | Drop-in SwiftUI chat: `AgentSessionView`, `MessageList`, `MessageComposer`, reasoning, tool call and approval cards, connector sign-in. Re-exports `StreamAgentsCore`. | `StreamAgentsCore` |
| `StreamAgentsVoice` | Real-time voice and camera over Stream Video: `VoiceSession`, `VoiceState`, `VoiceView`, `VoiceControls`, `VoiceGlow`, `VoiceWave`. | `StreamAgentsCore`, `StreamVideo` |
| `StreamAgentsOpenUI` | Renders the interactive UI an agent writes in OpenUI (`OpenUIRenderer`). | `StreamAgentsUI` |
| `StreamAgentsA2UI` | Renders the interactive UI an agent writes in A2UI (`A2UIRenderer`). | `StreamAgentsUI` |

## Installation

In Xcode, choose **File > Add Package Dependencies...**, enter `https://github.com/GetStream/Agents.git` and pick **Up to Next Major Version** from `0.9.0`. Or in `Package.swift`:

```swift
platforms: [.iOS(.v15)],
dependencies: [
    .package(url: "https://github.com/GetStream/Agents.git", from: "0.9.0"),
],
targets: [
    .target(
        name: "MyApp",
        dependencies: [
            .product(name: "StreamAgentsUI", package: "Agents"),
            // Only for real-time voice
            .product(name: "StreamAgentsVoice", package: "Agents"),
        ]
    ),
]
```

Stream Video comes with `StreamAgentsVoice`, so you don't add it yourself. Reading a conversation needs no Stream Chat SDK: `StreamAgentsCore` connects to Stream Chat itself. The first resolve clones the whole repository (about 300 MB), so it takes a while.

Add the `Info.plist` usage descriptions for what your app uses:

- Voice calls: `NSMicrophoneUsageDescription`. iOS stops the app if it is missing when a call starts.
- Dictation and photos in the composer: `NSSpeechRecognitionUsageDescription`, `NSCameraUsageDescription`, `NSPhotoLibraryUsageDescription`

## Quickstart

### 1. Sign in and open a session

Create `StreamAgents` with your Stream API key and set the user. In development, paste a token from `getstream token jlahey --ttl 2h`. In production, pass a `UserTokenProvider` closure that fetches the token from your backend; it is asked again when the token expires.

```swift
import StreamAgentsCore

let agents = StreamAgents(apiKey: "your_api_key")

func signIn() {
    agents.setUser(User(id: "jlahey"), token: "your_user_token")
}

@MainActor
func startSession() async throws -> AgentSession {
    try await agents.agent("my-agent").sessions.create()
}
```

The same user and token sign in to Stream Chat and Stream Video. If your app already has a `StreamVideo`, hand it over with `agents.use(streamVideo)`.

### 2. Show a chat screen

`AgentSessionState` holds the conversation: messages streaming in, reasoning, tool calls. `AgentSessionView` shows it:

```swift
import StreamAgentsUI
import SwiftUI

struct AgentScreen: View {
    @StateObject private var state: AgentSessionState

    init() {
        signIn() // Call this when the user signs in
        _state = StateObject(
            wrappedValue: AgentSessionState.create {
                try await startSession()
            }
        )
    }

    var body: some View {
        AgentSessionView(
            state: state,
            suggestions: ["What can you help with?", "Summarize today's notes"]
        )
    }
}
```

### 3. Add real-time voice

With `StreamAgentsVoice`, `state.voice` is a call on the same session, so chat and voice share one transcript. This adds a microphone button to the chat's top bar that opens the call in a sheet:

```swift
import StreamAgentsVoice

// In AgentScreen
@State private var inVoice = false

var body: some View {
    AgentSessionView(state: state, componentFactory: MicButton { inVoice = true })
        .sheet(isPresented: $inVoice, onDismiss: { state.voice.hangUp() }) {
            VoiceView(state: state.voice, autoStart: true)
        }
}

private struct MicButton: AgentSessionComponentFactory {
    let onTap: () -> Void

    func makeTopBar(options: TopBarOptions) -> some View {
        HStack {
            Spacer()
            Button(action: onTap) { Image(systemName: "mic") }
                .accessibilityLabel("Talk to the agent")
        }
        .padding()
    }
}
```

For a call without a chat, use `VoiceState.create { try await VoiceSession.start(agents: agents, agent: "my-agent") }`. To let an agent with the `vision` skill see through the back camera, join with `await voice.join(camera: true)` or call `await voice.setCameraEnabled(true)` later.

### 4. Run tools on the phone

A tool you register in the app runs on the device, so it can use what only the phone knows. The agent only sees what the tool returns:

```swift
let lookupOrder = AgentTool(
    name: "lookup_order",
    description: "Look up one of the user's orders by order number.",
    parameters: .strings(["order_id": "The order number"], required: ["order_id"]),
    displayTitle: "Looking up your order"
) { arguments in
    await Orders.local.find(arguments["order_id"]?.stringValue ?? "")
}

@MainActor
func startSession() async throws -> AgentSession { // replaces the one from step 1
    try await agents.agent("my-agent").sessions.create(SessionOptions(tools: [lookupOrder]))
}
```

The agent's `agent.yaml` names the tool in a tool group and defines it with the same description and arguments:

```yaml
tools:
  - name: device
    tools: [lookup_order]
    definitions:
      - name: lookup_order
        description: Look up one of the user's orders by order number.
        display_title: Looking up your order
        parameters:
          type: object
          properties:
            order_id: {type: string, description: The order number}
          required: [order_id]
```

Pass `approval:` to have the person allow each call before it runs. See [Client-side tools](https://getstream.io/agents/docs/tool-calling-and-dispatch/?client=swift#client-side-tools).

## What else is in the box

- **Custom UI at any depth.** Theme the views with `AIAppearance`, replace single slots with `AgentSessionComponentFactory`, `MessageComposerFactory` and `VoiceViewFactory`, or build your own views on `AgentSessionState` and `VoiceState`.
- **Conversation history.** Query, search, pin, rename and fork sessions, keep a guest's history before they sign up, and list the reminders an agent scheduled.
- **Connections that recover.** A dropped session socket reconnects by itself and picks up after the last event it read, including after the app comes back from the background.

The app only does what a device may: the agent's config, minting user tokens and moving a guest's history onto an account are your backend's, through a server SDK or the Stream CLI. [`swift_demo`](../../examples/voice_agents/swift_demo) shows both halves.

## Development

Run the tests on an iOS Simulator from the repository root:

```bash
xcodebuild test -scheme stream-agents-Package -destination 'platform=iOS Simulator,name=iPhone 17 Pro'
```

Live tests, regenerating the client and why some operations are left out are in [DEVELOPMENT.md](DEVELOPMENT.md).
