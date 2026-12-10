from __future__ import annotations

import datetime
from collections.abc import Mapping
from typing import Any, Self, TypeVar, cast

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..models.connection_validation_status import ConnectionValidationStatus
from ..types import UNSET, Unset

T = TypeVar("T", bound="ConnectionValidation")


@_attrs_define
class ConnectionValidation:
    """The result of a validate of a connection. The router asks the provider for the tools with the credential of the
    connection.

        Attributes:
            connection_id (str):
            status (ConnectionValidationStatus): The result of a validate. With connected, the credential works and the
                router listed the tools. With pending, the connection has no credentials. With needs_reauthorization, the
                provider does not accept the credential: connect the connection again. If the code is
                connector_credential_rejected, save the credentials again. With needs_scopes, the grant does not have all the
                scopes that the tools need: missing_scopes has them. With needs_reapproval, the provider changed the schema of a
                pinned tool, and sessions do not use the tool until you approve it again: changed_tools has the tools. With
                failed, the router could not list the tools, or the provider refused a consent (code connector_consent_refused):
                error has the reason.
            changed_tools (list[str] | None | Unset): The names of the pinned tools whose schema at the provider changed,
                sorted. It is present only with needs_reapproval. The name (instructions) means that the MCP server of a custom
                connector changed its instructions.
            checked_at (datetime.datetime | Unset): The time when the router listed the tools. It is absent if the validate
                did not list the tools.
            code (str | Unset): The code for a status other than connected. With needs_scopes, the code is
                connector_scope_required. With needs_reapproval, the code is connector_tool_schema_changed. With
                needs_reauthorization, the code is connector_credential_rejected for a bearer, api_key or none connection: save
                the credentials again with PUT .../credentials.
            error (str | Unset): The reason for a status other than connected, for a person to read.
            missing_scopes (list[str] | None | Unset): The scopes that the checked tools need and that the grant does not
                have, sorted. Only with needs_scopes.
            tools_digest (str | Unset): The digest of the tool list in GET .../tools. It is absent if the validate did not
                list the tools.
    """

    connection_id: str
    status: ConnectionValidationStatus
    changed_tools: list[str] | None | Unset = UNSET
    checked_at: datetime.datetime | Unset = UNSET
    code: str | Unset = UNSET
    error: str | Unset = UNSET
    missing_scopes: list[str] | None | Unset = UNSET
    tools_digest: str | Unset = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        connection_id = self.connection_id

        status = self.status.value

        changed_tools: list[str] | None | Unset
        if isinstance(self.changed_tools, Unset):
            changed_tools = UNSET
        elif isinstance(self.changed_tools, list):
            changed_tools = self.changed_tools

        else:
            changed_tools = self.changed_tools

        checked_at: str | Unset = UNSET
        if not isinstance(self.checked_at, Unset):
            checked_at = self.checked_at.isoformat()

        code = self.code

        error = self.error

        missing_scopes: list[str] | None | Unset
        if isinstance(self.missing_scopes, Unset):
            missing_scopes = UNSET
        elif isinstance(self.missing_scopes, list):
            missing_scopes = self.missing_scopes

        else:
            missing_scopes = self.missing_scopes

        tools_digest = self.tools_digest

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "connection_id": connection_id,
                "status": status,
            }
        )
        if changed_tools is not UNSET:
            field_dict["changed_tools"] = changed_tools
        if checked_at is not UNSET:
            field_dict["checked_at"] = checked_at
        if code is not UNSET:
            field_dict["code"] = code
        if error is not UNSET:
            field_dict["error"] = error
        if missing_scopes is not UNSET:
            field_dict["missing_scopes"] = missing_scopes
        if tools_digest is not UNSET:
            field_dict["tools_digest"] = tools_digest

        return field_dict

    @classmethod
    def from_dict(cls, src_dict: Mapping[str, Any]) -> Self:
        d = dict(src_dict)
        connection_id = d.pop("connection_id")

        status = ConnectionValidationStatus._decode(d.pop("status"))

        def _parse_changed_tools(data: object) -> list[str] | None | Unset:
            if data is None:
                return data
            if isinstance(data, Unset):
                return data
            try:
                if not isinstance(data, list):
                    raise TypeError()
                changed_tools_type_0 = cast(list[str], data)

                return changed_tools_type_0
            except (TypeError, ValueError, AttributeError, KeyError):
                pass
            return cast(list[str] | None | Unset, data)

        changed_tools = _parse_changed_tools(d.pop("changed_tools", UNSET))

        _checked_at = d.pop("checked_at", UNSET)
        checked_at: datetime.datetime | Unset
        if isinstance(_checked_at, Unset):
            checked_at = UNSET
        else:
            checked_at = datetime.datetime.fromisoformat(_checked_at)

        code = d.pop("code", UNSET)

        error = d.pop("error", UNSET)

        def _parse_missing_scopes(data: object) -> list[str] | None | Unset:
            if data is None:
                return data
            if isinstance(data, Unset):
                return data
            try:
                if not isinstance(data, list):
                    raise TypeError()
                missing_scopes_type_0 = cast(list[str], data)

                return missing_scopes_type_0
            except (TypeError, ValueError, AttributeError, KeyError):
                pass
            return cast(list[str] | None | Unset, data)

        missing_scopes = _parse_missing_scopes(d.pop("missing_scopes", UNSET))

        tools_digest = d.pop("tools_digest", UNSET)

        connection_validation = cls(
            connection_id=connection_id,
            status=status,
            changed_tools=changed_tools,
            checked_at=checked_at,
            code=code,
            error=error,
            missing_scopes=missing_scopes,
            tools_digest=tools_digest,
        )

        connection_validation.additional_properties = d
        return connection_validation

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
