from __future__ import annotations

from collections.abc import Mapping
from typing import TYPE_CHECKING, Any, Self, TypeVar, cast

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..models.tier import Tier
from ..types import UNSET, Unset

if TYPE_CHECKING:
    from ..models.model_voice import ModelVoice
    from ..models.provider_benchmark import ProviderBenchmark
    from ..models.provider_health import ProviderHealth
    from ..models.provider_price import ProviderPrice


T = TypeVar("T", bound="Provider")


@_attrs_define
class Provider:
    """
    Attributes:
        health (ProviderHealth):
        languages (list[str]):
        model (str):  Example: eleven_flash_v2_5.
        provider (str):  Example: elevenlabs.
        realtime (bool):
        region (str): The region where this instance of the model runs. Available regions: "us", "eu". A model that runs
            in more than one region has one item for each region. A request uses only the instances in the region of its
            agent or of its data policy. The default region is "us". All instances of a model have the same health. Example:
            us.
        tier (Tier): The tier of the model. With low-latency, the model answers fast. With high-quality, the model gives
            better answers more slowly.
        benchmark (ProviderBenchmark | Unset): The Artificial Analysis measurements of the model. A field is absent if
            Artificial Analysis did not measure it.
        description (str | Unset): A short description of the model, for example its strengths and speed. It is empty if
            the deployment has no description for the model.
        price (ProviderPrice | Unset): The token prices of the model, in US dollars for each million tokens. It is
            absent if the model has no token prices.
        supports (list[str] | Unset): The options that the model supports, for example "keyterms", "diarize" or
            "semantic_turns". If a request sets an option, the router uses only the models that support it. If no model
            supports it, the request fails. It is absent if the model supports no options. Example: ['keyterms', 'diarize'].
        usage_share (float | Unset): The share of this model in the requests of the modality from all customers in the
            last 7 days, from 0 to 1. It is 0 if the model served no requests or the deployment has no statistics.
        voices (list[ModelVoice] | Unset): The built-in voices of a speech-to-speech model. It is absent if the model
            has no built-in voices.
    """

    health: ProviderHealth
    languages: list[str]
    model: str
    provider: str
    realtime: bool
    region: str
    tier: Tier
    benchmark: ProviderBenchmark | Unset = UNSET
    description: str | Unset = UNSET
    price: ProviderPrice | Unset = UNSET
    supports: list[str] | Unset = UNSET
    usage_share: float | Unset = UNSET
    voices: list[ModelVoice] | Unset = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        health = self.health.to_dict()

        languages = self.languages

        model = self.model

        provider = self.provider

        realtime = self.realtime

        region = self.region

        tier = self.tier.value

        benchmark: dict[str, Any] | Unset = UNSET
        if not isinstance(self.benchmark, Unset):
            benchmark = self.benchmark.to_dict()

        description = self.description

        price: dict[str, Any] | Unset = UNSET
        if not isinstance(self.price, Unset):
            price = self.price.to_dict()

        supports: list[str] | Unset = UNSET
        if not isinstance(self.supports, Unset):
            supports = self.supports

        usage_share = self.usage_share

        voices: list[dict[str, Any]] | Unset = UNSET
        if not isinstance(self.voices, Unset):
            voices = []
            for voices_item_data in self.voices:
                voices_item = voices_item_data.to_dict()
                voices.append(voices_item)

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "health": health,
                "languages": languages,
                "model": model,
                "provider": provider,
                "realtime": realtime,
                "region": region,
                "tier": tier,
            }
        )
        if benchmark is not UNSET:
            field_dict["benchmark"] = benchmark
        if description is not UNSET:
            field_dict["description"] = description
        if price is not UNSET:
            field_dict["price"] = price
        if supports is not UNSET:
            field_dict["supports"] = supports
        if usage_share is not UNSET:
            field_dict["usage_share"] = usage_share
        if voices is not UNSET:
            field_dict["voices"] = voices

        return field_dict

    @classmethod
    def from_dict(cls, src_dict: Mapping[str, Any]) -> Self:
        from ..models.model_voice import ModelVoice
        from ..models.provider_benchmark import ProviderBenchmark
        from ..models.provider_health import ProviderHealth
        from ..models.provider_price import ProviderPrice

        d = dict(src_dict)
        health = ProviderHealth.from_dict(d.pop("health"))

        languages = cast(list[str], d.pop("languages"))

        model = d.pop("model")

        provider = d.pop("provider")

        realtime = d.pop("realtime")

        region = d.pop("region")

        tier = Tier._decode(d.pop("tier"))

        _benchmark = d.pop("benchmark", UNSET)
        benchmark: ProviderBenchmark | Unset
        if isinstance(_benchmark, Unset):
            benchmark = UNSET
        else:
            benchmark = ProviderBenchmark.from_dict(_benchmark)

        description = d.pop("description", UNSET)

        _price = d.pop("price", UNSET)
        price: ProviderPrice | Unset
        if isinstance(_price, Unset):
            price = UNSET
        else:
            price = ProviderPrice.from_dict(_price)

        supports = cast(list[str], d.pop("supports", UNSET))

        usage_share = d.pop("usage_share", UNSET)

        _voices = d.pop("voices", UNSET)
        voices: list[ModelVoice] | Unset = UNSET
        if _voices is not UNSET:
            voices = []
            for voices_item_data in _voices:
                voices_item = ModelVoice.from_dict(voices_item_data)

                voices.append(voices_item)

        provider = cls(
            health=health,
            languages=languages,
            model=model,
            provider=provider,
            realtime=realtime,
            region=region,
            tier=tier,
            benchmark=benchmark,
            description=description,
            price=price,
            supports=supports,
            usage_share=usage_share,
            voices=voices,
        )

        provider.additional_properties = d
        return provider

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
