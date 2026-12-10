from __future__ import annotations

from collections.abc import Mapping
from typing import Any, Self, TypeVar

from attrs import define as _attrs_define

from ..models.connector_event_forward import ConnectorEventForward

T = TypeVar("T", bound="ConnectorEventDestinationRequest")


@_attrs_define
class ConnectorEventDestinationRequest:
    """An event destination to create. The router refuses an unknown field.

    Attributes:
        forward (ConnectorEventForward): The deliveries that the destination gets. With unhandled, the destination gets
            the deliveries that the router does not act on, for example a Slack button click, a reaction, a modal submission
            or a message that no agent of the app answers. Use it if your own code runs next to the agent of the router.
            With all, the destination gets all verified deliveries, including messages and grant events. It gets no URL
            handshake of the provider. Use it if your app runs its own agent. With each value, an agent of the app answers
            its messages.
        url (str): The URL of the destination. It must be a public https URL with no userinfo, query or fragment. Its
            host must not be or resolve to a private, loopback or link-local address.
    """

    forward: ConnectorEventForward
    url: str

    def to_dict(self) -> dict[str, Any]:
        forward = self.forward.value

        url = self.url

        field_dict: dict[str, Any] = {}

        field_dict.update(
            {
                "forward": forward,
                "url": url,
            }
        )

        return field_dict

    @classmethod
    def from_dict(cls, src_dict: Mapping[str, Any]) -> Self:
        d = dict(src_dict)
        forward = ConnectorEventForward._decode(d.pop("forward"))

        url = d.pop("url")

        connector_event_destination_request = cls(
            forward=forward,
            url=url,
        )

        return connector_event_destination_request
