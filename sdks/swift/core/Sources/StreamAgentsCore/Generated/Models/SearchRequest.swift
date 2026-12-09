import Foundation
import StreamCore

final class SearchRequest: Sendable, Encodable {
    /// A stored router config to take the options from. Anything named here as well overrides that one field of it.
    let configId: String?
    /// How this config finds out today's answers.
    let options: SearchOptionsPayload?
    /// The question, in the caller's own words.
    let query: String
    let tags: [String: String]?

    init(configId: String? = nil, options: SearchOptionsPayload? = nil, query: String, tags: [String: String]? = nil) {
        self.configId = configId
        self.options = options
        self.query = query
        self.tags = tags
    }

    func encode(to encoder: Encoder) throws {
        var container = encoder.container(keyedBy: StringCodingKey.self)
        try container.encodeIfPresent(configId, forKey: .configId)
        try container.encodeIfPresent(options, forKey: .options)
        try container.encode(query, forKey: .query)
        try container.encodeIfPresent(tags, forKey: .tags)
    }

}
