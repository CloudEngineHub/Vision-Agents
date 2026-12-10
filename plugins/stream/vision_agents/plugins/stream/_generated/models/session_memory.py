from __future__ import annotations

from collections.abc import Mapping
from typing import TYPE_CHECKING, Any, Self, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..types import UNSET, Unset

if TYPE_CHECKING:
    from ..models.session_memory_filter import SessionMemoryFilter


T = TypeVar("T", bound="SessionMemory")


@_attrs_define
class SessionMemory:
    """The memory settings of a session.

    Attributes:
        enabled (bool): If true, the session recalls and stores the memories of one user: the user in the token of a
            device, or the user_id from a server-side caller.
        app_id (str | Unset): The ID of one deployment of your app. The router stores each memory with this ID. Recall
            gives only the memories that have the same ID. Use a different ID for each deployment that uses the same memory
            account. This ID is not a security control, because a device can set it.
        filter_ (SessionMemoryFilter | Unset): Your own labels that limit recall. The router applies the filter together
            with the user ID. A device can set it, so a filter does not separate the memories of users. To separate memories
            by group, use a different user_id for each group from your backend. The filter must not have a label that the
            router writes.
        user_id (str | Unset): The ID of the user whose memories the session recalls and stores. If enabled is true, a
            server-side caller must set it. Only a server-side caller can set it.
    """

    enabled: bool
    app_id: str | Unset = UNSET
    filter_: SessionMemoryFilter | Unset = UNSET
    user_id: str | Unset = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        enabled = self.enabled

        app_id = self.app_id

        filter_: dict[str, Any] | Unset = UNSET
        if not isinstance(self.filter_, Unset):
            filter_ = self.filter_.to_dict()

        user_id = self.user_id

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "enabled": enabled,
            }
        )
        if app_id is not UNSET:
            field_dict["app_id"] = app_id
        if filter_ is not UNSET:
            field_dict["filter"] = filter_
        if user_id is not UNSET:
            field_dict["user_id"] = user_id

        return field_dict

    @classmethod
    def from_dict(cls, src_dict: Mapping[str, Any]) -> Self:
        from ..models.session_memory_filter import SessionMemoryFilter

        d = dict(src_dict)
        enabled = d.pop("enabled")

        app_id = d.pop("app_id", UNSET)

        _filter_ = d.pop("filter", UNSET)
        filter_: SessionMemoryFilter | Unset
        if isinstance(_filter_, Unset):
            filter_ = UNSET
        else:
            filter_ = SessionMemoryFilter.from_dict(_filter_)

        user_id = d.pop("user_id", UNSET)

        session_memory = cls(
            enabled=enabled,
            app_id=app_id,
            filter_=filter_,
            user_id=user_id,
        )

        session_memory.additional_properties = d
        return session_memory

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
