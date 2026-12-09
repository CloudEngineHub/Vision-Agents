import Foundation
import StreamCore

/// The memory of a session: whether it is on, and whose memories the session keeps. If you do not send it, the session has no memory.
final class SessionMemory: Sendable, Encodable {
    /// Tells apart two deployments that share one memory account. A device may set it or leave it out. It only narrows what is recalled: it does not keep the user's other memories out of reach.
    let appId: String?
    /// If true, the session recalls and stores memories for one user: the user in a device's token, or the user_id a backend sends. If false, the session has no memory.
    let enabled: Bool
    /// Your own labels, which narrow recall further. A filter never widens recall, because it is applied together with the user id. A device may set it or leave it out, so it does not keep a user's memories apart. To keep memories apart by group, such as workspaces, name a different user id for each group from your backend.
    let filter: [String: String]?
    /// The ID of the user whose memories the session recalls and stores. A backend must send it when enabled is true. Server-side only: a device that sends it gets a 403.
    let userId: String?

    init(appId: String? = nil, enabled: Bool, filter: [String: String]? = nil, userId: String? = nil) {
        self.appId = appId
        self.enabled = enabled
        self.filter = filter
        self.userId = userId
    }

    func encode(to encoder: Encoder) throws {
        var container = encoder.container(keyedBy: StringCodingKey.self)
        try container.encodeIfPresent(appId, forKey: .appId)
        try container.encode(enabled, forKey: .enabled)
        try container.encodeIfPresent(filter, forKey: .filter)
        try container.encodeIfPresent(userId, forKey: .userId)
    }

}
