from __future__ import annotations

from collections.abc import Mapping
from typing import Any, Self, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..models.tool_approval_command_type import ToolApprovalCommandType
from ..types import UNSET, Unset

T = TypeVar("T", bound="ToolApprovalCommand")


@_attrs_define
class ToolApprovalCommand:
    """The answer of a person to a tool call that waits for approval. For a call of a durable command, the router records
    the answer, and the call still needs a tool_result. For a connector call whose binding sets require_approval, the
    router sends the call only if allowed is true.

        Attributes:
            allowed (bool):
            request_id (str):
            tool_call_id (str):
            type_ (ToolApprovalCommandType):
            summary (str | Unset): A short text for a declined call, for example "Location not shared".
            turn_id (str | Unset): The ID of the turn of the call. For a call of a durable command, you must set it.
    """

    allowed: bool
    request_id: str
    tool_call_id: str
    type_: ToolApprovalCommandType
    summary: str | Unset = UNSET
    turn_id: str | Unset = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        allowed = self.allowed

        request_id = self.request_id

        tool_call_id = self.tool_call_id

        type_ = self.type_.value

        summary = self.summary

        turn_id = self.turn_id

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "allowed": allowed,
                "request_id": request_id,
                "tool_call_id": tool_call_id,
                "type": type_,
            }
        )
        if summary is not UNSET:
            field_dict["summary"] = summary
        if turn_id is not UNSET:
            field_dict["turn_id"] = turn_id

        return field_dict

    @classmethod
    def from_dict(cls, src_dict: Mapping[str, Any]) -> Self:
        d = dict(src_dict)
        allowed = d.pop("allowed")

        request_id = d.pop("request_id")

        tool_call_id = d.pop("tool_call_id")

        type_ = ToolApprovalCommandType._decode(d.pop("type"))

        summary = d.pop("summary", UNSET)

        turn_id = d.pop("turn_id", UNSET)

        tool_approval_command = cls(
            allowed=allowed,
            request_id=request_id,
            tool_call_id=tool_call_id,
            type_=type_,
            summary=summary,
            turn_id=turn_id,
        )

        tool_approval_command.additional_properties = d
        return tool_approval_command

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
