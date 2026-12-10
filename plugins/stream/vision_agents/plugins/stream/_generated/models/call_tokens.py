from __future__ import annotations

from collections.abc import Mapping
from typing import TYPE_CHECKING, Any, Self, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

if TYPE_CHECKING:
    from ..models.cost_source import CostSource
    from ..models.input_parts import InputParts
    from ..models.model_tokens import ModelTokens


T = TypeVar("T", bound="CallTokens")


@_attrs_define
class CallTokens:
    """The tokens that the models of a call or a session used, with the parts of their prompts.

    Attributes:
        cached_input_tokens (int): The input tokens that the providers read from their cache.
        cost_micros (int): The cost in millionths of a dollar, from the configured prices of the providers.
        cost_sources (list[CostSource]): The sources of the cost. The most expensive source is first. A source with no
            cost is not in the list.
        input_parts (InputParts): The parts of the prompts, in tokens. The router estimates the parts of each request
            and scales them to the input tokens that the provider counted. The parts are an estimate, but their sum is equal
            to the input tokens. A request with no recorded parts has 0 for each part.
        input_tokens (int): All input tokens of the models, with the cached input tokens.
        models (list[ModelTokens]): The models that the call used. The model with the most tokens is first. A model that
            the provider bills by audio or by characters has 0 tokens.
        output_tokens (int): All output tokens of the models, with the reasoning tokens.
        requests (int): The number of requests to the models.
    """

    cached_input_tokens: int
    cost_micros: int
    cost_sources: list[CostSource]
    input_parts: InputParts
    input_tokens: int
    models: list[ModelTokens]
    output_tokens: int
    requests: int
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        cached_input_tokens = self.cached_input_tokens

        cost_micros = self.cost_micros

        cost_sources = []
        for cost_sources_item_data in self.cost_sources:
            cost_sources_item = cost_sources_item_data.to_dict()
            cost_sources.append(cost_sources_item)

        input_parts = self.input_parts.to_dict()

        input_tokens = self.input_tokens

        models = []
        for models_item_data in self.models:
            models_item = models_item_data.to_dict()
            models.append(models_item)

        output_tokens = self.output_tokens

        requests = self.requests

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "cached_input_tokens": cached_input_tokens,
                "cost_micros": cost_micros,
                "cost_sources": cost_sources,
                "input_parts": input_parts,
                "input_tokens": input_tokens,
                "models": models,
                "output_tokens": output_tokens,
                "requests": requests,
            }
        )

        return field_dict

    @classmethod
    def from_dict(cls, src_dict: Mapping[str, Any]) -> Self:
        from ..models.cost_source import CostSource
        from ..models.input_parts import InputParts
        from ..models.model_tokens import ModelTokens

        d = dict(src_dict)
        cached_input_tokens = d.pop("cached_input_tokens")

        cost_micros = d.pop("cost_micros")

        cost_sources = []
        _cost_sources = d.pop("cost_sources")
        for cost_sources_item_data in _cost_sources:
            cost_sources_item = CostSource.from_dict(cost_sources_item_data)

            cost_sources.append(cost_sources_item)

        input_parts = InputParts.from_dict(d.pop("input_parts"))

        input_tokens = d.pop("input_tokens")

        models = []
        _models = d.pop("models")
        for models_item_data in _models:
            models_item = ModelTokens.from_dict(models_item_data)

            models.append(models_item)

        output_tokens = d.pop("output_tokens")

        requests = d.pop("requests")

        call_tokens = cls(
            cached_input_tokens=cached_input_tokens,
            cost_micros=cost_micros,
            cost_sources=cost_sources,
            input_parts=input_parts,
            input_tokens=input_tokens,
            models=models,
            output_tokens=output_tokens,
            requests=requests,
        )

        call_tokens.additional_properties = d
        return call_tokens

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
