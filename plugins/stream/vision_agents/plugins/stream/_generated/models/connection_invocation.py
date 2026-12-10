from __future__ import annotations

import datetime
from collections.abc import Mapping
from typing import TYPE_CHECKING, Any, Self, TypeVar, cast

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..models.invocation_error_type import InvocationErrorType
from ..types import UNSET, Unset

if TYPE_CHECKING:
    from ..models.invocation_argument import InvocationArgument


T = TypeVar("T", bound="ConnectionInvocation")


@_attrs_define
class ConnectionInvocation:
    """A connector tool call that a session made through a connection. It does not contain the argument values or the
    result of the call.

        Attributes:
            binding (str): The alias of the binding in the agent config.
            config_id (str): The ID of the agent config whose binding the call used.
            connection_id (str):
            connector_id (str):
            id (str):
            latency_ms (int): The time in milliseconds from when the router got the call until the answer, including the
                checks of the router. For a call that needs approval, the time starts when the person allows the call.
            started_at (datetime.datetime):
            tool (str): The name of the tool at the provider, without the alias.
            arguments (list[InvocationArgument] | None | Unset): The shape of the arguments of the call, sorted by name,
                without the values. It is absent if the call had no arguments, for an incognito session, if the arguments were
                not a JSON object, and for old calls.
            error_message (str | Unset): The reason for the failure. For a call that the router held, it is a text of the
                router, for example "the person declined the call" or "the provider limits the rate of calls: try again after 5
                seconds". For other failures, it has the form: the call failed with the error_type "<value>". It is absent if
                the call succeeded, and for old calls.
            error_type (InvocationErrorType | Unset): The failure type of a connector tool call. With customer_auth, the
                provider refused the credential of the connection, or the connection had no credential: connect the account
                again. With external_server, the provider answered with a failure, or the router could not reach the provider.
                With client_timeout, the router stopped the call before the provider answered: the HTTP client of the connection
                timed out, or the turn was interrupted before the router sent the call. With outcome_unknown, the router sent
                the call, and the timeout of the binding or an interrupted turn stopped it. The provider possibly did the
                action. With denied, the router refused the call before it sent anything.
            provider_status (int | Unset): The HTTP status of the last response of the provider to the call. It is absent if
                the call succeeded, and if the provider did not answer: the router refused or held the call, or could not reach
                the provider.
            session_id (str | Unset): The ID of the session that called the tool. It is absent for an incognito session.
    """

    binding: str
    config_id: str
    connection_id: str
    connector_id: str
    id: str
    latency_ms: int
    started_at: datetime.datetime
    tool: str
    arguments: list[InvocationArgument] | None | Unset = UNSET
    error_message: str | Unset = UNSET
    error_type: InvocationErrorType | Unset = UNSET
    provider_status: int | Unset = UNSET
    session_id: str | Unset = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        binding = self.binding

        config_id = self.config_id

        connection_id = self.connection_id

        connector_id = self.connector_id

        id = self.id

        latency_ms = self.latency_ms

        started_at = self.started_at.isoformat()

        tool = self.tool

        arguments: list[dict[str, Any]] | None | Unset
        if isinstance(self.arguments, Unset):
            arguments = UNSET
        elif isinstance(self.arguments, list):
            arguments = []
            for arguments_type_0_item_data in self.arguments:
                arguments_type_0_item = arguments_type_0_item_data.to_dict()
                arguments.append(arguments_type_0_item)

        else:
            arguments = self.arguments

        error_message = self.error_message

        error_type: str | Unset = UNSET
        if not isinstance(self.error_type, Unset):
            error_type = self.error_type.value

        provider_status = self.provider_status

        session_id = self.session_id

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "binding": binding,
                "config_id": config_id,
                "connection_id": connection_id,
                "connector_id": connector_id,
                "id": id,
                "latency_ms": latency_ms,
                "started_at": started_at,
                "tool": tool,
            }
        )
        if arguments is not UNSET:
            field_dict["arguments"] = arguments
        if error_message is not UNSET:
            field_dict["error_message"] = error_message
        if error_type is not UNSET:
            field_dict["error_type"] = error_type
        if provider_status is not UNSET:
            field_dict["provider_status"] = provider_status
        if session_id is not UNSET:
            field_dict["session_id"] = session_id

        return field_dict

    @classmethod
    def from_dict(cls, src_dict: Mapping[str, Any]) -> Self:
        from ..models.invocation_argument import InvocationArgument

        d = dict(src_dict)
        binding = d.pop("binding")

        config_id = d.pop("config_id")

        connection_id = d.pop("connection_id")

        connector_id = d.pop("connector_id")

        id = d.pop("id")

        latency_ms = d.pop("latency_ms")

        started_at = datetime.datetime.fromisoformat(d.pop("started_at"))

        tool = d.pop("tool")

        def _parse_arguments(data: object) -> list[InvocationArgument] | None | Unset:
            if data is None:
                return data
            if isinstance(data, Unset):
                return data
            try:
                if not isinstance(data, list):
                    raise TypeError()
                arguments_type_0 = []
                _arguments_type_0 = data
                for arguments_type_0_item_data in _arguments_type_0:
                    arguments_type_0_item = InvocationArgument.from_dict(
                        arguments_type_0_item_data
                    )

                    arguments_type_0.append(arguments_type_0_item)

                return arguments_type_0
            except (TypeError, ValueError, AttributeError, KeyError):
                pass
            return cast(list[InvocationArgument] | None | Unset, data)

        arguments = _parse_arguments(d.pop("arguments", UNSET))

        error_message = d.pop("error_message", UNSET)

        _error_type = d.pop("error_type", UNSET)
        error_type: InvocationErrorType | Unset
        if isinstance(_error_type, Unset):
            error_type = UNSET
        else:
            error_type = InvocationErrorType._decode(_error_type)

        provider_status = d.pop("provider_status", UNSET)

        session_id = d.pop("session_id", UNSET)

        connection_invocation = cls(
            binding=binding,
            config_id=config_id,
            connection_id=connection_id,
            connector_id=connector_id,
            id=id,
            latency_ms=latency_ms,
            started_at=started_at,
            tool=tool,
            arguments=arguments,
            error_message=error_message,
            error_type=error_type,
            provider_status=provider_status,
            session_id=session_id,
        )

        connection_invocation.additional_properties = d
        return connection_invocation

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
