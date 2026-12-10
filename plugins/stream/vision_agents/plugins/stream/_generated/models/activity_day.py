from __future__ import annotations

import datetime
from collections.abc import Mapping
from typing import Any, Self, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

T = TypeVar("T", bound="ActivityDay")


@_attrs_define
class ActivityDay:
    """
    Attributes:
        app_id (str): The ID of the app.
        area (str): The area of the API, for example agent_setup or conversations.
        client (str): The client of the requests. With dashboard, cli, sdk or api, the requests came from this client.
            With router, the router did the work for the app, for example the run of a scheduled task, a call of a campaign,
            a simulation run or a forward to the endpoint of the app.
        day (datetime.date): The UTC day, as YYYY-MM-DD.
        first_at (datetime.datetime): The time of the first request.
        last_at (datetime.datetime): The time of the last request.
        last_refusal_code (str): The error code of the last refused request. It is empty if no request was refused.
        organization_id (str): The ID of the organization of the app when the router last wrote the row.
        refused (int): The number of requests with a response status of 400 or higher.
        requests (int): The number of requests, including refused requests.
    """

    app_id: str
    area: str
    client: str
    day: datetime.date
    first_at: datetime.datetime
    last_at: datetime.datetime
    last_refusal_code: str
    organization_id: str
    refused: int
    requests: int
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        app_id = self.app_id

        area = self.area

        client = self.client

        day = self.day.isoformat()

        first_at = self.first_at.isoformat()

        last_at = self.last_at.isoformat()

        last_refusal_code = self.last_refusal_code

        organization_id = self.organization_id

        refused = self.refused

        requests = self.requests

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "app_id": app_id,
                "area": area,
                "client": client,
                "day": day,
                "first_at": first_at,
                "last_at": last_at,
                "last_refusal_code": last_refusal_code,
                "organization_id": organization_id,
                "refused": refused,
                "requests": requests,
            }
        )

        return field_dict

    @classmethod
    def from_dict(cls, src_dict: Mapping[str, Any]) -> Self:
        d = dict(src_dict)
        app_id = d.pop("app_id")

        area = d.pop("area")

        client = d.pop("client")

        day = datetime.date.fromisoformat(d.pop("day"))

        first_at = datetime.datetime.fromisoformat(d.pop("first_at"))

        last_at = datetime.datetime.fromisoformat(d.pop("last_at"))

        last_refusal_code = d.pop("last_refusal_code")

        organization_id = d.pop("organization_id")

        refused = d.pop("refused")

        requests = d.pop("requests")

        activity_day = cls(
            app_id=app_id,
            area=area,
            client=client,
            day=day,
            first_at=first_at,
            last_at=last_at,
            last_refusal_code=last_refusal_code,
            organization_id=organization_id,
            refused=refused,
            requests=requests,
        )

        activity_day.additional_properties = d
        return activity_day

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
