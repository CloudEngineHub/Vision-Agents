from __future__ import annotations

import datetime
from collections.abc import Mapping
from typing import Any, Self, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..models.authorization_kind import AuthorizationKind

T = TypeVar("T", bound="Authorization")


@_attrs_define
class Authorization:
    """A started consent for a connection.

    Attributes:
        expires_at (datetime.datetime): The time when the consent expires, 10 minutes after it started. After this time,
            the router refuses the handoff and the callback.
        handoff_token (str): The token for the launch page. Send it to the page with postMessage from the origin of
            return_url or of the dashboard. Do not put it in a query string. A native app puts it in the fragment of
            launch_url. The router binds the consent to the first browser that sends the token, and refuses a second
            handoff.
        id (str): The ID of the consent.
        kind (AuthorizationKind): The kind of consent. With consent, the connection is pending. With reconnect, the
            connection was connected before. If it has a provider account, the consent must return the same account.
        launch_url (str): The URL of the launch page of the router. Open it in a popup from a page with the origin of
            return_url, or of the dashboard if you did not set return_url. The page then sends the browser to the provider.
    """

    expires_at: datetime.datetime
    handoff_token: str
    id: str
    kind: AuthorizationKind
    launch_url: str
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        expires_at = self.expires_at.isoformat()

        handoff_token = self.handoff_token

        id = self.id

        kind = self.kind.value

        launch_url = self.launch_url

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "expires_at": expires_at,
                "handoff_token": handoff_token,
                "id": id,
                "kind": kind,
                "launch_url": launch_url,
            }
        )

        return field_dict

    @classmethod
    def from_dict(cls, src_dict: Mapping[str, Any]) -> Self:
        d = dict(src_dict)
        expires_at = datetime.datetime.fromisoformat(d.pop("expires_at"))

        handoff_token = d.pop("handoff_token")

        id = d.pop("id")

        kind = AuthorizationKind._decode(d.pop("kind"))

        launch_url = d.pop("launch_url")

        authorization = cls(
            expires_at=expires_at,
            handoff_token=handoff_token,
            id=id,
            kind=kind,
            launch_url=launch_url,
        )

        authorization.additional_properties = d
        return authorization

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
