from __future__ import annotations

import datetime
from collections.abc import Mapping
from typing import TYPE_CHECKING, Any, Self, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..types import UNSET, Unset

if TYPE_CHECKING:
    from ..models.guest_user_custom import GuestUserCustom


T = TypeVar("T", bound="GuestUser")


@_attrs_define
class GuestUser:
    """
    Attributes:
        id (str):
        token (str): A Stream user token for the guest, for the chat and video SDKs. The user has the role guest in
            Stream. If the deployment records guests and the app turns off guests, the router refuses the token.
        custom (GuestUserCustom | Unset):
        expires_at (datetime.datetime | Unset): The time when the token expires. After it, a returning guest must get a
            new token.
        name (str | Unset):
        refresh_secret (str | Unset): The secret that the guest sends with its ID to get a new token after this token
            expires. Store it with the token. It works once, and the response to it has the next secret, so store the new
            one each time. It expires 30 days after the router gives it. It is absent if the deployment does not record
            guests.
    """

    id: str
    token: str
    custom: GuestUserCustom | Unset = UNSET
    expires_at: datetime.datetime | Unset = UNSET
    name: str | Unset = UNSET
    refresh_secret: str | Unset = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        id = self.id

        token = self.token

        custom: dict[str, Any] | Unset = UNSET
        if not isinstance(self.custom, Unset):
            custom = self.custom.to_dict()

        expires_at: str | Unset = UNSET
        if not isinstance(self.expires_at, Unset):
            expires_at = self.expires_at.isoformat()

        name = self.name

        refresh_secret = self.refresh_secret

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "id": id,
                "token": token,
            }
        )
        if custom is not UNSET:
            field_dict["custom"] = custom
        if expires_at is not UNSET:
            field_dict["expires_at"] = expires_at
        if name is not UNSET:
            field_dict["name"] = name
        if refresh_secret is not UNSET:
            field_dict["refresh_secret"] = refresh_secret

        return field_dict

    @classmethod
    def from_dict(cls, src_dict: Mapping[str, Any]) -> Self:
        from ..models.guest_user_custom import GuestUserCustom

        d = dict(src_dict)
        id = d.pop("id")

        token = d.pop("token")

        _custom = d.pop("custom", UNSET)
        custom: GuestUserCustom | Unset
        if isinstance(_custom, Unset):
            custom = UNSET
        else:
            custom = GuestUserCustom.from_dict(_custom)

        _expires_at = d.pop("expires_at", UNSET)
        expires_at: datetime.datetime | Unset
        if isinstance(_expires_at, Unset):
            expires_at = UNSET
        else:
            expires_at = datetime.datetime.fromisoformat(_expires_at)

        name = d.pop("name", UNSET)

        refresh_secret = d.pop("refresh_secret", UNSET)

        guest_user = cls(
            id=id,
            token=token,
            custom=custom,
            expires_at=expires_at,
            name=name,
            refresh_secret=refresh_secret,
        )

        guest_user.additional_properties = d
        return guest_user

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
