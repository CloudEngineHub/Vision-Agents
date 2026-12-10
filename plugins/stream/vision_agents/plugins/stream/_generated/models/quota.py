from __future__ import annotations

from collections.abc import Mapping
from typing import Any, Self, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..types import UNSET, Unset

T = TypeVar("T", bound="Quota")


@_attrs_define
class Quota:
    """The maximum use of one end user in a UTC day. For each value, the first level with a value applies: the user policy
    (/v1/policies/users/{user_id}), the app policy, the organization policy, then the default of the router. A quota in
    a policy counts only by user, and counts all use of the user: from their devices and from the app backend for the
    user. The default of the router counts only the requests of devices. It also counts by device IP address, and an
    IPv6 address by its /64. In a session that the app backend opened, a turn counts toward the quota of its sender, on
    the UTC day of the turn. A request over the quota gets a 429 rate_limited with Retry-After, and its message gives
    the quota. A counted request has the headers X-Quota-Limit, X-Quota-Remaining and X-Quota-Reset.

        Attributes:
            messages_per_user_per_day (int | Unset): The maximum number of responses for one end user in a UTC day. With 0,
                there is no limit. By default, the value of the next level applies: the app, then the organization, then the
                default of the router. Example: 20000.
            tokens_per_user_per_day (int | Unset): The maximum number of input and output tokens of the responses for one
                end user in a UTC day. With 0, there is no limit. By default, the value of the next level applies, as for
                messages_per_user_per_day. Example: 50000000.
    """

    messages_per_user_per_day: int | Unset = UNSET
    tokens_per_user_per_day: int | Unset = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        messages_per_user_per_day = self.messages_per_user_per_day

        tokens_per_user_per_day = self.tokens_per_user_per_day

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({})
        if messages_per_user_per_day is not UNSET:
            field_dict["messages_per_user_per_day"] = messages_per_user_per_day
        if tokens_per_user_per_day is not UNSET:
            field_dict["tokens_per_user_per_day"] = tokens_per_user_per_day

        return field_dict

    @classmethod
    def from_dict(cls, src_dict: Mapping[str, Any]) -> Self:
        d = dict(src_dict)
        messages_per_user_per_day = d.pop("messages_per_user_per_day", UNSET)

        tokens_per_user_per_day = d.pop("tokens_per_user_per_day", UNSET)

        quota = cls(
            messages_per_user_per_day=messages_per_user_per_day,
            tokens_per_user_per_day=tokens_per_user_per_day,
        )

        quota.additional_properties = d
        return quota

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
