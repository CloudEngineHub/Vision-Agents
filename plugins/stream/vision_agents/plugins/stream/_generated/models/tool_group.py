from __future__ import annotations

from collections.abc import Mapping
from typing import TYPE_CHECKING, Any, Self, TypeVar, cast

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..models.tool_loading import ToolLoading
from ..types import UNSET, Unset

if TYPE_CHECKING:
    from ..models.tool_definition import ToolDefinition


T = TypeVar("T", bound="ToolGroup")


@_attrs_define
class ToolGroup:
    """A named group of SDK functions that the agent can use.

    Attributes:
        name (str): The name of the group. It must be unique in the config.
        tools (list[str]): The names of the functions that the SDK registers. A function can be in only one group.
        loading (ToolLoading | Unset): How the router gives a tool to the model. With full, the router sends the full
            description and input schema at the start. With summary, the router sends the first line of the description and
            the arguments without their descriptions. The first call then returns the full description and schema and does
            not run the tool. With deferred, the router sends nothing at the start. The model finds the tool with
            search_tool and gets it with load_tool.
        output_retention (str | Unset): How long the sessions of the agent store the arguments, results and error texts
            of the tools of this group. Set none to store nothing, or a duration from 1h to 3650d after the call. A shorter
            tool_output_retention in the app or organization policy applies. By default, the router stores them for the life
            of the session. Example: 30d.
        definitions (list[ToolDefinition] | Unset): The definitions of the functions in tools. Each function can have
            only one definition. By default, the group has no definitions.
    """

    name: str
    tools: list[str]
    loading: ToolLoading | Unset = UNSET
    output_retention: str | Unset = UNSET
    definitions: list[ToolDefinition] | Unset = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        name = self.name

        tools = self.tools

        loading: str | Unset = UNSET
        if not isinstance(self.loading, Unset):
            loading = self.loading.value

        output_retention = self.output_retention

        definitions: list[dict[str, Any]] | Unset = UNSET
        if not isinstance(self.definitions, Unset):
            definitions = []
            for definitions_item_data in self.definitions:
                definitions_item = definitions_item_data.to_dict()
                definitions.append(definitions_item)

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "name": name,
                "tools": tools,
            }
        )
        if loading is not UNSET:
            field_dict["loading"] = loading
        if output_retention is not UNSET:
            field_dict["output_retention"] = output_retention
        if definitions is not UNSET:
            field_dict["definitions"] = definitions

        return field_dict

    @classmethod
    def from_dict(cls, src_dict: Mapping[str, Any]) -> Self:
        from ..models.tool_definition import ToolDefinition

        d = dict(src_dict)
        name = d.pop("name")

        tools = cast(list[str], d.pop("tools"))

        _loading = d.pop("loading", UNSET)
        loading: ToolLoading | Unset
        if isinstance(_loading, Unset):
            loading = UNSET
        else:
            loading = ToolLoading._decode(_loading)

        output_retention = d.pop("output_retention", UNSET)

        _definitions = d.pop("definitions", UNSET)
        definitions: list[ToolDefinition] | Unset = UNSET
        if _definitions is not UNSET:
            definitions = []
            for definitions_item_data in _definitions:
                definitions_item = ToolDefinition.from_dict(definitions_item_data)

                definitions.append(definitions_item)

        tool_group = cls(
            name=name,
            tools=tools,
            loading=loading,
            output_retention=output_retention,
            definitions=definitions,
        )

        tool_group.additional_properties = d
        return tool_group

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
