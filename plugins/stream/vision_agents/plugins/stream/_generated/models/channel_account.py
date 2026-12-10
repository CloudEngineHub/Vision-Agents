from __future__ import annotations

import datetime
from collections.abc import Mapping
from typing import Any, Self, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..models.channel_kind import ChannelKind
from ..types import UNSET, Unset

T = TypeVar("T", bound="ChannelAccount")


@_attrs_define
class ChannelAccount:
    """A phone line of the app: its number and the URL where its provider sends messages. It does not include the
    credentials.

        Attributes:
            created_at (datetime.datetime):
            delivering (bool): If true, the router set the webhook URL at the provider. Only the response of connectChannel
                can have the value true.
            id (str):
            kind (ChannelKind): The kind of a phone line.
            number (str): The phone number of the line, in E.164 format.
            updated_at (datetime.datetime):
            webhook_url (str): The URL where the provider must send the messages of the line. For whatsapp and imessage, set
                it in the webhook setup of the provider. For sms, the router sets it at Telnyx.
            account_id (str | Unset): The ID of the line at the provider, for example the phone number ID of WhatsApp.
    """

    created_at: datetime.datetime
    delivering: bool
    id: str
    kind: ChannelKind
    number: str
    updated_at: datetime.datetime
    webhook_url: str
    account_id: str | Unset = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        created_at = self.created_at.isoformat()

        delivering = self.delivering

        id = self.id

        kind = self.kind.value

        number = self.number

        updated_at = self.updated_at.isoformat()

        webhook_url = self.webhook_url

        account_id = self.account_id

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "created_at": created_at,
                "delivering": delivering,
                "id": id,
                "kind": kind,
                "number": number,
                "updated_at": updated_at,
                "webhook_url": webhook_url,
            }
        )
        if account_id is not UNSET:
            field_dict["account_id"] = account_id

        return field_dict

    @classmethod
    def from_dict(cls, src_dict: Mapping[str, Any]) -> Self:
        d = dict(src_dict)
        created_at = datetime.datetime.fromisoformat(d.pop("created_at"))

        delivering = d.pop("delivering")

        id = d.pop("id")

        kind = ChannelKind._decode(d.pop("kind"))

        number = d.pop("number")

        updated_at = datetime.datetime.fromisoformat(d.pop("updated_at"))

        webhook_url = d.pop("webhook_url")

        account_id = d.pop("account_id", UNSET)

        channel_account = cls(
            created_at=created_at,
            delivering=delivering,
            id=id,
            kind=kind,
            number=number,
            updated_at=updated_at,
            webhook_url=webhook_url,
            account_id=account_id,
        )

        channel_account.additional_properties = d
        return channel_account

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
