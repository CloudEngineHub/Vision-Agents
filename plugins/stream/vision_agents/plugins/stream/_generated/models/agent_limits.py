from __future__ import annotations

from collections.abc import Mapping
from typing import Any, Self, TypeVar

from attrs import define as _attrs_define

from ..types import UNSET, Unset

T = TypeVar("T", bound="AgentLimits")


@_attrs_define
class AgentLimits:
    """Safety limits on concurrent sessions, voice session duration, and voice idle timeout. Omitted fields take the router
    defaults (100 concurrent, 1800 seconds / 30 minutes duration, 60 seconds idle timeout); 0 means unlimited for
    max_concurrent and max_duration_seconds, while max_idle_timeout_seconds must be at least 1.

        Attributes:
            max_concurrent (int | Unset): Maximum number of concurrent sessions running this agent at once. Omitted is 100;
                0 means unlimited.
            max_duration_seconds (int | Unset): Maximum duration of a voice session in seconds before the router ends the
                call automatically. Omitted is 1800 (30 minutes); 0 means unlimited. Can be overridden per call through the
                session API.
            max_idle_timeout_seconds (int | Unset): Maximum time in seconds a voice session may remain idle with no
                conversation activity before the router ends the call automatically. Omitted is 60 (60 seconds). Must be at
                least 1; 0 is not allowed.
    """

    max_concurrent: int | Unset = UNSET
    max_duration_seconds: int | Unset = UNSET
    max_idle_timeout_seconds: int | Unset = UNSET

    def to_dict(self) -> dict[str, Any]:
        max_concurrent = self.max_concurrent

        max_duration_seconds = self.max_duration_seconds

        max_idle_timeout_seconds = self.max_idle_timeout_seconds

        field_dict: dict[str, Any] = {}

        field_dict.update({})
        if max_concurrent is not UNSET:
            field_dict["max_concurrent"] = max_concurrent
        if max_duration_seconds is not UNSET:
            field_dict["max_duration_seconds"] = max_duration_seconds
        if max_idle_timeout_seconds is not UNSET:
            field_dict["max_idle_timeout_seconds"] = max_idle_timeout_seconds

        return field_dict

    @classmethod
    def from_dict(cls, src_dict: Mapping[str, Any]) -> Self:
        d = dict(src_dict)
        max_concurrent = d.pop("max_concurrent", UNSET)

        max_duration_seconds = d.pop("max_duration_seconds", UNSET)

        max_idle_timeout_seconds = d.pop("max_idle_timeout_seconds", UNSET)

        agent_limits = cls(
            max_concurrent=max_concurrent,
            max_duration_seconds=max_duration_seconds,
            max_idle_timeout_seconds=max_idle_timeout_seconds,
        )

        return agent_limits
