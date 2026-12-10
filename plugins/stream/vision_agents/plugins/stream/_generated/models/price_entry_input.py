from __future__ import annotations

from collections.abc import Mapping
from typing import TYPE_CHECKING, Any, Self, TypeVar, cast

from attrs import define as _attrs_define

from ..types import UNSET, Unset

if TYPE_CHECKING:
    from ..models.price_entry_input_prices import PriceEntryInputPrices
    from ..models.price_entry_input_rates import PriceEntryInputRates
    from ..models.price_entry_input_when import PriceEntryInputWhen
    from ..models.price_tier import PriceTier


T = TypeVar("T", bound="PriceEntryInput")


@_attrs_define
class PriceEntryInput:
    """
    Attributes:
        modality (str): The modality, for example llm, stt, tts, sms or phone.
        model (str):
        provider (str):
        region (str): The region of the work, for example us or eu. The router prices work only with an entry of its own
            region.
        byok (bool | Unset): If true, the entry is for work with the customer's own key, which the vendor bills to the
            customer. Only a BYOK entry prices this work, and a BYOK entry prices no other work.
        free (bool | Unset): If true, the vendor charges nothing for the item. A free entry must not have prices.
        local (bool | Unset): Do not set it: the response is a 400 invalid_price. A model is local if the routing config
            marks it as local.
        price_tiers (list[PriceTier] | None | Unset): The charges to customers for long prompts. It must have one tier
            for each tier of tiers, with its threshold and its meters. If it does not, the response is a 400
            price_tiers_mismatch.
        prices (PriceEntryInputPrices | Unset): The charges to customers, in the same form as rates. It must have the
            same meters as rates. Otherwise, the response is a 400 price_meters_mismatch. It is required with rates. The
            router does not calculate it from rates, including for a BYOK entry in the change. Each price has the same
            limits as a rate.
        rates (PriceEntryInputRates | Unset): The cost of the vendor, by meter, for reference: input_tokens,
            cached_input_tokens, cache_write_input_tokens, output_tokens, characters, audio_ms, images, requests,
            message_segments, call_seconds and the other meters of pricing. It is required if the entry is not free or
            withdrawn.
        sku (str | Unset): The SKU of the item. By default, the item has the SKU that it has now, or a new item gets a
            SKU from its modality, provider, model, when, region and byok. A new item can use the SKU of another item, for
            example when the vendor renamed a model.
        tiers (list[PriceTier] | None | Unset): The cost of the vendor for long prompts. Each tier must have a rate for
            each meter of the entry.
        version (str | Unset): Do not set it: the response is a 400 invalid_price. The version of an entry is the price
            change that writes it.
        when (PriceEntryInputWhen | Unset): The item attributes of the entry, for example {"service_tier": "flex"}. If
            it is absent, the entry is the default entry of the item.
        withdrawn (bool | Unset): If true, the router stops pricing the item from effective_at. The entries of the same
            item with other when attributes do not change. A withdrawal must not have rates, prices, free or a SKU.
    """

    modality: str
    model: str
    provider: str
    region: str
    byok: bool | Unset = UNSET
    free: bool | Unset = UNSET
    local: bool | Unset = UNSET
    price_tiers: list[PriceTier] | None | Unset = UNSET
    prices: PriceEntryInputPrices | Unset = UNSET
    rates: PriceEntryInputRates | Unset = UNSET
    sku: str | Unset = UNSET
    tiers: list[PriceTier] | None | Unset = UNSET
    version: str | Unset = UNSET
    when: PriceEntryInputWhen | Unset = UNSET
    withdrawn: bool | Unset = UNSET

    def to_dict(self) -> dict[str, Any]:
        modality = self.modality

        model = self.model

        provider = self.provider

        region = self.region

        byok = self.byok

        free = self.free

        local = self.local

        price_tiers: list[dict[str, Any]] | None | Unset
        if isinstance(self.price_tiers, Unset):
            price_tiers = UNSET
        elif isinstance(self.price_tiers, list):
            price_tiers = []
            for price_tiers_type_0_item_data in self.price_tiers:
                price_tiers_type_0_item = price_tiers_type_0_item_data.to_dict()
                price_tiers.append(price_tiers_type_0_item)

        else:
            price_tiers = self.price_tiers

        prices: dict[str, Any] | Unset = UNSET
        if not isinstance(self.prices, Unset):
            prices = self.prices.to_dict()

        rates: dict[str, Any] | Unset = UNSET
        if not isinstance(self.rates, Unset):
            rates = self.rates.to_dict()

        sku = self.sku

        tiers: list[dict[str, Any]] | None | Unset
        if isinstance(self.tiers, Unset):
            tiers = UNSET
        elif isinstance(self.tiers, list):
            tiers = []
            for tiers_type_0_item_data in self.tiers:
                tiers_type_0_item = tiers_type_0_item_data.to_dict()
                tiers.append(tiers_type_0_item)

        else:
            tiers = self.tiers

        version = self.version

        when: dict[str, Any] | Unset = UNSET
        if not isinstance(self.when, Unset):
            when = self.when.to_dict()

        withdrawn = self.withdrawn

        field_dict: dict[str, Any] = {}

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
        if free is not UNSET:
            field_dict["free"] = free
        if local is not UNSET:
            field_dict["local"] = local
        if price_tiers is not UNSET:
            field_dict["price_tiers"] = price_tiers
        if prices is not UNSET:
            field_dict["prices"] = prices
        if rates is not UNSET:
            field_dict["rates"] = rates
        if sku is not UNSET:
            field_dict["sku"] = sku
        if tiers is not UNSET:
            field_dict["tiers"] = tiers
        if version is not UNSET:
            field_dict["version"] = version
        if when is not UNSET:
            field_dict["when"] = when
        if withdrawn is not UNSET:
            field_dict["withdrawn"] = withdrawn

        return field_dict

    @classmethod
    def from_dict(cls, src_dict: Mapping[str, Any]) -> Self:
        from ..models.price_entry_input_prices import PriceEntryInputPrices
        from ..models.price_entry_input_rates import PriceEntryInputRates
        from ..models.price_entry_input_when import PriceEntryInputWhen
        from ..models.price_tier import PriceTier

        d = dict(src_dict)
        modality = d.pop("modality")

        model = d.pop("model")

        provider = d.pop("provider")

        region = d.pop("region")

        byok = d.pop("byok", UNSET)

        free = d.pop("free", UNSET)

        local = d.pop("local", UNSET)

        def _parse_price_tiers(data: object) -> list[PriceTier] | None | Unset:
            if data is None:
                return data
            if isinstance(data, Unset):
                return data
            try:
                if not isinstance(data, list):
                    raise TypeError()
                price_tiers_type_0 = []
                _price_tiers_type_0 = data
                for price_tiers_type_0_item_data in _price_tiers_type_0:
                    price_tiers_type_0_item = PriceTier.from_dict(
                        price_tiers_type_0_item_data
                    )

                    price_tiers_type_0.append(price_tiers_type_0_item)

                return price_tiers_type_0
            except (TypeError, ValueError, AttributeError, KeyError):
                pass
            return cast(list[PriceTier] | None | Unset, data)

        price_tiers = _parse_price_tiers(d.pop("price_tiers", UNSET))

        _prices = d.pop("prices", UNSET)
        prices: PriceEntryInputPrices | Unset
        if isinstance(_prices, Unset):
            prices = UNSET
        else:
            prices = PriceEntryInputPrices.from_dict(_prices)

        _rates = d.pop("rates", UNSET)
        rates: PriceEntryInputRates | Unset
        if isinstance(_rates, Unset):
            rates = UNSET
        else:
            rates = PriceEntryInputRates.from_dict(_rates)

        sku = d.pop("sku", UNSET)

        def _parse_tiers(data: object) -> list[PriceTier] | None | Unset:
            if data is None:
                return data
            if isinstance(data, Unset):
                return data
            try:
                if not isinstance(data, list):
                    raise TypeError()
                tiers_type_0 = []
                _tiers_type_0 = data
                for tiers_type_0_item_data in _tiers_type_0:
                    tiers_type_0_item = PriceTier.from_dict(tiers_type_0_item_data)

                    tiers_type_0.append(tiers_type_0_item)

                return tiers_type_0
            except (TypeError, ValueError, AttributeError, KeyError):
                pass
            return cast(list[PriceTier] | None | Unset, data)

        tiers = _parse_tiers(d.pop("tiers", UNSET))

        version = d.pop("version", UNSET)

        _when = d.pop("when", UNSET)
        when: PriceEntryInputWhen | Unset
        if isinstance(_when, Unset):
            when = UNSET
        else:
            when = PriceEntryInputWhen.from_dict(_when)

        withdrawn = d.pop("withdrawn", UNSET)

        price_entry_input = cls(
            modality=modality,
            model=model,
            provider=provider,
            region=region,
            byok=byok,
            free=free,
            local=local,
            price_tiers=price_tiers,
            prices=prices,
            rates=rates,
            sku=sku,
            tiers=tiers,
            version=version,
            when=when,
            withdrawn=withdrawn,
        )

        return price_entry_input
