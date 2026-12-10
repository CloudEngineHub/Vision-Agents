from __future__ import annotations

import datetime
from collections.abc import Mapping
from typing import Any, Self, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

T = TypeVar("T", bound="ActivityArea")


@_attrs_define
class ActivityArea:
    """
    Attributes:
        area (str): The area of the API, for example agent_setup or conversations.
        client (str): The client of the requests. With dashboard, cli, sdk or api, the requests came from this client.
            With router, the router did the work for the app, for example the run of a scheduled task, a call of a campaign,
            a simulation run or a forward to the endpoint of the app.
        first_at (datetime.datetime): The time of the first request.
        last_at (datetime.datetime): The time of the last request.
        last_refusal_code (str): The error code of the last refused request. It is empty if no request was refused.
        refused (int): The number of requests with a response status of 400 or higher.
        requests (int): The number of requests, including refused requests.
    """

    area: str
    client: str
    first_at: datetime.datetime
    last_at: datetime.datetime
    last_refusal_code: str
    refused: int
    requests: int
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        area = self.area

        client = self.client

        first_at = self.first_at.isoformat()

        last_at = self.last_at.isoformat()

        last_refusal_code = self.last_refusal_code

        refused = self.refused

        requests = self.requests

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "area": area,
                "client": client,
                "first_at": first_at,
                "last_at": last_at,
                "last_refusal_code": last_refusal_code,
                "refused": refused,
                "requests": requests,
            }
        )

        return field_dict

    @classmethod
    def from_dict(cls, src_dict: Mapping[str, Any]) -> Self:
        d = dict(src_dict)
        area = d.pop("area")

        client = d.pop("client")

        first_at = datetime.datetime.fromisoformat(d.pop("first_at"))

        last_at = datetime.datetime.fromisoformat(d.pop("last_at"))

        last_refusal_code = d.pop("last_refusal_code")

        refused = d.pop("refused")

        requests = d.pop("requests")

        activity_area = cls(
            area=area,
            client=client,
            first_at=first_at,
            last_at=last_at,
            last_refusal_code=last_refusal_code,
            refused=refused,
            requests=requests,
        )

        activity_area.additional_properties = d
        return activity_area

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
