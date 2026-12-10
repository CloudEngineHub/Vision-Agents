from __future__ import annotations

from collections.abc import Mapping
from typing import Any, Self, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..types import UNSET, Unset

T = TypeVar("T", bound="SessionToolApproval")


@_attrs_define
class SessionToolApproval:
    """The approval question that a person must answer before each call of the tool runs. In a persistent conversation, the
    ai_tool_call attachment of the call opens as awaiting_approval for the person whose command it answers. Every
    channel member can read the question. The caller sends the answer with tool_approval on the events socket. After a
    decline, the router shows the call as cancelled. The caller must still send tool_result for the call. On a voice
    call, the agent asks the question, with each {argument} filled in from the call, and the model gets
    confirm_tool_call. The router sends the call, with approved true, only if the person says yes within 15 seconds
    after the question ends. The timeout of the tool starts then.

        Attributes:
            title (str): The question, for example "Share your location?". In a tool definition of an agent config, it must
                not be blank. In a session tool, a blank title asks with the name of the tool.
            allow_title (str | Unset): The label of the button that approves the call.
            decline_title (str | Unset): The label of the button that declines the call.
            message (str | Unset): The data that the tool shares, or the action that the tool does, if the person approves
                the call, for example "Only your city is shared."
            reason_argument (str | Unset): The name of a string argument where the model gives the reason for the call. The
                approval shows the first 160 characters of it as the reason. Every channel member can read it, also for a server
                tool.
    """

    title: str
    allow_title: str | Unset = UNSET
    decline_title: str | Unset = UNSET
    message: str | Unset = UNSET
    reason_argument: str | Unset = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        title = self.title

        allow_title = self.allow_title

        decline_title = self.decline_title

        message = self.message

        reason_argument = self.reason_argument

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "title": title,
            }
        )
        if allow_title is not UNSET:
            field_dict["allow_title"] = allow_title
        if decline_title is not UNSET:
            field_dict["decline_title"] = decline_title
        if message is not UNSET:
            field_dict["message"] = message
        if reason_argument is not UNSET:
            field_dict["reason_argument"] = reason_argument

        return field_dict

    @classmethod
    def from_dict(cls, src_dict: Mapping[str, Any]) -> Self:
        d = dict(src_dict)
        title = d.pop("title")

        allow_title = d.pop("allow_title", UNSET)

        decline_title = d.pop("decline_title", UNSET)

        message = d.pop("message", UNSET)

        reason_argument = d.pop("reason_argument", UNSET)

        session_tool_approval = cls(
            title=title,
            allow_title=allow_title,
            decline_title=decline_title,
            message=message,
            reason_argument=reason_argument,
        )

        session_tool_approval.additional_properties = d
        return session_tool_approval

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
