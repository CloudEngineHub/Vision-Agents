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
    """A custom MCP server or HTTP API for the app's agents to connect to. An unknown field is refused rather than ignored.

    Attributes:
        id (str): Starts with custom_, which no built-in does, so a custom definition never stands in for one. Creating
            an id that exists stores the next revision, unless the newest already says the same.
        name (str):
        schemes (list[str] | None): How a connection may authenticate. Each must be a scheme this deployment has, except
            oauth2_client_credentials, which a custom connector cannot use: it needs a token endpoint a custom connector
            cannot set.
        endpoint (str | Unset): The MCP server, over Streamable HTTP: a public https URL without userinfo, query or
            fragment. An address on a private network, loopback or link-local is refused. Set this or http, not both.
        category (str | Unset):
        client (ConnectorClient | Unset): How the OAuth client a connection uses is registered, and how the client
            authenticates at the token endpoint.
        description (str | Unset):
        scopes (list[str] | None | Unset): The scopes a consent asks for, each an RFC 6749 scope token.
        http (CustomHTTPAPI | Unset): An HTTP API a custom connector calls, and the tools it offers an agent.
        sync_hash (str | Unset): The fingerprint of the file this definition was synced from, which the connector then
            carries. Absent for a write that is no sync: the connector then carries none. Sending a definition the newest
            revision already says with another hash stores no new revision and records the hash on that one.
        check_changes (bool | Unset): Refuse the create, with unsynced_changes (409), when the newest revision of the id
            carries no sync_hash, because no sync wrote it, and says something else than this definition: a sync would write
            over an edit made outside it, in the dashboard, say. The same definition is not refused. Omitted, the create
            stores the next revision, as a sync that means to write over the edit wants.
        identity (list[str] | None | Unset): The claims of the id_token that make the account id, in order, such as sub.
            A reconnect that signs in to another account is refused. Needs oauth2_code in schemes and openid in scopes.
        owner_email (bool | Unset): If true, a user's first consent must sign in with the email your backend gave for
            that user. Any other account is refused and nothing is stored. The check trusts the provider to verify emails:
            an id_token without email_verified is accepted. Needs oauth2_code in schemes and openid in scopes.
        rate_limit_per (ConnectorRateLimitScope | Unset): Which connections pause together after the provider answers
            429. app is every connection of the app, tenant every connection with the same first identity claim, and user
            every connection to the same account. Without identity, tenant and user pause only the connection that got the
            429.
        read_only (bool | Unset): If true, every tool of the MCP server only reads. Set it for a sensitive connector
            whose tools never write, so an agent config can grant them. The router trusts every tool the server lists, now
            and later, so set it only for a server you control. Only with endpoint. If you do not send it, the connector's
            tools may write.
        read_only_tools (list[str] | None | Unset): The tools of the MCP server that only read, by name, for a server
            that also has tools that write. Only with endpoint, and not with read_only.
        refresh_ttl_seconds (int | Unset): How long a refresh token lives, in seconds, counted from each time the
            provider issues one. Needs oauth2_code in schemes. If you do not send it, a connection does not know when its
            refresh token expires.
        revoke_on_delete (bool | Unset): If true, deleting a connection, its user, the app's OAuth client or the
            connector revokes the grant at the provider's revocation_endpoint (RFC 8414). Needs oauth2_code in schemes.
        sensitive (bool | Unset): If true, the connector's tools read private data. An agent config that binds it cannot
            also grant a tool that may send data out, unless a person approves each call of that tool. A config saved before
            you turn it on is kept, but opens no session while it breaks this rule. If you do not send it, the connector is
            not sensitive.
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
