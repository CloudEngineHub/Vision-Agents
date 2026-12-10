from __future__ import annotations

import datetime
from collections.abc import Mapping
from typing import Any, Self, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

T = TypeVar("T", bound="ActivityBucket")


@_attrs_define
class ActivityBucket:
    """
    Attributes:
        active_users (int): The number of distinct end users who opened a session or asked an agent something in the
            bucket. A guest who later became a known user counts as that user. A caller with no user ID and an anonymous
            user do not count.
        bucket (datetime.datetime):
        calls (int):
        messages (int): The number of responses of the agents.
        phone_minutes (float): The part of voice_minutes from calls with a phone number.
        sessions (int):
        voice_minutes (float): The total length of the calls, in minutes. A call that still runs counts until now.
    """

    active_users: int
    bucket: datetime.datetime
    calls: int
    messages: int
    phone_minutes: float
    sessions: int
    voice_minutes: float
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        active_users = self.active_users

        bucket = self.bucket.isoformat()

        calls = self.calls

        messages = self.messages

        phone_minutes = self.phone_minutes

        sessions = self.sessions

        voice_minutes = self.voice_minutes

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "active_users": active_users,
                "bucket": bucket,
                "calls": calls,
                "messages": messages,
                "phone_minutes": phone_minutes,
                "sessions": sessions,
                "voice_minutes": voice_minutes,
            }
        )

        return field_dict

    @classmethod
    def from_dict(cls, src_dict: Mapping[str, Any]) -> Self:
        d = dict(src_dict)
        active_users = d.pop("active_users")

        bucket = datetime.datetime.fromisoformat(d.pop("bucket"))

        calls = d.pop("calls")

        messages = d.pop("messages")

        phone_minutes = d.pop("phone_minutes")

        sessions = d.pop("sessions")

        voice_minutes = d.pop("voice_minutes")

        activity_bucket = cls(
            active_users=active_users,
            bucket=bucket,
            calls=calls,
            messages=messages,
            phone_minutes=phone_minutes,
            sessions=sessions,
            voice_minutes=voice_minutes,
        )

        activity_bucket.additional_properties = d
        return activity_bucket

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
