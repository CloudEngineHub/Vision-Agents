from __future__ import annotations

from collections.abc import Mapping
from typing import TYPE_CHECKING, Any, Self, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..types import UNSET, Unset

if TYPE_CHECKING:
    from ..models.price_item_when import PriceItemWhen


T = TypeVar("T", bound="PriceItem")


@_attrs_define
class PriceItem:
    """
    Attributes:
        modality (str): The modality, for example llm, stt, tts, sms or phone.
        model (str):
        provider (str):
        region (str): The region of the work, for example us or eu. The router prices work only with an entry of its own
            region.
        byok (bool | Unset): If true, the entry is for work with the customer's own key, which the vendor bills to the
            customer. Only a BYOK entry prices this work, and a BYOK entry prices no other work.
        when (PriceItemWhen | Unset): The item attributes of the entry, for example {"service_tier": "flex"}. If it is
            absent, the entry is the default entry of the item.
    """

    modality: str
    model: str
    provider: str
    region: str
    byok: bool | Unset = UNSET
    when: PriceItemWhen | Unset = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        modality = self.modality

        model = self.model

        provider = self.provider

        region = self.region

        byok = self.byok

        when: dict[str, Any] | Unset = UNSET
        if not isinstance(self.when, Unset):
            when = self.when.to_dict()

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "modality": modality,
                "model": model,
                "provider": provider,
                "region": region,
            }
        )
        if byok is not UNSET:
            field_dict["byok"] = byok
        if when is not UNSET:
            field_dict["when"] = when

        return field_dict

    @classmethod
    def from_dict(cls, src_dict: Mapping[str, Any]) -> Self:
        from ..models.price_item_when import PriceItemWhen

        d = dict(src_dict)
        modality = d.pop("modality")

        model = d.pop("model")

        provider = d.pop("provider")

        region = d.pop("region")

        byok = d.pop("byok", UNSET)

        _when = d.pop("when", UNSET)
        when: PriceItemWhen | Unset
        if isinstance(_when, Unset):
            when = UNSET
        else:
            when = PriceItemWhen.from_dict(_when)

        price_item = cls(
            modality=modality,
            model=model,
            provider=provider,
            region=region,
            byok=byok,
            when=when,
        )

        price_item.additional_properties = d
        return price_item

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
