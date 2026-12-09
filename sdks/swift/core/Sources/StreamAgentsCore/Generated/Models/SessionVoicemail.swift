import Foundation
import StreamCore

/// What the agent does when an answering machine picks up.
final class SessionVoicemail: Sendable, Encodable {
    /// hang_up: end the call at once, saying nothing.
    /// leave_message: say message once the greeting has ended or once the call counts as a machine, then hang up.
    let action: VoicemailAction
    /// Said word for word once the machine's greeting has ended, or once the call counts as a machine, then the agent hangs up. Required for leave_message, and not only spaces. Ignored for hang_up.
    let message: String?

    init(action: VoicemailAction, message: String? = nil) {
        self.action = action
        self.message = message
    }

    func encode(to encoder: Encoder) throws {
        var container = encoder.container(keyedBy: StringCodingKey.self)
        try container.encode(action, forKey: .action)
        try container.encodeIfPresent(message, forKey: .message)
    }

}
