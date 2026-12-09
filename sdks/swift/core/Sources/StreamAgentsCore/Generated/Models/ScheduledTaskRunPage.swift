import Foundation
import StreamCore

final class ScheduledTaskRunPage: Sendable, Decodable {
    let hasMore: Bool
    let items: [ScheduledTaskRunPayload]
    /// Pass as cursor for the next page. Absent on the last one.
    let nextCursor: String?

    init(hasMore: Bool, items: [ScheduledTaskRunPayload], nextCursor: String? = nil) {
        self.hasMore = hasMore
        self.items = items
        self.nextCursor = nextCursor
    }

    init(from decoder: Decoder) throws {
        let container = try decoder.container(keyedBy: StringCodingKey.self)
        self.hasMore = try container.decode(Bool.self, forKey: .hasMore)
        self.items = try container.decode([ScheduledTaskRunPayload].self, forKey: .items)
        self.nextCursor = try container.decodeIfPresent(String.self, forKey: .nextCursor)
    }

}
