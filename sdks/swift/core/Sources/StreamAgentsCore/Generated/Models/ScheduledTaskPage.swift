import Foundation
import StreamCore

final class ScheduledTaskPage: Sendable, Decodable {
    let hasMore: Bool
    let items: [ScheduledTaskPayload]
    /// Pass as cursor for the next page. Absent on the last one.
    let nextCursor: String?

    init(hasMore: Bool, items: [ScheduledTaskPayload], nextCursor: String? = nil) {
        self.hasMore = hasMore
        self.items = items
        self.nextCursor = nextCursor
    }

    init(from decoder: Decoder) throws {
        let container = try decoder.container(keyedBy: StringCodingKey.self)
        self.hasMore = try container.decode(Bool.self, forKey: .hasMore)
        self.items = try container.decode([ScheduledTaskPayload].self, forKey: .items)
        self.nextCursor = try container.decodeIfPresent(String.self, forKey: .nextCursor)
    }

}
