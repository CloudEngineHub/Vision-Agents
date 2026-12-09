import Foundation
import StreamCore

struct AgentResponseStatus: RawRepresentable, Decodable, Hashable, Sendable {
    let rawValue: String

    init(rawValue: String) {
        self.rawValue = rawValue
    }

    static let cancelled = AgentResponseStatus(rawValue: "cancelled")
    static let completed = AgentResponseStatus(rawValue: "completed")
    static let failed = AgentResponseStatus(rawValue: "failed")
    static let refused = AgentResponseStatus(rawValue: "refused")
    static let running = AgentResponseStatus(rawValue: "running")
}

final class AgentResponse: Sendable, Decodable {
    let branch: ResponseBranch?
    let createdAt: Date
    let error: String?
    /// The code of the error. A caller can use it to select an action. It is a code of the error envelope, for example model_failed or insufficient_credits. The field is absent when error is absent. An older turn can have error and no error_code.
    let errorCode: String?
    let finishedAt: Date?
    let id: String
    /// The response this one was answered after, absent for a session's first.
    let parentResponseId: String?
    let rewoundTo: RewoundTo?
    /// What the person asked, which is the first item of every response.
    let said: String?
    let sessionId: String
    /// cancelled is a turn the caller interrupted, which is a different thing from one that failed: nothing went wrong, and what had already been said still counts. refused is a turn the prompt injection screen refused: a rewind or a fork carries what it asked forward as withheld.
    let status: AgentResponseStatus

    init(branch: ResponseBranch? = nil, createdAt: Date, error: String? = nil, errorCode: String? = nil, finishedAt: Date? = nil, id: String, parentResponseId: String? = nil, rewoundTo: RewoundTo? = nil, said: String? = nil, sessionId: String, status: AgentResponseStatus) {
        self.branch = branch
        self.createdAt = createdAt
        self.error = error
        self.errorCode = errorCode
        self.finishedAt = finishedAt
        self.id = id
        self.parentResponseId = parentResponseId
        self.rewoundTo = rewoundTo
        self.said = said
        self.sessionId = sessionId
        self.status = status
    }

    init(from decoder: Decoder) throws {
        let container = try decoder.container(keyedBy: StringCodingKey.self)
        self.branch = try container.decodeIfPresent(ResponseBranch.self, forKey: .branch)
        self.createdAt = try container.decode(Date.self, forKey: .createdAt)
        self.error = try container.decodeIfPresent(String.self, forKey: .error)
        self.errorCode = try container.decodeIfPresent(String.self, forKey: .errorCode)
        self.finishedAt = try container.decodeIfPresent(Date.self, forKey: .finishedAt)
        self.id = try container.decode(String.self, forKey: .id)
        self.parentResponseId = try container.decodeIfPresent(String.self, forKey: .parentResponseId)
        self.rewoundTo = try container.decodeIfPresent(RewoundTo.self, forKey: .rewoundTo)
        self.said = try container.decodeIfPresent(String.self, forKey: .said)
        self.sessionId = try container.decode(String.self, forKey: .sessionId)
        self.status = try container.decode(AgentResponseStatus.self, forKey: .status)
    }

}
