import Foundation
import StreamCore

/// The number the session acts from, which is what turns transferring on.
final class SessionPhone: Sendable, Encodable {
    /// One of the customer's own numbers, written as +15551234567.
    let number: String
    /// Who carries an outbound leg.
    let vendor: String?
    /// The outbound leg, set for a call the agent placed. Without one the agent has no keypad to press at.
    let vendorCallId: String?
    /// What the agent does when an answering machine picks up.
    let voicemail: SessionVoicemail?

    init(number: String, vendor: String? = nil, vendorCallId: String? = nil, voicemail: SessionVoicemail? = nil) {
        self.number = number
        self.vendor = vendor
        self.vendorCallId = vendorCallId
        self.voicemail = voicemail
    }

    func encode(to encoder: Encoder) throws {
        var container = encoder.container(keyedBy: StringCodingKey.self)
        try container.encode(number, forKey: .number)
        try container.encodeIfPresent(vendor, forKey: .vendor)
        try container.encodeIfPresent(vendorCallId, forKey: .vendorCallId)
        try container.encodeIfPresent(voicemail, forKey: .voicemail)
    }

}
