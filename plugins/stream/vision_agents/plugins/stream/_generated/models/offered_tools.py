from __future__ import annotations

from collections.abc import Mapping
from typing import TYPE_CHECKING, Any, Self, TypeVar, cast

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..types import UNSET, Unset

if TYPE_CHECKING:
    from ..models.offered_tool import OfferedTool


T = TypeVar("T", bound="OfferedTools")


@_attrs_define
class OfferedTools:
    """The tools that the router sends to the model of a session.

    Attributes:
        tokens (int): The approximate number of tokens that all tools add to each request.
        tools (list[OfferedTool] | None): All tools, in the order that the model gets them.
        ungrouped_worker_tools (list[str] | Unset): The names of the tools of a connected worker that the model does not
            get, because no tool group of the agent has them. The list is from the time when the session opened. It is
            absent if the session does not run on this router now.
    """

    tokens: int
    tools: list[OfferedTool] | None
    ungrouped_worker_tools: list[str] | Unset = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        tokens = self.tokens

        tools: list[dict[str, Any]] | None
        if isinstance(self.tools, list):
            tools = []
            for tools_type_0_item_data in self.tools:
                tools_type_0_item = tools_type_0_item_data.to_dict()
                tools.append(tools_type_0_item)

        else:
            tools = self.tools

        ungrouped_worker_tools: list[str] | Unset = UNSET
        if not isinstance(self.ungrouped_worker_tools, Unset):
            ungrouped_worker_tools = self.ungrouped_worker_tools

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "tokens": tokens,
                "tools": tools,
            }
        )
        if ungrouped_worker_tools is not UNSET:
            field_dict["ungrouped_worker_tools"] = ungrouped_worker_tools

        return field_dict

    @classmethod
    def from_dict(cls, src_dict: Mapping[str, Any]) -> Self:
        from ..models.offered_tool import OfferedTool

        d = dict(src_dict)
        tokens = d.pop("tokens")

        def _parse_tools(data: object) -> list[OfferedTool] | None:
            if data is None:
                return data
            try:
                if not isinstance(data, list):
                    raise TypeError()
                tools_type_0 = []
                _tools_type_0 = data
                for tools_type_0_item_data in _tools_type_0:
                    tools_type_0_item = OfferedTool.from_dict(tools_type_0_item_data)

                    tools_type_0.append(tools_type_0_item)

                return tools_type_0
            except (TypeError, ValueError, AttributeError, KeyError):
                pass
            return cast(list[OfferedTool] | None, data)

        tools = _parse_tools(d.pop("tools"))

        ungrouped_worker_tools = cast(list[str], d.pop("ungrouped_worker_tools", UNSET))

        offered_tools = cls(
            tokens=tokens,
            tools=tools,
            ungrouped_worker_tools=ungrouped_worker_tools,
        )

        offered_tools.additional_properties = d
        return offered_tools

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
