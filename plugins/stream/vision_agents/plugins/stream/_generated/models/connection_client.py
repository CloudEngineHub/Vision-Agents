from __future__ import annotations

from collections.abc import Mapping
from typing import Any, Self, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..models.connector_client_registration_method import (
    ConnectorClientRegistrationMethod,
)

T = TypeVar("T", bound="ConnectionClient")


@_attrs_define
class ConnectionClient:
    """The OAuth client that the grant of a connection was issued to. The response does not contain the client secret.

    Attributes:
        client_id (str): The ID of the OAuth client. It is not a secret (RFC 6749, section 2.2). For dcr, it is the ID
            that the provider gave when the router registered the client during the consent.
        registration (ConnectorClientRegistrationMethod): How an OAuth client is registered. With operator, the client
            is the client of this deployment. With customer, you registered the client. With managed, the router created the
            client for you (PUT /v1/agents/connectors/{id}/provider-app). With dcr, the router registers a client at the
            consent (RFC 7591). With cimd, a client ID metadata document identifies the client.
    """

    client_id: str
    registration: ConnectorClientRegistrationMethod
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        client_id = self.client_id

        registration = self.registration.value

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "client_id": client_id,
                "registration": registration,
            }
        )

        return field_dict

    @classmethod
    def from_dict(cls, src_dict: Mapping[str, Any]) -> Self:
        d = dict(src_dict)
        client_id = d.pop("client_id")

        registration = ConnectorClientRegistrationMethod._decode(d.pop("registration"))

        connection_client = cls(
            client_id=client_id,
            registration=registration,
        )

        connection_client.additional_properties = d
        return connection_client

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
