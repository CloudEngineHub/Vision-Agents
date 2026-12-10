from __future__ import annotations

import datetime
from collections.abc import Mapping
from typing import Any, Self, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..models.limit_grant_state import LimitGrantState
from ..models.limit_subject import LimitSubject
from ..types import UNSET, Unset

T = TypeVar("T", bound="LimitGrant")


@_attrs_define
class LimitGrant:
    """A one-time amount that one subject can spend after one of its own limits is spent. The balance of the organization
    still pays for the work.

        Attributes:
            amount_micros (int):
            created_at (datetime.datetime):
            created_by (str): The actor that created the grant, with the same name as in the audit log.
            id (int):
            reason (str):
            remaining_micros (int): The amount that is left: amount_micros minus used_micros. If used_micros is higher than
                amount_micros, it is 0.
            state (LimitGrantState): The state of a grant. With live, the router uses the grant when a limit of its subject
                is spent. With used, the grant has no amount left. With expired, the expires_at time is in the past. With
                revoked, somebody revoked the grant.
            subject (LimitSubject): The subject of a limit: the spend that the limit counts. With organization, it is the
                spend of the organization. With app, it is the spend of one app. With api_key, it is the spend of a key. With
                user, it is the spend of an end user of an app. With category, it is the spend of a usage category in the
                organization. With app_category, it is the spend of a usage category in one app. With team, it is the spend of a
                team in the organization. With app_team, it is the spend of a team in one app. The token of a user contains the
                team.
            used_micros (int): The billable cost of the work that the grant paid for. The last request on the grant can make
                it higher than amount_micros.
            api_key (str | Unset):
            app_id (str | Unset):
            category (str | Unset):
            expires_at (datetime.datetime | Unset):
            revoked_at (datetime.datetime | Unset):
            revoked_by (str | Unset):
            team (str | Unset):
            user_id (str | Unset):
    """

    amount_micros: int
    created_at: datetime.datetime
    created_by: str
    id: int
    reason: str
    remaining_micros: int
    state: LimitGrantState
    subject: LimitSubject
    used_micros: int
    api_key: str | Unset = UNSET
    app_id: str | Unset = UNSET
    category: str | Unset = UNSET
    expires_at: datetime.datetime | Unset = UNSET
    revoked_at: datetime.datetime | Unset = UNSET
    revoked_by: str | Unset = UNSET
    team: str | Unset = UNSET
    user_id: str | Unset = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        amount_micros = self.amount_micros

        created_at = self.created_at.isoformat()

        created_by = self.created_by

        id = self.id

        reason = self.reason

        remaining_micros = self.remaining_micros

        state = self.state.value

        subject = self.subject.value

        used_micros = self.used_micros

        api_key = self.api_key

        app_id = self.app_id

        category = self.category

        expires_at: str | Unset = UNSET
        if not isinstance(self.expires_at, Unset):
            expires_at = self.expires_at.isoformat()

        revoked_at: str | Unset = UNSET
        if not isinstance(self.revoked_at, Unset):
            revoked_at = self.revoked_at.isoformat()

        revoked_by = self.revoked_by

        team = self.team

        user_id = self.user_id

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "amount_micros": amount_micros,
                "created_at": created_at,
                "created_by": created_by,
                "id": id,
                "reason": reason,
                "remaining_micros": remaining_micros,
                "state": state,
                "subject": subject,
                "used_micros": used_micros,
            }
        )
        if api_key is not UNSET:
            field_dict["api_key"] = api_key
        if app_id is not UNSET:
            field_dict["app_id"] = app_id
        if category is not UNSET:
            field_dict["category"] = category
        if expires_at is not UNSET:
            field_dict["expires_at"] = expires_at
        if revoked_at is not UNSET:
            field_dict["revoked_at"] = revoked_at
        if revoked_by is not UNSET:
            field_dict["revoked_by"] = revoked_by
        if team is not UNSET:
            field_dict["team"] = team
        if user_id is not UNSET:
            field_dict["user_id"] = user_id

        return field_dict

    @classmethod
    def from_dict(cls, src_dict: Mapping[str, Any]) -> Self:
        d = dict(src_dict)
        amount_micros = d.pop("amount_micros")

        created_at = datetime.datetime.fromisoformat(d.pop("created_at"))

        created_by = d.pop("created_by")

        id = d.pop("id")

        reason = d.pop("reason")

        remaining_micros = d.pop("remaining_micros")

        state = LimitGrantState._decode(d.pop("state"))

        subject = LimitSubject._decode(d.pop("subject"))

        used_micros = d.pop("used_micros")

        api_key = d.pop("api_key", UNSET)

        app_id = d.pop("app_id", UNSET)

        category = d.pop("category", UNSET)

        _expires_at = d.pop("expires_at", UNSET)
        expires_at: datetime.datetime | Unset
        if isinstance(_expires_at, Unset):
            expires_at = UNSET
        else:
            expires_at = datetime.datetime.fromisoformat(_expires_at)

        _revoked_at = d.pop("revoked_at", UNSET)
        revoked_at: datetime.datetime | Unset
        if isinstance(_revoked_at, Unset):
            revoked_at = UNSET
        else:
            revoked_at = datetime.datetime.fromisoformat(_revoked_at)

        revoked_by = d.pop("revoked_by", UNSET)

        team = d.pop("team", UNSET)

        user_id = d.pop("user_id", UNSET)

        limit_grant = cls(
            amount_micros=amount_micros,
            created_at=created_at,
            created_by=created_by,
            id=id,
            reason=reason,
            remaining_micros=remaining_micros,
            state=state,
            subject=subject,
            used_micros=used_micros,
            api_key=api_key,
            app_id=app_id,
            category=category,
            expires_at=expires_at,
            revoked_at=revoked_at,
            revoked_by=revoked_by,
            team=team,
            user_id=user_id,
        )

        limit_grant.additional_properties = d
        return limit_grant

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
