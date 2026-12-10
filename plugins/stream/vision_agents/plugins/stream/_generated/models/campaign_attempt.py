from __future__ import annotations

from collections.abc import Mapping
from typing import Any, Self, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

T = TypeVar("T", bound="CampaignAttempt")


@_attrs_define
class CampaignAttempt:
    """
    Attributes:
        delay_minutes (int): The time from the start of the previous attempt, in minutes. If this time is outside the
            calling hours, the attempt moves to the next calling hours. For the first attempt, it must be 0. For other
            attempts, it must be 1 or higher and 43200 (30 days) or lower.
    """

    delay_minutes: int
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        delay_minutes = self.delay_minutes

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "delay_minutes": delay_minutes,
            }
        )

        return field_dict

    @classmethod
    def from_dict(cls, src_dict: Mapping[str, Any]) -> Self:
        d = dict(src_dict)
        delay_minutes = d.pop("delay_minutes")

        campaign_attempt = cls(
            delay_minutes=delay_minutes,
        )

        campaign_attempt.additional_properties = d
        return campaign_attempt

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
