from __future__ import annotations

from collections.abc import Mapping
from typing import Any, Self, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..models.routing_policy import RoutingPolicy
from ..types import UNSET, Unset

T = TypeVar("T", bound="UpdateAppSettings")


@_attrs_define
class UpdateAppSettings:
    """
    Attributes:
        routing_policy (RoutingPolicy | Unset): The regions where the router can place work. With closest or us_east,
            the router places the work in the region that receives the request. With us_only, eu_only or canada_only, the
            router keeps the work in that geography. It refuses a request that a region outside the geography receives. With
            an empty value, an agent config uses the policy of the app, and the app uses closest.
    """

    routing_policy: RoutingPolicy | Unset = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        routing_policy: str | Unset = UNSET
        if not isinstance(self.routing_policy, Unset):
            routing_policy = self.routing_policy.value

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({})
        if routing_policy is not UNSET:
            field_dict["routing_policy"] = routing_policy

        return field_dict

    @classmethod
    def from_dict(cls, src_dict: Mapping[str, Any]) -> Self:
        d = dict(src_dict)
        _routing_policy = d.pop("routing_policy", UNSET)
        routing_policy: RoutingPolicy | Unset
        if isinstance(_routing_policy, Unset):
            routing_policy = UNSET
        else:
            routing_policy = RoutingPolicy._decode(_routing_policy)

        update_app_settings = cls(
            routing_policy=routing_policy,
        )

        update_app_settings.additional_properties = d
        return update_app_settings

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
