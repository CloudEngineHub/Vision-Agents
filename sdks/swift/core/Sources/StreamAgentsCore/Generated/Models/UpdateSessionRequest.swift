import Foundation
import StreamCore

struct UpdateSessionRequestThinking: RawRepresentable, Encodable, Hashable, Sendable {
    let rawValue: String

    init(rawValue: String) {
        self.rawValue = rawValue
    }

    static let high = UpdateSessionRequestThinking(rawValue: "high")
    static let low = UpdateSessionRequestThinking(rawValue: "low")
    static let medium = UpdateSessionRequestThinking(rawValue: "medium")
    static let minimal = UpdateSessionRequestThinking(rawValue: "minimal")
    static let none = UpdateSessionRequestThinking(rawValue: "none")
}

struct UpdateSessionRequestVerbosity: RawRepresentable, Encodable, Hashable, Sendable {
    let rawValue: String

    init(rawValue: String) {
        self.rawValue = rawValue
    }

    static let high = UpdateSessionRequestVerbosity(rawValue: "high")
    static let low = UpdateSessionRequestVerbosity(rawValue: "low")
    static let medium = UpdateSessionRequestVerbosity(rawValue: "medium")
}

/// What to change about one session. A field left out is left as it is. Title, description, custom and pinned can change on a session that ended, and are all an end user's device may change; everything else needs the session running and a server-side caller.
final class UpdateSessionRequest: Sendable, Encodable {
    /// Replaces the caller's labels whole. An empty object clears them.
    let custom: [String: RawJSON]?
    let description: String?
    /// The conversation model, a provider/model or a capability shortcut.
    let llm: String?
    let maxOutputTokens: Int?
    /// true pins the session and false unpins it. Pinning one that is already pinned keeps the time it was first pinned. A pin changes nothing else about the session, its place in a last_message_at sort included.
    let pinned: Bool?
    /// A speech-to-speech target, which makes the session native. Empty makes it a cascade again.
    let sts: String?
    let stt: String?
    let temperature: Double?
    let thinking: UpdateSessionRequestThinking?
    let title: String?
    let tts: String?
    let verbosity: UpdateSessionRequestVerbosity?
    /// The voice to speak in: a provider's own voice id, or one of your voices by id or by the name you gave it. Prefix it with custom: to mean only the latter: without the prefix a name that is not one of yours is passed through to the provider's library, and with it a name that is not one of yours is refused. A native session (sts) takes the vendor's own voice name instead, such as marin at OpenAI. Empty returns to the provider's default.
    let voice: String?

    init(custom: [String: RawJSON]? = nil, description: String? = nil, llm: String? = nil, maxOutputTokens: Int? = nil, pinned: Bool? = nil, sts: String? = nil, stt: String? = nil, temperature: Double? = nil, thinking: UpdateSessionRequestThinking? = nil, title: String? = nil, tts: String? = nil, verbosity: UpdateSessionRequestVerbosity? = nil, voice: String? = nil) {
        self.custom = custom
        self.description = description
        self.llm = llm
        self.maxOutputTokens = maxOutputTokens
        self.pinned = pinned
        self.sts = sts
        self.stt = stt
        self.temperature = temperature
        self.thinking = thinking
        self.title = title
        self.tts = tts
        self.verbosity = verbosity
        self.voice = voice
    }

    func encode(to encoder: Encoder) throws {
        var container = encoder.container(keyedBy: StringCodingKey.self)
        try container.encodeIfPresent(custom, forKey: .custom)
        try container.encodeIfPresent(description, forKey: .description)
        try container.encodeIfPresent(llm, forKey: .llm)
        try container.encodeIfPresent(maxOutputTokens, forKey: .maxOutputTokens)
        try container.encodeIfPresent(pinned, forKey: .pinned)
        try container.encodeIfPresent(sts, forKey: .sts)
        try container.encodeIfPresent(stt, forKey: .stt)
        try container.encodeIfPresent(temperature, forKey: .temperature)
        try container.encodeIfPresent(thinking, forKey: .thinking)
        try container.encodeIfPresent(title, forKey: .title)
        try container.encodeIfPresent(tts, forKey: .tts)
        try container.encodeIfPresent(verbosity, forKey: .verbosity)
        try container.encodeIfPresent(voice, forKey: .voice)
    }

}
