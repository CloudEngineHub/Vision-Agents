from __future__ import annotations

import datetime
from collections.abc import Mapping
from typing import Any, Self, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..models.stream_tenancy import StreamTenancy
from ..models.stream_type_state import StreamTypeState
from ..models.stream_writes_into import StreamWritesInto
from ..types import UNSET, Unset

T = TypeVar("T", bound="StreamSettings")


@_attrs_define
class StreamSettings:
    """The Stream app where the router writes the conversations, transcripts, calls and phone lines of the calling app, and
    the state of the types that they need.

        Attributes:
            call_type (StreamTypeState): The state of a type that the router needs in a Stream app. With present, the type
                exists. With missing, the type does not exist. With unsafe, the grants of the type are not safe. With unknown,
                the router could not get the state from Stream.
            channel_type (StreamTypeState): The state of a type that the router needs in a Stream app. With present, the
                type exists. With missing, the type does not exist. With unsafe, the grants of the type are not safe. With
                unknown, the router could not get the state from Stream.
            tenancy (StreamTenancy): The owner of the Stream app that the router uses. With deployment, the router uses its
                own Stream app for all apps. With app, the router uses each app's own Stream app.
            writes_into (StreamWritesInto): The Stream app where the router writes the work of the calling app. With
                this_app, it is the app's own Stream app. With deployment_app, it is the Stream app of the router, shared with
                all apps that have no Stream app of their own. With nowhere, the router has no Stream app that it can use for
                the app, so it stores no conversations and cannot make calls.
            checked_at (datetime.datetime | Unset): The time of the last check with Stream. It is absent if the check
                failed, and then the types are unknown. The router uses the result of a check for one minute.
            stream_app_id (int | Unset): The ID of the calling app's own Stream app, in app mode, if the router writes its
                work there.
    """

    call_type: StreamTypeState
    channel_type: StreamTypeState
    tenancy: StreamTenancy
    writes_into: StreamWritesInto
    checked_at: datetime.datetime | Unset = UNSET
    stream_app_id: int | Unset = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        call_type = self.call_type.value

        channel_type = self.channel_type.value

        tenancy = self.tenancy.value

        writes_into = self.writes_into.value

        checked_at: str | Unset = UNSET
        if not isinstance(self.checked_at, Unset):
            checked_at = self.checked_at.isoformat()

        stream_app_id = self.stream_app_id

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "call_type": call_type,
                "channel_type": channel_type,
                "tenancy": tenancy,
                "writes_into": writes_into,
            }
        )
        if checked_at is not UNSET:
            field_dict["checked_at"] = checked_at
        if stream_app_id is not UNSET:
            field_dict["stream_app_id"] = stream_app_id

        return field_dict

    @classmethod
    def from_dict(cls, src_dict: Mapping[str, Any]) -> Self:
        d = dict(src_dict)
        call_type = StreamTypeState._decode(d.pop("call_type"))

        channel_type = StreamTypeState._decode(d.pop("channel_type"))

        tenancy = StreamTenancy._decode(d.pop("tenancy"))

        writes_into = StreamWritesInto._decode(d.pop("writes_into"))

        _checked_at = d.pop("checked_at", UNSET)
        checked_at: datetime.datetime | Unset
        if isinstance(_checked_at, Unset):
            checked_at = UNSET
        else:
            checked_at = datetime.datetime.fromisoformat(_checked_at)

        stream_app_id = d.pop("stream_app_id", UNSET)

        stream_settings = cls(
            call_type=call_type,
            channel_type=channel_type,
            tenancy=tenancy,
            writes_into=writes_into,
            checked_at=checked_at,
            stream_app_id=stream_app_id,
        )

        stream_settings.additional_properties = d
        return stream_settings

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
