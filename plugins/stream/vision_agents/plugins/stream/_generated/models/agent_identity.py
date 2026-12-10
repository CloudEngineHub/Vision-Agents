from __future__ import annotations

from collections.abc import Mapping
from typing import Any, Self, TypeVar

from attrs import define as _attrs_define

from ..types import UNSET, Unset

T = TypeVar("T", bound="AgentIdentity")


@_attrs_define
class AgentIdentity:
    """The Stream Chat identity of the agent of an agent config.

    Attributes:
        agent_id (str | Unset): The agent ID of a new conversation, as the agent_id of a session. The router writes the
            replies of a text conversation as the Chat user with this ID. It must not start with !.
        user_id (str | Unset): The Stream user that the agent uses to join a call and write Chat messages, as the
            user_id of a session. It must have 128 or fewer letters, digits, _, . and -, and must not start with !.
        user_name (str | Unset): The display name of the user, as the user_name of a session. The router also gives this
            name to the Chat user of agent_id when it creates that user.
    """

    agent_id: str | Unset = UNSET
    user_id: str | Unset = UNSET
    user_name: str | Unset = UNSET

    def to_dict(self) -> dict[str, Any]:
        agent_id = self.agent_id

        user_id = self.user_id

        user_name = self.user_name

        field_dict: dict[str, Any] = {}

        field_dict.update({})
        if agent_id is not UNSET:
            field_dict["agent_id"] = agent_id
        if user_id is not UNSET:
            field_dict["user_id"] = user_id
        if user_name is not UNSET:
            field_dict["user_name"] = user_name

        return field_dict

    @classmethod
    def from_dict(cls, src_dict: Mapping[str, Any]) -> Self:
        d = dict(src_dict)
        agent_id = d.pop("agent_id", UNSET)

        user_id = d.pop("user_id", UNSET)

        user_name = d.pop("user_name", UNSET)

        agent_identity = cls(
            agent_id=agent_id,
            user_id=user_id,
            user_name=user_name,
        )

        return agent_identity
