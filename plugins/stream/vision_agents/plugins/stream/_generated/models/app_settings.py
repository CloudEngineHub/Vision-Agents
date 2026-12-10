from __future__ import annotations

from collections.abc import Mapping
from typing import TYPE_CHECKING, Any, Self, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..models.routing_policy import RoutingPolicy

if TYPE_CHECKING:
    from ..models.stream_settings import StreamSettings


T = TypeVar("T", bound="AppSettings")


@_attrs_define
class AppSettings:
    """The settings of the router for the calling app. They never contain a secret.

    Attributes:
        stream (StreamSettings): The Stream app where the router writes the conversations, transcripts, calls and phone
            lines of the calling app, and the state of the types that they need.
        routing_policy (RoutingPolicy): The regions where the router can place work. With closest or us_east, the router
            places the work in the region that receives the request. With us_only, eu_only or canada_only, the router keeps
            the work in that geography. It refuses a request that a region outside the geography receives. With an empty
            value, an agent config uses the policy of the app, and the app uses closest.
    """

    stream: StreamSettings
    routing_policy: RoutingPolicy
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        stream = self.stream.to_dict()

        routing_policy = self.routing_policy.value

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "stream": stream,
                "routing_policy": routing_policy,
            }
        )

        return field_dict

    @classmethod
    def from_dict(cls, src_dict: Mapping[str, Any]) -> Self:
        from ..models.stream_settings import StreamSettings

        d = dict(src_dict)
        stream = StreamSettings.from_dict(d.pop("stream"))

        routing_policy = RoutingPolicy._decode(d.pop("routing_policy"))

        app_settings = cls(
            stream=stream,
            routing_policy=routing_policy,
        )

        app_settings.additional_properties = d
        return app_settings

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
