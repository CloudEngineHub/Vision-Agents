from __future__ import annotations

from collections.abc import Mapping
from typing import TYPE_CHECKING, Any, Self, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..types import UNSET, Unset

if TYPE_CHECKING:
    from ..models.input_parts import InputParts


T = TypeVar("T", bound="ModelTokens")


@_attrs_define
class ModelTokens:
    """The tokens that one model used on a call.

    Attributes:
        cached_input_tokens (int):
        cost_micros (int):
        input_parts (InputParts): The parts of the prompts, in tokens. The router estimates the parts of each request
            and scales them to the input tokens that the provider counted. The parts are an estimate, but their sum is equal
            to the input tokens. A request with no recorded parts has 0 for each part.
        input_tokens (int):
        modality (str): The modality of the model, for example "llm" for a language model or "sts" for a speech-to-
            speech model.
        model (str):
        output_tokens (int):
        provider (str):
        requests (int):
        label (str | Unset): The name to show in place of provider and model. Only the model that the router selects for
            its own checks has it: guardrails, the prompt injection screen and turn-taking.
    """

    cached_input_tokens: int
    cost_micros: int
    input_parts: InputParts
    input_tokens: int
    modality: str
    model: str
    output_tokens: int
    provider: str
    requests: int
    label: str | Unset = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        cached_input_tokens = self.cached_input_tokens

        cost_micros = self.cost_micros

        input_parts = self.input_parts.to_dict()

        input_tokens = self.input_tokens

        modality = self.modality

        model = self.model

        output_tokens = self.output_tokens

        provider = self.provider

        requests = self.requests

        label = self.label

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "cached_input_tokens": cached_input_tokens,
                "cost_micros": cost_micros,
                "input_parts": input_parts,
                "input_tokens": input_tokens,
                "modality": modality,
                "model": model,
                "output_tokens": output_tokens,
                "provider": provider,
                "requests": requests,
            }
        )
        if label is not UNSET:
            field_dict["label"] = label

        return field_dict

    @classmethod
    def from_dict(cls, src_dict: Mapping[str, Any]) -> Self:
        from ..models.input_parts import InputParts

        d = dict(src_dict)
        cached_input_tokens = d.pop("cached_input_tokens")

        cost_micros = d.pop("cost_micros")

        input_parts = InputParts.from_dict(d.pop("input_parts"))

        input_tokens = d.pop("input_tokens")

        modality = d.pop("modality")

        model = d.pop("model")

        output_tokens = d.pop("output_tokens")

        provider = d.pop("provider")

        requests = d.pop("requests")

        label = d.pop("label", UNSET)

        model_tokens = cls(
            cached_input_tokens=cached_input_tokens,
            cost_micros=cost_micros,
            input_parts=input_parts,
            input_tokens=input_tokens,
            modality=modality,
            model=model,
            output_tokens=output_tokens,
            provider=provider,
            requests=requests,
            label=label,
        )

        model_tokens.additional_properties = d
        return model_tokens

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
