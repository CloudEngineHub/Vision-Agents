from __future__ import annotations

import datetime
from collections.abc import Mapping
from typing import Any, Self, TypeVar

from attrs import define as _attrs_define

from ..models.limit_subject import LimitSubject
from ..types import UNSET, Unset

T = TypeVar("T", bound="ManageLimitGrantInput")


@_attrs_define
class ManageLimitGrantInput:
    """A one-time grant that Stream staff create for an organization. It has the same effect as a grant that the customer
    creates.

        Attributes:
            amount_micros (int):
            organization_id (str):
            reason (str): The reason for the grant.
            subject (LimitSubject): The subject of a limit: the spend that the limit counts. With organization, it is the
                spend of the organization. With app, it is the spend of one app. With api_key, it is the spend of a key. With
                user, it is the spend of an end user of an app. With category, it is the spend of a usage category in the
                organization. With app_category, it is the spend of a usage category in one app. With team, it is the spend of a
                team in the organization. With app_team, it is the spend of a team in one app. The token of a user contains the
                team.
            api_key (str | Unset): The key. It must have 1 to 128 characters of A-Z, a-z, 0-9, _ and -.
            app_id (str | Unset): The ID of the app. It is required at the level app, api_key or user, and for subject
                app_category or app_team.
            category (str | Unset): The usage category, for subject category or app_category. It must have 1 to 64
                characters of A-Z, a-z, 0-9, "_", ".", ":" and "-". It must not start with "team:". For a team, use subject team
                or app_team.
            expires_at (datetime.datetime | Unset): The time when the grant expires. It must be in the future and 366 days
                from now or earlier. The grant has no expiry time by default. For a grant for today only, set the next midnight
                UTC.
            team (str | Unset): The team, for subject team or app_team. It must have 1 to 59 characters of A-Z, a-z, 0-9,
                "_", "." and "-".
            user_id (str | Unset): The ID of the end user, from the tokens of the app. It must have 1 to 255 characters of
                A-Z, a-z, 0-9, @, _, ., - and space, as a Stream Chat user ID.
    """

    amount_micros: int
    organization_id: str
    reason: str
    subject: LimitSubject
    api_key: str | Unset = UNSET
    app_id: str | Unset = UNSET
    category: str | Unset = UNSET
    expires_at: datetime.datetime | Unset = UNSET
    team: str | Unset = UNSET
    user_id: str | Unset = UNSET

    def to_dict(self) -> dict[str, Any]:
        amount_micros = self.amount_micros

        organization_id = self.organization_id

        reason = self.reason

        subject = self.subject.value

        api_key = self.api_key

        app_id = self.app_id

        category = self.category

        expires_at: str | Unset = UNSET
        if not isinstance(self.expires_at, Unset):
            expires_at = self.expires_at.isoformat()

        team = self.team

        user_id = self.user_id

        field_dict: dict[str, Any] = {}

        field_dict.update(
            {
                "amount_micros": amount_micros,
                "organization_id": organization_id,
                "reason": reason,
                "subject": subject,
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
        if team is not UNSET:
            field_dict["team"] = team
        if user_id is not UNSET:
            field_dict["user_id"] = user_id

        return field_dict

    @classmethod
    def from_dict(cls, src_dict: Mapping[str, Any]) -> Self:
        d = dict(src_dict)
        amount_micros = d.pop("amount_micros")

        organization_id = d.pop("organization_id")

        reason = d.pop("reason")

        subject = LimitSubject._decode(d.pop("subject"))

        api_key = d.pop("api_key", UNSET)

        app_id = d.pop("app_id", UNSET)

        category = d.pop("category", UNSET)

        _expires_at = d.pop("expires_at", UNSET)
        expires_at: datetime.datetime | Unset
        if isinstance(_expires_at, Unset):
            expires_at = UNSET
        else:
            expires_at = datetime.datetime.fromisoformat(_expires_at)

        team = d.pop("team", UNSET)

        user_id = d.pop("user_id", UNSET)

        manage_limit_grant_input = cls(
            amount_micros=amount_micros,
            organization_id=organization_id,
            reason=reason,
            subject=subject,
            api_key=api_key,
            app_id=app_id,
            category=category,
            expires_at=expires_at,
            team=team,
            user_id=user_id,
        )

        return manage_limit_grant_input
