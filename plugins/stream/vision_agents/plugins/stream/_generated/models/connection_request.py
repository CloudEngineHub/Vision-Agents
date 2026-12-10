from __future__ import annotations

from collections.abc import Mapping
from typing import TYPE_CHECKING, Any, Self, TypeVar

from attrs import define as _attrs_define

from ..types import UNSET, Unset

if TYPE_CHECKING:
    from ..models.connection_owner import ConnectionOwner
    from ..models.connection_request_inputs import ConnectionRequestInputs


T = TypeVar("T", bound="ConnectionRequest")


@_attrs_define
class ConnectionRequest:
    """A connection to create.

    Attributes:
        connector_id (str): The ID of the connector: a built-in connector, for example slack, or a custom connector of
            the app.
        owner (ConnectionOwner): The owner of a connection: the app or one user of the app.
        auth_scheme (str | Unset): The auth scheme. It must be a scheme of the connector. If the connector has one
            scheme, it is the default. If the connector has several schemes, the default is the only scheme that is not
            bearer, api_key or none, for example oauth2_code for github. If there is no default, you must set it.
        inputs (ConnectionRequestInputs | Unset): Values for the inputs of the connector, for example a region. You must
            set each input that has no default value, unless the connector marks it as optional. Each name must be an input
            of the connector. Each value must match the enum or the pattern of the input.
        label (str | Unset): A name for the connection, for your own use.
    """

    connector_id: str
    owner: ConnectionOwner
    auth_scheme: str | Unset = UNSET
    inputs: ConnectionRequestInputs | Unset = UNSET
    label: str | Unset = UNSET

    def to_dict(self) -> dict[str, Any]:
        connector_id = self.connector_id

        owner = self.owner.to_dict()

        auth_scheme = self.auth_scheme

        inputs: dict[str, Any] | Unset = UNSET
        if not isinstance(self.inputs, Unset):
            inputs = self.inputs.to_dict()

        label = self.label

        field_dict: dict[str, Any] = {}

        field_dict.update(
            {
                "connector_id": connector_id,
                "owner": owner,
            }
        )
        if auth_scheme is not UNSET:
            field_dict["auth_scheme"] = auth_scheme
        if inputs is not UNSET:
            field_dict["inputs"] = inputs
        if label is not UNSET:
            field_dict["label"] = label

        return field_dict

    @classmethod
    def from_dict(cls, src_dict: Mapping[str, Any]) -> Self:
        from ..models.connection_owner import ConnectionOwner
        from ..models.connection_request_inputs import ConnectionRequestInputs

        d = dict(src_dict)
        connector_id = d.pop("connector_id")

        owner = ConnectionOwner.from_dict(d.pop("owner"))

        auth_scheme = d.pop("auth_scheme", UNSET)

        _inputs = d.pop("inputs", UNSET)
        inputs: ConnectionRequestInputs | Unset
        if isinstance(_inputs, Unset):
            inputs = UNSET
        else:
            inputs = ConnectionRequestInputs.from_dict(_inputs)

        label = d.pop("label", UNSET)

        connection_request = cls(
            connector_id=connector_id,
            owner=owner,
            auth_scheme=auth_scheme,
            inputs=inputs,
            label=label,
        )

        return connection_request
