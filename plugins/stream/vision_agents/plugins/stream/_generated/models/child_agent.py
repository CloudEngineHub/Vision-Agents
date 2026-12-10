from __future__ import annotations

from collections.abc import Mapping
from typing import Any, Self, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..types import UNSET, Unset

T = TypeVar("T", bound="ChildAgent")


@_attrs_define
class ChildAgent:
    """A text agent of the same app that a text agent can give work to. Its model gets it as a tool.

    Attributes:
        config (str): The agent config that gets the work, by name or ID. It must be a text agent of the same app. The
            router stores its name.
        tool (str): The tool name that the model uses to call the agent. The tool names in agents must be unique.
        description (str | Unset): The description of the agent for the model. The model uses it to decide when to call
            the agent.
        timeout_ms (int | Unset): The maximum duration of one call, in milliseconds. Defaults to 120000. A call cannot
            continue after the end of the run that made it. If the call times out or the agent fails, the model gets a
            failed tool call and the run continues.
        max_tool_rounds (int | Unset): The maximum number of tool rounds after the agent gets its input. After them, the
            agent gets no tools and must answer. All tool calls of one reply are one round. Defaults to 8. The value 0 means
            8. With a negative value, the agent always gets tools.
    """

    config: str
    tool: str
    description: str | Unset = UNSET
    timeout_ms: int | Unset = UNSET
    max_tool_rounds: int | Unset = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        config = self.config

        tool = self.tool

        description = self.description

        timeout_ms = self.timeout_ms

        max_tool_rounds = self.max_tool_rounds

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "config": config,
                "tool": tool,
            }
        )
        if description is not UNSET:
            field_dict["description"] = description
        if timeout_ms is not UNSET:
            field_dict["timeout_ms"] = timeout_ms
        if max_tool_rounds is not UNSET:
            field_dict["max_tool_rounds"] = max_tool_rounds

        return field_dict

    @classmethod
    def from_dict(cls, src_dict: Mapping[str, Any]) -> Self:
        d = dict(src_dict)
        config = d.pop("config")

        tool = d.pop("tool")

        description = d.pop("description", UNSET)

        timeout_ms = d.pop("timeout_ms", UNSET)

        max_tool_rounds = d.pop("max_tool_rounds", UNSET)

        child_agent = cls(
            config=config,
            tool=tool,
            description=description,
            timeout_ms=timeout_ms,
            max_tool_rounds=max_tool_rounds,
        )

        child_agent.additional_properties = d
        return child_agent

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
