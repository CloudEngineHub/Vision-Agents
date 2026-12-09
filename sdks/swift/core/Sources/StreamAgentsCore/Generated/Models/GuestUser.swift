import Foundation
import StreamCore

final class GuestUser: Sendable, Decodable {
    let custom: [String: RawJSON]?
    /// When the token stops working. A guest coming back after it asks for another.
    let expiresAt: Date?
    let id: String
    let name: String?
    /// What this guest sends back, with their id, to be given a fresh token once this one has expired. Keep it where the token is kept. It works once: every answer to it carries the next one, so store it each time. It stops working 30 days after it was handed out, and once an already spent one is presented again, which clears the guest's secrets. Absent where the deployment records no guests, and from a refresh made with the guest's own token while they already hold one, which keeps working.
    let refreshSecret: String?
    /// A Stream user token for this guest, which is what the chat and video SDKs connect with. It carries role guest, so an app that has turned guests off refuses it.
    let token: String

    init(custom: [String: RawJSON]? = nil, expiresAt: Date? = nil, id: String, name: String? = nil, refreshSecret: String? = nil, token: String) {
        self.custom = custom
        self.expiresAt = expiresAt
        self.id = id
        self.name = name
        self.refreshSecret = refreshSecret
        self.token = token
    }

    init(from decoder: Decoder) throws {
        let container = try decoder.container(keyedBy: StringCodingKey.self)
        self.custom = try container.decodeIfPresent([String: RawJSON].self, forKey: .custom)
        self.expiresAt = try container.decodeIfPresent(Date.self, forKey: .expiresAt)
        self.id = try container.decode(String.self, forKey: .id)
        self.name = try container.decodeIfPresent(String.self, forKey: .name)
        self.refreshSecret = try container.decodeIfPresent(String.self, forKey: .refreshSecret)
        self.token = try container.decode(String.self, forKey: .token)
    }

}
