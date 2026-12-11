from __future__ import annotations

from collections.abc import Mapping
from typing import TYPE_CHECKING, Any, Self, TypeVar, cast

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..models.agent_mode import AgentMode
from ..models.agent_role import AgentRole
from ..models.harness import Harness
from ..models.prompt_cache_ttl import PromptCacheTtl
from ..models.routing_policy import RoutingPolicy
from ..models.sandbox import Sandbox
from ..types import UNSET, Unset

if TYPE_CHECKING:
    from ..models.agent_calls import AgentCalls
    from ..models.agent_channels import AgentChannels
    from ..models.agent_chat_channel import AgentChatChannel
    from ..models.agent_connector_binding import AgentConnectorBinding
    from ..models.agent_dispatch import AgentDispatch
    from ..models.agent_limits import AgentLimits
    from ..models.agent_scheduling import AgentScheduling
    from ..models.child_agent import ChildAgent
    from ..models.floor_control import FloorControl
    from ..models.greeting import Greeting
    from ..models.knowledge_document import KnowledgeDocument
    from ..models.knowledge_file_digest import KnowledgeFileDigest
    from ..models.knowledge_url_declaration import KnowledgeUrlDeclaration
    from ..models.left_out_connector import LeftOutConnector
    from ..models.resume_history import ResumeHistory
    from ..models.sandbox_options import SandboxOptions
    from ..models.session_video import SessionVideo
    from ..models.simulation_declaration import SimulationDeclaration
    from ..models.skill_request import SkillRequest
    from ..models.sync_agent_request_mcp_servers_item import (
        SyncAgentRequestMcpServersItem,
    )
    from ..models.sync_agent_request_plugin_events_item import (
        SyncAgentRequestPluginEventsItem,
    )
    from ..models.sync_agent_request_plugins_item_type_1 import (
        SyncAgentRequestPluginsItemType1,
    )
    from ..models.sync_agent_request_tags import SyncAgentRequestTags
    from ..models.tool_group import ToolGroup


T = TypeVar("T", bound="SyncAgentRequest")


@_attrs_define
class SyncAgentRequest:
    """An agent directory: agent.yaml, instructions.md, guardrail.md, skills/, knowledge/ and simulations/. If you do not
    set instructions, guardrail, ui_instructions, skills or knowledge, the sync removes the stored value. If you do not
    set any other field, its stored value does not change.

        Attributes:
            hash_ (str): A hash of the directory. If it is the same as the hash of the last sync, the sync writes nothing. A
                change to the agent config after the last sync clears the stored hash, so the next sync writes. With
                check_changes or base_change, the sync also writes if the agent changed after the last sync.
            name (str): The name of the agent config. If no agent config has this name, the sync creates one.
            base_change (str | Unset): The last_change from GET /v1/agents/configs/{id}/changes. The sync does not fail with
                unsynced_changes for this change or for older changes.
            calls (AgentCalls | Unset): The tools of an agent on a phone call: end the call, press keys and transfer. A tool
                that you set replaces all stored settings of that tool.
            channels (AgentChannels | Unset): The phone lines of the agent, in addition to its Stream Chat channel. Only one
                agent config can use a number.
            check_changes (bool | Unset): If true, the sync fails with a 409 unsynced_changes when it replaces a change made
                after the last sync, for example in the dashboard. Get the changes with GET /v1/agents/configs/{id}/changes.
                Then sync again with base_change.
            connectors (list[AgentConnectorBinding] | Unset): The connectors whose tools the agent can use, each with an
                alias that is unique in the config. They replace the stored bindings. With an empty list, the router removes all
                bindings.
            dispatch (AgentDispatch | Unset): The work of the agent that your own dispatch worker does. The worker connects
                to /v1/dispatch. Each setting is disabled by default. patchAgentConfig changes only the settings that you set.
            floor_control (FloorControl | Unset): The model that controls the floor of an agent, and the maximum wait after
                the caller stops. With an empty object, the router uses its default rules. In an update, if you do not set it or
                set it to null, the stored value does not change. Any other value replaces the whole stored value.
            greeting (Greeting | Unset): The first words of the agent when it joins, before a person speaks.
            guardrail (str | Unset): A guardrail.md file: frontmatter with the screening method (decision_model, webhook or
                llm), then the policy as text. A decision_model guardrail can set question to replace the default question to
                the decision model. By default, or with an empty string, the agent answers every turn.
            harness (Harness | Unset): The harness of the sessions of the agent. It gives work to the subagent, loads
                skills, compacts the conversation and starts the sandbox. Defaults to default.
            instructions (str | Unset):
            keyterms (list[str] | Unset): Words that the transcriber can get wrong, for example product or company names.
                The list must have 100 items or fewer. Providers that cannot use a vocabulary ignore them.
            knowledge (list[KnowledgeDocument] | Unset):
            knowledge_urls (list[KnowledgeUrlDeclaration] | Unset): The web pages from knowledge/urls.yaml. The router adds
                them to the knowledge base that has the name of the agent. This knowledge base also has the knowledge files. The
                sync removes each page of this knowledge base that is not in the list. If you do not set it, or set an empty
                list, the stored pages do not change.
            left_out_connectors (list[LeftOutConnector] | Unset): The connectors in agent.yaml that the client did not add
                to connectors, because the app has no connector with the ID that agent.yaml names, or no connection with the ID
                or label that agent.yaml names. If the list is not empty, connectors must also be set. If you set connectors,
                this list replaces the stored list.
            llm (str | Unset): The model that answers in the conversation, as a provider/model or a shortcut.
            mcp_servers (list[SyncAgentRequestMcpServersItem] | Unset): Deprecated: use a custom connector in connectors.
                The list must be empty.
            mode (AgentMode | Unset): How a person talks to the agent. With voice, the agent joins a call and talks with
                speech. With text, the agent uses written messages and needs no call.
            plugin_events (list[SyncAgentRequestPluginEventsItem] | Unset): Deprecated: use connectors. The list must be
                empty.
            plugins (list[str | SyncAgentRequestPluginsItemType1] | Unset): Deprecated: use connectors. The list must be
                empty.
            region (str | Unset): The region where the router runs the agent. Available regions: "us", "eu". The models, the
                knowledge base and the sandbox of the agent must be available in this region. Defaults to us. Example: eu.
            resume_history (ResumeHistory | Unset): How the router gives a conversation back to the model when a session
                continues it.
            role (AgentRole | Unset): The role of the agent in the app. agent_moderator is the moderator agent of the app,
                which reviews flagged messages. An app can have only one live agent with a given role. A test copy (tagged
                draft_of) can have the role of the agent that it copies. If you do not set it in an update or a sync, the stored
                role does not change.
            sandbox (Sandbox | Unset): Where the agent runs the code that it writes. A text agent runs the code itself, and
                a voice agent gives it to the subagent. The agent runs no code by default.
            sandbox_options (SandboxOptions | Unset): The image, resources, network access and run time of the sandbox. They
                apply only if sandbox is set.
            scheduling (AgentScheduling | Unset): The settings that let the agent schedule tasks for its users.
            search (str | Unset): The model that the agent uses to search the web, as a provider/model or a shortcut such as
                search-fast. Set it to none to give the agent no search tool. Defaults to search-fast.
            simulations (list[SimulationDeclaration] | Unset): The simulations from simulations/*.yaml. The simulation names
                must be unique. The sync changes the stored simulation with the same name, adds each new simulation and deletes
                each simulation of the agent that is not in the list. If you do not set it, the stored simulations do not
                change.
            skills (list[SkillRequest] | Unset):
            sts (str | Unset): The speech-to-speech model that hears the caller and speaks the answer, in place of stt, tts
                and llm. By default, the router uses sts-fast, where it is available, for a new voice config with no stt, tts,
                llm, keyterms, floor_control or guardrail. With an empty string, the router selects stt, tts and llm.
            stt (str | Unset): The speech-to-text model, as a provider/model or a shortcut. A text agent does not use it.
                The router selects the model by default.
            subagent (str | Unset): The slower model that runs the skills of a voice agent while the voice model speaks. A
                text agent must not have a subagent. The router selects the subagent by default.
            tags (SyncAgentRequestTags | Unset): Cost labels that the router adds to each request of a session of this
                agent. The team tag also sets the team of these sessions if the session and its token do not set one. The value
                of the team tag must be 1 to 59 letters, digits, _, . and -. Each key must have 1 to 64 characters from A-Z,
                a-z, 0-9, _, . and -. Each value must have 256 bytes or fewer. A config can have 16 tags or fewer. A config with
                the tag draft_of is a test copy of the config with that ID.
            tools (list[ToolGroup] | Unset): The SDK functions that the agent can use, in named groups. The agent can use a
                function only if a group lists it. They replace the stored groups. With an empty list, the router removes all
                groups.
            tts (str | Unset):
            video (SessionVideo | Unset):
            voice (str | Unset): The voice of the agent: the voice ID of a provider, or the ID or name of one of your own
                voices. Add the prefix custom: to use only your own voices. A speech-to-speech agent uses the voice name of the
                vendor, for example marin at OpenAI.
            chat_channels (list[AgentChatChannel] | Unset): The Stream Chat channel types in your Stream app where the agent
                answers, in addition to agent channels. The types must be unique and must not be agent. It replaces the stored
                list. With an empty list, the router removes it.
            agents (list[ChildAgent] | Unset): The text agents of the app that this text agent can give work to, as tools of
                its model. Each agent must be a text agent that has no agents. The list must not contain this agent. Sync these
                agents first. It replaces the stored list. With an empty list, the router removes it.
            image (str | Unset): The model that the agent uses to make images, as a provider/model or a shortcut such as
                image-fast. If you set it, a text agent with a Chat channel gets the generate_image tool. The agent has no image
                tool by default. With an empty string, the router removes it.
            ui_instructions (str | Unset): The instructions that teach the model to answer with UI, for example the section
                that the SDK makes from the ui key of agent.yaml. The router adds them after the instructions, unless the
                session sets ui to false. The agent has no UI instructions by default.
            prompt_cache_ttl (PromptCacheTtl | Unset): The time that the provider stores the tools and instructions of the
                agent in its cache, if the provider lets a request set it. Use 1h for an agent with a long shared prefix and
                turns that are minutes apart. Cache writes cost more with 1h. The router meters these writes as
                cache_write_1h_input_tokens.
            knowledge_files (list[KnowledgeFileDigest] | Unset): The files in knowledge/ of the directory that the router
                reads as documents, for example PDF and Word files. Each item has the source of the file and the SHA-256 of its
                content. By default, the sync does not change the uploaded files of the knowledge base.
            routing_policy (RoutingPolicy | Unset): The regions where the router can place work. With closest or us_east,
                the router places the work in the region that receives the request. With us_only, eu_only or canada_only, the
                router keeps the work in that geography. It refuses a request that a region outside the geography receives. With
                an empty value, an agent config uses the policy of the app, and the app uses closest.
            limits (AgentLimits | Unset): Safety limits on concurrent sessions, voice session duration, and voice idle
                timeout. Omitted fields take the router defaults (100 concurrent, 1800 seconds / 30 minutes duration, 60 seconds
                idle timeout); 0 means unlimited for max_concurrent and max_duration_seconds, while max_idle_timeout_seconds
                must be at least 1.
    """

    hash_: str
    name: str
    base_change: str | Unset = UNSET
    calls: AgentCalls | Unset = UNSET
    channels: AgentChannels | Unset = UNSET
    check_changes: bool | Unset = UNSET
    connectors: list[AgentConnectorBinding] | Unset = UNSET
    dispatch: AgentDispatch | Unset = UNSET
    floor_control: FloorControl | Unset = UNSET
    greeting: Greeting | Unset = UNSET
    guardrail: str | Unset = UNSET
    harness: Harness | Unset = UNSET
    instructions: str | Unset = UNSET
    keyterms: list[str] | Unset = UNSET
    knowledge: list[KnowledgeDocument] | Unset = UNSET
    knowledge_urls: list[KnowledgeUrlDeclaration] | Unset = UNSET
    left_out_connectors: list[LeftOutConnector] | Unset = UNSET
    llm: str | Unset = UNSET
    mcp_servers: list[SyncAgentRequestMcpServersItem] | Unset = UNSET
    mode: AgentMode | Unset = UNSET
    plugin_events: list[SyncAgentRequestPluginEventsItem] | Unset = UNSET
    plugins: list[str | SyncAgentRequestPluginsItemType1] | Unset = UNSET
    region: str | Unset = UNSET
    resume_history: ResumeHistory | Unset = UNSET
    role: AgentRole | Unset = UNSET
    sandbox: Sandbox | Unset = UNSET
    sandbox_options: SandboxOptions | Unset = UNSET
    scheduling: AgentScheduling | Unset = UNSET
    search: str | Unset = UNSET
    simulations: list[SimulationDeclaration] | Unset = UNSET
    skills: list[SkillRequest] | Unset = UNSET
    sts: str | Unset = UNSET
    stt: str | Unset = UNSET
    subagent: str | Unset = UNSET
    tags: SyncAgentRequestTags | Unset = UNSET
    tools: list[ToolGroup] | Unset = UNSET
    tts: str | Unset = UNSET
    video: SessionVideo | Unset = UNSET
    voice: str | Unset = UNSET
    chat_channels: list[AgentChatChannel] | Unset = UNSET
    agents: list[ChildAgent] | Unset = UNSET
    image: str | Unset = UNSET
    ui_instructions: str | Unset = UNSET
    prompt_cache_ttl: PromptCacheTtl | Unset = UNSET
    knowledge_files: list[KnowledgeFileDigest] | Unset = UNSET
    routing_policy: RoutingPolicy | Unset = UNSET
    limits: AgentLimits | Unset = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        from ..models.sync_agent_request_plugins_item_type_1 import (
            SyncAgentRequestPluginsItemType1,
        )

        hash_ = self.hash_

        name = self.name

        base_change = self.base_change

        calls: dict[str, Any] | Unset = UNSET
        if not isinstance(self.calls, Unset):
            calls = self.calls.to_dict()

        channels: dict[str, Any] | Unset = UNSET
        if not isinstance(self.channels, Unset):
            channels = self.channels.to_dict()

        check_changes = self.check_changes

        connectors: list[dict[str, Any]] | Unset = UNSET
        if not isinstance(self.connectors, Unset):
            connectors = []
            for connectors_item_data in self.connectors:
                connectors_item = connectors_item_data.to_dict()
                connectors.append(connectors_item)

        dispatch: dict[str, Any] | Unset = UNSET
        if not isinstance(self.dispatch, Unset):
            dispatch = self.dispatch.to_dict()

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

        knowledge: list[dict[str, Any]] | Unset = UNSET
        if not isinstance(self.knowledge, Unset):
            knowledge = []
            for knowledge_item_data in self.knowledge:
                knowledge_item = knowledge_item_data.to_dict()
                knowledge.append(knowledge_item)

        knowledge_urls: list[dict[str, Any]] | Unset = UNSET
        if not isinstance(self.knowledge_urls, Unset):
            knowledge_urls = []
            for knowledge_urls_item_data in self.knowledge_urls:
                knowledge_urls_item = knowledge_urls_item_data.to_dict()
                knowledge_urls.append(knowledge_urls_item)

        left_out_connectors: list[dict[str, Any]] | Unset = UNSET
        if not isinstance(self.left_out_connectors, Unset):
            left_out_connectors = []
            for left_out_connectors_item_data in self.left_out_connectors:
                left_out_connectors_item = left_out_connectors_item_data.to_dict()
                left_out_connectors.append(left_out_connectors_item)

        llm = self.llm

        mcp_servers: list[dict[str, Any]] | Unset = UNSET
        if not isinstance(self.mcp_servers, Unset):
            mcp_servers = []
            for mcp_servers_item_data in self.mcp_servers:
                mcp_servers_item = mcp_servers_item_data.to_dict()
                mcp_servers.append(mcp_servers_item)

        mode: str | Unset = UNSET
        if not isinstance(self.mode, Unset):
            mode = self.mode.value

        plugin_events: list[dict[str, Any]] | Unset = UNSET
        if not isinstance(self.plugin_events, Unset):
            plugin_events = []
            for plugin_events_item_data in self.plugin_events:
                plugin_events_item = plugin_events_item_data.to_dict()
                plugin_events.append(plugin_events_item)

        plugins: list[dict[str, Any] | str] | Unset = UNSET
        if not isinstance(self.plugins, Unset):
            plugins = []
            for plugins_item_data in self.plugins:
                plugins_item: dict[str, Any] | str
                if isinstance(plugins_item_data, SyncAgentRequestPluginsItemType1):
                    plugins_item = plugins_item_data.to_dict()
                else:
                    plugins_item = plugins_item_data
                plugins.append(plugins_item)

        region = self.region

        resume_history: dict[str, Any] | Unset = UNSET
        if not isinstance(self.resume_history, Unset):
            resume_history = self.resume_history.to_dict()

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

        simulations: list[dict[str, Any]] | Unset = UNSET
        if not isinstance(self.simulations, Unset):
            simulations = []
            for simulations_item_data in self.simulations:
                simulations_item = simulations_item_data.to_dict()
                simulations.append(simulations_item)

        skills: list[dict[str, Any]] | Unset = UNSET
        if not isinstance(self.skills, Unset):
            skills = []
            for skills_item_data in self.skills:
                skills_item = skills_item_data.to_dict()
                skills.append(skills_item)

        sts = self.sts

        stt = self.stt

        subagent = self.subagent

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

        voice = self.voice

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

        prompt_cache_ttl: str | Unset = UNSET
        if not isinstance(self.prompt_cache_ttl, Unset):
            prompt_cache_ttl = self.prompt_cache_ttl.value

        knowledge_files: list[dict[str, Any]] | Unset = UNSET
        if not isinstance(self.knowledge_files, Unset):
            knowledge_files = []
            for knowledge_files_item_data in self.knowledge_files:
                knowledge_files_item = knowledge_files_item_data.to_dict()
                knowledge_files.append(knowledge_files_item)

        routing_policy: str | Unset = UNSET
        if not isinstance(self.routing_policy, Unset):
            routing_policy = self.routing_policy.value

        limits: dict[str, Any] | Unset = UNSET
        if not isinstance(self.limits, Unset):
            limits = self.limits.to_dict()

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "hash": hash_,
                "name": name,
            }
        )
        if base_change is not UNSET:
            field_dict["base_change"] = base_change
        if calls is not UNSET:
            field_dict["calls"] = calls
        if channels is not UNSET:
            field_dict["channels"] = channels
        if check_changes is not UNSET:
            field_dict["check_changes"] = check_changes
        if connectors is not UNSET:
            field_dict["connectors"] = connectors
        if dispatch is not UNSET:
            field_dict["dispatch"] = dispatch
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
        if knowledge is not UNSET:
            field_dict["knowledge"] = knowledge
        if knowledge_urls is not UNSET:
            field_dict["knowledge_urls"] = knowledge_urls
        if left_out_connectors is not UNSET:
            field_dict["left_out_connectors"] = left_out_connectors
        if llm is not UNSET:
            field_dict["llm"] = llm
        if mcp_servers is not UNSET:
            field_dict["mcp_servers"] = mcp_servers
        if mode is not UNSET:
            field_dict["mode"] = mode
        if plugin_events is not UNSET:
            field_dict["plugin_events"] = plugin_events
        if plugins is not UNSET:
            field_dict["plugins"] = plugins
        if region is not UNSET:
            field_dict["region"] = region
        if resume_history is not UNSET:
            field_dict["resume_history"] = resume_history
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
        if simulations is not UNSET:
            field_dict["simulations"] = simulations
        if skills is not UNSET:
            field_dict["skills"] = skills
        if sts is not UNSET:
            field_dict["sts"] = sts
        if stt is not UNSET:
            field_dict["stt"] = stt
        if subagent is not UNSET:
            field_dict["subagent"] = subagent
        if tags is not UNSET:
            field_dict["tags"] = tags
        if tools is not UNSET:
            field_dict["tools"] = tools
        if tts is not UNSET:
            field_dict["tts"] = tts
        if video is not UNSET:
            field_dict["video"] = video
        if voice is not UNSET:
            field_dict["voice"] = voice
        if chat_channels is not UNSET:
            field_dict["chat_channels"] = chat_channels
        if agents is not UNSET:
            field_dict["agents"] = agents
        if image is not UNSET:
            field_dict["image"] = image
        if ui_instructions is not UNSET:
            field_dict["ui_instructions"] = ui_instructions
        if prompt_cache_ttl is not UNSET:
            field_dict["prompt_cache_ttl"] = prompt_cache_ttl
        if knowledge_files is not UNSET:
            field_dict["knowledge_files"] = knowledge_files
        if routing_policy is not UNSET:
            field_dict["routing_policy"] = routing_policy
        if limits is not UNSET:
            field_dict["limits"] = limits

        return field_dict

    @classmethod
    def from_dict(cls, src_dict: Mapping[str, Any]) -> Self:
        from ..models.agent_calls import AgentCalls
        from ..models.agent_channels import AgentChannels
        from ..models.agent_chat_channel import AgentChatChannel
        from ..models.agent_connector_binding import AgentConnectorBinding
        from ..models.agent_dispatch import AgentDispatch
        from ..models.agent_limits import AgentLimits
        from ..models.agent_scheduling import AgentScheduling
        from ..models.child_agent import ChildAgent
        from ..models.floor_control import FloorControl
        from ..models.greeting import Greeting
        from ..models.knowledge_document import KnowledgeDocument
        from ..models.knowledge_file_digest import KnowledgeFileDigest
        from ..models.knowledge_url_declaration import KnowledgeUrlDeclaration
        from ..models.left_out_connector import LeftOutConnector
        from ..models.resume_history import ResumeHistory
        from ..models.sandbox_options import SandboxOptions
        from ..models.session_video import SessionVideo
        from ..models.simulation_declaration import SimulationDeclaration
        from ..models.skill_request import SkillRequest
        from ..models.sync_agent_request_mcp_servers_item import (
            SyncAgentRequestMcpServersItem,
        )
        from ..models.sync_agent_request_plugin_events_item import (
            SyncAgentRequestPluginEventsItem,
        )
        from ..models.sync_agent_request_plugins_item_type_1 import (
            SyncAgentRequestPluginsItemType1,
        )
        from ..models.sync_agent_request_tags import SyncAgentRequestTags
        from ..models.tool_group import ToolGroup

        d = dict(src_dict)
        hash_ = d.pop("hash")

        name = d.pop("name")

        base_change = d.pop("base_change", UNSET)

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

        check_changes = d.pop("check_changes", UNSET)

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

        _knowledge = d.pop("knowledge", UNSET)
        knowledge: list[KnowledgeDocument] | Unset = UNSET
        if _knowledge is not UNSET:
            knowledge = []
            for knowledge_item_data in _knowledge:
                knowledge_item = KnowledgeDocument.from_dict(knowledge_item_data)

                knowledge.append(knowledge_item)

        _knowledge_urls = d.pop("knowledge_urls", UNSET)
        knowledge_urls: list[KnowledgeUrlDeclaration] | Unset = UNSET
        if _knowledge_urls is not UNSET:
            knowledge_urls = []
            for knowledge_urls_item_data in _knowledge_urls:
                knowledge_urls_item = KnowledgeUrlDeclaration.from_dict(
                    knowledge_urls_item_data
                )

                knowledge_urls.append(knowledge_urls_item)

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

        _mcp_servers = d.pop("mcp_servers", UNSET)
        mcp_servers: list[SyncAgentRequestMcpServersItem] | Unset = UNSET
        if _mcp_servers is not UNSET:
            mcp_servers = []
            for mcp_servers_item_data in _mcp_servers:
                mcp_servers_item = SyncAgentRequestMcpServersItem.from_dict(
                    mcp_servers_item_data
                )

                mcp_servers.append(mcp_servers_item)

        _mode = d.pop("mode", UNSET)
        mode: AgentMode | Unset
        if isinstance(_mode, Unset):
            mode = UNSET
        else:
            mode = AgentMode._decode(_mode)

        _plugin_events = d.pop("plugin_events", UNSET)
        plugin_events: list[SyncAgentRequestPluginEventsItem] | Unset = UNSET
        if _plugin_events is not UNSET:
            plugin_events = []
            for plugin_events_item_data in _plugin_events:
                plugin_events_item = SyncAgentRequestPluginEventsItem.from_dict(
                    plugin_events_item_data
                )

                plugin_events.append(plugin_events_item)

        _plugins = d.pop("plugins", UNSET)
        plugins: list[str | SyncAgentRequestPluginsItemType1] | Unset = UNSET
        if _plugins is not UNSET:
            plugins = []
            for plugins_item_data in _plugins:

                def _parse_plugins_item(
                    data: object,
                ) -> str | SyncAgentRequestPluginsItemType1:
                    try:
                        if not isinstance(data, dict):
                            raise TypeError()
                        plugins_item_type_1 = (
                            SyncAgentRequestPluginsItemType1.from_dict(data)
                        )

                        return plugins_item_type_1
                    except (TypeError, ValueError, AttributeError, KeyError):
                        pass
                    return cast(str | SyncAgentRequestPluginsItemType1, data)

                plugins_item = _parse_plugins_item(plugins_item_data)

                plugins.append(plugins_item)

        region = d.pop("region", UNSET)

        _resume_history = d.pop("resume_history", UNSET)
        resume_history: ResumeHistory | Unset
        if isinstance(_resume_history, Unset):
            resume_history = UNSET
        else:
            resume_history = ResumeHistory.from_dict(_resume_history)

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

        _simulations = d.pop("simulations", UNSET)
        simulations: list[SimulationDeclaration] | Unset = UNSET
        if _simulations is not UNSET:
            simulations = []
            for simulations_item_data in _simulations:
                simulations_item = SimulationDeclaration.from_dict(
                    simulations_item_data
                )

                simulations.append(simulations_item)

        _skills = d.pop("skills", UNSET)
        skills: list[SkillRequest] | Unset = UNSET
        if _skills is not UNSET:
            skills = []
            for skills_item_data in _skills:
                skills_item = SkillRequest.from_dict(skills_item_data)

                skills.append(skills_item)

        sts = d.pop("sts", UNSET)

        stt = d.pop("stt", UNSET)

        subagent = d.pop("subagent", UNSET)

        _tags = d.pop("tags", UNSET)
        tags: SyncAgentRequestTags | Unset
        if isinstance(_tags, Unset):
            tags = UNSET
        else:
            tags = SyncAgentRequestTags.from_dict(_tags)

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

        voice = d.pop("voice", UNSET)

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

        _prompt_cache_ttl = d.pop("prompt_cache_ttl", UNSET)
        prompt_cache_ttl: PromptCacheTtl | Unset
        if isinstance(_prompt_cache_ttl, Unset):
            prompt_cache_ttl = UNSET
        else:
            prompt_cache_ttl = PromptCacheTtl._decode(_prompt_cache_ttl)

        _knowledge_files = d.pop("knowledge_files", UNSET)
        knowledge_files: list[KnowledgeFileDigest] | Unset = UNSET
        if _knowledge_files is not UNSET:
            knowledge_files = []
            for knowledge_files_item_data in _knowledge_files:
                knowledge_files_item = KnowledgeFileDigest.from_dict(
                    knowledge_files_item_data
                )

                knowledge_files.append(knowledge_files_item)

        _routing_policy = d.pop("routing_policy", UNSET)
        routing_policy: RoutingPolicy | Unset
        if isinstance(_routing_policy, Unset):
            routing_policy = UNSET
        else:
            routing_policy = RoutingPolicy._decode(_routing_policy)

        _limits = d.pop("limits", UNSET)
        limits: AgentLimits | Unset
        if isinstance(_limits, Unset):
            limits = UNSET
        else:
            limits = AgentLimits.from_dict(_limits)

        sync_agent_request = cls(
            hash_=hash_,
            name=name,
            base_change=base_change,
            calls=calls,
            channels=channels,
            check_changes=check_changes,
            connectors=connectors,
            dispatch=dispatch,
            floor_control=floor_control,
            greeting=greeting,
            guardrail=guardrail,
            harness=harness,
            instructions=instructions,
            keyterms=keyterms,
            knowledge=knowledge,
            knowledge_urls=knowledge_urls,
            left_out_connectors=left_out_connectors,
            llm=llm,
            mcp_servers=mcp_servers,
            mode=mode,
            plugin_events=plugin_events,
            plugins=plugins,
            region=region,
            resume_history=resume_history,
            role=role,
            sandbox=sandbox,
            sandbox_options=sandbox_options,
            scheduling=scheduling,
            search=search,
            simulations=simulations,
            skills=skills,
            sts=sts,
            stt=stt,
            subagent=subagent,
            tags=tags,
            tools=tools,
            tts=tts,
            video=video,
            voice=voice,
            chat_channels=chat_channels,
            agents=agents,
            image=image,
            ui_instructions=ui_instructions,
            prompt_cache_ttl=prompt_cache_ttl,
            knowledge_files=knowledge_files,
            routing_policy=routing_policy,
            limits=limits,
        )

        sync_agent_request.additional_properties = d
        return sync_agent_request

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
