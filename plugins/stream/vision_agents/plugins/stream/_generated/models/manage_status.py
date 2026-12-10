from __future__ import annotations

from collections.abc import Mapping
from typing import Any, Self, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..types import UNSET, Unset

T = TypeVar("T", bound="ManageStatus")


@_attrs_define
class ManageStatus:
    """Who a management call is recorded as made by, as verified from its management JWT.

    Attributes:
        kid (str): The signing key id (kid) that verified the management JWT.
        scope (str): The scope claim carried by the management JWT.
        actor (str | Unset): The actor_id claim the management JWT named.
        name (str | Unset): The actor_name claim the management JWT named.
    """

    kid: str
    scope: str
    actor: str | Unset = UNSET
    name: str | Unset = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        kid = self.kid

        scope = self.scope

        actor = self.actor

        name = self.name

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "kid": kid,
                "scope": scope,
            }
        )
        if actor is not UNSET:
            field_dict["actor"] = actor
        if name is not UNSET:
            field_dict["name"] = name

        return field_dict

    @classmethod
    def from_dict(cls, src_dict: Mapping[str, Any]) -> Self:
        d = dict(src_dict)
        kid = d.pop("kid")

        scope = d.pop("scope")

        actor = d.pop("actor", UNSET)

        name = d.pop("name", UNSET)

        manage_status = cls(
            kid=kid,
            scope=scope,
            actor=actor,
            name=name,
        )

        manage_status.additional_properties = d
        return manage_status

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
