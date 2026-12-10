from __future__ import annotations

import datetime
from collections.abc import Mapping
from typing import Any, Self, TypeVar, cast

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..types import UNSET, Unset

T = TypeVar("T", bound="AgentUserRequest")


@_attrs_define
class AgentUserRequest:
    """An end user of the app, identified by the app backend. phone is required: a number, or null for no number.

    Attributes:
        phone (None | str): The phone number of the user in E.164, with the plus. After the link, the SMS, WhatsApp
            messages and iMessages from this number share one omni-channel with the app chat of the user, for each agent of
            the app. Set null to unlink the number of the user. A new number replaces the old number. Example: +15551234567.
        include_phone_history (bool | Unset): The part of the past of the number before this request that the user
            reads. With true, the user reads all of it. With false, the user reads none of it, from this request on. By
            default, the user reads the past of a new number from the link on. For the current number of the user, the
            stored value applies.
        phone_history_since (datetime.datetime | Unset): The time from which the user reads the past of the number, in
            RFC 3339, for example 2026-11-02T00:00:00Z. The user reads no conversation that started before it. It must not
            be in the future.
    """

    phone: None | str
    include_phone_history: bool | Unset = UNSET
    phone_history_since: datetime.datetime | Unset = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        phone: None | str
        phone = self.phone

        include_phone_history = self.include_phone_history

        phone_history_since: str | Unset = UNSET
        if not isinstance(self.phone_history_since, Unset):
            phone_history_since = self.phone_history_since.isoformat()

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "phone": phone,
            }
        )
        if include_phone_history is not UNSET:
            field_dict["include_phone_history"] = include_phone_history
        if phone_history_since is not UNSET:
            field_dict["phone_history_since"] = phone_history_since

        return field_dict

    @classmethod
    def from_dict(cls, src_dict: Mapping[str, Any]) -> Self:
        d = dict(src_dict)

        def _parse_phone(data: object) -> None | str:
            if data is None:
                return data
            return cast(None | str, data)

        phone = _parse_phone(d.pop("phone"))

        include_phone_history = d.pop("include_phone_history", UNSET)

        _phone_history_since = d.pop("phone_history_since", UNSET)
        phone_history_since: datetime.datetime | Unset
        if isinstance(_phone_history_since, Unset):
            phone_history_since = UNSET
        else:
            phone_history_since = datetime.datetime.fromisoformat(_phone_history_since)

        agent_user_request = cls(
            phone=phone,
            include_phone_history=include_phone_history,
            phone_history_since=phone_history_since,
        )

        agent_user_request.additional_properties = d
        return agent_user_request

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
