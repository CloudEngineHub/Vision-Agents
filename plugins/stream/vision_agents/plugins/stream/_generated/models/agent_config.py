from __future__ import annotations

import datetime
from collections.abc import Mapping
from typing import TYPE_CHECKING, Any, Self, TypeVar, cast

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..models.agent_mode import AgentMode
from ..models.agent_role import AgentRole
from ..models.episode_cards_mode import EpisodeCardsMode
from ..models.harness import Harness
from ..models.prompt_cache_ttl import PromptCacheTtl
from ..models.routing_policy import RoutingPolicy
from ..models.sandbox import Sandbox
from ..types import UNSET, Unset

if TYPE_CHECKING:
    from ..models.agent_calls import AgentCalls
    from ..models.agent_channels import AgentChannels
    from ..models.agent_chat_channel import AgentChatChannel
    from ..models.agent_config_tags import AgentConfigTags
    from ..models.agent_connector_binding import AgentConnectorBinding
    from ..models.agent_dispatch import AgentDispatch
    from ..models.agent_identity import AgentIdentity
    from ..models.agent_limits import AgentLimits
    from ..models.agent_review import AgentReview
    from ..models.agent_scheduling import AgentScheduling
    from ..models.child_agent import ChildAgent
    from ..models.floor_control import FloorControl
    from ..models.greeting import Greeting
    from ..models.left_out_connector import LeftOutConnector
    from ..models.resume_history import ResumeHistory
    from ..models.sandbox_options import SandboxOptions
    from ..models.session_video import SessionVideo
    from ..models.tool_group import ToolGroup


T = TypeVar("T", bound="AgentConfig")


@_attrs_define
class AgentConfig:
    """
    Attributes:
        created_at (datetime.datetime):
        id (str):
        mode (AgentMode): How a person talks to the agent. With voice, the agent joins a call and talks with speech.
            With text, the agent uses written messages and needs no call.
        name (str):
        region (str): The region where the router runs the agent. The models, the knowledge base and the sandbox of the
            agent are in this region. Example: us.
        updated_at (datetime.datetime):
        calls (AgentCalls | Unset): The tools of an agent on a phone call: end the call, press keys and transfer. A tool
            that you set replaces all stored settings of that tool.
        channels (AgentChannels | Unset): The phone lines of the agent, in addition to its Stream Chat channel. Only one
            agent config can use a number.
        connectors (list[AgentConnectorBinding] | Unset): The connector bindings that you set.
        dispatch (AgentDispatch | Unset): The work of the agent that your own dispatch worker does. The worker connects
            to /v1/dispatch. Each setting is disabled by default. patchAgentConfig changes only the settings that you set.
        episode_cards (EpisodeCardsMode | Unset): What the agent does with episode cards in phone calls, the app chat
            and the threads of its channel connections. With off, the agent writes and reads no cards. With record, the
            agent writes the card and the summary of each conversation into the omni-channel of the person, and no session
            reads them. With on, the agent writes cards as with record, and a session starts with the other cards of the
            person.
        floor_control (FloorControl | Unset): The model that controls the floor of an agent, and the maximum wait after
            the caller stops. With an empty object, the router uses its default rules. In an update, if you do not set it or
            set it to null, the stored value does not change. Any other value replaces the whole stored value.
        greeting (Greeting | Unset): The first words of the agent when it joins, before a person speaks.
        guardrail (str | Unset):
        harness (Harness | Unset): The harness of the sessions of the agent. It gives work to the subagent, loads
            skills, compacts the conversation and starts the sandbox. Defaults to default.
        instructions (str | Unset):
        keyterms (list[str] | Unset):
        knowledge_namespace (str | Unset):
        left_out_connectors (list[LeftOutConnector] | Unset): The connectors in agent.yaml that the last sync did not
            add. The app has no connection with their ID or label. The agent runs without them until the connection exists
            and the next sync runs.
        llm (str | Unset):
        resume_history (ResumeHistory | Unset): How the router gives a conversation back to the model when a session
            continues it.
        review (AgentReview | Unset): How the router reviews a finished call of an agent.
        role (AgentRole | Unset): The role of the agent in the app. agent_moderator is the moderator agent of the app,
            which reviews flagged messages. An app can have only one live agent with a given role. A test copy (tagged
            draft_of) can have the role of the agent that it copies. If you do not set it in an update or a sync, the stored
            role does not change.
        sandbox (Sandbox | Unset): Where the agent runs the code that it writes. A text agent runs the code itself, and
            a voice agent gives it to the subagent. The agent runs no code by default.
        sandbox_options (SandboxOptions | Unset): The image, resources, network access and run time of the sandbox. They
            apply only if sandbox is set.
        scheduling (AgentScheduling | Unset): The settings that let the agent schedule tasks for its users.
        search (str | Unset):
        skills (list[str] | Unset):
        sts (str | Unset): The speech-to-speech model that hears the caller and speaks the answer, in place of stt, tts
            and llm. It is absent if the agent uses stt, tts and llm.
        stt (str | Unset):
        subagent (str | Unset):
        sync_hash (str | Unset): The hash of the last directory that a sync wrote to this config. It is absent if no
            sync wrote the config.
        tags (AgentConfigTags | Unset):
        tools (list[ToolGroup] | Unset): The SDK functions that the agent can use, in named groups. If it is empty, the
            agent uses no SDK function.
        tts (str | Unset):
        video (SessionVideo | Unset):
        visible_tools (list[str] | Unset):
        voice (str | Unset): The voice of the agent: the voice ID of a provider, or one of your own voices. With the
            prefix custom:, the router selects only your own voices. A speech-to-speech agent uses the voice name of the
            vendor.
        llm_fallbacks (list[str] | Unset): Fallback models, tried in order if the llm model fails.
        chat_channels (list[AgentChatChannel] | Unset): The Stream Chat channel types where the agent answers, in
            addition to agent channels.
        agents (list[ChildAgent] | Unset): The text agents of the app that this agent can give work to.
        image (str | Unset):
        ui_instructions (str | Unset): The instructions that teach the model to answer with UI.
        routing_policy (RoutingPolicy | Unset): The regions where the router can place work. With closest or us_east,
            the router places the work in the region that receives the request. With us_only, eu_only or canada_only, the
            router keeps the work in that geography. It refuses a request that a region outside the geography receives. With
            an empty value, an agent config uses the policy of the app, and the app uses closest.
        identity (AgentIdentity | Unset): The Stream Chat identity of the agent of an agent config.
        prompt_cache_ttl (PromptCacheTtl | Unset): The time that the provider stores the tools and instructions of the
            agent in its cache, if the provider lets a request set it. Use 1h for an agent with a long shared prefix and
            turns that are minutes apart. Cache writes cost more with 1h. The router meters these writes as
            cache_write_1h_input_tokens.
        limits (AgentLimits | Unset): Safety limits on concurrent sessions, voice session duration, and voice idle
            timeout. Omitted fields take the router defaults (100 concurrent, 1800 seconds / 30 minutes duration, 60 seconds
            idle timeout); 0 means unlimited for max_concurrent and max_duration_seconds, while max_idle_timeout_seconds
            must be at least 1.
    """

    created_at: datetime.datetime
    id: str
    mode: AgentMode
    name: str
    region: str
    updated_at: datetime.datetime
    calls: AgentCalls | Unset = UNSET
    channels: AgentChannels | Unset = UNSET
    connectors: list[AgentConnectorBinding] | Unset = UNSET
    dispatch: AgentDispatch | Unset = UNSET
    episode_cards: EpisodeCardsMode | Unset = UNSET
    floor_control: FloorControl | Unset = UNSET
    greeting: Greeting | Unset = UNSET
    guardrail: str | Unset = UNSET
    harness: Harness | Unset = UNSET
    instructions: str | Unset = UNSET
    keyterms: list[str] | Unset = UNSET
    knowledge_namespace: str | Unset = UNSET
    left_out_connectors: list[LeftOutConnector] | Unset = UNSET
    llm: str | Unset = UNSET
    resume_history: ResumeHistory | Unset = UNSET
    review: AgentReview | Unset = UNSET
    role: AgentRole | Unset = UNSET
    sandbox: Sandbox | Unset = UNSET
    sandbox_options: SandboxOptions | Unset = UNSET
    scheduling: AgentScheduling | Unset = UNSET
    search: str | Unset = UNSET
    skills: list[str] | Unset = UNSET
    sts: str | Unset = UNSET
    stt: str | Unset = UNSET
    subagent: str | Unset = UNSET
    sync_hash: str | Unset = UNSET
    tags: AgentConfigTags | Unset = UNSET
    tools: list[ToolGroup] | Unset = UNSET
    tts: str | Unset = UNSET
    video: SessionVideo | Unset = UNSET
    visible_tools: list[str] | Unset = UNSET
    voice: str | Unset = UNSET
    llm_fallbacks: list[str] | Unset = UNSET
    chat_channels: list[AgentChatChannel] | Unset = UNSET
    agents: list[ChildAgent] | Unset = UNSET
    image: str | Unset = UNSET
    ui_instructions: str | Unset = UNSET
    routing_policy: RoutingPolicy | Unset = UNSET
    identity: AgentIdentity | Unset = UNSET
    prompt_cache_ttl: PromptCacheTtl | Unset = UNSET
    limits: AgentLimits | Unset = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        created_at = self.created_at.isoformat()

        id = self.id

        mode = self.mode.value

        name = self.name

        region = self.region

        updated_at = self.updated_at.isoformat()

        calls: dict[str, Any] | Unset = UNSET
        if not isinstance(self.calls, Unset):
            calls = self.calls.to_dict()

        channels: dict[str, Any] | Unset = UNSET
        if not isinstance(self.channels, Unset):
            channels = self.channels.to_dict()

        connectors: list[dict[str, Any]] | Unset = UNSET
        if not isinstance(self.connectors, Unset):
            connectors = []
            for connectors_item_data in self.connectors:
                connectors_item = connectors_item_data.to_dict()
                connectors.append(connectors_item)

        dispatch: dict[str, Any] | Unset = UNSET
        if not isinstance(self.dispatch, Unset):
            dispatch = self.dispatch.to_dict()

        episode_cards: str | Unset = UNSET
        if not isinstance(self.episode_cards, Unset):
            episode_cards = self.episode_cards.value

        floor_control: dict[str, Any] | Unset = UNSET
        if not isinstance(self.floor_control, Unset):
            floor_control = self.floor_control.to_dict()

        greeting: dict[str, Any] | Unset = UNSET
        if not isinstance(self.greeting, Unset):
            greeting = self.greeting.to_dict()

        guardrail = self.guardrail

        harness: str | Unset = UNSET
        if not isinstance(self.harness, Unset):
            harness = self.harness.value

        instructions = self.instructions

        keyterms: list[str] | Unset = UNSET
        if not isinstance(self.keyterms, Unset):
            keyterms = self.keyterms

        knowledge_namespace = self.knowledge_namespace

        left_out_connectors: list[dict[str, Any]] | Unset = UNSET
        if not isinstance(self.left_out_connectors, Unset):
            left_out_connectors = []
            for left_out_connectors_item_data in self.left_out_connectors:
                left_out_connectors_item = left_out_connectors_item_data.to_dict()
                left_out_connectors.append(left_out_connectors_item)

        llm = self.llm

        resume_history: dict[str, Any] | Unset = UNSET
        if not isinstance(self.resume_history, Unset):
            resume_history = self.resume_history.to_dict()

        review: dict[str, Any] | Unset = UNSET
        if not isinstance(self.review, Unset):
            review = self.review.to_dict()

        role: str | Unset = UNSET
        if not isinstance(self.role, Unset):
            role = self.role.value

        sandbox: str | Unset = UNSET
        if not isinstance(self.sandbox, Unset):
            sandbox = self.sandbox.value

        sandbox_options: dict[str, Any] | Unset = UNSET
        if not isinstance(self.sandbox_options, Unset):
            sandbox_options = self.sandbox_options.to_dict()

        scheduling: dict[str, Any] | Unset = UNSET
        if not isinstance(self.scheduling, Unset):
            scheduling = self.scheduling.to_dict()

        search = self.search

        skills: list[str] | Unset = UNSET
        if not isinstance(self.skills, Unset):
            skills = self.skills

        sts = self.sts

        stt = self.stt

        subagent = self.subagent

        sync_hash = self.sync_hash

        tags: dict[str, Any] | Unset = UNSET
        if not isinstance(self.tags, Unset):
            tags = self.tags.to_dict()

        tools: list[dict[str, Any]] | Unset = UNSET
        if not isinstance(self.tools, Unset):
            tools = []
            for tools_item_data in self.tools:
                tools_item = tools_item_data.to_dict()
                tools.append(tools_item)

        tts = self.tts

        video: dict[str, Any] | Unset = UNSET
        if not isinstance(self.video, Unset):
            video = self.video.to_dict()

        visible_tools: list[str] | Unset = UNSET
        if not isinstance(self.visible_tools, Unset):
            visible_tools = self.visible_tools

        voice = self.voice

        llm_fallbacks: list[str] | Unset = UNSET
        if not isinstance(self.llm_fallbacks, Unset):
            llm_fallbacks = self.llm_fallbacks

        chat_channels: list[dict[str, Any]] | Unset = UNSET
        if not isinstance(self.chat_channels, Unset):
            chat_channels = []
            for chat_channels_item_data in self.chat_channels:
                chat_channels_item = chat_channels_item_data.to_dict()
                chat_channels.append(chat_channels_item)

        agents: list[dict[str, Any]] | Unset = UNSET
        if not isinstance(self.agents, Unset):
            agents = []
            for agents_item_data in self.agents:
                agents_item = agents_item_data.to_dict()
                agents.append(agents_item)

        image = self.image

        ui_instructions = self.ui_instructions

        routing_policy: str | Unset = UNSET
        if not isinstance(self.routing_policy, Unset):
            routing_policy = self.routing_policy.value

        identity: dict[str, Any] | Unset = UNSET
        if not isinstance(self.identity, Unset):
            identity = self.identity.to_dict()

        prompt_cache_ttl: str | Unset = UNSET
        if not isinstance(self.prompt_cache_ttl, Unset):
            prompt_cache_ttl = self.prompt_cache_ttl.value

        limits: dict[str, Any] | Unset = UNSET
        if not isinstance(self.limits, Unset):
            limits = self.limits.to_dict()

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "created_at": created_at,
                "id": id,
                "mode": mode,
                "name": name,
                "region": region,
                "updated_at": updated_at,
            }
        )
        if calls is not UNSET:
            field_dict["calls"] = calls
        if channels is not UNSET:
            field_dict["channels"] = channels
        if connectors is not UNSET:
            field_dict["connectors"] = connectors
        if dispatch is not UNSET:
            field_dict["dispatch"] = dispatch
        if episode_cards is not UNSET:
            field_dict["episode_cards"] = episode_cards
        if floor_control is not UNSET:
            field_dict["floor_control"] = floor_control
        if greeting is not UNSET:
            field_dict["greeting"] = greeting
        if guardrail is not UNSET:
            field_dict["guardrail"] = guardrail
        if harness is not UNSET:
            field_dict["harness"] = harness
        if instructions is not UNSET:
            field_dict["instructions"] = instructions
        if keyterms is not UNSET:
            field_dict["keyterms"] = keyterms
        if knowledge_namespace is not UNSET:
            field_dict["knowledge_namespace"] = knowledge_namespace
        if left_out_connectors is not UNSET:
            field_dict["left_out_connectors"] = left_out_connectors
        if llm is not UNSET:
            field_dict["llm"] = llm
        if resume_history is not UNSET:
            field_dict["resume_history"] = resume_history
        if review is not UNSET:
            field_dict["review"] = review
        if role is not UNSET:
            field_dict["role"] = role
        if sandbox is not UNSET:
            field_dict["sandbox"] = sandbox
        if sandbox_options is not UNSET:
            field_dict["sandbox_options"] = sandbox_options
        if scheduling is not UNSET:
            field_dict["scheduling"] = scheduling
        if search is not UNSET:
            field_dict["search"] = search
        if skills is not UNSET:
            field_dict["skills"] = skills
        if sts is not UNSET:
            field_dict["sts"] = sts
        if stt is not UNSET:
            field_dict["stt"] = stt
        if subagent is not UNSET:
            field_dict["subagent"] = subagent
        if sync_hash is not UNSET:
            field_dict["sync_hash"] = sync_hash
        if tags is not UNSET:
            field_dict["tags"] = tags
        if tools is not UNSET:
            field_dict["tools"] = tools
        if tts is not UNSET:
            field_dict["tts"] = tts
        if video is not UNSET:
            field_dict["video"] = video
        if visible_tools is not UNSET:
            field_dict["visible_tools"] = visible_tools
        if voice is not UNSET:
            field_dict["voice"] = voice
        if llm_fallbacks is not UNSET:
            field_dict["llm_fallbacks"] = llm_fallbacks
        if chat_channels is not UNSET:
            field_dict["chat_channels"] = chat_channels
        if agents is not UNSET:
            field_dict["agents"] = agents
        if image is not UNSET:
            field_dict["image"] = image
        if ui_instructions is not UNSET:
            field_dict["ui_instructions"] = ui_instructions
        if routing_policy is not UNSET:
            field_dict["routing_policy"] = routing_policy
        if identity is not UNSET:
            field_dict["identity"] = identity
        if prompt_cache_ttl is not UNSET:
            field_dict["prompt_cache_ttl"] = prompt_cache_ttl
        if limits is not UNSET:
            field_dict["limits"] = limits

        return field_dict

    @classmethod
    def from_dict(cls, src_dict: Mapping[str, Any]) -> Self:
        from ..models.agent_calls import AgentCalls
        from ..models.agent_channels import AgentChannels
        from ..models.agent_chat_channel import AgentChatChannel
        from ..models.agent_config_tags import AgentConfigTags
        from ..models.agent_connector_binding import AgentConnectorBinding
        from ..models.agent_dispatch import AgentDispatch
        from ..models.agent_identity import AgentIdentity
        from ..models.agent_limits import AgentLimits
        from ..models.agent_review import AgentReview
        from ..models.agent_scheduling import AgentScheduling
        from ..models.child_agent import ChildAgent
        from ..models.floor_control import FloorControl
        from ..models.greeting import Greeting
        from ..models.left_out_connector import LeftOutConnector
        from ..models.resume_history import ResumeHistory
        from ..models.sandbox_options import SandboxOptions
        from ..models.session_video import SessionVideo
        from ..models.tool_group import ToolGroup

        d = dict(src_dict)
        created_at = datetime.datetime.fromisoformat(d.pop("created_at"))

        id = d.pop("id")

        mode = AgentMode._decode(d.pop("mode"))

        name = d.pop("name")

        region = d.pop("region")

        updated_at = datetime.datetime.fromisoformat(d.pop("updated_at"))

        _calls = d.pop("calls", UNSET)
        calls: AgentCalls | Unset
        if isinstance(_calls, Unset):
            calls = UNSET
        else:
            calls = AgentCalls.from_dict(_calls)

        _channels = d.pop("channels", UNSET)
        channels: AgentChannels | Unset
        if isinstance(_channels, Unset):
            channels = UNSET
        else:
            channels = AgentChannels.from_dict(_channels)

        _connectors = d.pop("connectors", UNSET)
        connectors: list[AgentConnectorBinding] | Unset = UNSET
        if _connectors is not UNSET:
            connectors = []
            for connectors_item_data in _connectors:
                connectors_item = AgentConnectorBinding.from_dict(connectors_item_data)

                connectors.append(connectors_item)

        _dispatch = d.pop("dispatch", UNSET)
        dispatch: AgentDispatch | Unset
        if isinstance(_dispatch, Unset):
            dispatch = UNSET
        else:
            dispatch = AgentDispatch.from_dict(_dispatch)

        _episode_cards = d.pop("episode_cards", UNSET)
        episode_cards: EpisodeCardsMode | Unset
        if isinstance(_episode_cards, Unset):
            episode_cards = UNSET
        else:
            episode_cards = EpisodeCardsMode._decode(_episode_cards)

        _floor_control = d.pop("floor_control", UNSET)
        floor_control: FloorControl | Unset
        if isinstance(_floor_control, Unset):
            floor_control = UNSET
        else:
            floor_control = FloorControl.from_dict(_floor_control)

        _greeting = d.pop("greeting", UNSET)
        greeting: Greeting | Unset
        if isinstance(_greeting, Unset):
            greeting = UNSET
        else:
            greeting = Greeting.from_dict(_greeting)

        guardrail = d.pop("guardrail", UNSET)

        _harness = d.pop("harness", UNSET)
        harness: Harness | Unset
        if isinstance(_harness, Unset):
            harness = UNSET
        else:
            harness = Harness._decode(_harness)

        instructions = d.pop("instructions", UNSET)

        keyterms = cast(list[str], d.pop("keyterms", UNSET))

        knowledge_namespace = d.pop("knowledge_namespace", UNSET)

        _left_out_connectors = d.pop("left_out_connectors", UNSET)
        left_out_connectors: list[LeftOutConnector] | Unset = UNSET
        if _left_out_connectors is not UNSET:
            left_out_connectors = []
            for left_out_connectors_item_data in _left_out_connectors:
                left_out_connectors_item = LeftOutConnector.from_dict(
                    left_out_connectors_item_data
                )

                left_out_connectors.append(left_out_connectors_item)

        llm = d.pop("llm", UNSET)

        _resume_history = d.pop("resume_history", UNSET)
        resume_history: ResumeHistory | Unset
        if isinstance(_resume_history, Unset):
            resume_history = UNSET
        else:
            resume_history = ResumeHistory.from_dict(_resume_history)

        _review = d.pop("review", UNSET)
        review: AgentReview | Unset
        if isinstance(_review, Unset):
            review = UNSET
        else:
            review = AgentReview.from_dict(_review)

        _role = d.pop("role", UNSET)
        role: AgentRole | Unset
        if isinstance(_role, Unset):
            role = UNSET
        else:
            role = AgentRole._decode(_role)

        _sandbox = d.pop("sandbox", UNSET)
        sandbox: Sandbox | Unset
        if isinstance(_sandbox, Unset):
            sandbox = UNSET
        else:
            sandbox = Sandbox._decode(_sandbox)

        _sandbox_options = d.pop("sandbox_options", UNSET)
        sandbox_options: SandboxOptions | Unset
        if isinstance(_sandbox_options, Unset):
            sandbox_options = UNSET
        else:
            sandbox_options = SandboxOptions.from_dict(_sandbox_options)

        _scheduling = d.pop("scheduling", UNSET)
        scheduling: AgentScheduling | Unset
        if isinstance(_scheduling, Unset):
            scheduling = UNSET
        else:
            scheduling = AgentScheduling.from_dict(_scheduling)

        search = d.pop("search", UNSET)

        skills = cast(list[str], d.pop("skills", UNSET))

        sts = d.pop("sts", UNSET)

        stt = d.pop("stt", UNSET)

        subagent = d.pop("subagent", UNSET)

        sync_hash = d.pop("sync_hash", UNSET)

        _tags = d.pop("tags", UNSET)
        tags: AgentConfigTags | Unset
        if isinstance(_tags, Unset):
            tags = UNSET
        else:
            tags = AgentConfigTags.from_dict(_tags)

        _tools = d.pop("tools", UNSET)
        tools: list[ToolGroup] | Unset = UNSET
        if _tools is not UNSET:
            tools = []
            for tools_item_data in _tools:
                tools_item = ToolGroup.from_dict(tools_item_data)

                tools.append(tools_item)

        tts = d.pop("tts", UNSET)

        _video = d.pop("video", UNSET)
        video: SessionVideo | Unset
        if isinstance(_video, Unset):
            video = UNSET
        else:
            video = SessionVideo.from_dict(_video)

        visible_tools = cast(list[str], d.pop("visible_tools", UNSET))

        voice = d.pop("voice", UNSET)

        llm_fallbacks = cast(list[str], d.pop("llm_fallbacks", UNSET))

        _chat_channels = d.pop("chat_channels", UNSET)
        chat_channels: list[AgentChatChannel] | Unset = UNSET
        if _chat_channels is not UNSET:
            chat_channels = []
            for chat_channels_item_data in _chat_channels:
                chat_channels_item = AgentChatChannel.from_dict(chat_channels_item_data)

                chat_channels.append(chat_channels_item)

        _agents = d.pop("agents", UNSET)
        agents: list[ChildAgent] | Unset = UNSET
        if _agents is not UNSET:
            agents = []
            for agents_item_data in _agents:
                agents_item = ChildAgent.from_dict(agents_item_data)

                agents.append(agents_item)

        image = d.pop("image", UNSET)

        ui_instructions = d.pop("ui_instructions", UNSET)

        _routing_policy = d.pop("routing_policy", UNSET)
        routing_policy: RoutingPolicy | Unset
        if isinstance(_routing_policy, Unset):
            routing_policy = UNSET
        else:
            routing_policy = RoutingPolicy._decode(_routing_policy)

        _identity = d.pop("identity", UNSET)
        identity: AgentIdentity | Unset
        if isinstance(_identity, Unset):
            identity = UNSET
        else:
            identity = AgentIdentity.from_dict(_identity)

        _prompt_cache_ttl = d.pop("prompt_cache_ttl", UNSET)
        prompt_cache_ttl: PromptCacheTtl | Unset
        if isinstance(_prompt_cache_ttl, Unset):
            prompt_cache_ttl = UNSET
        else:
            prompt_cache_ttl = PromptCacheTtl._decode(_prompt_cache_ttl)

        _limits = d.pop("limits", UNSET)
        limits: AgentLimits | Unset
        if isinstance(_limits, Unset):
            limits = UNSET
        else:
            limits = AgentLimits.from_dict(_limits)

        agent_config = cls(
            created_at=created_at,
            id=id,
            mode=mode,
            name=name,
            region=region,
            updated_at=updated_at,
            calls=calls,
            channels=channels,
            connectors=connectors,
            dispatch=dispatch,
            episode_cards=episode_cards,
            floor_control=floor_control,
            greeting=greeting,
            guardrail=guardrail,
            harness=harness,
            instructions=instructions,
            keyterms=keyterms,
            knowledge_namespace=knowledge_namespace,
            left_out_connectors=left_out_connectors,
            llm=llm,
            resume_history=resume_history,
            review=review,
            role=role,
            sandbox=sandbox,
            sandbox_options=sandbox_options,
            scheduling=scheduling,
            search=search,
            skills=skills,
            sts=sts,
            stt=stt,
            subagent=subagent,
            sync_hash=sync_hash,
            tags=tags,
            tools=tools,
            tts=tts,
            video=video,
            visible_tools=visible_tools,
            voice=voice,
            llm_fallbacks=llm_fallbacks,
            chat_channels=chat_channels,
            agents=agents,
            image=image,
            ui_instructions=ui_instructions,
            routing_policy=routing_policy,
            identity=identity,
            prompt_cache_ttl=prompt_cache_ttl,
            limits=limits,
        )

        agent_config.additional_properties = d
        return agent_config

    @property
    def additional_keys(self) -> list[str]:
        return list(self.additional_properties.keys())

    def __getitem__(self, key: str) -> Any:
        return self.additional_properties[key]

    def __setitem__(self, key: str, value: Any) -> None:
        self.additional_properties[key] = value

    def __delitem__(self, key: str) -> None:
        del self.additional_properties[key]

    def __contains__(self, key: str) -> bool:
        return key in self.additional_properties
