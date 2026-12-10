from __future__ import annotations

from collections.abc import Mapping
from typing import Any, Self, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

T = TypeVar("T", bound="ProviderHealth")


@_attrs_define
class ProviderHealth:
    """
    Attributes:
        available (bool): If true, the model is healthy. It is false when the health window has 3 or more requests and
            the error rate is 0.5 or higher. It is also false for one health window after a fatal error, for example an
            account that the vendor does not accept.
        error_rate (float):
        errors (int):
        latency_ms_avg (float):
        requests (int): The number of requests in the current health window.
    """

    available: bool
    error_rate: float
    errors: int
    latency_ms_avg: float
    requests: int
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        available = self.available

        error_rate = self.error_rate

        errors = self.errors

        latency_ms_avg = self.latency_ms_avg

        requests = self.requests

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "available": available,
                "error_rate": error_rate,
                "errors": errors,
                "latency_ms_avg": latency_ms_avg,
                "requests": requests,
            }
        )

        return field_dict

    @classmethod
    def from_dict(cls, src_dict: Mapping[str, Any]) -> Self:
        d = dict(src_dict)
        available = d.pop("available")

        error_rate = d.pop("error_rate")

        errors = d.pop("errors")

        latency_ms_avg = d.pop("latency_ms_avg")

        requests = d.pop("requests")

        provider_health = cls(
            available=available,
            error_rate=error_rate,
            errors=errors,
            latency_ms_avg=latency_ms_avg,
            requests=requests,
        )

        provider_health.additional_properties = d
        return provider_health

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
