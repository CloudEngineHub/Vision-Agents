from __future__ import annotations

from collections.abc import Mapping
from typing import Any, Self, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..models.limit_level import LimitLevel

T = TypeVar("T", bound="LimitInForce")


@_attrs_define
class LimitInForce:
    """
    Attributes:
        effective_limit_micros (int):
        id (int):
        level (LimitLevel): The level of the IDs of a limit. With organization, a limit on api_key or user is a default
            for each key or user of the organization. With app, a limit on api_key or user is a default for each key or user
            of the app. For a default, the router counts the spend of each key or user separately. With api_key, the limit
            is for one key. With user, the limit is for one user. The most specific level applies. The subjects
            organization, category and team have only the level organization. The subjects app, app_category and app_team
            have only the level app.
        limit_micros (int):
    """

    effective_limit_micros: int
    id: int
    level: LimitLevel
    limit_micros: int
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        effective_limit_micros = self.effective_limit_micros

        id = self.id

        level = self.level.value

        limit_micros = self.limit_micros

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "effective_limit_micros": effective_limit_micros,
                "id": id,
                "level": level,
                "limit_micros": limit_micros,
            }
        )

        return field_dict

    @classmethod
    def from_dict(cls, src_dict: Mapping[str, Any]) -> Self:
        d = dict(src_dict)
        effective_limit_micros = d.pop("effective_limit_micros")

        id = d.pop("id")

        level = LimitLevel._decode(d.pop("level"))

        limit_micros = d.pop("limit_micros")

        limit_in_force = cls(
            effective_limit_micros=effective_limit_micros,
            id=id,
            level=level,
            limit_micros=limit_micros,
        )

        limit_in_force.additional_properties = d
        return limit_in_force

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
