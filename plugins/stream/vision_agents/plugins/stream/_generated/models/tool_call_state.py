from __future__ import annotations

import datetime
from collections.abc import Mapping
from typing import TYPE_CHECKING, Any, Self, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..models.tool_call_frame_type import ToolCallFrameType
from ..models.tool_call_status import ToolCallStatus
from ..types import UNSET, Unset

if TYPE_CHECKING:
    from ..models.tool_call_state_custom import ToolCallStateCustom


T = TypeVar("T", bound="ToolCallState")


@_attrs_define
class ToolCallState:
    """A frame with the state of a tool call. Every watcher gets tool_call.started one time, tool_call.progress for each
    change while the call runs or waits, and tool_call.finished one time. Each frame has the full state of the call, so
    a client needs only the last frame for each tool_call_id.

        Attributes:
            duration_ms (int): The time from started_at to this change, in milliseconds. On tool_call.finished, it is the
                duration of the call.
            started_at (datetime.datetime):
            status (ToolCallStatus): The status of the call. With in_progress, the call runs. With waiting, a person must
                approve the call. With success, the call ended and succeeded. With failed, the call ended and failed. With
                cancelled, the call ended without a result. A call that a person declines, or does not approve in time, is
                cancelled and has rejected_at.
            tool (str):
            tool_call_id (str): The ID of the call, as in tool_call, tool_started and tool_ran.
            turn_id (str):
            type_ (ToolCallFrameType): The kind of change. With tool_call.started, the frame is the first frame of the call.
                With tool_call.progress, the call runs or waits. With tool_call.finished, the frame is the last frame of the
                call.
            approved_at (datetime.datetime | Unset): The time when a person approved the call.
            error (str | Unset): The reason that the call failed, or the text that a declined call shows, for example "Not
                allowed in time".
            progress (str | Unset): The last progress text of the running call, for example "Searching for flights". It
                comes from a tool_update, from the pre_speech of the connector binding, or from the question that a person must
                answer before the call continues.
            rejected_at (datetime.datetime | Unset): The time when a person declined the call, or when the wait for approval
                ended.
            display_title (str | Unset): A short text that tells what the call does, for example "Checking the weather". It
                is the display_title of the tool, or "Searching the web" for the search of the router.
            custom (ToolCallStateCustom | Unset): The data from the last tool_update of the call, for example the content of
                a card under the message. Each update with custom replaces the data. The data stays after the call ends.
    """

    duration_ms: int
    started_at: datetime.datetime
    status: ToolCallStatus
    tool: str
    tool_call_id: str
    turn_id: str
    type_: ToolCallFrameType
    approved_at: datetime.datetime | Unset = UNSET
    error: str | Unset = UNSET
    progress: str | Unset = UNSET
    rejected_at: datetime.datetime | Unset = UNSET
    display_title: str | Unset = UNSET
    custom: ToolCallStateCustom | Unset = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        duration_ms = self.duration_ms

        started_at = self.started_at.isoformat()

        status = self.status.value

        tool = self.tool

        tool_call_id = self.tool_call_id

        turn_id = self.turn_id

        type_ = self.type_.value

        approved_at: str | Unset = UNSET
        if not isinstance(self.approved_at, Unset):
            approved_at = self.approved_at.isoformat()

        error = self.error

        progress = self.progress

        rejected_at: str | Unset = UNSET
        if not isinstance(self.rejected_at, Unset):
            rejected_at = self.rejected_at.isoformat()

        display_title = self.display_title

        custom: dict[str, Any] | Unset = UNSET
        if not isinstance(self.custom, Unset):
            custom = self.custom.to_dict()

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "duration_ms": duration_ms,
                "started_at": started_at,
                "status": status,
                "tool": tool,
                "tool_call_id": tool_call_id,
                "turn_id": turn_id,
                "type": type_,
            }
        )
        if approved_at is not UNSET:
            field_dict["approved_at"] = approved_at
        if error is not UNSET:
            field_dict["error"] = error
        if progress is not UNSET:
            field_dict["progress"] = progress
        if rejected_at is not UNSET:
            field_dict["rejected_at"] = rejected_at
        if display_title is not UNSET:
            field_dict["display_title"] = display_title
        if custom is not UNSET:
            field_dict["custom"] = custom

        return field_dict

    @classmethod
    def from_dict(cls, src_dict: Mapping[str, Any]) -> Self:
        from ..models.tool_call_state_custom import ToolCallStateCustom

        d = dict(src_dict)
        duration_ms = d.pop("duration_ms")

        started_at = datetime.datetime.fromisoformat(d.pop("started_at"))

        status = ToolCallStatus._decode(d.pop("status"))

        tool = d.pop("tool")

        tool_call_id = d.pop("tool_call_id")

        turn_id = d.pop("turn_id")

        type_ = ToolCallFrameType._decode(d.pop("type"))

        _approved_at = d.pop("approved_at", UNSET)
        approved_at: datetime.datetime | Unset
        if isinstance(_approved_at, Unset):
            approved_at = UNSET
        else:
            approved_at = datetime.datetime.fromisoformat(_approved_at)

        error = d.pop("error", UNSET)

        progress = d.pop("progress", UNSET)

        _rejected_at = d.pop("rejected_at", UNSET)
        rejected_at: datetime.datetime | Unset
        if isinstance(_rejected_at, Unset):
            rejected_at = UNSET
        else:
            rejected_at = datetime.datetime.fromisoformat(_rejected_at)

        display_title = d.pop("display_title", UNSET)

        _custom = d.pop("custom", UNSET)
        custom: ToolCallStateCustom | Unset
        if isinstance(_custom, Unset):
            custom = UNSET
        else:
            custom = ToolCallStateCustom.from_dict(_custom)

        tool_call_state = cls(
            duration_ms=duration_ms,
            started_at=started_at,
            status=status,
            tool=tool,
            tool_call_id=tool_call_id,
            turn_id=turn_id,
            type_=type_,
            approved_at=approved_at,
            error=error,
            progress=progress,
            rejected_at=rejected_at,
            display_title=display_title,
            custom=custom,
        )

        tool_call_state.additional_properties = d
        return tool_call_state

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
