from __future__ import annotations

from collections.abc import Mapping
from typing import TYPE_CHECKING, Any, Self, TypeVar, cast

from attrs import define as _attrs_define

from ..models.connector_rate_limit_scope import ConnectorRateLimitScope
from ..types import UNSET, Unset

if TYPE_CHECKING:
    from ..models.connector_client import ConnectorClient
    from ..models.custom_httpapi import CustomHTTPAPI


T = TypeVar("T", bound="CustomConnectorRequest")


@_attrs_define
class CustomConnectorRequest:
    """A custom connector: an MCP server or an HTTP API for your agents.

    Attributes:
        id (str): The ID of the connector. If a connector with this ID exists, the router stores a new revision of it,
            unless the latest revision has the same definition.
        name (str):
        schemes (list[str] | None): The auth schemes that a connection can use. Each scheme must be available on this
            deployment. The schemes must be unique. A custom connector cannot use oauth2_client_credentials. An http custom
            connector cannot use oauth2_code. If you set oauth2_code, client.registration must not be empty.
        endpoint (str | Unset): The URL of the MCP server, over Streamable HTTP. It must be a public https URL with no
            userinfo, query or fragment. You cannot set both endpoint and http.
        category (str | Unset):
        client (ConnectorClient | Unset): How the OAuth client of a connection is registered, and how the client
            authenticates at the token endpoint.
        description (str | Unset):
        scopes (list[str] | None | Unset): The scopes that a consent requests.
        http (CustomHTTPAPI | Unset): An HTTP API that a custom connector calls, and its tools for agents.
        sync_hash (str | Unset): The fingerprint of the file that the CLI syncs the connector from. The router stores it
            on the revision. By default, the revision has no sync hash.
        check_changes (bool | Unset): If true, the router refuses a changed definition if the latest revision has no
            sync_hash. A revision has no sync_hash if a write that is not a sync stored it, for example in the dashboard. By
            default, the router stores the next revision.
        identity (list[str] | None | Unset): The claims of the id_token that make the account ID, in order, for example
            sub. The router refuses a reconnect that signs in to another account. It needs oauth2_code in schemes and openid
            in scopes.
        owner_email (bool | Unset): If true, the first consent of a user must sign in with the email that your backend
            gave for that user. The router refuses any other account and stores nothing. The router trusts the provider to
            verify emails, so it accepts an id_token without email_verified. It needs oauth2_code in schemes and openid in
            scopes.
        rate_limit_per (ConnectorRateLimitScope | Unset): The connections that pause together after the provider answers
            429. With app, all connections of the app pause. With tenant, all connections with the same first identity claim
            pause. With user, all connections to the same account pause. Without identity, tenant and user pause only the
            connection that got the 429.
        read_only (bool | Unset): If true, each tool of the MCP server only reads. Set it for a sensitive connector
            whose tools never write, so that an agent config can grant them. The router trusts each tool that the server
            lists, now and later. Set it only for a server that you control. You can set it only with endpoint. By default,
            the tools of the connector can write.
        read_only_tools (list[str] | None | Unset): The names of the tools of the MCP server that only read, for a
            server that also has tools that write. You can set it only with endpoint, and not with read_only.
        refresh_ttl_seconds (int | Unset): The lifetime of a refresh token, in seconds, from each time the provider
            issues one. It needs oauth2_code in schemes. By default, a connection does not know when its refresh token
            expires.
        revoke_on_delete (bool | Unset): If true, the router revokes the grant at the revocation_endpoint of the
            provider (RFC 8414) when it deletes a connection. It does the same when it deletes the user of the connection,
            the OAuth client of the app or the connector. It needs oauth2_code in schemes.
        sensitive (bool | Unset): If true, the tools of the connector read private data. An agent config that binds the
            connector cannot also grant a tool that can send data out, unless a person approves each call of that tool. By
            default, the connector is not sensitive.
    """

    id: str
    name: str
    schemes: list[str] | None
    endpoint: str | Unset = UNSET
    category: str | Unset = UNSET
    client: ConnectorClient | Unset = UNSET
    description: str | Unset = UNSET
    scopes: list[str] | None | Unset = UNSET
    http: CustomHTTPAPI | Unset = UNSET
    sync_hash: str | Unset = UNSET
    check_changes: bool | Unset = UNSET
    identity: list[str] | None | Unset = UNSET
    owner_email: bool | Unset = UNSET
    rate_limit_per: ConnectorRateLimitScope | Unset = UNSET
    read_only: bool | Unset = UNSET
    read_only_tools: list[str] | None | Unset = UNSET
    refresh_ttl_seconds: int | Unset = UNSET
    revoke_on_delete: bool | Unset = UNSET
    sensitive: bool | Unset = UNSET

    def to_dict(self) -> dict[str, Any]:
        id = self.id

        name = self.name

        schemes: list[str] | None
        if isinstance(self.schemes, list):
            schemes = self.schemes

        else:
            schemes = self.schemes

        endpoint = self.endpoint

        category = self.category

        client: dict[str, Any] | Unset = UNSET
        if not isinstance(self.client, Unset):
            client = self.client.to_dict()

        description = self.description

        scopes: list[str] | None | Unset
        if isinstance(self.scopes, Unset):
            scopes = UNSET
        elif isinstance(self.scopes, list):
            scopes = self.scopes

        else:
            scopes = self.scopes

        http: dict[str, Any] | Unset = UNSET
        if not isinstance(self.http, Unset):
            http = self.http.to_dict()

        sync_hash = self.sync_hash

        check_changes = self.check_changes

        identity: list[str] | None | Unset
        if isinstance(self.identity, Unset):
            identity = UNSET
        elif isinstance(self.identity, list):
            identity = self.identity

        else:
            identity = self.identity

        owner_email = self.owner_email

        rate_limit_per: str | Unset = UNSET
        if not isinstance(self.rate_limit_per, Unset):
            rate_limit_per = self.rate_limit_per.value

        read_only = self.read_only

        read_only_tools: list[str] | None | Unset
        if isinstance(self.read_only_tools, Unset):
            read_only_tools = UNSET
        elif isinstance(self.read_only_tools, list):
            read_only_tools = self.read_only_tools

        else:
            read_only_tools = self.read_only_tools

        refresh_ttl_seconds = self.refresh_ttl_seconds

        revoke_on_delete = self.revoke_on_delete

        sensitive = self.sensitive

        field_dict: dict[str, Any] = {}

        field_dict.update(
            {
                "id": id,
                "name": name,
                "schemes": schemes,
            }
        )
        if endpoint is not UNSET:
            field_dict["endpoint"] = endpoint
        if category is not UNSET:
            field_dict["category"] = category
        if client is not UNSET:
            field_dict["client"] = client
        if description is not UNSET:
            field_dict["description"] = description
        if scopes is not UNSET:
            field_dict["scopes"] = scopes
        if http is not UNSET:
            field_dict["http"] = http
        if sync_hash is not UNSET:
            field_dict["sync_hash"] = sync_hash
        if check_changes is not UNSET:
            field_dict["check_changes"] = check_changes
        if identity is not UNSET:
            field_dict["identity"] = identity
        if owner_email is not UNSET:
            field_dict["owner_email"] = owner_email
        if rate_limit_per is not UNSET:
            field_dict["rate_limit_per"] = rate_limit_per
        if read_only is not UNSET:
            field_dict["read_only"] = read_only
        if read_only_tools is not UNSET:
            field_dict["read_only_tools"] = read_only_tools
        if refresh_ttl_seconds is not UNSET:
            field_dict["refresh_ttl_seconds"] = refresh_ttl_seconds
        if revoke_on_delete is not UNSET:
            field_dict["revoke_on_delete"] = revoke_on_delete
        if sensitive is not UNSET:
            field_dict["sensitive"] = sensitive

        return field_dict

    @classmethod
    def from_dict(cls, src_dict: Mapping[str, Any]) -> Self:
        from ..models.connector_client import ConnectorClient
        from ..models.custom_httpapi import CustomHTTPAPI

        d = dict(src_dict)
        id = d.pop("id")

        name = d.pop("name")

        def _parse_schemes(data: object) -> list[str] | None:
            if data is None:
                return data
            try:
                if not isinstance(data, list):
                    raise TypeError()
                schemes_type_0 = cast(list[str], data)

                return schemes_type_0
            except (TypeError, ValueError, AttributeError, KeyError):
                pass
            return cast(list[str] | None, data)

        schemes = _parse_schemes(d.pop("schemes"))

        endpoint = d.pop("endpoint", UNSET)

        category = d.pop("category", UNSET)

        _client = d.pop("client", UNSET)
        client: ConnectorClient | Unset
        if isinstance(_client, Unset):
            client = UNSET
        else:
            client = ConnectorClient.from_dict(_client)

        description = d.pop("description", UNSET)

        def _parse_scopes(data: object) -> list[str] | None | Unset:
            if data is None:
                return data
            if isinstance(data, Unset):
                return data
            try:
                if not isinstance(data, list):
                    raise TypeError()
                scopes_type_0 = cast(list[str], data)

                return scopes_type_0
            except (TypeError, ValueError, AttributeError, KeyError):
                pass
            return cast(list[str] | None | Unset, data)

        scopes = _parse_scopes(d.pop("scopes", UNSET))

        _http = d.pop("http", UNSET)
        http: CustomHTTPAPI | Unset
        if isinstance(_http, Unset):
            http = UNSET
        else:
            http = CustomHTTPAPI.from_dict(_http)

        sync_hash = d.pop("sync_hash", UNSET)

        check_changes = d.pop("check_changes", UNSET)

        def _parse_identity(data: object) -> list[str] | None | Unset:
            if data is None:
                return data
            if isinstance(data, Unset):
                return data
            try:
                if not isinstance(data, list):
                    raise TypeError()
                identity_type_0 = cast(list[str], data)

                return identity_type_0
            except (TypeError, ValueError, AttributeError, KeyError):
                pass
            return cast(list[str] | None | Unset, data)

        identity = _parse_identity(d.pop("identity", UNSET))

        owner_email = d.pop("owner_email", UNSET)

        _rate_limit_per = d.pop("rate_limit_per", UNSET)
        rate_limit_per: ConnectorRateLimitScope | Unset
        if isinstance(_rate_limit_per, Unset):
            rate_limit_per = UNSET
        else:
            rate_limit_per = ConnectorRateLimitScope._decode(_rate_limit_per)

        read_only = d.pop("read_only", UNSET)

        def _parse_read_only_tools(data: object) -> list[str] | None | Unset:
            if data is None:
                return data
            if isinstance(data, Unset):
                return data
            try:
                if not isinstance(data, list):
                    raise TypeError()
                read_only_tools_type_0 = cast(list[str], data)

                return read_only_tools_type_0
            except (TypeError, ValueError, AttributeError, KeyError):
                pass
            return cast(list[str] | None | Unset, data)

        read_only_tools = _parse_read_only_tools(d.pop("read_only_tools", UNSET))

        refresh_ttl_seconds = d.pop("refresh_ttl_seconds", UNSET)

        revoke_on_delete = d.pop("revoke_on_delete", UNSET)

        sensitive = d.pop("sensitive", UNSET)

        custom_connector_request = cls(
            id=id,
            name=name,
            schemes=schemes,
            endpoint=endpoint,
            category=category,
            client=client,
            description=description,
            scopes=scopes,
            http=http,
            sync_hash=sync_hash,
            check_changes=check_changes,
            identity=identity,
            owner_email=owner_email,
            rate_limit_per=rate_limit_per,
            read_only=read_only,
            read_only_tools=read_only_tools,
            refresh_ttl_seconds=refresh_ttl_seconds,
            revoke_on_delete=revoke_on_delete,
            sensitive=sensitive,
        )

        return custom_connector_request
