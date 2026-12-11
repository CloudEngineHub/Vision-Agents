from __future__ import annotations

import datetime
from collections.abc import Mapping
from typing import TYPE_CHECKING, Any, Self, TypeVar, cast

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..models.connector_rate_limit_scope import ConnectorRateLimitScope
from ..types import UNSET, Unset

if TYPE_CHECKING:
    from ..models.connector_binding_use import ConnectorBindingUse
    from ..models.connector_client import ConnectorClient
    from ..models.connector_input import ConnectorInput
    from ..models.connector_provider_app_fields import ConnectorProviderAppFields
    from ..models.connector_sandbox import ConnectorSandbox
    from ..models.connector_setup import ConnectorSetup
    from ..models.connector_source import ConnectorSource


T = TypeVar("T", bound="Connector")


@_attrs_define
class Connector:
    """A provider that agents can reach through a connection. It is a built-in connector or one of your custom connectors.

    Attributes:
        channel (bool): If true, the connector is an inbound channel. The provider sends messages to the router, and
            agents answer them.
        client (ConnectorClient): How the OAuth client of a connection is registered, and how the client authenticates
            at the token endpoint.
        created_at (datetime.datetime): The time when the router stored this revision.
        custom (bool): If true, the connector is one of your custom connectors.
        id (str): The ID of the connector. The ID of a custom connector starts with custom_. The ID of a built-in
            connector does not.
        inputs (list[ConnectorInput] | None): The inputs that you set when you create a connection, for example a region
            or a shop.
        name (str):
        revision (int): The revision of the connector. A new connection uses the latest revision.
        schemes (list[str] | None): The auth schemes that a connection can use, for example oauth2_code.
        scopes (list[str] | None): The scopes that a consent requests.
        sources (list[ConnectorSource]): Deprecated: use tool_sources.
        tool_sources (list[ConnectorSource] | Unset): The sources of the tools of the connector. Each item shows only
            the kind of the source. A custom connector with endpoint has a source of the kind mcp. A custom connector with
            http has a source of the kind http.
        category (str | Unset):
        description (str | Unset):
        provider_app (ConnectorProviderAppFields | Unset): The provider app of the customer that the router uses to
            verify the events of a channel.
        redirect_uri (str | Unset): The redirect URI to register in the OAuth client at the provider. After a consent,
            the provider sends the browser to this URI. Only a connector with the scheme oauth2_code has it. It is absent if
            this deployment has no public URL.
        sandbox (ConnectorSandbox | Unset): Access to the API of the provider from the sandbox of an agent, with the
            credential of a connection.
        setup (ConnectorSetup | Unset): The setup at the provider before the first consent.
        sync_hash (str | Unset): The fingerprint of the file of the last CLI sync of the connector. It is absent for a
            built-in connector, and if the last write of the connector was not a sync.
        identity (list[str] | Unset): The claims of the id_token that make the account ID, in order. It is present only
            for a custom connector.
        owner_email (bool | Unset): If true, the first consent of a user must sign in with the email that you gave for
            that user. It is present only for a custom connector.
        rate_limit_per (ConnectorRateLimitScope | Unset): The connections that pause together after the provider answers
            429. With app, all connections of the app pause. With tenant, all connections with the same first identity claim
            pause. With user, all connections to the same account pause. Without identity, tenant and user pause only the
            connection that got the 429.
        refresh_ttl_seconds (int | Unset): The lifetime of a refresh token, in seconds. It is present only for a custom
            connector.
        revoke_on_delete (bool | Unset): If true, the router revokes the grant at the provider when it deletes a
            connection. It is present only for a custom connector.
        sensitive (bool | Unset): If true, the tools of the connector read private data. It is present only for a custom
            connector.
        bound_by (list[ConnectorBindingUse] | Unset): The bindings of the agent configs of the app that name this
            connector, sorted by config name and then alias. A forced delete does not change them, so read them before a
            forced delete. Only a get of one connector returns it, not the list. It is absent if no agent config binds the
            connector.
        scope_subset (list[str] | Unset): The scopes that a consent asks for. Only a get of one connector returns it. It
            is absent if a consent asks for all the scopes of the connector.
        scopes_narrowable (bool | Unset): If true, the app can set the scopes that a consent asks for, with PUT
            /v1/agents/connectors/{id}/scopes.
    """

    channel: bool
    client: ConnectorClient
    created_at: datetime.datetime
    custom: bool
    id: str
    inputs: list[ConnectorInput] | None
    name: str
    revision: int
    schemes: list[str] | None
    scopes: list[str] | None
    sources: list[ConnectorSource]
    tool_sources: list[ConnectorSource] | Unset = UNSET
    category: str | Unset = UNSET
    description: str | Unset = UNSET
    provider_app: ConnectorProviderAppFields | Unset = UNSET
    redirect_uri: str | Unset = UNSET
    sandbox: ConnectorSandbox | Unset = UNSET
    setup: ConnectorSetup | Unset = UNSET
    sync_hash: str | Unset = UNSET
    identity: list[str] | Unset = UNSET
    owner_email: bool | Unset = UNSET
    rate_limit_per: ConnectorRateLimitScope | Unset = UNSET
    refresh_ttl_seconds: int | Unset = UNSET
    revoke_on_delete: bool | Unset = UNSET
    sensitive: bool | Unset = UNSET
    bound_by: list[ConnectorBindingUse] | Unset = UNSET
    scope_subset: list[str] | Unset = UNSET
    scopes_narrowable: bool | Unset = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        channel = self.channel

        client = self.client.to_dict()

        created_at = self.created_at.isoformat()

        custom = self.custom

        id = self.id

        inputs: list[dict[str, Any]] | None
        if isinstance(self.inputs, list):
            inputs = []
            for inputs_type_0_item_data in self.inputs:
                inputs_type_0_item = inputs_type_0_item_data.to_dict()
                inputs.append(inputs_type_0_item)

        else:
            inputs = self.inputs

        name = self.name

        revision = self.revision

        schemes: list[str] | None
        if isinstance(self.schemes, list):
            schemes = self.schemes

        else:
            schemes = self.schemes

        scopes: list[str] | None
        if isinstance(self.scopes, list):
            scopes = self.scopes

        else:
            scopes = self.scopes

        sources = []
        for sources_item_data in self.sources:
            sources_item = sources_item_data.to_dict()
            sources.append(sources_item)

        tool_sources: list[dict[str, Any]] | Unset = UNSET
        if not isinstance(self.tool_sources, Unset):
            tool_sources = []
            for tool_sources_item_data in self.tool_sources:
                tool_sources_item = tool_sources_item_data.to_dict()
                tool_sources.append(tool_sources_item)

        category = self.category

        description = self.description

        provider_app: dict[str, Any] | Unset = UNSET
        if not isinstance(self.provider_app, Unset):
            provider_app = self.provider_app.to_dict()

        redirect_uri = self.redirect_uri

        sandbox: dict[str, Any] | Unset = UNSET
        if not isinstance(self.sandbox, Unset):
            sandbox = self.sandbox.to_dict()

        setup: dict[str, Any] | Unset = UNSET
        if not isinstance(self.setup, Unset):
            setup = self.setup.to_dict()

        sync_hash = self.sync_hash

        identity: list[str] | Unset = UNSET
        if not isinstance(self.identity, Unset):
            identity = self.identity

        owner_email = self.owner_email

        rate_limit_per: str | Unset = UNSET
        if not isinstance(self.rate_limit_per, Unset):
            rate_limit_per = self.rate_limit_per.value

        refresh_ttl_seconds = self.refresh_ttl_seconds

        revoke_on_delete = self.revoke_on_delete

        sensitive = self.sensitive

        bound_by: list[dict[str, Any]] | Unset = UNSET
        if not isinstance(self.bound_by, Unset):
            bound_by = []
            for bound_by_item_data in self.bound_by:
                bound_by_item = bound_by_item_data.to_dict()
                bound_by.append(bound_by_item)

        scope_subset: list[str] | Unset = UNSET
        if not isinstance(self.scope_subset, Unset):
            scope_subset = self.scope_subset

        scopes_narrowable = self.scopes_narrowable

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "channel": channel,
                "client": client,
                "created_at": created_at,
                "custom": custom,
                "id": id,
                "inputs": inputs,
                "name": name,
                "revision": revision,
                "schemes": schemes,
                "scopes": scopes,
                "sources": sources,
            }
        )
        if tool_sources is not UNSET:
            field_dict["tool_sources"] = tool_sources
        if category is not UNSET:
            field_dict["category"] = category
        if description is not UNSET:
            field_dict["description"] = description
        if provider_app is not UNSET:
            field_dict["provider_app"] = provider_app
        if redirect_uri is not UNSET:
            field_dict["redirect_uri"] = redirect_uri
        if sandbox is not UNSET:
            field_dict["sandbox"] = sandbox
        if setup is not UNSET:
            field_dict["setup"] = setup
        if sync_hash is not UNSET:
            field_dict["sync_hash"] = sync_hash
        if identity is not UNSET:
            field_dict["identity"] = identity
        if owner_email is not UNSET:
            field_dict["owner_email"] = owner_email
        if rate_limit_per is not UNSET:
            field_dict["rate_limit_per"] = rate_limit_per
        if refresh_ttl_seconds is not UNSET:
            field_dict["refresh_ttl_seconds"] = refresh_ttl_seconds
        if revoke_on_delete is not UNSET:
            field_dict["revoke_on_delete"] = revoke_on_delete
        if sensitive is not UNSET:
            field_dict["sensitive"] = sensitive
        if bound_by is not UNSET:
            field_dict["bound_by"] = bound_by
        if scope_subset is not UNSET:
            field_dict["scope_subset"] = scope_subset
        if scopes_narrowable is not UNSET:
            field_dict["scopes_narrowable"] = scopes_narrowable

        return field_dict

    @classmethod
    def from_dict(cls, src_dict: Mapping[str, Any]) -> Self:
        from ..models.connector_binding_use import ConnectorBindingUse
        from ..models.connector_client import ConnectorClient
        from ..models.connector_input import ConnectorInput
        from ..models.connector_provider_app_fields import ConnectorProviderAppFields
        from ..models.connector_sandbox import ConnectorSandbox
        from ..models.connector_setup import ConnectorSetup
        from ..models.connector_source import ConnectorSource

        d = dict(src_dict)
        channel = d.pop("channel")

        client = ConnectorClient.from_dict(d.pop("client"))

        created_at = datetime.datetime.fromisoformat(d.pop("created_at"))

        custom = d.pop("custom")

        id = d.pop("id")

        def _parse_inputs(data: object) -> list[ConnectorInput] | None:
            if data is None:
                return data
            try:
                if not isinstance(data, list):
                    raise TypeError()
                inputs_type_0 = []
                _inputs_type_0 = data
                for inputs_type_0_item_data in _inputs_type_0:
                    inputs_type_0_item = ConnectorInput.from_dict(
                        inputs_type_0_item_data
                    )

                    inputs_type_0.append(inputs_type_0_item)

                return inputs_type_0
            except (TypeError, ValueError, AttributeError, KeyError):
                pass
            return cast(list[ConnectorInput] | None, data)

        inputs = _parse_inputs(d.pop("inputs"))

        name = d.pop("name")

        revision = d.pop("revision")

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

        def _parse_scopes(data: object) -> list[str] | None:
            if data is None:
                return data
            try:
                if not isinstance(data, list):
                    raise TypeError()
                scopes_type_0 = cast(list[str], data)

                return scopes_type_0
            except (TypeError, ValueError, AttributeError, KeyError):
                pass
            return cast(list[str] | None, data)

        scopes = _parse_scopes(d.pop("scopes"))

        sources = []
        _sources = d.pop("sources")
        for sources_item_data in _sources:
            sources_item = ConnectorSource.from_dict(sources_item_data)

            sources.append(sources_item)

        _tool_sources = d.pop("tool_sources", UNSET)
        tool_sources: list[ConnectorSource] | Unset = UNSET
        if _tool_sources is not UNSET:
            tool_sources = []
            for tool_sources_item_data in _tool_sources:
                tool_sources_item = ConnectorSource.from_dict(tool_sources_item_data)

                tool_sources.append(tool_sources_item)

        category = d.pop("category", UNSET)

        description = d.pop("description", UNSET)

        _provider_app = d.pop("provider_app", UNSET)
        provider_app: ConnectorProviderAppFields | Unset
        if isinstance(_provider_app, Unset):
            provider_app = UNSET
        else:
            provider_app = ConnectorProviderAppFields.from_dict(_provider_app)

        redirect_uri = d.pop("redirect_uri", UNSET)

        _sandbox = d.pop("sandbox", UNSET)
        sandbox: ConnectorSandbox | Unset
        if isinstance(_sandbox, Unset):
            sandbox = UNSET
        else:
            sandbox = ConnectorSandbox.from_dict(_sandbox)

        _setup = d.pop("setup", UNSET)
        setup: ConnectorSetup | Unset
        if isinstance(_setup, Unset):
            setup = UNSET
        else:
            setup = ConnectorSetup.from_dict(_setup)

        sync_hash = d.pop("sync_hash", UNSET)

        identity = cast(list[str], d.pop("identity", UNSET))

        owner_email = d.pop("owner_email", UNSET)

        _rate_limit_per = d.pop("rate_limit_per", UNSET)
        rate_limit_per: ConnectorRateLimitScope | Unset
        if isinstance(_rate_limit_per, Unset):
            rate_limit_per = UNSET
        else:
            rate_limit_per = ConnectorRateLimitScope._decode(_rate_limit_per)

        refresh_ttl_seconds = d.pop("refresh_ttl_seconds", UNSET)

        revoke_on_delete = d.pop("revoke_on_delete", UNSET)

        sensitive = d.pop("sensitive", UNSET)

        _bound_by = d.pop("bound_by", UNSET)
        bound_by: list[ConnectorBindingUse] | Unset = UNSET
        if _bound_by is not UNSET:
            bound_by = []
            for bound_by_item_data in _bound_by:
                bound_by_item = ConnectorBindingUse.from_dict(bound_by_item_data)

                bound_by.append(bound_by_item)

        scope_subset = cast(list[str], d.pop("scope_subset", UNSET))

        scopes_narrowable = d.pop("scopes_narrowable", UNSET)

        connector = cls(
            channel=channel,
            client=client,
            created_at=created_at,
            custom=custom,
            id=id,
            inputs=inputs,
            name=name,
            revision=revision,
            schemes=schemes,
            scopes=scopes,
            sources=sources,
            tool_sources=tool_sources,
            category=category,
            description=description,
            provider_app=provider_app,
            redirect_uri=redirect_uri,
            sandbox=sandbox,
            setup=setup,
            sync_hash=sync_hash,
            identity=identity,
            owner_email=owner_email,
            rate_limit_per=rate_limit_per,
            refresh_ttl_seconds=refresh_ttl_seconds,
            revoke_on_delete=revoke_on_delete,
            sensitive=sensitive,
            bound_by=bound_by,
            scope_subset=scope_subset,
            scopes_narrowable=scopes_narrowable,
        )

        connector.additional_properties = d
        return connector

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
