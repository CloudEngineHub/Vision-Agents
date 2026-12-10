from __future__ import annotations

import datetime
from collections.abc import Mapping
from typing import TYPE_CHECKING, Any, Self, TypeVar, cast

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..models.call_direction import CallDirection
from ..models.session_mode import SessionMode
from ..types import UNSET, Unset

if TYPE_CHECKING:
    from ..models.call_tags import CallTags
    from ..models.call_usage import CallUsage


T = TypeVar("T", bound="Call")


@_attrs_define
class Call:
    """
    Attributes:
        agent_id (str): The agent ID of the session.
        call_id (str):
        direction (CallDirection):
        id (str):
        started_at (datetime.datetime):
        campaign_id (str | Unset):
        contact_id (str | Unset):
        ended_at (datetime.datetime | Unset): The time when the call ended. It is absent while the call runs.
        from_number (str | Unset):
        instructions (str | Unset): The instructions that the agent got on this call.
        llm (str | Unset): The LLM of the call, as a provider/model or a shortcut.
        llm_used (str | Unset): The provider and model of the LLM, after routing selects one. After a failover, it is
            the last model that the call used. Only getCall returns it.
        mode (SessionMode | Unset): How the session hears and speaks. With cascade, it uses a transcriber, an LLM and a
            voice. With native, it uses one speech-to-speech model. With text, the conversation is in text.
        review_notes (str | Unset):
        review_score (int | Unset): The review score of the call, from 1 to 5. A model gives it to the last call of a
            session, after the session ends.
        skills (list[str] | Unset): The names of the skills that the agent can use on this call. If the agent config has
            no skills, these are the built-in skills.
        sts (str | Unset): The speech-to-speech model of a native call, as a provider/model or a shortcut. It is absent
            for a call that uses stt, llm and tts.
        sts_used (str | Unset): The provider and model of the speech-to-speech model, after routing selects one. After a
            failover, it is the last model that the call used. Only getCall returns it.
        stt (str | Unset): The speech-to-text model of the call, as a provider/model or a shortcut.
        stt_used (str | Unset): The provider and model of the speech-to-text model, after routing selects one. After a
            failover, it is the last model that the call used. Only getCall returns it.
        subagent (str | Unset): The subagent of the call, as a provider/model or a shortcut. It is absent if the call
            had no subagent.
        subagent_used (str | Unset): The provider and model of the subagent, after routing selects one. Only getCall
            returns it.
        summary (str | Unset): A summary of the call. A model writes it for the last call of a session, after the
            session ends.
        tags (CallTags | Unset):
        to_number (str | Unset):
        tts (str | Unset): The text-to-speech model of the call, as a provider/model or a shortcut.
        tts_used (str | Unset): The provider and model of the text-to-speech model, after routing selects one. After a
            failover, it is the last model that the call used. Only getCall returns it.
        usage (CallUsage | Unset): The usage of all requests of a call, failed requests included. It is absent while the
            call runs.
        voice (str | Unset): The voice that the call requested. It is absent if the call used the default voice of the
            provider.
        voice_used (str | Unset): The voice that speaks on the call. Only getCall returns it, while the call runs.
        session_id (str | Unset): The ID of the session of the call. A session starts a new call each time voice starts
            or stops. It is absent if the session was deleted.
        region (str | Unset): The shard that stores the call. It is present on a listed call of a deployment with
            shards.
    """

    agent_id: str
    call_id: str
    direction: CallDirection
    id: str
    started_at: datetime.datetime
    campaign_id: str | Unset = UNSET
    contact_id: str | Unset = UNSET
    ended_at: datetime.datetime | Unset = UNSET
    from_number: str | Unset = UNSET
    instructions: str | Unset = UNSET
    llm: str | Unset = UNSET
    llm_used: str | Unset = UNSET
    mode: SessionMode | Unset = UNSET
    review_notes: str | Unset = UNSET
    review_score: int | Unset = UNSET
    skills: list[str] | Unset = UNSET
    sts: str | Unset = UNSET
    sts_used: str | Unset = UNSET
    stt: str | Unset = UNSET
    stt_used: str | Unset = UNSET
    subagent: str | Unset = UNSET
    subagent_used: str | Unset = UNSET
    summary: str | Unset = UNSET
    tags: CallTags | Unset = UNSET
    to_number: str | Unset = UNSET
    tts: str | Unset = UNSET
    tts_used: str | Unset = UNSET
    usage: CallUsage | Unset = UNSET
    voice: str | Unset = UNSET
    voice_used: str | Unset = UNSET
    session_id: str | Unset = UNSET
    region: str | Unset = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        agent_id = self.agent_id

        call_id = self.call_id

        direction = self.direction.value

        id = self.id

        started_at = self.started_at.isoformat()

        campaign_id = self.campaign_id

        contact_id = self.contact_id

        ended_at: str | Unset = UNSET
        if not isinstance(self.ended_at, Unset):
            ended_at = self.ended_at.isoformat()

        from_number = self.from_number

        instructions = self.instructions

        llm = self.llm

        llm_used = self.llm_used

        mode: str | Unset = UNSET
        if not isinstance(self.mode, Unset):
            mode = self.mode.value

        review_notes = self.review_notes

        review_score = self.review_score

        skills: list[str] | Unset = UNSET
        if not isinstance(self.skills, Unset):
            skills = self.skills

        sts = self.sts

        sts_used = self.sts_used

        stt = self.stt

        stt_used = self.stt_used

        subagent = self.subagent

        subagent_used = self.subagent_used

        summary = self.summary

        tags: dict[str, Any] | Unset = UNSET
        if not isinstance(self.tags, Unset):
            tags = self.tags.to_dict()

        to_number = self.to_number

        tts = self.tts

        tts_used = self.tts_used

        usage: dict[str, Any] | Unset = UNSET
        if not isinstance(self.usage, Unset):
            usage = self.usage.to_dict()

        voice = self.voice

        voice_used = self.voice_used

        session_id = self.session_id

        region = self.region

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "agent_id": agent_id,
                "call_id": call_id,
                "direction": direction,
                "id": id,
                "started_at": started_at,
            }
        )
        if campaign_id is not UNSET:
            field_dict["campaign_id"] = campaign_id
        if contact_id is not UNSET:
            field_dict["contact_id"] = contact_id
        if ended_at is not UNSET:
            field_dict["ended_at"] = ended_at
        if from_number is not UNSET:
            field_dict["from_number"] = from_number
        if instructions is not UNSET:
            field_dict["instructions"] = instructions
        if llm is not UNSET:
            field_dict["llm"] = llm
        if llm_used is not UNSET:
            field_dict["llm_used"] = llm_used
        if mode is not UNSET:
            field_dict["mode"] = mode
        if review_notes is not UNSET:
            field_dict["review_notes"] = review_notes
        if review_score is not UNSET:
            field_dict["review_score"] = review_score
        if skills is not UNSET:
            field_dict["skills"] = skills
        if sts is not UNSET:
            field_dict["sts"] = sts
        if sts_used is not UNSET:
            field_dict["sts_used"] = sts_used
        if stt is not UNSET:
            field_dict["stt"] = stt
        if stt_used is not UNSET:
            field_dict["stt_used"] = stt_used
        if subagent is not UNSET:
            field_dict["subagent"] = subagent
        if subagent_used is not UNSET:
            field_dict["subagent_used"] = subagent_used
        if summary is not UNSET:
            field_dict["summary"] = summary
        if tags is not UNSET:
            field_dict["tags"] = tags
        if to_number is not UNSET:
            field_dict["to_number"] = to_number
        if tts is not UNSET:
            field_dict["tts"] = tts
        if tts_used is not UNSET:
            field_dict["tts_used"] = tts_used
        if usage is not UNSET:
            field_dict["usage"] = usage
        if voice is not UNSET:
            field_dict["voice"] = voice
        if voice_used is not UNSET:
            field_dict["voice_used"] = voice_used
        if session_id is not UNSET:
            field_dict["session_id"] = session_id
        if region is not UNSET:
            field_dict["region"] = region

        return field_dict

    @classmethod
    def from_dict(cls, src_dict: Mapping[str, Any]) -> Self:
        from ..models.call_tags import CallTags
        from ..models.call_usage import CallUsage

        d = dict(src_dict)
        agent_id = d.pop("agent_id")

        call_id = d.pop("call_id")

        direction = CallDirection._decode(d.pop("direction"))

        id = d.pop("id")

        started_at = datetime.datetime.fromisoformat(d.pop("started_at"))

        campaign_id = d.pop("campaign_id", UNSET)

        contact_id = d.pop("contact_id", UNSET)

        _ended_at = d.pop("ended_at", UNSET)
        ended_at: datetime.datetime | Unset
        if isinstance(_ended_at, Unset):
            ended_at = UNSET
        else:
            ended_at = datetime.datetime.fromisoformat(_ended_at)

        from_number = d.pop("from_number", UNSET)

        instructions = d.pop("instructions", UNSET)

        llm = d.pop("llm", UNSET)

        llm_used = d.pop("llm_used", UNSET)

        _mode = d.pop("mode", UNSET)
        mode: SessionMode | Unset
        if isinstance(_mode, Unset):
            mode = UNSET
        else:
            mode = SessionMode._decode(_mode)

        review_notes = d.pop("review_notes", UNSET)

        review_score = d.pop("review_score", UNSET)

        skills = cast(list[str], d.pop("skills", UNSET))

        sts = d.pop("sts", UNSET)

        sts_used = d.pop("sts_used", UNSET)

        stt = d.pop("stt", UNSET)

        stt_used = d.pop("stt_used", UNSET)

        subagent = d.pop("subagent", UNSET)

        subagent_used = d.pop("subagent_used", UNSET)

        summary = d.pop("summary", UNSET)

        _tags = d.pop("tags", UNSET)
        tags: CallTags | Unset
        if isinstance(_tags, Unset):
            tags = UNSET
        else:
            tags = CallTags.from_dict(_tags)

        to_number = d.pop("to_number", UNSET)

        tts = d.pop("tts", UNSET)

        tts_used = d.pop("tts_used", UNSET)

        _usage = d.pop("usage", UNSET)
        usage: CallUsage | Unset
        if isinstance(_usage, Unset):
            usage = UNSET
        else:
            usage = CallUsage.from_dict(_usage)

        voice = d.pop("voice", UNSET)

        voice_used = d.pop("voice_used", UNSET)

        session_id = d.pop("session_id", UNSET)

        region = d.pop("region", UNSET)

        call = cls(
            agent_id=agent_id,
            call_id=call_id,
            direction=direction,
            id=id,
            started_at=started_at,
            campaign_id=campaign_id,
            contact_id=contact_id,
            ended_at=ended_at,
            from_number=from_number,
            instructions=instructions,
            llm=llm,
            llm_used=llm_used,
            mode=mode,
            review_notes=review_notes,
            review_score=review_score,
            skills=skills,
            sts=sts,
            sts_used=sts_used,
            stt=stt,
            stt_used=stt_used,
            subagent=subagent,
            subagent_used=subagent_used,
            summary=summary,
            tags=tags,
            to_number=to_number,
            tts=tts,
            tts_used=tts_used,
            usage=usage,
            voice=voice,
            voice_used=voice_used,
            session_id=session_id,
            region=region,
        )

        call.additional_properties = d
        return call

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
