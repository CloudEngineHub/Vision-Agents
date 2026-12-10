from __future__ import annotations

import datetime
from collections.abc import Mapping
from typing import TYPE_CHECKING, Any, Self, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..models.floor_check_kind import FloorCheckKind
from ..types import UNSET, Unset

if TYPE_CHECKING:
    from ..models.floor_option import FloorOption
    from ..models.floor_ruling import FloorRuling


T = TypeVar("T", bound="FloorCheck")


@_attrs_define
class FloorCheck:
    """
    Attributes:
        acted (bool): If true, the router acted on the ruling. With the floor free, the turn of the caller ended on this
            check. While the agent talked, the router sent a stop or a shorten to the agent, or the turn ended on the check.
            True does not mean that the agent stopped: a shorten only ends its reply early. It is false for a ruling to
            continue or a ruling that the router dropped.
        at (datetime.datetime): The time of the check.
        kind (FloorCheckKind): The decision that a chorus-asr floor-control check must make. With pause, the floor is
            free, and the check finds whether the caller finished. With over_agent, the agent talks, and the check finds
            whether the caller makes the agent stop or shorten its reply, at a pause or while the caller talks.
        latency_ms (float): The round-trip time to the server of the stream/chorus-asr model.
        ruling (FloorRuling):
        options (list[FloorOption] | Unset): The probability of each answer, in the order that the model got them. At a
            pause, the first answers are respond, wait, clarify and ignore. Over the agent, they are stop, shorten, continue
            and ignore. Then come cannot and the tools of the agent, each only with a probability of 0.01 or higher.
        paused_ms (float | Unset): The time from the start of the pause of the caller to the check. It is absent for a
            check while the caller talked over the agent.
        point (str | Unset): The setting of the model that decides the end of the turn at this check, for example
            preset:<name> for a preset of the model, or max_wait_ms:<n> for the setting that floor_control.max_wait_ms
            selected. It is absent for a check over the agent.
    """

    acted: bool
    at: datetime.datetime
    kind: FloorCheckKind
    latency_ms: float
    ruling: FloorRuling
    options: list[FloorOption] | Unset = UNSET
    paused_ms: float | Unset = UNSET
    point: str | Unset = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        acted = self.acted

        at = self.at.isoformat()

        kind = self.kind.value

        latency_ms = self.latency_ms

        ruling = self.ruling.to_dict()

        options: list[dict[str, Any]] | Unset = UNSET
        if not isinstance(self.options, Unset):
            options = []
            for options_item_data in self.options:
                options_item = options_item_data.to_dict()
                options.append(options_item)

        paused_ms = self.paused_ms

        point = self.point

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "acted": acted,
                "at": at,
                "kind": kind,
                "latency_ms": latency_ms,
                "ruling": ruling,
            }
        )
        if options is not UNSET:
            field_dict["options"] = options
        if paused_ms is not UNSET:
            field_dict["paused_ms"] = paused_ms
        if point is not UNSET:
            field_dict["point"] = point

        return field_dict

    @classmethod
    def from_dict(cls, src_dict: Mapping[str, Any]) -> Self:
        from ..models.floor_option import FloorOption
        from ..models.floor_ruling import FloorRuling

        d = dict(src_dict)
        acted = d.pop("acted")

        at = datetime.datetime.fromisoformat(d.pop("at"))

        kind = FloorCheckKind._decode(d.pop("kind"))

        latency_ms = d.pop("latency_ms")

        ruling = FloorRuling.from_dict(d.pop("ruling"))

        _options = d.pop("options", UNSET)
        options: list[FloorOption] | Unset = UNSET
        if _options is not UNSET:
            options = []
            for options_item_data in _options:
                options_item = FloorOption.from_dict(options_item_data)

                options.append(options_item)

        paused_ms = d.pop("paused_ms", UNSET)

        point = d.pop("point", UNSET)

        floor_check = cls(
            acted=acted,
            at=at,
            kind=kind,
            latency_ms=latency_ms,
            ruling=ruling,
            options=options,
            paused_ms=paused_ms,
            point=point,
        )

        floor_check.additional_properties = d
        return floor_check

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
