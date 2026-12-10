from __future__ import annotations

from collections.abc import Mapping
from typing import Any, Self, TypeVar, cast

from attrs import define as _attrs_define
from attrs import field as _attrs_field

T = TypeVar("T", bound="ToolStats")


@_attrs_define
class ToolStats:
    """
    Attributes:
        avg_ms (float | None): The average time from the start of a call to its result, in milliseconds. It is null if
            no call has a time.
        avg_tokens (float): The average size of the arguments and the result of a call, in tokens. The size is an
            estimate.
        calls (int):
        failed (int): The number of calls that ended with an error.
        p99_ms (float | None):
        tool (str):
        avg_turns_before_use (float | None): The average number of turns of a session before its first call of the tool.
            The value 0 is a call on the first turn. It is null on the row of all tools.
        definition_tokens (int | None): The size of the full definition of the tool in each turn that has it, in tokens:
            the name, the description and the schema. The size is an estimate. It is null if no call recorded it.
        loading (str): How the model got the tool in the latest call: full, summary or deferred. It is empty if no call
            recorded it, for example for old calls and built-in tools.
        session_share (float | None): The share of the sessions of the window that called the tool, from 0 to 1. It is
            null if no session had a turn.
        sessions (int): The number of sessions that called the tool at least once.
        summary_tokens (int | None): The size of the definition as a summary, in tokens. It is null if loading is not
            summary.
    """

    avg_ms: float | None
    avg_tokens: float
    calls: int
    failed: int
    p99_ms: float | None
    tool: str
    avg_turns_before_use: float | None
    definition_tokens: int | None
    loading: str
    session_share: float | None
    sessions: int
    summary_tokens: int | None
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        avg_ms: float | None
        avg_ms = self.avg_ms

        avg_tokens = self.avg_tokens

        calls = self.calls

        failed = self.failed

        p99_ms: float | None
        p99_ms = self.p99_ms

        tool = self.tool

        avg_turns_before_use: float | None
        avg_turns_before_use = self.avg_turns_before_use

        definition_tokens: int | None
        definition_tokens = self.definition_tokens

        loading = self.loading

        session_share: float | None
        session_share = self.session_share

        sessions = self.sessions

        summary_tokens: int | None
        summary_tokens = self.summary_tokens

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "avg_ms": avg_ms,
                "avg_tokens": avg_tokens,
                "calls": calls,
                "failed": failed,
                "p99_ms": p99_ms,
                "tool": tool,
                "avg_turns_before_use": avg_turns_before_use,
                "definition_tokens": definition_tokens,
                "loading": loading,
                "session_share": session_share,
                "sessions": sessions,
                "summary_tokens": summary_tokens,
            }
        )

        return field_dict

    @classmethod
    def from_dict(cls, src_dict: Mapping[str, Any]) -> Self:
        d = dict(src_dict)

        def _parse_avg_ms(data: object) -> float | None:
            if data is None:
                return data
            return cast(float | None, data)

        avg_ms = _parse_avg_ms(d.pop("avg_ms"))

        avg_tokens = d.pop("avg_tokens")

        calls = d.pop("calls")

        failed = d.pop("failed")

        def _parse_p99_ms(data: object) -> float | None:
            if data is None:
                return data
            return cast(float | None, data)

        p99_ms = _parse_p99_ms(d.pop("p99_ms"))

        tool = d.pop("tool")

        def _parse_avg_turns_before_use(data: object) -> float | None:
            if data is None:
                return data
            return cast(float | None, data)

        avg_turns_before_use = _parse_avg_turns_before_use(
            d.pop("avg_turns_before_use")
        )

        def _parse_definition_tokens(data: object) -> int | None:
            if data is None:
                return data
            return cast(int | None, data)

        definition_tokens = _parse_definition_tokens(d.pop("definition_tokens"))

        loading = d.pop("loading")

        def _parse_session_share(data: object) -> float | None:
            if data is None:
                return data
            return cast(float | None, data)

        session_share = _parse_session_share(d.pop("session_share"))

        sessions = d.pop("sessions")

        def _parse_summary_tokens(data: object) -> int | None:
            if data is None:
                return data
            return cast(int | None, data)

        summary_tokens = _parse_summary_tokens(d.pop("summary_tokens"))

        tool_stats = cls(
            avg_ms=avg_ms,
            avg_tokens=avg_tokens,
            calls=calls,
            failed=failed,
            p99_ms=p99_ms,
            tool=tool,
            avg_turns_before_use=avg_turns_before_use,
            definition_tokens=definition_tokens,
            loading=loading,
            session_share=session_share,
            sessions=sessions,
            summary_tokens=summary_tokens,
        )

        tool_stats.additional_properties = d
        return tool_stats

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
