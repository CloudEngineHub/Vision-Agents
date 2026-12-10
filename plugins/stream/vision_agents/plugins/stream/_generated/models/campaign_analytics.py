from __future__ import annotations

from collections.abc import Mapping
from typing import TYPE_CHECKING, Any, Self, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

if TYPE_CHECKING:
    from ..models.campaign_analytics_call_outcomes import CampaignAnalyticsCallOutcomes
    from ..models.campaign_analytics_outcomes import CampaignAnalyticsOutcomes
    from ..models.campaign_dial_day import CampaignDialDay


T = TypeVar("T", bound="CampaignAnalytics")


@_attrs_define
class CampaignAnalytics:
    """
    Attributes:
        call_outcomes (CampaignAnalyticsCallOutcomes): The number of ended calls for each call outcome. A call that an
            answering machine took has the outcome completed.
        connected (int): The number of contacts that answered one call or more and spoke.
        conversion_rate (float): The share of dialed contacts that converted, from 0 to 1. It is 0 if dialed is 0.
        converted (int): The number of contacts with a successful end.
        dialed (int): The number of contacts that got one call or more.
        dials_per_day (list[CampaignDialDay]): The calls for each day with one call or more. The oldest day is first.
        outcomes (CampaignAnalyticsOutcomes): The number of finished contacts for each outcome ID, including
            no_response.
    """

    call_outcomes: CampaignAnalyticsCallOutcomes
    connected: int
    conversion_rate: float
    converted: int
    dialed: int
    dials_per_day: list[CampaignDialDay]
    outcomes: CampaignAnalyticsOutcomes
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        call_outcomes = self.call_outcomes.to_dict()

        connected = self.connected

        conversion_rate = self.conversion_rate

        converted = self.converted

        dialed = self.dialed

        dials_per_day = []
        for dials_per_day_item_data in self.dials_per_day:
            dials_per_day_item = dials_per_day_item_data.to_dict()
            dials_per_day.append(dials_per_day_item)

        outcomes = self.outcomes.to_dict()

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "call_outcomes": call_outcomes,
                "connected": connected,
                "conversion_rate": conversion_rate,
                "converted": converted,
                "dialed": dialed,
                "dials_per_day": dials_per_day,
                "outcomes": outcomes,
            }
        )

        return field_dict

    @classmethod
    def from_dict(cls, src_dict: Mapping[str, Any]) -> Self:
        from ..models.campaign_analytics_call_outcomes import (
            CampaignAnalyticsCallOutcomes,
        )
        from ..models.campaign_analytics_outcomes import CampaignAnalyticsOutcomes
        from ..models.campaign_dial_day import CampaignDialDay

        d = dict(src_dict)
        call_outcomes = CampaignAnalyticsCallOutcomes.from_dict(d.pop("call_outcomes"))

        connected = d.pop("connected")

        conversion_rate = d.pop("conversion_rate")

        converted = d.pop("converted")

        dialed = d.pop("dialed")

        dials_per_day = []
        _dials_per_day = d.pop("dials_per_day")
        for dials_per_day_item_data in _dials_per_day:
            dials_per_day_item = CampaignDialDay.from_dict(dials_per_day_item_data)

            dials_per_day.append(dials_per_day_item)

        outcomes = CampaignAnalyticsOutcomes.from_dict(d.pop("outcomes"))

        campaign_analytics = cls(
            call_outcomes=call_outcomes,
            connected=connected,
            conversion_rate=conversion_rate,
            converted=converted,
            dialed=dialed,
            dials_per_day=dials_per_day,
            outcomes=outcomes,
        )

        campaign_analytics.additional_properties = d
        return campaign_analytics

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
