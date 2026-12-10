from __future__ import annotations

from collections.abc import Mapping
from typing import TYPE_CHECKING, Any, Self, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..models.offered_tool_source import OfferedToolSource
from ..models.tool_loading import ToolLoading
from ..types import UNSET, Unset

if TYPE_CHECKING:
    from ..models.offered_tool_parameters import OfferedToolParameters


T = TypeVar("T", bound="OfferedTool")


@_attrs_define
class OfferedTool:
    """A tool that the model gets.

    Attributes:
        description (str): The description of the tool for the model.
        name (str): The name that the model uses to call the tool.
        tokens (int): The approximate number of tokens that the tool adds to each request.
        parameters (OfferedToolParameters | Unset): The JSON Schema of the arguments.
        source (OfferedToolSource | Unset): The source of the tool. With session, the caller that opened the session
            declared it. With worker, a worker that was connected when the session opened has it. With connector, a
            connector binding of the agent gives it. With builtin, the router gives it. It is absent for old sessions.
        loading (ToolLoading | Unset): How the router gives a tool to the model. With full, the router sends the full
            description and input schema at the start. With summary, the router sends the first line of the description and
            the arguments without their descriptions. The first call then returns the full description and schema and does
            not run the tool. With deferred, the router sends nothing at the start. The model finds the tool with
            search_tool and gets it with load_tool.
    """

    description: str
    name: str
    tokens: int
    parameters: OfferedToolParameters | Unset = UNSET
    source: OfferedToolSource | Unset = UNSET
    loading: ToolLoading | Unset = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        description = self.description

        name = self.name

        tokens = self.tokens

        parameters: dict[str, Any] | Unset = UNSET
        if not isinstance(self.parameters, Unset):
            parameters = self.parameters.to_dict()

        source: str | Unset = UNSET
        if not isinstance(self.source, Unset):
            source = self.source.value

        loading: str | Unset = UNSET
        if not isinstance(self.loading, Unset):
            loading = self.loading.value

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "description": description,
                "name": name,
                "tokens": tokens,
            }
        )
        if parameters is not UNSET:
            field_dict["parameters"] = parameters
        if source is not UNSET:
            field_dict["source"] = source
        if loading is not UNSET:
            field_dict["loading"] = loading

        return field_dict

    @classmethod
    def from_dict(cls, src_dict: Mapping[str, Any]) -> Self:
        from ..models.offered_tool_parameters import OfferedToolParameters

        d = dict(src_dict)
        description = d.pop("description")

        name = d.pop("name")

        tokens = d.pop("tokens")

        _parameters = d.pop("parameters", UNSET)
        parameters: OfferedToolParameters | Unset
        if isinstance(_parameters, Unset):
            parameters = UNSET
        else:
            parameters = OfferedToolParameters.from_dict(_parameters)

        _source = d.pop("source", UNSET)
        source: OfferedToolSource | Unset
        if isinstance(_source, Unset):
            source = UNSET
        else:
            source = OfferedToolSource._decode(_source)

        _loading = d.pop("loading", UNSET)
        loading: ToolLoading | Unset
        if isinstance(_loading, Unset):
            loading = UNSET
        else:
            loading = ToolLoading._decode(_loading)

        offered_tool = cls(
            description=description,
            name=name,
            tokens=tokens,
            parameters=parameters,
            source=source,
            loading=loading,
        )

        offered_tool.additional_properties = d
        return offered_tool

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
