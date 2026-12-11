from __future__ import annotations

from collections.abc import Mapping
from typing import TYPE_CHECKING, Any, Self, TypeVar, cast

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..types import UNSET, Unset

if TYPE_CHECKING:
    from ..models.create_session_request_custom import CreateSessionRequestCustom
    from ..models.create_session_request_tags import CreateSessionRequestTags
    from ..models.floor_control import FloorControl
    from ..models.greeting import Greeting
    from ..models.history_message import HistoryMessage
    from ..models.model_overwrites import ModelOverwrites
    from ..models.resume_history import ResumeHistory
    from ..models.session_call import SessionCall
    from ..models.session_connector_binding import SessionConnectorBinding
    from ..models.session_memory import SessionMemory
    from ..models.session_phone import SessionPhone
    from ..models.session_tool import SessionTool
    from ..models.session_video import SessionVideo


T = TypeVar("T", bound="CreateSessionRequest")


@_attrs_define
class CreateSessionRequest:
    """
    Attributes:
        agent (str | Unset): The name of the agent config to start from. It must be the name of one of your agent
            configs. You cannot set both agent and config_id.
        agent_id (str | Unset): The ID that groups the transcripts and statistics of the agent. Only a server-side
            caller can set it. By default, the router uses the agent_id of the agent config. Without one, a voice session of
            a server-side caller uses the call ID. Other sessions get a new ID.
        backchannel (bool | Unset): If true, the agent makes short sounds of agreement while a participant speaks.
            Default: False.
        call (SessionCall | Unset): An existing Stream call, by its type and ID.
        config_id (str | Unset): The ID of the agent config to start from. The other fields of this request replace the
            values of the config. You cannot set both config_id and agent.
        connector_bindings (list[SessionConnectorBinding] | Unset): The connections for the session connector bindings
            of the agent config. Each connection must be a connection of the verified caller to the connector of the
            binding. By default, a binding uses the only connection of the caller to its connector.
        context_truncated (bool | Unset): If true, the model context does not contain the older history.
        custom (CreateSessionRequestCustom | Unset): Your own data about the session. The router stores it and does not
            read it. You can query sessions by it.
        description (str | Unset): A long note about the conversation. A session search looks in it and in the title.
        floor_control (FloorControl | Unset): The model that controls the floor of an agent, and the maximum wait after
            the caller stops. With an empty object, the router uses its default rules. In an update, if you do not set it or
            set it to null, the stored value does not change. Any other value replaces the whole stored value.
        greeting (Greeting | Unset): The first words of the agent when it joins, before a person speaks.
        history (list[HistoryMessage] | Unset): The previous messages of a conversation that your backend stores, oldest
            first. The model gets them before the first response. The router does not record them. The messages must have
            60000 characters of text or fewer in total. Only a server-side caller can set it.
        id (str | Unset): The ID of the session. It must have only the letters A-Z and a-z, digits, "-" and "_", and 64
            characters or fewer. It must not be the ID of an earlier session. The router stores a UUID in lowercase. By
            default, the router makes a UUIDv7.
        incognito (bool | Unset): If true, the router records nothing about the session: no session record, turns,
            transcript or Stream Chat channel. You cannot fork the session. You cannot get it after it ends. Default: False.
        instructions (str | Unset): Instructions for the agent in this session only. They replace the instructions of
            the agent config. By default, the agent uses the instructions of the config. Only a server-side caller can set
            them.
        keyterms (list[str] | Unset): Words of your business that the transcriber can get wrong. The list must have 100
            items or fewer. A provider with no vocabulary support ignores them.
        languages (list[str] | Unset): Language hints for all modalities.
        llm (str | Unset): The LLM, as provider/model or a capability shortcut. Only a server-side caller can set it. By
            default, the session uses the llm of the agent config, or llm-fast if there is no config.
        max_tokens (int | Unset): The maximum number of tokens in one response of the model. Only a server-side caller
            can set it.
        max_tool_rounds (int | Unset): The maximum number of tool rounds after the last user message. After them, the
            model gets no tools and must answer. With a negative number, the router never removes the tools. Only a server-
            side caller can set it. Defaults to 8. The value 0 means 8.
        memory (SessionMemory | Unset): The memory settings of a session.
        min_confidence (float | Unset): The minimum confidence of the transcript for the agent to answer. Below it, the
            agent asks what the user meant.
        model_overwrites (ModelOverwrites | Unset): Model settings of one session. They replace the settings of the
            agent config.
        navigating (bool | Unset): If true, the agent placed the call. The agent waits until a recording ends and
            answers phone menus. Default: False.
        phone (SessionPhone | Unset): The phone number of a session. With it, the agent can transfer the call.
        project_id (str | Unset): The project of the conversation. From a server-side caller, the router also adds it as
            the cost tag "project", unless tags or the agent config set that tag.
        resume_history (ResumeHistory | Unset): How the router gives a conversation back to the model when a session
            continues it.
        return_url (str | Unset): The page of your app that the browser returns to after a login or a consent that the
            chat requires. The browser gets connection_id and status in the query. By default, the browser goes back to the
            dashboard. The URL must follow the rules of return_url of createAuthorization.
        search (str | Unset): The model for web search, or none for no search tool. Only a server-side caller can set
            it. By default, the session uses the search of the agent config, or search-fast if there is no config.
        start_voice (bool | Unset): If true, voice starts when the session opens, as with startSessionVoice. The
            operation returns when the agent is on the call. If you set call, start_voice must be true. Default: False.
        sts (str | Unset): The speech-to-speech model. When voice starts, this model hears and speaks, and the session
            uses no stt, llm or tts. Only a server-side caller can set it. By default, the session uses the sts of the agent
            config.
        stt (str | Unset): The speech-to-text model. Only a server-side caller can set it. By default, the session uses
            the stt of the agent config, or en-low-latency if there is no config.
        tags (CreateSessionRequestTags | Unset): Cost labels that the router adds to each request of the session. The
            router merges them with the tags of the agent config. For a key in both, the router uses the value of the
            session. Only a server-side caller can set it.
        timezone (str | Unset): The IANA time zone of the end user, for example Europe/Amsterdam. The agent uses it for
            dates in this session. If the user is not anonymous and the session is not incognito, the router also stores it
            as the time zone of the user. It must be a valid IANA time zone.
        title (str | Unset): The title of the conversation. A person reads it in a list. The router can replace it with
            a title from the conversation of a persistent session. The model does not get it.
        tool_timeout_ms (int | Unset): The maximum wait of the model for the result of a tool that the caller or a
            worker runs, in milliseconds. The timeout_ms of a tool replaces it for that tool. Defaults to 30000. The value 0
            means 30000.
        tools (list[SessionTool] | Unset):
        tts (str | Unset): The text-to-speech model. Only a server-side caller can set it. By default, the session uses
            the tts of the agent config, or en-low-latency if there is no config.
        user_id (str | Unset): The user ID that the agent uses to join the call. This user does not own the session.
            Only a server-side caller can set it. By default, the router uses the user ID of the agent config, or vision-
            agent.
        user_name (str | Unset): The name of the agent on the call and in Chat messages. Only a server-side caller can
            set it. By default, the router uses the user name of the agent config, or Vision Agent.
        video (SessionVideo | Unset):
        voice (str | Unset): The voice of the agent: the voice ID of a provider, or the ID or name of one of your own
            voices. Add the prefix "custom:" to use only your own voices. A speech-to-speech session uses the voice name of
            the vendor, for example marin at OpenAI. Only a server-side caller can set it.
        team (str | Unset): The team that the router counts the usage of the session under. The spend limits of the team
            apply. It must have only letters, digits, _, . and -. If the token has a team, the value must be that team. Only
            a server-side caller can set it. By default, the session uses the team of the token, or the team tag of the
            agent config.
        ui (bool | Unset): If true, the model gets the ui_instructions of the agent config after the instructions. The
            value false does not remove UI blocks that the model writes. A continued session and a fork use the same value.
            Defaults to true.
        max_duration_seconds (int | Unset): The maximum duration of a voice call on this session in seconds before the
            router ends it automatically. It replaces limits.max_duration_seconds of the agent config. Only a server-side
            caller can set it. By default, the session uses the limit of the config (1800 seconds). The value 0 means
            unlimited.
    """

    agent: str | Unset = UNSET
    agent_id: str | Unset = UNSET
    backchannel: bool | Unset = False
    call: SessionCall | Unset = UNSET
    config_id: str | Unset = UNSET
    connector_bindings: list[SessionConnectorBinding] | Unset = UNSET
    context_truncated: bool | Unset = UNSET
    custom: CreateSessionRequestCustom | Unset = UNSET
    description: str | Unset = UNSET
    floor_control: FloorControl | Unset = UNSET
    greeting: Greeting | Unset = UNSET
    history: list[HistoryMessage] | Unset = UNSET
    id: str | Unset = UNSET
    incognito: bool | Unset = False
    instructions: str | Unset = UNSET
    keyterms: list[str] | Unset = UNSET
    languages: list[str] | Unset = UNSET
    llm: str | Unset = UNSET
    max_tokens: int | Unset = UNSET
    max_tool_rounds: int | Unset = UNSET
    memory: SessionMemory | Unset = UNSET
    min_confidence: float | Unset = UNSET
    model_overwrites: ModelOverwrites | Unset = UNSET
    navigating: bool | Unset = False
    phone: SessionPhone | Unset = UNSET
    project_id: str | Unset = UNSET
    resume_history: ResumeHistory | Unset = UNSET
    return_url: str | Unset = UNSET
    search: str | Unset = UNSET
    start_voice: bool | Unset = False
    sts: str | Unset = UNSET
    stt: str | Unset = UNSET
    tags: CreateSessionRequestTags | Unset = UNSET
    timezone: str | Unset = UNSET
    title: str | Unset = UNSET
    tool_timeout_ms: int | Unset = UNSET
    tools: list[SessionTool] | Unset = UNSET
    tts: str | Unset = UNSET
    user_id: str | Unset = UNSET
    user_name: str | Unset = UNSET
    video: SessionVideo | Unset = UNSET
    voice: str | Unset = UNSET
    team: str | Unset = UNSET
    ui: bool | Unset = UNSET
    max_duration_seconds: int | Unset = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        agent = self.agent

        agent_id = self.agent_id

        backchannel = self.backchannel

        call: dict[str, Any] | Unset = UNSET
        if not isinstance(self.call, Unset):
            call = self.call.to_dict()

        config_id = self.config_id

        connector_bindings: list[dict[str, Any]] | Unset = UNSET
        if not isinstance(self.connector_bindings, Unset):
            connector_bindings = []
            for connector_bindings_item_data in self.connector_bindings:
                connector_bindings_item = connector_bindings_item_data.to_dict()
                connector_bindings.append(connector_bindings_item)

        context_truncated = self.context_truncated

        custom: dict[str, Any] | Unset = UNSET
        if not isinstance(self.custom, Unset):
            custom = self.custom.to_dict()

        description = self.description

        floor_control: dict[str, Any] | Unset = UNSET
        if not isinstance(self.floor_control, Unset):
            floor_control = self.floor_control.to_dict()

        greeting: dict[str, Any] | Unset = UNSET
        if not isinstance(self.greeting, Unset):
            greeting = self.greeting.to_dict()

        history: list[dict[str, Any]] | Unset = UNSET
        if not isinstance(self.history, Unset):
            history = []
            for history_item_data in self.history:
                history_item = history_item_data.to_dict()
                history.append(history_item)

        id = self.id

        incognito = self.incognito

        instructions = self.instructions

        keyterms: list[str] | Unset = UNSET
        if not isinstance(self.keyterms, Unset):
            keyterms = self.keyterms

        languages: list[str] | Unset = UNSET
        if not isinstance(self.languages, Unset):
            languages = self.languages

        llm = self.llm

        max_tokens = self.max_tokens

        max_tool_rounds = self.max_tool_rounds

        memory: dict[str, Any] | Unset = UNSET
        if not isinstance(self.memory, Unset):
            memory = self.memory.to_dict()

        min_confidence = self.min_confidence

        model_overwrites: dict[str, Any] | Unset = UNSET
        if not isinstance(self.model_overwrites, Unset):
            model_overwrites = self.model_overwrites.to_dict()

        navigating = self.navigating

        phone: dict[str, Any] | Unset = UNSET
        if not isinstance(self.phone, Unset):
            phone = self.phone.to_dict()

        project_id = self.project_id

        resume_history: dict[str, Any] | Unset = UNSET
        if not isinstance(self.resume_history, Unset):
            resume_history = self.resume_history.to_dict()

        return_url = self.return_url

        search = self.search

        start_voice = self.start_voice

        sts = self.sts

        stt = self.stt

        tags: dict[str, Any] | Unset = UNSET
        if not isinstance(self.tags, Unset):
            tags = self.tags.to_dict()

        timezone = self.timezone

        title = self.title

        tool_timeout_ms = self.tool_timeout_ms

        tools: list[dict[str, Any]] | Unset = UNSET
        if not isinstance(self.tools, Unset):
            tools = []
            for tools_item_data in self.tools:
                tools_item = tools_item_data.to_dict()
                tools.append(tools_item)

        tts = self.tts

        user_id = self.user_id

        user_name = self.user_name

        video: dict[str, Any] | Unset = UNSET
        if not isinstance(self.video, Unset):
            video = self.video.to_dict()

        voice = self.voice

        team = self.team

        ui = self.ui

        max_duration_seconds = self.max_duration_seconds

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({})
        if agent is not UNSET:
            field_dict["agent"] = agent
        if agent_id is not UNSET:
            field_dict["agent_id"] = agent_id
        if backchannel is not UNSET:
            field_dict["backchannel"] = backchannel
        if call is not UNSET:
            field_dict["call"] = call
        if config_id is not UNSET:
            field_dict["config_id"] = config_id
        if connector_bindings is not UNSET:
            field_dict["connector_bindings"] = connector_bindings
        if context_truncated is not UNSET:
            field_dict["context_truncated"] = context_truncated
        if custom is not UNSET:
            field_dict["custom"] = custom
        if description is not UNSET:
            field_dict["description"] = description
        if floor_control is not UNSET:
            field_dict["floor_control"] = floor_control
        if greeting is not UNSET:
            field_dict["greeting"] = greeting
        if history is not UNSET:
            field_dict["history"] = history
        if id is not UNSET:
            field_dict["id"] = id
        if incognito is not UNSET:
            field_dict["incognito"] = incognito
        if instructions is not UNSET:
            field_dict["instructions"] = instructions
        if keyterms is not UNSET:
            field_dict["keyterms"] = keyterms
        if languages is not UNSET:
            field_dict["languages"] = languages
        if llm is not UNSET:
            field_dict["llm"] = llm
        if max_tokens is not UNSET:
            field_dict["max_tokens"] = max_tokens
        if max_tool_rounds is not UNSET:
            field_dict["max_tool_rounds"] = max_tool_rounds
        if memory is not UNSET:
            field_dict["memory"] = memory
        if min_confidence is not UNSET:
            field_dict["min_confidence"] = min_confidence
        if model_overwrites is not UNSET:
            field_dict["model_overwrites"] = model_overwrites
        if navigating is not UNSET:
            field_dict["navigating"] = navigating
        if phone is not UNSET:
            field_dict["phone"] = phone
        if project_id is not UNSET:
            field_dict["project_id"] = project_id
        if resume_history is not UNSET:
            field_dict["resume_history"] = resume_history
        if return_url is not UNSET:
            field_dict["return_url"] = return_url
        if search is not UNSET:
            field_dict["search"] = search
        if start_voice is not UNSET:
            field_dict["start_voice"] = start_voice
        if sts is not UNSET:
            field_dict["sts"] = sts
        if stt is not UNSET:
            field_dict["stt"] = stt
        if tags is not UNSET:
            field_dict["tags"] = tags
        if timezone is not UNSET:
            field_dict["timezone"] = timezone
        if title is not UNSET:
            field_dict["title"] = title
        if tool_timeout_ms is not UNSET:
            field_dict["tool_timeout_ms"] = tool_timeout_ms
        if tools is not UNSET:
            field_dict["tools"] = tools
        if tts is not UNSET:
            field_dict["tts"] = tts
        if user_id is not UNSET:
            field_dict["user_id"] = user_id
        if user_name is not UNSET:
            field_dict["user_name"] = user_name
        if video is not UNSET:
            field_dict["video"] = video
        if voice is not UNSET:
            field_dict["voice"] = voice
        if team is not UNSET:
            field_dict["team"] = team
        if ui is not UNSET:
            field_dict["ui"] = ui
        if max_duration_seconds is not UNSET:
            field_dict["max_duration_seconds"] = max_duration_seconds

        return field_dict

    @classmethod
    def from_dict(cls, src_dict: Mapping[str, Any]) -> Self:
        from ..models.create_session_request_custom import CreateSessionRequestCustom
        from ..models.create_session_request_tags import CreateSessionRequestTags
        from ..models.floor_control import FloorControl
        from ..models.greeting import Greeting
        from ..models.history_message import HistoryMessage
        from ..models.model_overwrites import ModelOverwrites
        from ..models.resume_history import ResumeHistory
        from ..models.session_call import SessionCall
        from ..models.session_connector_binding import SessionConnectorBinding
        from ..models.session_memory import SessionMemory
        from ..models.session_phone import SessionPhone
        from ..models.session_tool import SessionTool
        from ..models.session_video import SessionVideo

        d = dict(src_dict)
        agent = d.pop("agent", UNSET)

        agent_id = d.pop("agent_id", UNSET)

        backchannel = d.pop("backchannel", UNSET)

        _call = d.pop("call", UNSET)
        call: SessionCall | Unset
        if isinstance(_call, Unset):
            call = UNSET
        else:
            call = SessionCall.from_dict(_call)

        config_id = d.pop("config_id", UNSET)

        _connector_bindings = d.pop("connector_bindings", UNSET)
        connector_bindings: list[SessionConnectorBinding] | Unset = UNSET
        if _connector_bindings is not UNSET:
            connector_bindings = []
            for connector_bindings_item_data in _connector_bindings:
                connector_bindings_item = SessionConnectorBinding.from_dict(
                    connector_bindings_item_data
                )

                connector_bindings.append(connector_bindings_item)

        context_truncated = d.pop("context_truncated", UNSET)

        _custom = d.pop("custom", UNSET)
        custom: CreateSessionRequestCustom | Unset
        if isinstance(_custom, Unset):
            custom = UNSET
        else:
            custom = CreateSessionRequestCustom.from_dict(_custom)

        description = d.pop("description", UNSET)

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

        _history = d.pop("history", UNSET)
        history: list[HistoryMessage] | Unset = UNSET
        if _history is not UNSET:
            history = []
            for history_item_data in _history:
                history_item = HistoryMessage.from_dict(history_item_data)

                history.append(history_item)

        id = d.pop("id", UNSET)

        incognito = d.pop("incognito", UNSET)

        instructions = d.pop("instructions", UNSET)

        keyterms = cast(list[str], d.pop("keyterms", UNSET))

        languages = cast(list[str], d.pop("languages", UNSET))

        llm = d.pop("llm", UNSET)

        max_tokens = d.pop("max_tokens", UNSET)

        max_tool_rounds = d.pop("max_tool_rounds", UNSET)

        _memory = d.pop("memory", UNSET)
        memory: SessionMemory | Unset
        if isinstance(_memory, Unset):
            memory = UNSET
        else:
            memory = SessionMemory.from_dict(_memory)

        min_confidence = d.pop("min_confidence", UNSET)

        _model_overwrites = d.pop("model_overwrites", UNSET)
        model_overwrites: ModelOverwrites | Unset
        if isinstance(_model_overwrites, Unset):
            model_overwrites = UNSET
        else:
            model_overwrites = ModelOverwrites.from_dict(_model_overwrites)

        navigating = d.pop("navigating", UNSET)

        _phone = d.pop("phone", UNSET)
        phone: SessionPhone | Unset
        if isinstance(_phone, Unset):
            phone = UNSET
        else:
            phone = SessionPhone.from_dict(_phone)

        project_id = d.pop("project_id", UNSET)

        _resume_history = d.pop("resume_history", UNSET)
        resume_history: ResumeHistory | Unset
        if isinstance(_resume_history, Unset):
            resume_history = UNSET
        else:
            resume_history = ResumeHistory.from_dict(_resume_history)

        return_url = d.pop("return_url", UNSET)

        search = d.pop("search", UNSET)

        start_voice = d.pop("start_voice", UNSET)

        sts = d.pop("sts", UNSET)

        stt = d.pop("stt", UNSET)

        _tags = d.pop("tags", UNSET)
        tags: CreateSessionRequestTags | Unset
        if isinstance(_tags, Unset):
            tags = UNSET
        else:
            tags = CreateSessionRequestTags.from_dict(_tags)

        timezone = d.pop("timezone", UNSET)

        title = d.pop("title", UNSET)

        tool_timeout_ms = d.pop("tool_timeout_ms", UNSET)

        _tools = d.pop("tools", UNSET)
        tools: list[SessionTool] | Unset = UNSET
        if _tools is not UNSET:
            tools = []
            for tools_item_data in _tools:
                tools_item = SessionTool.from_dict(tools_item_data)

                tools.append(tools_item)

        tts = d.pop("tts", UNSET)

        user_id = d.pop("user_id", UNSET)

        user_name = d.pop("user_name", UNSET)

        _video = d.pop("video", UNSET)
        video: SessionVideo | Unset
        if isinstance(_video, Unset):
            video = UNSET
        else:
            video = SessionVideo.from_dict(_video)

        voice = d.pop("voice", UNSET)

        team = d.pop("team", UNSET)

        ui = d.pop("ui", UNSET)

        max_duration_seconds = d.pop("max_duration_seconds", UNSET)

        create_session_request = cls(
            agent=agent,
            agent_id=agent_id,
            backchannel=backchannel,
            call=call,
            config_id=config_id,
            connector_bindings=connector_bindings,
            context_truncated=context_truncated,
            custom=custom,
            description=description,
            floor_control=floor_control,
            greeting=greeting,
            history=history,
            id=id,
            incognito=incognito,
            instructions=instructions,
            keyterms=keyterms,
            languages=languages,
            llm=llm,
            max_tokens=max_tokens,
            max_tool_rounds=max_tool_rounds,
            memory=memory,
            min_confidence=min_confidence,
            model_overwrites=model_overwrites,
            navigating=navigating,
            phone=phone,
            project_id=project_id,
            resume_history=resume_history,
            return_url=return_url,
            search=search,
            start_voice=start_voice,
            sts=sts,
            stt=stt,
            tags=tags,
            timezone=timezone,
            title=title,
            tool_timeout_ms=tool_timeout_ms,
            tools=tools,
            tts=tts,
            user_id=user_id,
            user_name=user_name,
            video=video,
            voice=voice,
            team=team,
            ui=ui,
            max_duration_seconds=max_duration_seconds,
        )

        create_session_request.additional_properties = d
        return create_session_request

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
