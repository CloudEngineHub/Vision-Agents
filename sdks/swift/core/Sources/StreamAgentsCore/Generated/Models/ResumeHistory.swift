import Foundation
import StreamCore

/// How a conversation is handed back to the model when a session carries it on.
final class ResumeHistory: Sendable, Encodable {
    /// Hand each reply back with the tool calls it made and what they returned, as they were recorded, so a resumed agent knows what it already looked up and does not run its tools again. Over max_characters the oldest results are replaced with [result trimmed] before any turn is left out, and the conversation's first message is kept. A reply whose calls were not recorded, have been removed with their session or redacted under a retention setting is handed back as text. Results are replayed as recorded: credentials redacted and any result over 8 KB cut to its first 2048 characters. False turns off what a broader level turned on. If no level sets it, it is true for a session that offers tools on a thread channel, such as an SMS, WhatsApp, iMessage or Slack thread, and false for any other session.
    let includeTools: Bool?
    /// How many characters are handed back, tool calls and results included: about four to a token. The whole of it is sent, and billed, with the first reply after the conversation is resumed, and is cached from then on by models that cache, so keep it well inside the model's context window. Omitted is 60000.
    let maxCharacters: Int?
    /// How many turns are handed back, newest first. Tool calls and their results are not turns. Omitted is 100.
    let maxMessages: Int?

    init(includeTools: Bool? = nil, maxCharacters: Int? = nil, maxMessages: Int? = nil) {
        self.includeTools = includeTools
        self.maxCharacters = maxCharacters
        self.maxMessages = maxMessages
    }

    func encode(to encoder: Encoder) throws {
        var container = encoder.container(keyedBy: StringCodingKey.self)
        try container.encodeIfPresent(includeTools, forKey: .includeTools)
        try container.encodeIfPresent(maxCharacters, forKey: .maxCharacters)
        try container.encodeIfPresent(maxMessages, forKey: .maxMessages)
    }

}
