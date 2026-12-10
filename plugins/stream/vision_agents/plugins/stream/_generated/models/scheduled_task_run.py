from __future__ import annotations

import datetime
from collections.abc import Mapping
from typing import Any, Self, TypeVar, cast

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..models.scheduled_task_run_state import ScheduledTaskRunState
from ..models.scheduled_task_run_trigger import ScheduledTaskRunTrigger

T = TypeVar("T", bound="ScheduledTaskRun")


@_attrs_define
class ScheduledTaskRun:
    """
    Attributes:
        attempts (int):
        delivered_to (str): The channel that delivered the occurrence: "conversation", "sms", "whatsapp", "imessage" or
            "phone". It is empty until the occurrence is delivered.
        error (None | str): The error code of a failed or missed run. It is null for other runs. The router logs the
            full error. Codes of a failed run: "delivery_failed", "timed_out", "schedule_unreadable", "user_on_call",
            "channel_unreachable", "no_reply", "reply_failed", "no_phone_number", "no_agent_number", "not_answered",
            "already_called", "outside_window", "thread_gone", "connection_removed", "tier_limit_reached", "not_in_team",
            and the money codes "account_suspended", "insufficient_credits", "system_limit_reached", "spend_limit_reached",
            "user_limit_reached", "spend_check_unavailable". With already_called, the router called the user for this
            occurrence on an earlier attempt. With outside_window, the person of a WhatsApp thread last wrote more than 24
            hours ago, and the router had no template to send. With thread_gone, the message thread of the task does not
            exist or is not the thread of the user. With connection_removed, the line of the thread was removed. With
            tier_limit_reached, the tier limits of the organization do not allow the call or the text. With not_in_team, the
            user who made the task is not in the team of the agent config. The code of a missed run is "task_paused" if the
            time of the run came while the task was paused.
        finished_at (datetime.datetime | None):
        id (str):
        scheduled_for (str): When the occurrence was due, in RFC 3339 with the offset of the timezone of the task. For a
            manual run, it is the time of the request.
        session_id (str):
        started_at (datetime.datetime | None):
        state (ScheduledTaskRunState): The state of the run. With running, the router tries to deliver the occurrence.
            With delivered, the router delivered it. With failed, the delivery failed. With missed, the router did not
            deliver the occurrence because it was too late or the task was paused.
        task_id (str):
        trigger (ScheduledTaskRunTrigger): The start of the run. With schedule, an occurrence came due. With manual, a
            caller started the run with runScheduledTask.
    """

    attempts: int
    delivered_to: str
    error: None | str
    finished_at: datetime.datetime | None
    id: str
    scheduled_for: str
    session_id: str
    started_at: datetime.datetime | None
    state: ScheduledTaskRunState
    task_id: str
    trigger: ScheduledTaskRunTrigger
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        attempts = self.attempts

        delivered_to = self.delivered_to

        error: None | str
        error = self.error

        finished_at: None | str
        if isinstance(self.finished_at, datetime.datetime):
            finished_at = self.finished_at.isoformat()
        else:
            finished_at = self.finished_at

        id = self.id

        scheduled_for = self.scheduled_for

        session_id = self.session_id

        started_at: None | str
        if isinstance(self.started_at, datetime.datetime):
            started_at = self.started_at.isoformat()
        else:
            started_at = self.started_at

        state = self.state.value

        task_id = self.task_id

        trigger = self.trigger.value

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "attempts": attempts,
                "delivered_to": delivered_to,
                "error": error,
                "finished_at": finished_at,
                "id": id,
                "scheduled_for": scheduled_for,
                "session_id": session_id,
                "started_at": started_at,
                "state": state,
                "task_id": task_id,
                "trigger": trigger,
            }
        )

        return field_dict

    @classmethod
    def from_dict(cls, src_dict: Mapping[str, Any]) -> Self:
        d = dict(src_dict)
        attempts = d.pop("attempts")

        delivered_to = d.pop("delivered_to")

        def _parse_error(data: object) -> None | str:
            if data is None:
                return data
            return cast(None | str, data)

        error = _parse_error(d.pop("error"))

        def _parse_finished_at(data: object) -> datetime.datetime | None:
            if data is None:
                return data
            try:
                if not isinstance(data, str):
                    raise TypeError()
                finished_at_type_0 = datetime.datetime.fromisoformat(data)

                return finished_at_type_0
            except (TypeError, ValueError, AttributeError, KeyError):
                pass
            return cast(datetime.datetime | None, data)

        finished_at = _parse_finished_at(d.pop("finished_at"))

        id = d.pop("id")

        scheduled_for = d.pop("scheduled_for")

        session_id = d.pop("session_id")

        def _parse_started_at(data: object) -> datetime.datetime | None:
            if data is None:
                return data
            try:
                if not isinstance(data, str):
                    raise TypeError()
                started_at_type_0 = datetime.datetime.fromisoformat(data)

                return started_at_type_0
            except (TypeError, ValueError, AttributeError, KeyError):
                pass
            return cast(datetime.datetime | None, data)

        started_at = _parse_started_at(d.pop("started_at"))

        state = ScheduledTaskRunState._decode(d.pop("state"))

        task_id = d.pop("task_id")

        trigger = ScheduledTaskRunTrigger._decode(d.pop("trigger"))

        scheduled_task_run = cls(
            attempts=attempts,
            delivered_to=delivered_to,
            error=error,
            finished_at=finished_at,
            id=id,
            scheduled_for=scheduled_for,
            session_id=session_id,
            started_at=started_at,
            state=state,
            task_id=task_id,
            trigger=trigger,
        )

        scheduled_task_run.additional_properties = d
        return scheduled_task_run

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
