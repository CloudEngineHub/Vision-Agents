from __future__ import annotations

from collections.abc import Mapping
from typing import TYPE_CHECKING, Any, Self, TypeVar

from attrs import define as _attrs_define

if TYPE_CHECKING:
    from ..models.custom_http_tool import CustomHTTPTool


T = TypeVar("T", bound="CustomHTTPAPI")


@_attrs_define
class CustomHTTPAPI:
    """An HTTP API that a custom connector calls, and its tools for agents.

    Attributes:
        base_url (str): The base URL of the API. Each tool calls its path under this URL. It must be a public https URL
            with no userinfo, query or fragment. The router does not show it after it stores it.
        tools (list[CustomHTTPTool]): The tools of the API. The tool names must be unique.
    """

    base_url: str
    tools: list[CustomHTTPTool]

    def to_dict(self) -> dict[str, Any]:
        base_url = self.base_url

        tools = []
        for tools_item_data in self.tools:
            tools_item = tools_item_data.to_dict()
            tools.append(tools_item)

        field_dict: dict[str, Any] = {}

        field_dict.update(
            {
                "base_url": base_url,
                "tools": tools,
            }
        )

        return field_dict

    @classmethod
    def from_dict(cls, src_dict: Mapping[str, Any]) -> Self:
        from ..models.custom_http_tool import CustomHTTPTool

        d = dict(src_dict)
        base_url = d.pop("base_url")

        tools = []
        _tools = d.pop("tools")
        for tools_item_data in _tools:
            tools_item = CustomHTTPTool.from_dict(tools_item_data)

            tools.append(tools_item)

        custom_httpapi = cls(
            base_url=base_url,
            tools=tools,
        )

        return custom_httpapi
