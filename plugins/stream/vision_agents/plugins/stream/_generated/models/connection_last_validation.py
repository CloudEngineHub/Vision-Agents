from __future__ import annotations

import datetime
from collections.abc import Mapping
from typing import Any, Self, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..models.connection_validation_status import ConnectionValidationStatus
from ..types import UNSET, Unset

T = TypeVar("T", bound="ConnectionLastValidation")


@_attrs_define
class ConnectionLastValidation:
    """The stored result of the last validation of a connection. If the provider refuses a bearer or api_key credential
    with a 4xx status other than 429, the validation also moves the connection to needs_reauthorization.

        Attributes:
            checked_at (datetime.datetime): The time of the validation, or of the consent that the provider refused.
            status (ConnectionValidationStatus): The result of a validate. With connected, the credential works and the
                router listed the tools. With pending, the connection has no credentials. With needs_reauthorization, the
                provider does not accept the credential: connect the connection again. If the code is
                connector_credential_rejected, save the credentials again. With needs_scopes, the grant does not have all the
                scopes that the tools need: missing_scopes has them. With needs_reapproval, the provider changed the schema of a
                pinned tool, and sessions do not use the tool until you approve it again: changed_tools has the tools. With
                failed, the router could not list the tools, or the provider refused a consent (code connector_consent_refused):
                error has the reason.
            code (str | Unset): The code of the validation, if it has one: connector_credential_rejected,
                connector_scope_required or connector_tool_schema_changed. A consent that the provider refused with an error
                other than access_denied has connector_consent_refused. Otherwise, if the last response of the provider was an
                HTTP error, it is the status, for example 503.
            error (str | Unset): The reason for the status, for a person to read. The router removes the credential from the
                text and cuts the text at 1 KiB. The router does not change other text from the provider.
    """

    checked_at: datetime.datetime
    status: ConnectionValidationStatus
    code: str | Unset = UNSET
    error: str | Unset = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        checked_at = self.checked_at.isoformat()

        status = self.status.value

        code = self.code

        error = self.error

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "checked_at": checked_at,
                "status": status,
            }
        )
        if code is not UNSET:
            field_dict["code"] = code
        if error is not UNSET:
            field_dict["error"] = error

        return field_dict

    @classmethod
    def from_dict(cls, src_dict: Mapping[str, Any]) -> Self:
        d = dict(src_dict)
        checked_at = datetime.datetime.fromisoformat(d.pop("checked_at"))

        status = ConnectionValidationStatus._decode(d.pop("status"))

        code = d.pop("code", UNSET)

        error = d.pop("error", UNSET)

        connection_last_validation = cls(
            checked_at=checked_at,
            status=status,
            code=code,
            error=error,
        )

        connection_last_validation.additional_properties = d
        return connection_last_validation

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
