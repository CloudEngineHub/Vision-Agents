from __future__ import annotations

from collections.abc import Mapping
from typing import Any, Self, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..types import UNSET, Unset

T = TypeVar("T", bound="ConnectChannelRequest")


@_attrs_define
class ConnectChannelRequest:
    """The credentials of a phone line of the app.

    Attributes:
        kind (str): The kind of the line. Available kinds: "whatsapp", "sms", "imessage".
        number (str): The phone number of the line, in E.164 format. For sms, it must be a number that the app bought
            with POST /v1/phone/numbers.
        account_id (str | Unset): The ID of the line at the provider. For whatsapp, it must be set to the phone number
            ID from Meta.
        challenge (str | Unset): The verify token of the Meta webhook setup. It must be set for whatsapp.
        signing (str | Unset): The secret that the provider signs messages with: the Meta app secret for whatsapp, the
            Telnyx public key for sms, or the whsec_ secret for imessage. It must be set.
        token (str | Unset): The key that the router uses to send messages: a Meta access token for whatsapp, a Telnyx
            API key for sms, or the API key of the iMessage provider for imessage. It must be set.
    """

    kind: str
    number: str
    account_id: str | Unset = UNSET
    challenge: str | Unset = UNSET
    signing: str | Unset = UNSET
    token: str | Unset = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        kind = self.kind

        number = self.number

        account_id = self.account_id

        challenge = self.challenge

        signing = self.signing

        token = self.token

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "kind": kind,
                "number": number,
            }
        )
        if account_id is not UNSET:
            field_dict["account_id"] = account_id
        if challenge is not UNSET:
            field_dict["challenge"] = challenge
        if signing is not UNSET:
            field_dict["signing"] = signing
        if token is not UNSET:
            field_dict["token"] = token

        return field_dict

    @classmethod
    def from_dict(cls, src_dict: Mapping[str, Any]) -> Self:
        d = dict(src_dict)
        kind = d.pop("kind")

        number = d.pop("number")

        account_id = d.pop("account_id", UNSET)

        challenge = d.pop("challenge", UNSET)

        signing = d.pop("signing", UNSET)

        token = d.pop("token", UNSET)

        connect_channel_request = cls(
            kind=kind,
            number=number,
            account_id=account_id,
            challenge=challenge,
            signing=signing,
            token=token,
        )

        connect_channel_request.additional_properties = d
        return connect_channel_request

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
