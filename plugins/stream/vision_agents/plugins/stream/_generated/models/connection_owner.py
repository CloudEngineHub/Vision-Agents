from __future__ import annotations

from collections.abc import Mapping
from typing import Any, Self, TypeVar

from attrs import define as _attrs_define

from ..models.connection_owner_type import ConnectionOwnerType
from ..types import UNSET, Unset

T = TypeVar("T", bound="ConnectionOwner")


@_attrs_define
class ConnectionOwner:
    """The owner of a connection: the app or one user of the app.

    Attributes:
        type_ (ConnectionOwnerType): The owner type of a connection. With app, the app owns the connection. With user,
            one user of the app owns the connection.
        user_id (str | Unset): The ID of the user that owns the connection. If type is user, it must be the user in the
            user_id claim of the token. If type is app, it must be empty.
    """

    type_: ConnectionOwnerType
    user_id: str | Unset = UNSET

    def to_dict(self) -> dict[str, Any]:
        type_ = self.type_.value

        user_id = self.user_id

        field_dict: dict[str, Any] = {}

        field_dict.update(
            {
                "type": type_,
            }
        )
        if user_id is not UNSET:
            field_dict["user_id"] = user_id

        return field_dict

    @classmethod
    def from_dict(cls, src_dict: Mapping[str, Any]) -> Self:
        d = dict(src_dict)
        type_ = ConnectionOwnerType._decode(d.pop("type"))

        user_id = d.pop("user_id", UNSET)

        connection_owner = cls(
            type_=type_,
            user_id=user_id,
        )

        return connection_owner
