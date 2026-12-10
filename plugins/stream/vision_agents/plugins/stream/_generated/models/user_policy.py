from __future__ import annotations

import datetime
from collections.abc import Mapping
from typing import TYPE_CHECKING, Any, Self, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..types import UNSET, Unset

if TYPE_CHECKING:
    from ..models.effective_quota import EffectiveQuota
    from ..models.quota import Quota


T = TypeVar("T", bound="UserPolicy")


@_attrs_define
class UserPolicy:
    """An end user of the calling app: the user's own quota, the quota that applies, and the use today.

    Attributes:
        effective (EffectiveQuota): The quota that applies to a user. For each value, the first level that sets it
            applies: the user, the app, the organization, then the default of the router. Both values are 0 on a router that
            counts nothing.
        messages (int): The number of responses today that count toward a quota from a policy, including the requests of
            the app backend for the user. It does not include the requests that the router counts for its default quota.
        resets_at (datetime.datetime): The time when the count starts again: the next UTC midnight.
        tokens (int): The number of tokens today that count toward a quota from a policy, counted as for messages.
        user_id (str):
        quota (Quota | Unset): The maximum use of one end user in a UTC day. For each value, the first level with a
            value applies: the user policy (/v1/policies/users/{user_id}), the app policy, the organization policy, then the
            default of the router. A quota in a policy counts only by user, and counts all use of the user: from their
            devices and from the app backend for the user. The default of the router counts only the requests of devices. It
            also counts by device IP address, and an IPv6 address by its /64. In a session that the app backend opened, a
            turn counts toward the quota of its sender, on the UTC day of the turn. A request over the quota gets a 429
            rate_limited with Retry-After, and its message gives the quota. A counted request has the headers X-Quota-Limit,
            X-Quota-Remaining and X-Quota-Reset.
    """

    effective: EffectiveQuota
    messages: int
    resets_at: datetime.datetime
    tokens: int
    user_id: str
    quota: Quota | Unset = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        effective = self.effective.to_dict()

        messages = self.messages

        resets_at = self.resets_at.isoformat()

        tokens = self.tokens

        user_id = self.user_id

        quota: dict[str, Any] | Unset = UNSET
        if not isinstance(self.quota, Unset):
            quota = self.quota.to_dict()

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "effective": effective,
                "messages": messages,
                "resets_at": resets_at,
                "tokens": tokens,
                "user_id": user_id,
            }
        )
        if quota is not UNSET:
            field_dict["quota"] = quota

        return field_dict

    @classmethod
    def from_dict(cls, src_dict: Mapping[str, Any]) -> Self:
        from ..models.effective_quota import EffectiveQuota
        from ..models.quota import Quota

        d = dict(src_dict)
        effective = EffectiveQuota.from_dict(d.pop("effective"))

        messages = d.pop("messages")

        resets_at = datetime.datetime.fromisoformat(d.pop("resets_at"))

        tokens = d.pop("tokens")

        user_id = d.pop("user_id")

        _quota = d.pop("quota", UNSET)
        quota: Quota | Unset
        if isinstance(_quota, Unset):
            quota = UNSET
        else:
            quota = Quota.from_dict(_quota)

        user_policy = cls(
            effective=effective,
            messages=messages,
            resets_at=resets_at,
            tokens=tokens,
            user_id=user_id,
            quota=quota,
        )

        user_policy.additional_properties = d
        return user_policy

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
