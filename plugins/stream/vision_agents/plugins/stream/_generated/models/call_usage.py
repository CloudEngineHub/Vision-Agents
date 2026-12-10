from __future__ import annotations

from collections.abc import Mapping
from typing import Any, Self, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

T = TypeVar("T", bound="CallUsage")


@_attrs_define
class CallUsage:
    """The usage of all requests of a call, failed requests included. It is absent while the call runs.

    Attributes:
        cached_input_tokens (int): The part of the input tokens that a provider served from its cache.
        cost_micros (int): The cost in millionths of a dollar, at the configured rates of the providers.
        input_tokens (int): All prompt tokens that the models receive, cached tokens included.
        output_tokens (int): All tokens that the models generated, reasoning included.
        requests (int): The number of model requests, transcription and speech included.
    """

    cached_input_tokens: int
    cost_micros: int
    input_tokens: int
    output_tokens: int
    requests: int
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        cached_input_tokens = self.cached_input_tokens

        cost_micros = self.cost_micros

        input_tokens = self.input_tokens

        output_tokens = self.output_tokens

        requests = self.requests

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "cached_input_tokens": cached_input_tokens,
                "cost_micros": cost_micros,
                "input_tokens": input_tokens,
                "output_tokens": output_tokens,
                "requests": requests,
            }
        )

        return field_dict

    @classmethod
    def from_dict(cls, src_dict: Mapping[str, Any]) -> Self:
        d = dict(src_dict)
        cached_input_tokens = d.pop("cached_input_tokens")

        cost_micros = d.pop("cost_micros")

        input_tokens = d.pop("input_tokens")

        output_tokens = d.pop("output_tokens")

        requests = d.pop("requests")

        call_usage = cls(
            cached_input_tokens=cached_input_tokens,
            cost_micros=cost_micros,
            input_tokens=input_tokens,
            output_tokens=output_tokens,
            requests=requests,
        )

        call_usage.additional_properties = d
        return call_usage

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
