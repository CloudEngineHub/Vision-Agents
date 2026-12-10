from __future__ import annotations

import datetime
from collections.abc import Mapping
from typing import TYPE_CHECKING, Any, Self, TypeVar, cast

from attrs import define as _attrs_define
from attrs import field as _attrs_field

if TYPE_CHECKING:
    from ..models.tool_stats import ToolStats


T = TypeVar("T", bound="AgentStats")


@_attrs_define
class AgentStats:
    """
    Attributes:
        peak_at (datetime.datetime | None): The time when the number of open sessions first reached the peak. It is null
            if no session was open in the window.
        peak_concurrent_sessions (int): The maximum number of sessions that were open at the same time. A session that
            is still open counts until now.
        tool_calls (ToolStats):
        tools (list[ToolStats]): One row for each tool. The tool with the most calls is first.
        avg_turns (float | None): The average number of turns of a session in the window. A turn is a reply that was not
            rewound. Delegated work that returns after its turn ended also counts. It is null if no session had a turn.
        sessions (int): The number of sessions with a turn in the window. The session_share of a tool is a share of this
            number.
    """

    peak_at: datetime.datetime | None
    peak_concurrent_sessions: int
    tool_calls: ToolStats
    tools: list[ToolStats]
    avg_turns: float | None
    sessions: int
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        peak_at: None | str
        if isinstance(self.peak_at, datetime.datetime):
            peak_at = self.peak_at.isoformat()
        else:
            peak_at = self.peak_at

        peak_concurrent_sessions = self.peak_concurrent_sessions

        tool_calls = self.tool_calls.to_dict()

        tools = []
        for tools_item_data in self.tools:
            tools_item = tools_item_data.to_dict()
            tools.append(tools_item)

        avg_turns: float | None
        avg_turns = self.avg_turns

        sessions = self.sessions

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "peak_at": peak_at,
                "peak_concurrent_sessions": peak_concurrent_sessions,
                "tool_calls": tool_calls,
                "tools": tools,
                "avg_turns": avg_turns,
                "sessions": sessions,
            }
        )

        return field_dict

    @classmethod
    def from_dict(cls, src_dict: Mapping[str, Any]) -> Self:
        from ..models.tool_stats import ToolStats

        d = dict(src_dict)

        def _parse_peak_at(data: object) -> datetime.datetime | None:
            if data is None:
                return data
            try:
                if not isinstance(data, str):
                    raise TypeError()
                peak_at_type_0 = datetime.datetime.fromisoformat(data)

                return peak_at_type_0
            except (TypeError, ValueError, AttributeError, KeyError):
                pass
            return cast(datetime.datetime | None, data)

        peak_at = _parse_peak_at(d.pop("peak_at"))

        peak_concurrent_sessions = d.pop("peak_concurrent_sessions")

        tool_calls = ToolStats.from_dict(d.pop("tool_calls"))

        tools = []
        _tools = d.pop("tools")
        for tools_item_data in _tools:
            tools_item = ToolStats.from_dict(tools_item_data)

            tools.append(tools_item)

        def _parse_avg_turns(data: object) -> float | None:
            if data is None:
                return data
            return cast(float | None, data)

        avg_turns = _parse_avg_turns(d.pop("avg_turns"))

        sessions = d.pop("sessions")

        agent_stats = cls(
            peak_at=peak_at,
            peak_concurrent_sessions=peak_concurrent_sessions,
            tool_calls=tool_calls,
            tools=tools,
            avg_turns=avg_turns,
            sessions=sessions,
        )

        agent_stats.additional_properties = d
        return agent_stats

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
