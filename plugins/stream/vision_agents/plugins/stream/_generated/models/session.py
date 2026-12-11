from __future__ import annotations

import datetime
from collections.abc import Mapping
from typing import TYPE_CHECKING, Any, Self, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..models.session_end_fault import SessionEndFault
from ..models.session_end_reason import SessionEndReason
from ..models.session_end_stage import SessionEndStage
from ..models.session_modality import SessionModality
from ..models.session_mode import SessionMode
from ..models.session_state import SessionState
from ..types import UNSET, Unset

if TYPE_CHECKING:
    from ..models.call_usage import CallUsage
    from ..models.model_overwrites import ModelOverwrites
    from ..models.session_call_outcome import SessionCallOutcome
    from ..models.session_custom import SessionCustom
    from ..models.session_video import SessionVideo


T = TypeVar("T", bound="Session")


@_attrs_define
class Session:
    """
    Attributes:
        agent_id (str):
        call_id (str): The ID of the call while voice runs. It is the session ID, unless the request set call. It is
            empty while the conversation is in text.
        call_type (str):
        created_at (datetime.datetime):
        id (str):
        modality (SessionModality): How the user takes part in the session. With text, the conversation is in text. With
            voice, it is on a call. With video, the agent receives video of the user. The value only goes from text or voice
            to video.
        state (SessionState): Whether the session still runs.
        user_id (str): The user ID that the agent used to join the call. This user does not own the session.
        agent (str | Unset): The name of the agent config that the session started from. It does not change when the
            config gets a new name.
        call_outcome (SessionCallOutcome | Unset): How the call that the router placed for a session ended.
        closed_at (datetime.datetime | Unset): The time when the session ended. It is absent while the session runs.
        config_id (str | Unset): The ID of the agent config of the session. It is absent for a session with no config.
        context_truncated (bool | Unset): If true, the model context does not contain the older history.
        conversation_id (str | Unset): The Stream Chat channel of the conversation, for text and speech. It is empty for
            an incognito session.
        custom (SessionCustom | Unset):
        description (str | Unset):
        end_fault (SessionEndFault | Unset): The party that caused the end of a session. With none, the agent or the app
            ended it. With caller, the person on the call caused the end. With router, the router caused the end. With
            vendor, a model vendor caused the end. With carrier, the phone carrier caused the end. With customer_config, the
            configuration or the key of the app caused the end. With customer_credit, the credit or the spend limits of the
            organization caused the end.
        end_reason (SessionEndReason | Unset): The reason why the session ended. Each reason has a fault and a stage:
            agent_hangup, the agent hung up (fault none, stage conversation); transferred, the agent handed the caller to a
            person (fault none, stage conversation); hangup, the caller left (fault caller, stage conversation); alone, only
            the agent was connected to the call for too long (fault caller, stage conversation); max_duration, the voice
            session reached its maximum duration (fault none, stage conversation); idle, the voice session was idle for too
            long (fault caller, stage conversation); start, nobody joined the phone call in time (fault carrier, stage
            ringing); unanswered, the call placed was never answered (fault caller, stage ringing); voicemail, an answering
            machine picked up the call placed, and the agent left its message or hung up (fault none, stage ringing);
            closed, the session was closed through the API, or replaced by a newer one (fault none, stage conversation);
            shutdown, the router ended the session as it shut down (fault router, stage conversation); agent_failed, the
            agent left the call or answered no turn for a failure of the router's own (fault router, stage conversation);
            model_failed, a model vendor failed: the agent left the call or answered no turn (fault vendor, stage
            conversation); model_config_refused, the model failed on the customer's own key or model, or refused a setting,
            and the agent answered no turn (fault customer_config, stage conversation); model_no_credit, the credit or spend
            limits refused the model's work, and the agent answered no turn (fault customer_credit, stage conversation).
        end_stage (SessionEndStage | Unset): The stage of a session when it ended. With ringing, no person was on the
            line of the phone call yet. With conversation, the session was open.
        forked_from (str | Unset): The ID of the session that this session continues from. It is absent for a new
            session.
        incognito (bool | Unset): If true, the router records nothing about the session.
        instructions (str | Unset): The instructions of the agent: the instructions of the session or of its config.
            Only a server-side caller gets it.
        last_response_at (datetime.datetime | Unset): The time of the last answer of the agent. Use it to sort
            conversations by recent use.
        llm (str | Unset): The provider and model of the LLM, after routing selects one.
        mode (SessionMode | Unset): How the session hears and speaks. With cascade, it uses a transcriber, an LLM and a
            voice. With native, it uses one speech-to-speech model. With text, the conversation is in text.
        model_overwrites (ModelOverwrites | Unset): Model settings of one session. They replace the settings of the
            agent config.
        project_id (str | Unset):
        review_notes (str | Unset): The reasons for the review score. Only a server-side caller gets it.
        review_score (int | Unset): The review score of the conversation, from 1 to 5. The router writes it a few
            seconds after the conversation ends. Only a server-side caller gets it.
        sts (str | Unset): The provider and model of a speech-to-speech conversation, after routing selects one.
        stt (str | Unset): The provider and model of the transcriber, after the agent first hears a person.
        subagent (str | Unset): The provider and model of the subagent.
        summary (str | Unset): A summary of the conversation from a model. The router writes it a few seconds after the
            conversation ends. A session with no speech has no summary. Only a server-side caller gets it.
        text (bool | Unset): If true, the conversation is in text, with no call.
        title (str | Unset):
        tts (str | Unset): The provider and model of the speech.
        usage (CallUsage | Unset): The usage of all requests of a call, failed requests included. It is absent while the
            call runs.
        video (SessionVideo | Unset):
        voice (str | Unset): The voice ID of the provider. If the session set no voice, it is the default voice of the
            provider.
        team (str | Unset): The team that the usage of the session counts against. It is the team of the token. If the
            token has no team, it is the team of the request. If the request has no team, it is the team tag of the agent
            config. It is absent if the session counts against no team.
        pinned_at (datetime.datetime | Unset): The time when the session was pinned. It is absent if the session is not
            pinned.
        region (str | Unset): The shard that stores the session and its logs. It is present on a listed session of a
            deployment with shards.
        max_duration_seconds (int | Unset): The maximum duration of a voice call on this session in seconds, or 0 for
            unlimited. It is absent on a text-only session when neither the session nor its agent config set one.
    """

    agent_id: str
    call_id: str
    call_type: str
    created_at: datetime.datetime
    id: str
    modality: SessionModality
    state: SessionState
    user_id: str
    agent: str | Unset = UNSET
    call_outcome: SessionCallOutcome | Unset = UNSET
    closed_at: datetime.datetime | Unset = UNSET
    config_id: str | Unset = UNSET
    context_truncated: bool | Unset = UNSET
    conversation_id: str | Unset = UNSET
    custom: SessionCustom | Unset = UNSET
    description: str | Unset = UNSET
    end_fault: SessionEndFault | Unset = UNSET
    end_reason: SessionEndReason | Unset = UNSET
    end_stage: SessionEndStage | Unset = UNSET
    forked_from: str | Unset = UNSET
    incognito: bool | Unset = UNSET
    instructions: str | Unset = UNSET
    last_response_at: datetime.datetime | Unset = UNSET
    llm: str | Unset = UNSET
    mode: SessionMode | Unset = UNSET
    model_overwrites: ModelOverwrites | Unset = UNSET
    project_id: str | Unset = UNSET
    review_notes: str | Unset = UNSET
    review_score: int | Unset = UNSET
    sts: str | Unset = UNSET
    stt: str | Unset = UNSET
    subagent: str | Unset = UNSET
    summary: str | Unset = UNSET
    text: bool | Unset = UNSET
    title: str | Unset = UNSET
    tts: str | Unset = UNSET
    usage: CallUsage | Unset = UNSET
    video: SessionVideo | Unset = UNSET
    voice: str | Unset = UNSET
    team: str | Unset = UNSET
    pinned_at: datetime.datetime | Unset = UNSET
    region: str | Unset = UNSET
    max_duration_seconds: int | Unset = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        agent_id = self.agent_id

        call_id = self.call_id

        call_type = self.call_type

        created_at = self.created_at.isoformat()

        id = self.id

        modality = self.modality.value

        state = self.state.value

        user_id = self.user_id

        agent = self.agent

        call_outcome: dict[str, Any] | Unset = UNSET
        if not isinstance(self.call_outcome, Unset):
            call_outcome = self.call_outcome.to_dict()

        closed_at: str | Unset = UNSET
        if not isinstance(self.closed_at, Unset):
            closed_at = self.closed_at.isoformat()

        config_id = self.config_id

        context_truncated = self.context_truncated

        conversation_id = self.conversation_id

        custom: dict[str, Any] | Unset = UNSET
        if not isinstance(self.custom, Unset):
            custom = self.custom.to_dict()

        description = self.description

        end_fault: str | Unset = UNSET
        if not isinstance(self.end_fault, Unset):
            end_fault = self.end_fault.value

        end_reason: str | Unset = UNSET
        if not isinstance(self.end_reason, Unset):
            end_reason = self.end_reason.value

        end_stage: str | Unset = UNSET
        if not isinstance(self.end_stage, Unset):
            end_stage = self.end_stage.value

        forked_from = self.forked_from

        incognito = self.incognito

        instructions = self.instructions

        last_response_at: str | Unset = UNSET
        if not isinstance(self.last_response_at, Unset):
            last_response_at = self.last_response_at.isoformat()

        llm = self.llm

        mode: str | Unset = UNSET
        if not isinstance(self.mode, Unset):
            mode = self.mode.value

        model_overwrites: dict[str, Any] | Unset = UNSET
        if not isinstance(self.model_overwrites, Unset):
            model_overwrites = self.model_overwrites.to_dict()

        project_id = self.project_id

        review_notes = self.review_notes

        review_score = self.review_score

        sts = self.sts

        stt = self.stt

        subagent = self.subagent

        summary = self.summary

        text = self.text

        title = self.title

        tts = self.tts

        usage: dict[str, Any] | Unset = UNSET
        if not isinstance(self.usage, Unset):
            usage = self.usage.to_dict()

        video: dict[str, Any] | Unset = UNSET
        if not isinstance(self.video, Unset):
            video = self.video.to_dict()

        voice = self.voice

        team = self.team

        pinned_at: str | Unset = UNSET
        if not isinstance(self.pinned_at, Unset):
            pinned_at = self.pinned_at.isoformat()

        region = self.region

        max_duration_seconds = self.max_duration_seconds

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "agent_id": agent_id,
                "call_id": call_id,
                "call_type": call_type,
                "created_at": created_at,
                "id": id,
                "modality": modality,
                "state": state,
                "user_id": user_id,
            }
        )
        if agent is not UNSET:
            field_dict["agent"] = agent
        if call_outcome is not UNSET:
            field_dict["call_outcome"] = call_outcome
        if closed_at is not UNSET:
            field_dict["closed_at"] = closed_at
        if config_id is not UNSET:
            field_dict["config_id"] = config_id
        if context_truncated is not UNSET:
            field_dict["context_truncated"] = context_truncated
        if conversation_id is not UNSET:
            field_dict["conversation_id"] = conversation_id
        if custom is not UNSET:
            field_dict["custom"] = custom
        if description is not UNSET:
            field_dict["description"] = description
        if end_fault is not UNSET:
            field_dict["end_fault"] = end_fault
        if end_reason is not UNSET:
            field_dict["end_reason"] = end_reason
        if end_stage is not UNSET:
            field_dict["end_stage"] = end_stage
        if forked_from is not UNSET:
            field_dict["forked_from"] = forked_from
        if incognito is not UNSET:
            field_dict["incognito"] = incognito
        if instructions is not UNSET:
            field_dict["instructions"] = instructions
        if last_response_at is not UNSET:
            field_dict["last_response_at"] = last_response_at
        if llm is not UNSET:
            field_dict["llm"] = llm
        if mode is not UNSET:
            field_dict["mode"] = mode
        if model_overwrites is not UNSET:
            field_dict["model_overwrites"] = model_overwrites
        if project_id is not UNSET:
            field_dict["project_id"] = project_id
        if review_notes is not UNSET:
            field_dict["review_notes"] = review_notes
        if review_score is not UNSET:
            field_dict["review_score"] = review_score
        if sts is not UNSET:
            field_dict["sts"] = sts
        if stt is not UNSET:
            field_dict["stt"] = stt
        if subagent is not UNSET:
            field_dict["subagent"] = subagent
        if summary is not UNSET:
            field_dict["summary"] = summary
        if text is not UNSET:
            field_dict["text"] = text
        if title is not UNSET:
            field_dict["title"] = title
        if tts is not UNSET:
            field_dict["tts"] = tts
        if usage is not UNSET:
            field_dict["usage"] = usage
        if video is not UNSET:
            field_dict["video"] = video
        if voice is not UNSET:
            field_dict["voice"] = voice
        if team is not UNSET:
            field_dict["team"] = team
        if pinned_at is not UNSET:
            field_dict["pinned_at"] = pinned_at
        if region is not UNSET:
            field_dict["region"] = region
        if max_duration_seconds is not UNSET:
            field_dict["max_duration_seconds"] = max_duration_seconds

        return field_dict

    @classmethod
    def from_dict(cls, src_dict: Mapping[str, Any]) -> Self:
        from ..models.call_usage import CallUsage
        from ..models.model_overwrites import ModelOverwrites
        from ..models.session_call_outcome import SessionCallOutcome
        from ..models.session_custom import SessionCustom
        from ..models.session_video import SessionVideo

        d = dict(src_dict)
        agent_id = d.pop("agent_id")

        call_id = d.pop("call_id")

        call_type = d.pop("call_type")

        created_at = datetime.datetime.fromisoformat(d.pop("created_at"))

        id = d.pop("id")

        modality = SessionModality._decode(d.pop("modality"))

        state = SessionState._decode(d.pop("state"))

        user_id = d.pop("user_id")

        agent = d.pop("agent", UNSET)

        _call_outcome = d.pop("call_outcome", UNSET)
        call_outcome: SessionCallOutcome | Unset
        if isinstance(_call_outcome, Unset):
            call_outcome = UNSET
        else:
            call_outcome = SessionCallOutcome.from_dict(_call_outcome)

        _closed_at = d.pop("closed_at", UNSET)
        closed_at: datetime.datetime | Unset
        if isinstance(_closed_at, Unset):
            closed_at = UNSET
        else:
            closed_at = datetime.datetime.fromisoformat(_closed_at)

        config_id = d.pop("config_id", UNSET)

        context_truncated = d.pop("context_truncated", UNSET)

        conversation_id = d.pop("conversation_id", UNSET)

        _custom = d.pop("custom", UNSET)
        custom: SessionCustom | Unset
        if isinstance(_custom, Unset):
            custom = UNSET
        else:
            custom = SessionCustom.from_dict(_custom)

        description = d.pop("description", UNSET)

        _end_fault = d.pop("end_fault", UNSET)
        end_fault: SessionEndFault | Unset
        if isinstance(_end_fault, Unset):
            end_fault = UNSET
        else:
            end_fault = SessionEndFault._decode(_end_fault)

        _end_reason = d.pop("end_reason", UNSET)
        end_reason: SessionEndReason | Unset
        if isinstance(_end_reason, Unset):
            end_reason = UNSET
        else:
            end_reason = SessionEndReason._decode(_end_reason)

        _end_stage = d.pop("end_stage", UNSET)
        end_stage: SessionEndStage | Unset
        if isinstance(_end_stage, Unset):
            end_stage = UNSET
        else:
            end_stage = SessionEndStage._decode(_end_stage)

        forked_from = d.pop("forked_from", UNSET)

        incognito = d.pop("incognito", UNSET)

        instructions = d.pop("instructions", UNSET)

        _last_response_at = d.pop("last_response_at", UNSET)
        last_response_at: datetime.datetime | Unset
        if isinstance(_last_response_at, Unset):
            last_response_at = UNSET
        else:
            last_response_at = datetime.datetime.fromisoformat(_last_response_at)

        llm = d.pop("llm", UNSET)

        _mode = d.pop("mode", UNSET)
        mode: SessionMode | Unset
        if isinstance(_mode, Unset):
            mode = UNSET
        else:
            mode = SessionMode._decode(_mode)

        _model_overwrites = d.pop("model_overwrites", UNSET)
        model_overwrites: ModelOverwrites | Unset
        if isinstance(_model_overwrites, Unset):
            model_overwrites = UNSET
        else:
            model_overwrites = ModelOverwrites.from_dict(_model_overwrites)

        project_id = d.pop("project_id", UNSET)

        review_notes = d.pop("review_notes", UNSET)

        review_score = d.pop("review_score", UNSET)

        sts = d.pop("sts", UNSET)

        stt = d.pop("stt", UNSET)

        subagent = d.pop("subagent", UNSET)

        summary = d.pop("summary", UNSET)

        text = d.pop("text", UNSET)

        title = d.pop("title", UNSET)

        tts = d.pop("tts", UNSET)

        _usage = d.pop("usage", UNSET)
        usage: CallUsage | Unset
        if isinstance(_usage, Unset):
            usage = UNSET
        else:
            usage = CallUsage.from_dict(_usage)

        _video = d.pop("video", UNSET)
        video: SessionVideo | Unset
        if isinstance(_video, Unset):
            video = UNSET
        else:
            video = SessionVideo.from_dict(_video)

        voice = d.pop("voice", UNSET)

        team = d.pop("team", UNSET)

        _pinned_at = d.pop("pinned_at", UNSET)
        pinned_at: datetime.datetime | Unset
        if isinstance(_pinned_at, Unset):
            pinned_at = UNSET
        else:
            pinned_at = datetime.datetime.fromisoformat(_pinned_at)

        region = d.pop("region", UNSET)

        max_duration_seconds = d.pop("max_duration_seconds", UNSET)

        session = cls(
            agent_id=agent_id,
            call_id=call_id,
            call_type=call_type,
            created_at=created_at,
            id=id,
            modality=modality,
            state=state,
            user_id=user_id,
            agent=agent,
            call_outcome=call_outcome,
            closed_at=closed_at,
            config_id=config_id,
            context_truncated=context_truncated,
            conversation_id=conversation_id,
            custom=custom,
            description=description,
            end_fault=end_fault,
            end_reason=end_reason,
            end_stage=end_stage,
            forked_from=forked_from,
            incognito=incognito,
            instructions=instructions,
            last_response_at=last_response_at,
            llm=llm,
            mode=mode,
            model_overwrites=model_overwrites,
            project_id=project_id,
            review_notes=review_notes,
            review_score=review_score,
            sts=sts,
            stt=stt,
            subagent=subagent,
            summary=summary,
            text=text,
            title=title,
            tts=tts,
            usage=usage,
            video=video,
            voice=voice,
            team=team,
            pinned_at=pinned_at,
            region=region,
            max_duration_seconds=max_duration_seconds,
        )

        session.additional_properties = d
        return session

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
