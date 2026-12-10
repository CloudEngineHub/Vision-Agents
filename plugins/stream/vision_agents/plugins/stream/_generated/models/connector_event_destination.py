from __future__ import annotations

import datetime
from collections.abc import Mapping
from typing import Any, Self, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..models.connector_event_forward import ConnectorEventForward
from ..types import UNSET, Unset

T = TypeVar("T", bound="ConnectorEventDestination")


@_attrs_define
class ConnectorEventDestination:
    """A URL of your app that gets the raw provider events of a connector, for example the Slack events block_actions or
    reaction_added. The router sends each event as a POST, and signs it with the secret of the destination in the
    Standard Webhooks format.

        Attributes:
            connector_id (str):
            created_at (datetime.datetime):
            forward (ConnectorEventForward): The deliveries that the destination gets. With unhandled, the destination gets
                the deliveries that the router does not act on, for example a Slack button click, a reaction, a modal submission
                or a message that no agent of the app answers. Use it if your own code runs next to the agent of the router.
                With all, the destination gets all verified deliveries, including messages and grant events. It gets no URL
                handshake of the provider. Use it if your app runs its own agent. With each value, an agent of the app answers
                its messages.
            id (str):
            updated_at (datetime.datetime): When the secret was last rotated. Before the first rotation, it is the creation
                time.
            url (str):
            previous_secret_until (datetime.datetime | Unset): The end of the period in which the router also signs with the
                previous secret after a rotation. It is absent if the router signs only with the current secret.
    """

    connector_id: str
    created_at: datetime.datetime
    forward: ConnectorEventForward
    id: str
    updated_at: datetime.datetime
    url: str
    previous_secret_until: datetime.datetime | Unset = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        connector_id = self.connector_id

        created_at = self.created_at.isoformat()

        forward = self.forward.value

        id = self.id

        updated_at = self.updated_at.isoformat()

        url = self.url

        previous_secret_until: str | Unset = UNSET
        if not isinstance(self.previous_secret_until, Unset):
            previous_secret_until = self.previous_secret_until.isoformat()

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "connector_id": connector_id,
                "created_at": created_at,
                "forward": forward,
                "id": id,
                "updated_at": updated_at,
                "url": url,
            }
        )
        if previous_secret_until is not UNSET:
            field_dict["previous_secret_until"] = previous_secret_until

        return field_dict

    @classmethod
    def from_dict(cls, src_dict: Mapping[str, Any]) -> Self:
        d = dict(src_dict)
        connector_id = d.pop("connector_id")

        created_at = datetime.datetime.fromisoformat(d.pop("created_at"))

        forward = ConnectorEventForward._decode(d.pop("forward"))

        id = d.pop("id")

        updated_at = datetime.datetime.fromisoformat(d.pop("updated_at"))

        url = d.pop("url")

        _previous_secret_until = d.pop("previous_secret_until", UNSET)
        previous_secret_until: datetime.datetime | Unset
        if isinstance(_previous_secret_until, Unset):
            previous_secret_until = UNSET
        else:
            previous_secret_until = datetime.datetime.fromisoformat(
                _previous_secret_until
            )

        connector_event_destination = cls(
            connector_id=connector_id,
            created_at=created_at,
            forward=forward,
            id=id,
            updated_at=updated_at,
            url=url,
            previous_secret_until=previous_secret_until,
        )

        connector_event_destination.additional_properties = d
        return connector_event_destination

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
