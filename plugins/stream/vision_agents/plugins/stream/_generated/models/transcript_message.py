from __future__ import annotations

import datetime
from collections.abc import Mapping
from typing import Any, Self, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..models.transcript_message_purpose import TranscriptMessagePurpose
from ..types import UNSET, Unset

T = TypeVar("T", bound="TranscriptMessage")


@_attrs_define
class TranscriptMessage:
    """
    Attributes:
        created_at (datetime.datetime):
        id (str): The ID of the stored message. For words that the router heard from a participant, it is the line_id of
            the hearing and heard frames of the session. For other messages, it is the ID from Stream Chat.
        speaker (str): The user ID of the speaker. For the agent, it is the user ID of the agent.
        text (str):
        agent (bool | Unset): If true, the agent said the message.
        generating (bool | Unset): If true, the message is not complete: a reply that streams now, or words that a
            participant says now. The text is the text that the message had when the router first stored it. The remaining
            text arrives in the live frames of the session.
        interrupted (bool | Unset): If true, the reply stopped before its end, because the caller talked over it or its
            voice failed. The text is the full planned reply. The caller heard some or none of it.
        name (str | Unset): The display name of the speaker, if the speaker has one.
        purpose (TranscriptMessagePurpose | Unset): The reason for a message that the agent said with no request. With
            greeting, it is the greeting of the call. With checkin, it is a check on a caller who is quiet. With update, it
            is an update on work that runs now. It is absent for an answer.
        turn_id (str | Unset): The turn of the reply, with the same ID as in the response frames of the session.
    """

    created_at: datetime.datetime
    id: str
    speaker: str
    text: str
    agent: bool | Unset = UNSET
    generating: bool | Unset = UNSET
    interrupted: bool | Unset = UNSET
    name: str | Unset = UNSET
    purpose: TranscriptMessagePurpose | Unset = UNSET
    turn_id: str | Unset = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        created_at = self.created_at.isoformat()

        id = self.id

        speaker = self.speaker

        text = self.text

        agent = self.agent

        generating = self.generating

        interrupted = self.interrupted

        name = self.name

        purpose: str | Unset = UNSET
        if not isinstance(self.purpose, Unset):
            purpose = self.purpose.value

        turn_id = self.turn_id

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "created_at": created_at,
                "id": id,
                "speaker": speaker,
                "text": text,
            }
        )
        if agent is not UNSET:
            field_dict["agent"] = agent
        if generating is not UNSET:
            field_dict["generating"] = generating
        if interrupted is not UNSET:
            field_dict["interrupted"] = interrupted
        if name is not UNSET:
            field_dict["name"] = name
        if purpose is not UNSET:
            field_dict["purpose"] = purpose
        if turn_id is not UNSET:
            field_dict["turn_id"] = turn_id

        return field_dict

    @classmethod
    def from_dict(cls, src_dict: Mapping[str, Any]) -> Self:
        d = dict(src_dict)
        created_at = datetime.datetime.fromisoformat(d.pop("created_at"))

        id = d.pop("id")

        speaker = d.pop("speaker")

        text = d.pop("text")

        agent = d.pop("agent", UNSET)

        generating = d.pop("generating", UNSET)

        interrupted = d.pop("interrupted", UNSET)

        name = d.pop("name", UNSET)

        _purpose = d.pop("purpose", UNSET)
        purpose: TranscriptMessagePurpose | Unset
        if isinstance(_purpose, Unset):
            purpose = UNSET
        else:
            purpose = TranscriptMessagePurpose._decode(_purpose)

        turn_id = d.pop("turn_id", UNSET)

        transcript_message = cls(
            created_at=created_at,
            id=id,
            speaker=speaker,
            text=text,
            agent=agent,
            generating=generating,
            interrupted=interrupted,
            name=name,
            purpose=purpose,
            turn_id=turn_id,
        )

        transcript_message.additional_properties = d
        return transcript_message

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
