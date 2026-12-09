import Foundation
import StreamCore

/// What the call spent, summed over every request it made. Counted once the call is over, so it is absent while one is still running. Requests that failed are included: a model that read the prompt and then fell over is still billed for it.
final class CallUsage: Sendable, Decodable {
    /// The part of those prompts a provider served from its own cache.
    let cachedInputTokens: Int
    /// Millionths of a dollar, priced from the providers' configured rates.
    let costMicros: Int
    /// Every prompt the models read, the cached part included.
    let inputTokens: Int
    /// Everything the models generated, reasoning included.
    let outputTokens: Int
    /// How many calls to a model it took, transcription and speech included.
    let requests: Int

    init(cachedInputTokens: Int, costMicros: Int, inputTokens: Int, outputTokens: Int, requests: Int) {
        self.cachedInputTokens = cachedInputTokens
        self.costMicros = costMicros
        self.inputTokens = inputTokens
        self.outputTokens = outputTokens
        self.requests = requests
    }

    init(from decoder: Decoder) throws {
        let container = try decoder.container(keyedBy: StringCodingKey.self)
        self.cachedInputTokens = try container.decode(Int.self, forKey: .cachedInputTokens)
        self.costMicros = try container.decode(Int.self, forKey: .costMicros)
        self.inputTokens = try container.decode(Int.self, forKey: .inputTokens)
        self.outputTokens = try container.decode(Int.self, forKey: .outputTokens)
        self.requests = try container.decode(Int.self, forKey: .requests)
    }

}
