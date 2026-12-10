from __future__ import annotations

from collections.abc import Mapping
from typing import Any, Self, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..types import UNSET, Unset

T = TypeVar("T", bound="DataPolicy")


@_attrs_define
class DataPolicy:
    """The data rules of a request. The router sends the request only to a model whose declared data handling meets these
    rules and the rules of your organization and app. Otherwise, it refuses the request.

        Attributes:
            allow_training (bool | Unset): If false, the router uses only models whose declared data handling says that the
                provider does not train on the data. A model with no such declaration counts as a model that trains on the data.
                By default, there is no training rule.
            region (str | Unset): The region where the router does the work. Available regions: "us", "eu". Only a model in
                this region serves the request. If no model runs there, the router refuses the request. By default, the router
                uses the region of the agent, or "us" if there is no agent. For the work of an agent, it must be the region of
                the agent. Example: eu.
            retention (str | Unset): The maximum time that a provider can store the data: none, or a duration such as 30d or
                24h. By default, there is no retention rule. Example: none.
    """

    allow_training: bool | Unset = UNSET
    region: str | Unset = UNSET
    retention: str | Unset = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        allow_training = self.allow_training

        region = self.region

        retention = self.retention

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({})
        if allow_training is not UNSET:
            field_dict["allow_training"] = allow_training
        if region is not UNSET:
            field_dict["region"] = region
        if retention is not UNSET:
            field_dict["retention"] = retention

        return field_dict

    @classmethod
    def from_dict(cls, src_dict: Mapping[str, Any]) -> Self:
        d = dict(src_dict)
        allow_training = d.pop("allow_training", UNSET)

        region = d.pop("region", UNSET)

        retention = d.pop("retention", UNSET)

        data_policy = cls(
            allow_training=allow_training,
            region=region,
            retention=retention,
        )

        data_policy.additional_properties = d
        return data_policy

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
