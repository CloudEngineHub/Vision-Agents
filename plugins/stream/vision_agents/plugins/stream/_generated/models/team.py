from __future__ import annotations

from collections.abc import Mapping
from typing import TYPE_CHECKING, Any, Self, TypeVar, cast

from attrs import define as _attrs_define
from attrs import field as _attrs_field

if TYPE_CHECKING:
    from ..models.limit import Limit
    from ..models.window_spend import WindowSpend


T = TypeVar("T", bound="Team")


@_attrs_define
class Team:
    """A team of the organization: a team that has a spend limit, or a team with work in this month. A team has no members:
    the token of each user contains the team.

        Attributes:
            apps (list[str]): The IDs of the apps with work of the team in this calendar month (UTC).
            limits (list[Limit]): The spend limits of the team, in the organization and in each app.
            name (str):
            spent (list[WindowSpend]): The spend of the team in the current daily, weekly, biweekly and monthly windows.
    """

    apps: list[str]
    limits: list[Limit]
    name: str
    spent: list[WindowSpend]
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        apps = self.apps

        limits = []
        for limits_item_data in self.limits:
            limits_item = limits_item_data.to_dict()
            limits.append(limits_item)

        name = self.name

        spent = []
        for spent_item_data in self.spent:
            spent_item = spent_item_data.to_dict()
            spent.append(spent_item)

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "apps": apps,
                "limits": limits,
                "name": name,
                "spent": spent,
            }
        )

        return field_dict

    @classmethod
    def from_dict(cls, src_dict: Mapping[str, Any]) -> Self:
        from ..models.limit import Limit
        from ..models.window_spend import WindowSpend

        d = dict(src_dict)
        apps = cast(list[str], d.pop("apps"))

        limits = []
        _limits = d.pop("limits")
        for limits_item_data in _limits:
            limits_item = Limit.from_dict(limits_item_data)

            limits.append(limits_item)

        name = d.pop("name")

        spent = []
        _spent = d.pop("spent")
        for spent_item_data in _spent:
            spent_item = WindowSpend.from_dict(spent_item_data)

            spent.append(spent_item)

        team = cls(
            apps=apps,
            limits=limits,
            name=name,
            spent=spent,
        )

        team.additional_properties = d
        return team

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
