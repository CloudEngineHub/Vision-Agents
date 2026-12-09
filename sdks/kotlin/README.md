# Stream Agents Android SDK

<p align="center">
  <a href="https://stream-io-repo.com/io/getstream/stream-agents-android-ui/"><img src="https://img.shields.io/badge/Maven-0.9.1-green" alt="Maven 0.9.1" /></a>
  <a href="https://developer.android.com/about/versions"><img src="https://img.shields.io/badge/minSdk-24-lightblue" alt="minSdk 24" /></a>
  <a href="https://kotlinlang.org"><img src="https://img.shields.io/badge/Kotlin-2.3%2B-purple" alt="Kotlin 2.3+" /></a>
  <a href="https://developer.android.com/compose"><img src="https://img.shields.io/badge/Jetpack-Compose-4285f4" alt="Jetpack Compose" /></a>
</p>

The official Android SDK for [Stream Agents](https://getstream.io/agents/docs/). Build AI chat, voice and vision into a Jetpack Compose app: use the drop-in composables, or build your own on the same state.

## Quick Links

- [Quickstart](https://getstream.io/agents/docs/quickstart/?client=kotlin&server=go-golang): build an agent and connect an Android app to it
- [Documentation](https://getstream.io/agents/docs/): agents, sessions, tools, connectors and auth
- [State](https://getstream.io/agents/docs/state/?client=kotlin): a custom UI on `AgentSessionState` and `VoiceState`
- [UI and theming](https://getstream.io/agents/docs/ui/?client=kotlin): `StreamAITheme` and the component factories
- Sample apps: [`android_assistant`](../../examples/voice_agents/android_assistant), a complete assistant, and [`android_default`](../../examples/voice_agents/android_default), the default composables with an offline preview
- [`stream-android` agent skill](https://getstream.io/agent-skills/docs/skills/stream-android/): teaches Claude Code, Cursor or Codex to build with this SDK. Add it with `getstream skills stream-android`, or start from [getstream.io/SKILL.md](https://getstream.io/SKILL.md)
- [MCP server](https://getstream.io/cli/docs/mcp/): gives your coding agent access to your Stream apps

## Requirements

`minSdk` 24 and `compileSdk` 37, Kotlin 2.3 or later with the Compose compiler plugin.

## Modules

Add only the modules your app needs. An app that only chats never pulls in WebRTC or asks for the microphone.

| Module | Artifact | What it provides |
| --- | --- | --- |
| Core | `stream-agents-android-core` | The client (`StreamAgents`), sessions (`AgentSession`), tools (`AgentTool`), the conversation as a `StateFlow`, guests and scheduled tasks. No Compose, no WebRTC. |
| UI | `stream-agents-android-ui` | Drop-in Compose chat: `AgentSessionScreen`, `MessageList`, `MessageComposer`, reasoning, tool call and approval cards, and `StreamAITheme`. Depends on core. |
| Voice | `stream-agents-android-voice` | Real-time voice and camera over Stream Video: `VoiceSession`, `VoiceState`, `VoiceScreen`, `VoiceControls`, `VoiceGlow`, `VoiceWave`. Declares `RECORD_AUDIO`. |
| OpenUI, A2UI | `stream-agents-android-openui`, `-a2ui` | Render the interactive UI an agent writes, in OpenUI or A2UI. |

## Installation

The SDK and the Stream Chat it uses come from Stream's Maven repository:

```kotlin
// settings.gradle.kts
dependencyResolutionManagement {
    repositories {
        google()
        mavenCentral()
        maven("https://stream-io-repo.com") {
            content { includeGroup("io.getstream") }
        }
    }
}

// build.gradle.kts, with the Compose compiler plugin applied
android {
    buildFeatures { compose = true }
}

dependencies {
    implementation("io.getstream:stream-agents-android-ui:0.9.1")
    // Only for real-time voice
    implementation("io.getstream:stream-agents-android-voice:0.9.1")
    // For the snippets below: setContent, BackHandler and the mic icon
    implementation(platform("androidx.compose:compose-bom:2026.09.00"))
    implementation("androidx.activity:activity-compose:1.13.0")
    implementation("androidx.compose.material:material-icons-extended")
}
```

The UI and voice modules bring Material 3 and the rest of Compose. The app needs the `INTERNET` permission in its manifest. `VoiceScreen` asks for the microphone itself.

## Quickstart

### 1. Sign in and open a session

Create `StreamAgents` once, with your Stream API key and the app's context, and set the user. In development, paste a token from `getstream token jlahey --ttl 2h`. In production, pass a `TokenProvider` that fetches the token from your backend; it is asked again when the token expires.

```kotlin
import android.app.Application
import io.getstream.agents.android.core.AgentSession
import io.getstream.agents.android.core.StreamAgents
import io.getstream.agents.android.core.User

lateinit var agents: StreamAgents

class AgentsApp : Application() {
    override fun onCreate() {
        super.onCreate()
        // With the context, the socket waits for the network and lets go in the background.
        agents = StreamAgents(apiKey = "your_api_key", context = this)
    }
}

fun signIn() {
    agents.setUser(User(id = "jlahey"), token = "your_user_token")
}

suspend fun startSession(): AgentSession = agents.agent("my-agent").sessions.create()
```

Name the class in `AndroidManifest.xml`: `<application android:name=".AgentsApp">`.

### 2. Show a chat screen

`rememberAgentSessionState` holds the conversation across configuration changes: messages streaming in, reasoning, tool calls. `AgentSessionScreen` shows it:

```kotlin
import android.os.Bundle
import androidx.activity.ComponentActivity
import androidx.activity.compose.setContent
import androidx.activity.enableEdgeToEdge
import io.getstream.agents.android.ui.AgentSessionScreen
import io.getstream.agents.android.ui.StreamAITheme
import io.getstream.agents.android.ui.rememberAgentSessionState

class MainActivity : ComponentActivity() {
    override fun onCreate(savedInstanceState: Bundle?) {
        super.onCreate(savedInstanceState)
        enableEdgeToEdge()
        signIn() // Call this when the user signs in
        setContent {
            StreamAITheme {
                val state = rememberAgentSessionState { startSession() }
                AgentSessionScreen(state, suggestions = listOf("What can you help with?"))
            }
        }
    }
}
```

### 3. Add real-time voice

`rememberVoiceState(session = state.session)` is a call on the chat's own session, so chat and voice share one transcript. This adds a microphone button to the chat's top bar that switches to the call:

```kotlin
import io.getstream.agents.android.ui.AgentSessionComponentFactory
import io.getstream.agents.android.ui.TopBarParams
import io.getstream.agents.android.voice.VoiceScreen
import io.getstream.agents.android.voice.rememberVoiceState
// plus the Compose imports Android Studio adds: BackHandler, Row, IconButton, Icons.Outlined.Mic...

@Composable
fun ChatWithVoice() {
    val state = rememberAgentSessionState { startSession() }
    val voice = rememberVoiceState(session = state.session)
    var inVoice by rememberSaveable { mutableStateOf(false) }

    if (inVoice) {
        BackHandler { voice.hangUp(); inVoice = false }
        VoiceScreen(state = voice, autoStart = true)
    } else {
        val micButton = remember { MicButton { inVoice = true } }
        AgentSessionScreen(state, componentFactory = micButton)
    }
}

private class MicButton(private val onTap: () -> Unit) : AgentSessionComponentFactory {
    @Composable
    override fun TopBar(params: TopBarParams) {
        Row(Modifier.fillMaxWidth().padding(8.dp), horizontalArrangement = Arrangement.End) {
            IconButton(onClick = onTap) {
                Icon(Icons.Outlined.Mic, contentDescription = "Talk to the agent")
            }
        }
    }
}
```

For a call without a chat, use `rememberVoiceState { VoiceSession.start(context, agents, options = SessionOptions(agent = "my-agent")) }`. To let an agent with the `vision` skill see through the back camera, call `setCameraEnabled(true)` on the call's `VoiceSession`, or join with `join(camera = true)`.

### 4. Run tools on the phone

A tool you register in the app runs on the device, so it can use what only the phone knows. The agent only sees what the tool returns:

```kotlin
import io.getstream.agents.android.core.AgentTool
import io.getstream.agents.android.core.SessionOptions
import kotlinx.serialization.json.jsonPrimitive

val lookupOrder = AgentTool(
    name = "lookup_order",
    description = "Look up one of the user's orders by order number.",
    parameters = AgentTool.strings(mapOf("order_id" to "The order number"), required = listOf("order_id")),
    displayTitle = "Looking up your order",
) { arguments -> orders.find(arguments["order_id"]?.jsonPrimitive?.content.orEmpty()) }

suspend fun startSession(): AgentSession = // replaces the one from step 1
    agents.agent("my-agent").sessions.create(SessionOptions(tools = listOf(lookupOrder)))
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

Pass `approval` to have the person allow each call before it runs, or use `AgentTool.typed` to take the arguments as a `@Serializable` class. See [Client-side tools](https://getstream.io/agents/docs/tool-calling-and-dispatch/?client=kotlin#client-side-tools).

## What else is in the box

- **Custom UI at any depth.** Theme the composables with `StreamAITheme`, replace single slots with `AgentSessionComponentFactory` and `VoiceComponentFactory`, or build your own on `AgentSessionState` and `VoiceState`.
- **Conversation history.** Query, search, pin, rename and fork sessions, keep a guest's history before they sign up, and list the reminders an agent scheduled.
- **Connections that recover.** A dropped session socket reconnects by itself and picks up after the last event it read, including across network changes and the app going to the background.
- **A router on your network.** An app targeting SDK 37 reaches a local router (such as the emulator's `10.0.2.2`) only with `ACCESS_LOCAL_NETWORK`, declared and asked for at runtime.

The app only does what a device may: the agent's config, minting user tokens and moving a guest's history onto an account are your backend's, through a server SDK or the Stream CLI.

## Development

Building, testing (in Docker), regenerating the models and releasing are in [DEVELOPMENT.md](DEVELOPMENT.md).
