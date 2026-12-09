import Foundation
import StreamCore

final class UpdateScheduledTaskRequest: Sendable, Encodable {
    /// Replaces where an occurrence is delivered, in order. An empty list is the conversation alone.
    let deliverTo: [String]?
    /// What the agent is told when the task comes due. Server-side only: a device sending it is refused.
    let instructions: String?
    let next: ScheduledTaskNext?
    let quietHours: ScheduledTaskQuietHours?
    let schedule: ScheduledTaskSchedule?
    /// A short name the user will recognise.
    let title: String?

    init(deliverTo: [String]? = nil, instructions: String? = nil, next: ScheduledTaskNext? = nil, quietHours: ScheduledTaskQuietHours? = nil, schedule: ScheduledTaskSchedule? = nil, title: String? = nil) {
        self.deliverTo = deliverTo
        self.instructions = instructions
        self.next = next
        self.quietHours = quietHours
        self.schedule = schedule
        self.title = title
    }

    func encode(to encoder: Encoder) throws {
        var container = encoder.container(keyedBy: StringCodingKey.self)
        try container.encodeIfPresent(deliverTo, forKey: .deliverTo)
        try container.encodeIfPresent(instructions, forKey: .instructions)
        try container.encodeIfPresent(next, forKey: .next)
        try container.encodeIfPresent(quietHours, forKey: .quietHours)
        try container.encodeIfPresent(schedule, forKey: .schedule)
        try container.encodeIfPresent(title, forKey: .title)
    }

}
