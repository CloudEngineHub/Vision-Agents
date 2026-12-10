from __future__ import annotations

import datetime
from collections.abc import Mapping
from typing import TYPE_CHECKING, Any, Self, TypeVar, cast

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..models.connection_owner_type import ConnectionOwnerType
from ..models.connector_audit_action import ConnectorAuditAction
from ..types import UNSET, Unset

if TYPE_CHECKING:
    from ..models.approved_connection_tool import ApprovedConnectionTool
    from ..models.connector_audit_credential import ConnectorAuditCredential


T = TypeVar("T", bound="ConnectorAuditEvent")


@_attrs_define
class ConnectorAuditEvent:
    """An event in the connector audit: a grant of a connection, a token export, a direct call to the provider or a tool
    approval. It does not contain a user ID or a provider account ID.

        Attributes:
            action (ConnectorAuditAction): The action of a connector audit event. With grant_created, a consent or a save of
                credentials gave the connection a grant. With grant_refreshed, the router renewed the credential. With
                grant_revoked, the grant ended: the provider refused or revoked it, or the connection was deleted. With
                token_export, your backend exported the access credential. With proxy_call, a direct call went to the provider
                through the connection. With tool_reapproved, your backend approved tools with their current schemas
                (approveConnectionTools). The tools field has these tools.
            connection_id (str): The ID of the connection. The connection possibly no longer exists.
            connector_id (str):
            created_at (datetime.datetime):
            id (str):
            owner_type (ConnectionOwnerType): The owner type of a connection. With app, the app owns the connection. With
                user, one user of the app owns the connection.
            attempt_id (str | Unset): The ID of the authorization attempt of the consent. It is absent after a delete of the
                connections of the user.
            credential (ConnectorAuditCredential | Unset): The token fingerprints of a grant event. A fingerprint is the
                first 4 bytes of the SHA-256 of the token, as 8 lowercase hex characters. Two equal fingerprints are the same
                token.
            latency_ms (int | Unset): For proxy_call, the time in milliseconds until the response of the provider.
            reason (str | Unset): The reason for the event. For grant_created, the reason is consent or credentials. For a
                delete, it is deleted or user_deleted. For a grant that the provider ended, it is the reason from the provider,
                for example invalid_grant or revoked.
            request_id (str | Unset): The X-Request-Id of the API request that caused the event. For an event from a tool
                call of a session, it is the request that created the session. It is absent for an incognito session, and after
                a delete of the connections of the user.
            revision (int | Unset): The revision of the credentials after the change. It is absent if the change has no
                revision, for example a delete.
            session_id (str | Unset): The ID of the session whose tool call caused the event. It is absent for an incognito
                session, and after a delete of the connections of the user.
            status_code (int | Unset): For proxy_call, the HTTP status of the response of the provider. It is absent if the
                provider did not answer.
            target (str | Unset): For proxy_call, the host that the call went to.
            tools (list[ApprovedConnectionTool] | None | Unset): For tool_reapproved, the approved tools, sorted by name.
                Each tool has the approved schema digest and the digest from before the approval.
    """

    action: ConnectorAuditAction
    connection_id: str
    connector_id: str
    created_at: datetime.datetime
    id: str
    owner_type: ConnectionOwnerType
    attempt_id: str | Unset = UNSET
    credential: ConnectorAuditCredential | Unset = UNSET
    latency_ms: int | Unset = UNSET
    reason: str | Unset = UNSET
    request_id: str | Unset = UNSET
    revision: int | Unset = UNSET
    session_id: str | Unset = UNSET
    status_code: int | Unset = UNSET
    target: str | Unset = UNSET
    tools: list[ApprovedConnectionTool] | None | Unset = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        action = self.action.value

        connection_id = self.connection_id

        connector_id = self.connector_id

        created_at = self.created_at.isoformat()

        id = self.id

        owner_type = self.owner_type.value

        attempt_id = self.attempt_id

        credential: dict[str, Any] | Unset = UNSET
        if not isinstance(self.credential, Unset):
            credential = self.credential.to_dict()

        latency_ms = self.latency_ms

        reason = self.reason

        request_id = self.request_id

        revision = self.revision

        session_id = self.session_id

        status_code = self.status_code

        target = self.target

        tools: list[dict[str, Any]] | None | Unset
        if isinstance(self.tools, Unset):
            tools = UNSET
        elif isinstance(self.tools, list):
            tools = []
            for tools_type_0_item_data in self.tools:
                tools_type_0_item = tools_type_0_item_data.to_dict()
                tools.append(tools_type_0_item)

        else:
            tools = self.tools

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "action": action,
                "connection_id": connection_id,
                "connector_id": connector_id,
                "created_at": created_at,
                "id": id,
                "owner_type": owner_type,
            }
        )
        if attempt_id is not UNSET:
            field_dict["attempt_id"] = attempt_id
        if credential is not UNSET:
            field_dict["credential"] = credential
        if latency_ms is not UNSET:
            field_dict["latency_ms"] = latency_ms
        if reason is not UNSET:
            field_dict["reason"] = reason
        if request_id is not UNSET:
            field_dict["request_id"] = request_id
        if revision is not UNSET:
            field_dict["revision"] = revision
        if session_id is not UNSET:
            field_dict["session_id"] = session_id
        if status_code is not UNSET:
            field_dict["status_code"] = status_code
        if target is not UNSET:
            field_dict["target"] = target
        if tools is not UNSET:
            field_dict["tools"] = tools

        return field_dict

    @classmethod
    def from_dict(cls, src_dict: Mapping[str, Any]) -> Self:
        from ..models.approved_connection_tool import ApprovedConnectionTool
        from ..models.connector_audit_credential import ConnectorAuditCredential

        d = dict(src_dict)
        action = ConnectorAuditAction._decode(d.pop("action"))

        connection_id = d.pop("connection_id")

        connector_id = d.pop("connector_id")

        created_at = datetime.datetime.fromisoformat(d.pop("created_at"))

        id = d.pop("id")

        owner_type = ConnectionOwnerType._decode(d.pop("owner_type"))

        attempt_id = d.pop("attempt_id", UNSET)

        _credential = d.pop("credential", UNSET)
        credential: ConnectorAuditCredential | Unset
        if isinstance(_credential, Unset):
            credential = UNSET
        else:
            credential = ConnectorAuditCredential.from_dict(_credential)

        latency_ms = d.pop("latency_ms", UNSET)

        reason = d.pop("reason", UNSET)

        request_id = d.pop("request_id", UNSET)

        revision = d.pop("revision", UNSET)

        session_id = d.pop("session_id", UNSET)

        status_code = d.pop("status_code", UNSET)

        target = d.pop("target", UNSET)

        def _parse_tools(data: object) -> list[ApprovedConnectionTool] | None | Unset:
            if data is None:
                return data
            if isinstance(data, Unset):
                return data
            try:
                if not isinstance(data, list):
                    raise TypeError()
                tools_type_0 = []
                _tools_type_0 = data
                for tools_type_0_item_data in _tools_type_0:
                    tools_type_0_item = ApprovedConnectionTool.from_dict(
                        tools_type_0_item_data
                    )

                    tools_type_0.append(tools_type_0_item)

                return tools_type_0
            except (TypeError, ValueError, AttributeError, KeyError):
                pass
            return cast(list[ApprovedConnectionTool] | None | Unset, data)

        tools = _parse_tools(d.pop("tools", UNSET))

        connector_audit_event = cls(
            action=action,
            connection_id=connection_id,
            connector_id=connector_id,
            created_at=created_at,
            id=id,
            owner_type=owner_type,
            attempt_id=attempt_id,
            credential=credential,
            latency_ms=latency_ms,
            reason=reason,
            request_id=request_id,
            revision=revision,
            session_id=session_id,
            status_code=status_code,
            target=target,
            tools=tools,
        )

        connector_audit_event.additional_properties = d
        return connector_audit_event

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
