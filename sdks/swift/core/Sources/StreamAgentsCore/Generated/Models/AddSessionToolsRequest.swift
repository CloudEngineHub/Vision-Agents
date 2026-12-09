import Foundation
import StreamCore

/// Tools to give a running session's caller.
final class AddSessionToolsRequest: Sendable, Encodable {
    /// The tools, each declared as it is when a session is created, and each named as no tool the caller already has.
    let tools: [SessionTool]?

    init(tools: [SessionTool]? = nil) {
        self.tools = tools
    }

    func encode(to encoder: Encoder) throws {
        var container = encoder.container(keyedBy: StringCodingKey.self)
        try container.encodeIfPresent(tools, forKey: .tools)
    }

}
