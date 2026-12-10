from __future__ import annotations

from collections.abc import Mapping
from typing import Any, Self, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

T = TypeVar("T", bound="CostSource")


@_attrs_define
class CostSource:
    """A source of the cost of a call.

    Attributes:
        cost_micros (int): The cost in millionths of a dollar. Each part of the prompt gets a share of the prompt cost
            by its number of tokens.
        source (str): The source of the cost. For a model with tokens, it is a part of the prompt ("instructions",
            "messages", "tool_definitions", "tool_use", "images" or "video"), "output" for the output tokens, or "input" for
            input tokens with no recorded parts. For a model with no tokens, it is the modality of the model, for example
            "stt", "tts" or "search".
    """

    cost_micros: int
    source: str
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        cost_micros = self.cost_micros

        source = self.source

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "cost_micros": cost_micros,
                "source": source,
            }
        )

        return field_dict

    @classmethod
    def from_dict(cls, src_dict: Mapping[str, Any]) -> Self:
        d = dict(src_dict)
        cost_micros = d.pop("cost_micros")

        source = d.pop("source")

        cost_source = cls(
            cost_micros=cost_micros,
            source=source,
        )

        cost_source.additional_properties = d
        return cost_source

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
