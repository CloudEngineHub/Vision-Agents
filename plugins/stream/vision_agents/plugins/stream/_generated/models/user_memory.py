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
        created_at (datetime.datetime): The time when the memory was learned.
        id (str): The ID of the memory in the memory store.
        text (str): The text of the fact in the memory store. The memory store usually writes the fact in its own words.
        updated_at (datetime.datetime): The time of the last change to the memory in the memory store. For example, the
            memory store changes a memory when a later conversation corrects the fact.
        user_id (str): The memory user ID that the memory is about.
        agent_id (str | Unset): The ID of the agent config of the session where the memory was learned.
        session_id (str | Unset): The ID of the session where the memory was learned. It is absent if the memory has no
            session in the memory store.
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
