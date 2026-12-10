from __future__ import annotations

import datetime
from collections.abc import Mapping
from typing import Any, Self, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..types import UNSET, Unset

T = TypeVar("T", bound="UserMemory")


@_attrs_define
class UserMemory:
    """
    Attributes:
        created_at (datetime.datetime): When it was learned.
        id (str): The memory store's id for it.
        text (str): The fact as the memory store keeps it, usually a rewrite of what was said rather than the words
            themselves.
        updated_at (datetime.datetime): When the memory store last rewrote it, as it does when a later conversation
            corrects it.
        user_id (str): Who it is about: the memory user id of the session that learned it.
        agent_id (str | Unset): The agent config that learned it, or the agent id of a session that named no config.
        session_id (str | Unset): The session it was learned in. Absent for one the memory store keeps under no session,
            such as a guest's memory moved to the account that claimed it.
    """

    created_at: datetime.datetime
    id: str
    text: str
    updated_at: datetime.datetime
    user_id: str
    agent_id: str | Unset = UNSET
    session_id: str | Unset = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        created_at = self.created_at.isoformat()

        id = self.id

        text = self.text

        updated_at = self.updated_at.isoformat()

        user_id = self.user_id

        agent_id = self.agent_id

        session_id = self.session_id

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "created_at": created_at,
                "id": id,
                "text": text,
                "updated_at": updated_at,
                "user_id": user_id,
            }
        )
        if agent_id is not UNSET:
            field_dict["agent_id"] = agent_id
        if session_id is not UNSET:
            field_dict["session_id"] = session_id

        return field_dict

    @classmethod
    def from_dict(cls, src_dict: Mapping[str, Any]) -> Self:
        d = dict(src_dict)
        created_at = datetime.datetime.fromisoformat(d.pop("created_at"))

        id = d.pop("id")

        text = d.pop("text")

        updated_at = datetime.datetime.fromisoformat(d.pop("updated_at"))

        user_id = d.pop("user_id")

        agent_id = d.pop("agent_id", UNSET)

        session_id = d.pop("session_id", UNSET)

        user_memory = cls(
            created_at=created_at,
            id=id,
            text=text,
            updated_at=updated_at,
            user_id=user_id,
            agent_id=agent_id,
            session_id=session_id,
        )

        user_memory.additional_properties = d
        return user_memory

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
