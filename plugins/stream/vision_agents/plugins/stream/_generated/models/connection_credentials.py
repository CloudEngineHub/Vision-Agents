from __future__ import annotations

from collections.abc import Mapping
from typing import TYPE_CHECKING, Any, Self, TypeVar

from attrs import define as _attrs_define

from ..types import UNSET, Unset

if TYPE_CHECKING:
    from ..models.connection_credentials_values import ConnectionCredentialsValues


T = TypeVar("T", bound="ConnectionCredentials")


@_attrs_define
class ConnectionCredentials:
    """The credentials for a connection.

    Attributes:
        expected_revision (int): The revision of the connection that you last read. It must be the current revision of
            the connection. Otherwise, the response is a 409.
        values (ConnectionCredentialsValues | Unset): The credentials for the auth_scheme of the connection. No response
            contains them. For api_key, set api_key and header. For bearer, set token. For none, set no values. For
            oauth2_client_credentials, set client_id and client_secret. For oauth2_code, set access_token, refresh_token,
            expires_at and scope.
    """

    expected_revision: int
    values: ConnectionCredentialsValues | Unset = UNSET

    def to_dict(self) -> dict[str, Any]:
        expected_revision = self.expected_revision

        values: dict[str, Any] | Unset = UNSET
        if not isinstance(self.values, Unset):
            values = self.values.to_dict()

        field_dict: dict[str, Any] = {}

        field_dict.update(
            {
                "expected_revision": expected_revision,
            }
        )
        if values is not UNSET:
            field_dict["values"] = values

        return field_dict

    @classmethod
    def from_dict(cls, src_dict: Mapping[str, Any]) -> Self:
        from ..models.connection_credentials_values import ConnectionCredentialsValues

        d = dict(src_dict)
        expected_revision = d.pop("expected_revision")

        _values = d.pop("values", UNSET)
        values: ConnectionCredentialsValues | Unset
        if isinstance(_values, Unset):
            values = UNSET
        else:
            values = ConnectionCredentialsValues.from_dict(_values)

        connection_credentials = cls(
            expected_revision=expected_revision,
            values=values,
        )

        return connection_credentials
