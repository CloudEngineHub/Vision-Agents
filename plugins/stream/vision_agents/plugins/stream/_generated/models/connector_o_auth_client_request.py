from __future__ import annotations

from collections.abc import Mapping
from typing import Any, Self, TypeVar

from attrs import define as _attrs_define

from ..models.connector_o_auth_client_auth_method import ConnectorOAuthClientAuthMethod
from ..types import UNSET, Unset

T = TypeVar("T", bound="ConnectorOAuthClientRequest")


@_attrs_define
class ConnectorOAuthClientRequest:
    """Your own OAuth client at the provider of the connector. The router refuses an unknown field.

    Attributes:
        auth_method (ConnectorOAuthClientAuthMethod | Unset): The method that your own OAuth client uses to authenticate
            at the token endpoint (RFC 7591 section 2). With none, the client is a public client and has no secret. With
            client_secret_basic, the router sends the client secret in the Authorization header. With client_secret_post,
            the router sends the client secret in the request body.
        client_id (str | Unset): The client ID at the provider. For a connector that does not use oauth2_code, you can
            set only provider_app_id and signing_secret, with no client_id.
        client_secret (str | Unset): The client secret. The router encrypts it and never returns it. For the auth method
            none, it must be empty. For client_secret_basic and client_secret_post, it must not be empty.
        provider_app_id (str | Unset): The ID of the app at the provider, for example a Slack app ID (A012ABCD0A0). The
            router gets the events of the app at /v1/connectors/events/{id}/{provider_app_id}. It must not be "." or "..".
            If another app uses the same provider app, the response is a 409.
        signing_secret (str | Unset): The secret that the provider uses to sign the events of the app, for example the
            signing secret of a Slack app. If you set it, provider_app_id must not be empty and the connector must get
            events from your own provider app. The router encrypts it and never returns it.
    """

    auth_method: ConnectorOAuthClientAuthMethod | Unset = UNSET
    client_id: str | Unset = UNSET
    client_secret: str | Unset = UNSET
    provider_app_id: str | Unset = UNSET
    signing_secret: str | Unset = UNSET

    def to_dict(self) -> dict[str, Any]:
        auth_method: str | Unset = UNSET
        if not isinstance(self.auth_method, Unset):
            auth_method = self.auth_method.value

        client_id = self.client_id

        client_secret = self.client_secret

        provider_app_id = self.provider_app_id

        signing_secret = self.signing_secret

        field_dict: dict[str, Any] = {}

        field_dict.update({})
        if auth_method is not UNSET:
            field_dict["auth_method"] = auth_method
        if client_id is not UNSET:
            field_dict["client_id"] = client_id
        if client_secret is not UNSET:
            field_dict["client_secret"] = client_secret
        if provider_app_id is not UNSET:
            field_dict["provider_app_id"] = provider_app_id
        if signing_secret is not UNSET:
            field_dict["signing_secret"] = signing_secret

        return field_dict

    @classmethod
    def from_dict(cls, src_dict: Mapping[str, Any]) -> Self:
        d = dict(src_dict)
        _auth_method = d.pop("auth_method", UNSET)
        auth_method: ConnectorOAuthClientAuthMethod | Unset
        if isinstance(_auth_method, Unset):
            auth_method = UNSET
        else:
            auth_method = ConnectorOAuthClientAuthMethod._decode(_auth_method)

        client_id = d.pop("client_id", UNSET)

        client_secret = d.pop("client_secret", UNSET)

        provider_app_id = d.pop("provider_app_id", UNSET)

        signing_secret = d.pop("signing_secret", UNSET)

        connector_o_auth_client_request = cls(
            auth_method=auth_method,
            client_id=client_id,
            client_secret=client_secret,
            provider_app_id=provider_app_id,
            signing_secret=signing_secret,
        )

        return connector_o_auth_client_request
