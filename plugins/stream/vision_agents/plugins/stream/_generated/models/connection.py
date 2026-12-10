from __future__ import annotations

import datetime
from collections.abc import Mapping
from typing import TYPE_CHECKING, Any, Self, TypeVar, cast

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..models.connection_definition_status import ConnectionDefinitionStatus
from ..models.connection_status import ConnectionStatus
from ..types import UNSET, Unset

if TYPE_CHECKING:
    from ..models.connection_client import ConnectionClient
    from ..models.connection_inputs import ConnectionInputs
    from ..models.connection_last_validation import ConnectionLastValidation
    from ..models.connection_metadata import ConnectionMetadata
    from ..models.connection_owner import ConnectionOwner
    from ..models.connection_use import ConnectionUse


T = TypeVar("T", bound="Connection")


@_attrs_define
class Connection:
    """An account at a connector, owned by the app or by one of its users. The response does not contain the credentials.

    Attributes:
        auth_scheme (str): The auth scheme of the connection, one of the schemes of the connector.
        connector_id (str):
        created_at (datetime.datetime):
        definition_revision (int): The revision of the connector that the connection uses. A consent that connects the
            connection moves it to the latest revision. For a bearer, api_key or none connection, a new save of the
            credentials also moves it to the latest revision, if that revision accepts the auth_scheme and the inputs of the
            connection.
        definition_status (ConnectionDefinitionStatus): How the revision of a connection compares with the latest
            revision of its connector. With current, the connection uses the latest revision, or an earlier revision that
            differs only in fields that a connection does not use. With outdated, a later revision changes fields that the
            connection uses. With broken, the revision of the connection is marked as broken, and the connection gets no
            credential until it moves to the latest revision. A consent that connects the connection again moves it to the
            latest revision. For a bearer, api_key or none connection, a new save of the credentials also moves it.
        granted_scopes (list[str] | None):
        id (str):
        inputs (ConnectionInputs): The inputs of the connection. An input that is not optional and that you did not set
            has its default value.
        metadata (ConnectionMetadata): Data about the account from the provider, for example a workspace ID. It is empty
            until the account connects.
        owner (ConnectionOwner): The owner of a connection: the app or one user of the app.
        revision (int): The revision of the credentials. It starts at 1 and increases by 1 with each new credential.
        status (ConnectionStatus): The state of a connection. With pending, no account is connected yet. With connected,
            an account is connected. With needs_reauthorization, the provider does not accept the credential: connect the
            account again. With disconnected, the connection is deleted.
        updated_at (datetime.datetime):
        used_by (list[ConnectionUse] | None): The bindings of agent configs that use this connection as their fixed
            connection. A binding that uses the connection of the session caller is not in the list.
        account_id (str | Unset): The ID of the account at the provider. The router sets it when the account connects,
            if the provider gives it.
        client (ConnectionClient | Unset): The OAuth client that the grant of a connection was issued to. The response
            does not contain the client secret.
        definition_broken_reason (str | Unset): The reason why the connector marks definition_revision as broken. It is
            set only if definition_status is broken.
        expires_at (datetime.datetime | Unset): The expiry time of the current credential. It is absent if the
            connection has no credential or the credential does not expire.
        label (str | Unset):
        last_validation (ConnectionLastValidation | Unset): The stored result of the last validation of a connection. If
            the provider refuses a bearer or api_key credential with a 4xx status other than 429, the validation also moves
            the connection to needs_reauthorization.
    """

    auth_scheme: str
    connector_id: str
    created_at: datetime.datetime
    definition_revision: int
    definition_status: ConnectionDefinitionStatus
    granted_scopes: list[str] | None
    id: str
    inputs: ConnectionInputs
    metadata: ConnectionMetadata
    owner: ConnectionOwner
    revision: int
    status: ConnectionStatus
    updated_at: datetime.datetime
    used_by: list[ConnectionUse] | None
    account_id: str | Unset = UNSET
    client: ConnectionClient | Unset = UNSET
    definition_broken_reason: str | Unset = UNSET
    expires_at: datetime.datetime | Unset = UNSET
    label: str | Unset = UNSET
    last_validation: ConnectionLastValidation | Unset = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        auth_scheme = self.auth_scheme

        connector_id = self.connector_id

        created_at = self.created_at.isoformat()

        definition_revision = self.definition_revision

        definition_status = self.definition_status.value

        granted_scopes: list[str] | None
        if isinstance(self.granted_scopes, list):
            granted_scopes = self.granted_scopes

        else:
            granted_scopes = self.granted_scopes

        id = self.id

        inputs = self.inputs.to_dict()

        metadata = self.metadata.to_dict()

        owner = self.owner.to_dict()

        revision = self.revision

        status = self.status.value

        updated_at = self.updated_at.isoformat()

        used_by: list[dict[str, Any]] | None
        if isinstance(self.used_by, list):
            used_by = []
            for used_by_type_0_item_data in self.used_by:
                used_by_type_0_item = used_by_type_0_item_data.to_dict()
                used_by.append(used_by_type_0_item)

        else:
            used_by = self.used_by

        account_id = self.account_id

        client: dict[str, Any] | Unset = UNSET
        if not isinstance(self.client, Unset):
            client = self.client.to_dict()

        definition_broken_reason = self.definition_broken_reason

        expires_at: str | Unset = UNSET
        if not isinstance(self.expires_at, Unset):
            expires_at = self.expires_at.isoformat()

        label = self.label

        last_validation: dict[str, Any] | Unset = UNSET
        if not isinstance(self.last_validation, Unset):
            last_validation = self.last_validation.to_dict()

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "auth_scheme": auth_scheme,
                "connector_id": connector_id,
                "created_at": created_at,
                "definition_revision": definition_revision,
                "definition_status": definition_status,
                "granted_scopes": granted_scopes,
                "id": id,
                "inputs": inputs,
                "metadata": metadata,
                "owner": owner,
                "revision": revision,
                "status": status,
                "updated_at": updated_at,
                "used_by": used_by,
            }
        )
        if account_id is not UNSET:
            field_dict["account_id"] = account_id
        if client is not UNSET:
            field_dict["client"] = client
        if definition_broken_reason is not UNSET:
            field_dict["definition_broken_reason"] = definition_broken_reason
        if expires_at is not UNSET:
            field_dict["expires_at"] = expires_at
        if label is not UNSET:
            field_dict["label"] = label
        if last_validation is not UNSET:
            field_dict["last_validation"] = last_validation

        return field_dict

    @classmethod
    def from_dict(cls, src_dict: Mapping[str, Any]) -> Self:
        from ..models.connection_client import ConnectionClient
        from ..models.connection_inputs import ConnectionInputs
        from ..models.connection_last_validation import ConnectionLastValidation
        from ..models.connection_metadata import ConnectionMetadata
        from ..models.connection_owner import ConnectionOwner
        from ..models.connection_use import ConnectionUse

        d = dict(src_dict)
        auth_scheme = d.pop("auth_scheme")

        connector_id = d.pop("connector_id")

        created_at = datetime.datetime.fromisoformat(d.pop("created_at"))

        definition_revision = d.pop("definition_revision")

        definition_status = ConnectionDefinitionStatus._decode(
            d.pop("definition_status")
        )

        def _parse_granted_scopes(data: object) -> list[str] | None:
            if data is None:
                return data
            try:
                if not isinstance(data, list):
                    raise TypeError()
                granted_scopes_type_0 = cast(list[str], data)

                return granted_scopes_type_0
            except (TypeError, ValueError, AttributeError, KeyError):
                pass
            return cast(list[str] | None, data)

        granted_scopes = _parse_granted_scopes(d.pop("granted_scopes"))

        id = d.pop("id")

        inputs = ConnectionInputs.from_dict(d.pop("inputs"))

        metadata = ConnectionMetadata.from_dict(d.pop("metadata"))

        owner = ConnectionOwner.from_dict(d.pop("owner"))

        revision = d.pop("revision")

        status = ConnectionStatus._decode(d.pop("status"))

        updated_at = datetime.datetime.fromisoformat(d.pop("updated_at"))

        def _parse_used_by(data: object) -> list[ConnectionUse] | None:
            if data is None:
                return data
            try:
                if not isinstance(data, list):
                    raise TypeError()
                used_by_type_0 = []
                _used_by_type_0 = data
                for used_by_type_0_item_data in _used_by_type_0:
                    used_by_type_0_item = ConnectionUse.from_dict(
                        used_by_type_0_item_data
                    )

                    used_by_type_0.append(used_by_type_0_item)

                return used_by_type_0
            except (TypeError, ValueError, AttributeError, KeyError):
                pass
            return cast(list[ConnectionUse] | None, data)

        used_by = _parse_used_by(d.pop("used_by"))

        account_id = d.pop("account_id", UNSET)

        _client = d.pop("client", UNSET)
        client: ConnectionClient | Unset
        if isinstance(_client, Unset):
            client = UNSET
        else:
            client = ConnectionClient.from_dict(_client)

        definition_broken_reason = d.pop("definition_broken_reason", UNSET)

        _expires_at = d.pop("expires_at", UNSET)
        expires_at: datetime.datetime | Unset
        if isinstance(_expires_at, Unset):
            expires_at = UNSET
        else:
            expires_at = datetime.datetime.fromisoformat(_expires_at)

        label = d.pop("label", UNSET)

        _last_validation = d.pop("last_validation", UNSET)
        last_validation: ConnectionLastValidation | Unset
        if isinstance(_last_validation, Unset):
            last_validation = UNSET
        else:
            last_validation = ConnectionLastValidation.from_dict(_last_validation)

        connection = cls(
            auth_scheme=auth_scheme,
            connector_id=connector_id,
            created_at=created_at,
            definition_revision=definition_revision,
            definition_status=definition_status,
            granted_scopes=granted_scopes,
            id=id,
            inputs=inputs,
            metadata=metadata,
            owner=owner,
            revision=revision,
            status=status,
            updated_at=updated_at,
            used_by=used_by,
            account_id=account_id,
            client=client,
            definition_broken_reason=definition_broken_reason,
            expires_at=expires_at,
            label=label,
            last_validation=last_validation,
        )

        connection.additional_properties = d
        return connection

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
