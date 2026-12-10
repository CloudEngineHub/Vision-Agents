from __future__ import annotations

from collections.abc import Mapping
from typing import Any, Self, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..types import UNSET, Unset

T = TypeVar("T", bound="ResumeHistory")


@_attrs_define
class ResumeHistory:
    """How the router gives a conversation back to the model when a session continues it.

    Attributes:
        include_tools (bool | Unset): If true, the model gets each reply with its recorded tool calls and results, so
            the agent does not run its tools again. A reply with no recorded calls comes back as text. Results come back as
            recorded: credentials are redacted, and a result above 8 KB is cut to its first 2048 characters. Above
            max_characters, the router replaces the oldest results with [result trimmed] before it removes turns. It does
            not remove the first message. By default, it is true for a session with tools on a thread channel, for example
            SMS, WhatsApp, iMessage or Slack, and false for other sessions. A false value overrides true from a broader
            level.
        max_characters (int | Unset): The maximum number of characters that the model gets, tool calls and results
            included, at about four characters for each token. The router sends and bills all of them with the first reply
            after the resume. A model with a cache caches them after that. Set it well below the context window of the
            model. Defaults to 60000.
        max_messages (int | Unset): The maximum number of turns that the model gets, newest first. Tool calls and
            results are not turns. Defaults to 100.
    """

    include_tools: bool | Unset = UNSET
    max_characters: int | Unset = UNSET
    max_messages: int | Unset = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        include_tools = self.include_tools

        max_characters = self.max_characters

        max_messages = self.max_messages

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({})
        if include_tools is not UNSET:
            field_dict["include_tools"] = include_tools
        if max_characters is not UNSET:
            field_dict["max_characters"] = max_characters
        if max_messages is not UNSET:
            field_dict["max_messages"] = max_messages

        return field_dict

    @classmethod
    def from_dict(cls, src_dict: Mapping[str, Any]) -> Self:
        d = dict(src_dict)
        include_tools = d.pop("include_tools", UNSET)

        max_characters = d.pop("max_characters", UNSET)

        max_messages = d.pop("max_messages", UNSET)

        resume_history = cls(
            include_tools=include_tools,
            max_characters=max_characters,
            max_messages=max_messages,
        )

        resume_history.additional_properties = d
        return resume_history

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
