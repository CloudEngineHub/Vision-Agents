import Foundation
import StreamCore

final class CreateSessionRequest: Sendable, Encodable {
    /// The name of an agent config to start from, as an alternative to config_id. It is what a caller actually knows the agent as: "docs" rather than an id they never chose. A name matching nothing is refused rather than silently starting an unconfigured agent, and naming both this and config_id is refused too, since there is no sensible answer when they disagree.
    let agent: String?
    /// Keys transcripts and statistics. Empty means the call id. Server-side only: a device sending it is refused with a 403.
    let agentId: String?
    /// Murmur while a participant is still talking, the way a person does.
    let backchannel: Bool?
    /// An existing Stream call for the agent to join, by its type and id.
    let call: SessionCall?
    /// An agent config to start from. Everything else in this request overrides what the config says, so a caller can reuse a configuration and still change one thing about this call.
    let configId: String?
    /// The connection to use for each of the agent config's connector bindings chosen per session (connection.type session), by its alias. Each must be the verified caller's own connection to the binding's connector: an end user's, or the one a backend names in its JWT user_id claim, never an anonymous caller's or a guest's. A binding with a fixed connection cannot be given one here, and an alias the config does not declare is refused. A session binding given none here uses the caller's own connection to its connector when exactly one of theirs is connected. Otherwise, with none connected or more than one, a required binding fails the session; an optional one is left out and reported with a connector_unavailable event (no_selection). A fork chooses the same connections again, against the config as it is then and the caller asking for the fork.
    let connectorBindings: [SessionConnectorBinding]?
    /// Older history was omitted from the model context.
    let contextTruncated: Bool?
    /// Anything the caller wants to remember about the session, handed back untouched and never read by the router. Sessions can be queried by these, which is what makes them worth writing.
    let custom: [String: RawJSON]?
    /// A longer note about the conversation, searched alongside the title.
    let description: String?
    /// The model that controls an agent's floor, and how long a caller may wait once they stop. Left out or null, the stored choice stays; an empty object is no choice again, which the router's default rules: the flow controller, or stream/chorus-asr at the server's default point where the router defaults every agent to it; {model: flow-controller} keeps the flow controller whatever the router's default; anything else replaces the stored choice whole.
    let floorControl: FloorControl?
    /// What the agent says as it joins, before anyone speaks.
    let greeting: GreetingPayload?
    /// The conversation so far, for a backend that keeps its own: a thread in its own Slack app, say, that outlives any one session. Send it when a session closed and the thread goes on: open a new session with the thread's messages here, oldest first, then send the message to answer to the responses endpoint. The model is handed them before the first response, as a resumed conversation's history is. They are recorded nowhere, as turns, transcript or Chat messages, so add incognito to keep nothing at all. Up to 100 messages and 60000 characters of text, the most a session reads back of a conversation the router kept; more is refused rather than cut. Server-side only: a device sending it is refused with a 403, because an assistant message puts words in the agent's mouth.
    let history: [HistoryMessage]?
    /// The id to hold the session by, so a caller can know it before the session exists. It may be any string of up to 64 letters, digits, - and _, such as your own record's id, that nobody has used for a session before. A UUID is held lowercase. Omitted, the router generates a UUIDv7.
    let id: String?
    /// Hold the conversation and record nothing about it: no session row, no turns, no transcript, and no Stream Chat channel. The session still works exactly as any other while it is running; it simply cannot be found afterwards, which is the point. Forking one is refused, because there is nothing to fork from.
    let incognito: Bool?
    /// What the agent is told to be for this session alone, in place of its config's instructions: a role given at call time, such as the brief of a customer somebody practises on, without a stored config per brief. Empty or left out, the config's instructions stand. There is no limit but the request body's, as a config's instructions have none. They are held only by the running session: a session carried on in writing after it ended in another process, a fork of a session no longer running and a fork naming a config run on the config's instructions again. Server-side only: a device sending them is refused with a 403, because what the agent is told decides who it is, and a device could make it impersonate a different agent.
    let instructions: String?
    /// Business-specific words the transcriber would otherwise get wrong. Up to 100 terms, and providers that cannot be told about vocabulary ignore them.
    let keyterms: [String]?
    /// Language hints, which narrow the candidates in every modality.
    let languages: [String]?
    /// A provider/model or a capability shortcut. Omit it and the config decides, or llm-fast when there is no config. These carry no schema default on purpose: a generated client that filled one in would send it, and a caller naming a config would silently lose the model it configured. Server-side only: a device sending it is refused with a 403.
    let llm: String?
    /// Server-side only: a device sending it is refused with a 403.
    let maxTokens: Int?
    /// The reply to a tool result, counted since the user last spoke, that is offered no more tools and made to answer from what it has. Zero is the default of 8; a negative number never withdraws them, for a written conversation that chains many lookups. Server-side only: a device sending it is refused with a 403.
    let maxToolRounds: Int?
    /// The memory of a session: whether it is on, and whose memories the session keeps. If you do not send it, the session has no memory.
    let memory: SessionMemory?
    /// How sure the transcriber must be before the agent answers rather than checks what was meant.
    let minConfidence: Double?
    /// What to change about the models for one session, over whatever its agent config decided.
    /// It is one object rather than a dozen fields at the top level because it is one idea: everything here overrides the config, and a caller reading a session back wants to see what they changed in one place rather than diffed against a config they would have to fetch. Only the safe knobs are here. Instructions and tools are not, because a caller able to rewrite those could make a session impersonate a different agent. A backend sets one session's instructions with the instructions of CreateSessionRequest instead, which a device may not send.
    let modelOverwrites: ModelOverwritesPayload?
    /// The agent placed this call, so let recordings finish and answer their menus.
    let navigating: Bool?
    /// The number the session acts from, which is what turns transferring on.
    let phone: SessionPhone?
    /// What the conversation belongs to. Sent server-side it is also recorded as the "project" cost tag, so spend breaks down by project without the caller labelling it twice; a tag spelled out in tags, or the agent config's, wins. A device's groups the session and is no cost tag.
    let projectId: String?
    /// How a conversation is handed back to the model when a session carries it on.
    let resumeHistory: ResumeHistory?
    /// The app's own page a login or step-up the chat asks for goes back to, as createAuthorization's return_url: the launch page takes the handoff only from a page of its origin, and the browser comes back to it with connection_id and status added to its query. The same rules as createAuthorization's return_url apply, and a URL they refuse is answered with a 400 invalid_request naming the rule (an error frame on the session socket). Absent or empty, those consents go back to the dashboard. It is kept with the session, so a chat carried on after it ended and a fork go back to it too. An end user's device may send it: a consent the chat asks for is only ever for the caller's own connection, shown to the caller alone, and bound to the first browser that hands it off, so the URL only decides where the caller's own consent lands.
    let returnUrl: String?
    /// The model that the session searches the web with, or none for no search tool. If you do not send it, the session uses the value of the config, or search-fast without a config. Server-side only: a device sending it is refused with a 403.
    let search: String?
    /// Start voice as the session opens, as startSessionVoice does: the agent joins the call named in call, else agent:<session id>, which joining creates, and returns once it is there. Left out, the conversation is held in writing until voice is started.
    let startVoice: Bool?
    /// A speech-to-speech target. Naming one makes the session native once voice is started: the model hears and speaks for itself, so no transcriber, conversation model or voice is opened. Omit it and the config decides. Server-side only: a device sending it is refused with a 403.
    let sts: String?
    /// Omit it and the config decides, or en-low-latency when there is no config. Server-side only: a device sending it is refused with a 403.
    let stt: String?
    /// Cost labels, carried onto every request the session makes. Merged with the agent config's tags; where both name a key, this one wins. Server-side only: a device sending it is refused with a 403.
    let tags: [String: String]?
    /// The team the session's work is counted under, its team spend limits included, as team:<name> is among a token's usage categories: 1 to 59 letters, digits, _ . and -. Left out, the session is counted under the team the caller's token names, else the agent config's team tag. A token naming another team is refused with a 400: the team a token was signed for is not moved. Server-side only: a device sending it is refused with a 403, since its team is the one its token was signed for.
    let team: String?
    /// The end user's IANA timezone, such as Europe/Amsterdam, which a device knows and the router does not. It sets the zone the agent reads dates in for this session and, for a user the caller may name, is remembered as theirs for the scheduled tasks and sessions that follow. An unknown zone is refused with a 400 invalid_timezone.
    let timezone: String?
    /// What to call the conversation, for a list a person reads, until the router names a persistent one for what was said. Never shown to the model: what a conversation is called is a label on it rather than part of it.
    let title: String?
    /// How long the model waits for the result of a tool the caller or a worker runs, in milliseconds. Zero or omitted is 30 seconds. A tool's own timeout_ms replaces it for that tool, which is how one slow tool, such as one that draws a picture, gets longer without every tool waiting as long.
    let toolTimeoutMs: Int?
    let tools: [SessionTool]?
    /// Omit it and the config decides, or en-low-latency when there is no config. Server-side only: a device sending it is refused with a 403.
    let tts: String?
    /// Whether the model is told its config's ui_instructions in this session. Left out or true, it is told them after the instructions; false leaves them out, for a client that shows no UI. It is no filter: instructions that teach UI themselves still do, and a UI block the model writes is still split off the reply. Reopening or forking the session keeps it. A device may send it, since it only chooses whether to use what the agent's owner wrote.
    let ui: Bool?
    /// The user ID the agent joins the call as. It does not own the session: the caller does, from its auth. A backend opens a session for one of its end users with the query parameter user_id. Server-side only: a device that sends it gets a 403. If you leave it out, the agent config's user ID is used, or vision-agent when the config has none.
    let userId: String?
    /// The name the agent joins the call with and writes Chat messages under. Server-side only: a device that sends it gets a 403. If you leave it out, the agent config's user name is used, or Vision Agent when the config has none.
    let userName: String?
    let video: SessionVideo?
    /// The voice to speak in: a provider's own voice id, or one of your voices by id or by the name you gave it. Prefix it with custom: to mean only the latter: without the prefix a name that is not one of yours is passed through to the provider's library, and with it a name that is not one of yours is refused. A native session (sts) takes the vendor's own voice name instead, such as marin at OpenAI. Server-side only: a device sending it is refused with a 403.
    let voice: String?

    init(agent: String? = nil, agentId: String? = nil, backchannel: Bool? = nil, call: SessionCall? = nil, configId: String? = nil, connectorBindings: [SessionConnectorBinding]? = nil, contextTruncated: Bool? = nil, custom: [String: RawJSON]? = nil, description: String? = nil, floorControl: FloorControl? = nil, greeting: GreetingPayload? = nil, history: [HistoryMessage]? = nil, id: String? = nil, incognito: Bool? = nil, instructions: String? = nil, keyterms: [String]? = nil, languages: [String]? = nil, llm: String? = nil, maxTokens: Int? = nil, maxToolRounds: Int? = nil, memory: SessionMemory? = nil, minConfidence: Double? = nil, modelOverwrites: ModelOverwritesPayload? = nil, navigating: Bool? = nil, phone: SessionPhone? = nil, projectId: String? = nil, resumeHistory: ResumeHistory? = nil, returnUrl: String? = nil, search: String? = nil, startVoice: Bool? = nil, sts: String? = nil, stt: String? = nil, tags: [String: String]? = nil, team: String? = nil, timezone: String? = nil, title: String? = nil, toolTimeoutMs: Int? = nil, tools: [SessionTool]? = nil, tts: String? = nil, ui: Bool? = nil, userId: String? = nil, userName: String? = nil, video: SessionVideo? = nil, voice: String? = nil) {
        self.agent = agent
        self.agentId = agentId
        self.backchannel = backchannel
        self.call = call
        self.configId = configId
        self.connectorBindings = connectorBindings
        self.contextTruncated = contextTruncated
        self.custom = custom
        self.description = description
        self.floorControl = floorControl
        self.greeting = greeting
        self.history = history
        self.id = id
        self.incognito = incognito
        self.instructions = instructions
        self.keyterms = keyterms
        self.languages = languages
        self.llm = llm
        self.maxTokens = maxTokens
        self.maxToolRounds = maxToolRounds
        self.memory = memory
        self.minConfidence = minConfidence
        self.modelOverwrites = modelOverwrites
        self.navigating = navigating
        self.phone = phone
        self.projectId = projectId
        self.resumeHistory = resumeHistory
        self.returnUrl = returnUrl
        self.search = search
        self.startVoice = startVoice
        self.sts = sts
        self.stt = stt
        self.tags = tags
        self.team = team
        self.timezone = timezone
        self.title = title
        self.toolTimeoutMs = toolTimeoutMs
        self.tools = tools
        self.tts = tts
        self.ui = ui
        self.userId = userId
        self.userName = userName
        self.video = video
        self.voice = voice
    }

    func encode(to encoder: Encoder) throws {
        var container = encoder.container(keyedBy: StringCodingKey.self)
        try container.encodeIfPresent(agent, forKey: .agent)
        try container.encodeIfPresent(agentId, forKey: .agentId)
        try container.encodeIfPresent(backchannel, forKey: .backchannel)
        try container.encodeIfPresent(call, forKey: .call)
        try container.encodeIfPresent(configId, forKey: .configId)
        try container.encodeIfPresent(connectorBindings, forKey: .connectorBindings)
        try container.encodeIfPresent(contextTruncated, forKey: .contextTruncated)
        try container.encodeIfPresent(custom, forKey: .custom)
        try container.encodeIfPresent(description, forKey: .description)
        try container.encodeIfPresent(floorControl, forKey: .floorControl)
        try container.encodeIfPresent(greeting, forKey: .greeting)
        try container.encodeIfPresent(history, forKey: .history)
        try container.encodeIfPresent(id, forKey: .id)
        try container.encodeIfPresent(incognito, forKey: .incognito)
        try container.encodeIfPresent(instructions, forKey: .instructions)
        try container.encodeIfPresent(keyterms, forKey: .keyterms)
        try container.encodeIfPresent(languages, forKey: .languages)
        try container.encodeIfPresent(llm, forKey: .llm)
        try container.encodeIfPresent(maxTokens, forKey: .maxTokens)
        try container.encodeIfPresent(maxToolRounds, forKey: .maxToolRounds)
        try container.encodeIfPresent(memory, forKey: .memory)
        try container.encodeIfPresent(minConfidence, forKey: .minConfidence)
        try container.encodeIfPresent(modelOverwrites, forKey: .modelOverwrites)
        try container.encodeIfPresent(navigating, forKey: .navigating)
        try container.encodeIfPresent(phone, forKey: .phone)
        try container.encodeIfPresent(projectId, forKey: .projectId)
        try container.encodeIfPresent(resumeHistory, forKey: .resumeHistory)
        try container.encodeIfPresent(returnUrl, forKey: .returnUrl)
        try container.encodeIfPresent(search, forKey: .search)
        try container.encodeIfPresent(startVoice, forKey: .startVoice)
        try container.encodeIfPresent(sts, forKey: .sts)
        try container.encodeIfPresent(stt, forKey: .stt)
        try container.encodeIfPresent(tags, forKey: .tags)
        try container.encodeIfPresent(team, forKey: .team)
        try container.encodeIfPresent(timezone, forKey: .timezone)
        try container.encodeIfPresent(title, forKey: .title)
        try container.encodeIfPresent(toolTimeoutMs, forKey: .toolTimeoutMs)
        try container.encodeIfPresent(tools, forKey: .tools)
        try container.encodeIfPresent(tts, forKey: .tts)
        try container.encodeIfPresent(ui, forKey: .ui)
        try container.encodeIfPresent(userId, forKey: .userId)
        try container.encodeIfPresent(userName, forKey: .userName)
        try container.encodeIfPresent(video, forKey: .video)
        try container.encodeIfPresent(voice, forKey: .voice)
    }

}
