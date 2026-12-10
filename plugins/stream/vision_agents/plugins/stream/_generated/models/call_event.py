from __future__ import annotations

import datetime
from collections.abc import Mapping
from typing import Any, Self, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..models.decision_kind import DecisionKind
from ..types import UNSET, Unset

T = TypeVar("T", bound="CallEvent")


@_attrs_define
class CallEvent:
    """
    Attributes:
        at (datetime.datetime):
        kind (DecisionKind): A decision of the conversation. With ask, the router sends a complete turn to the flow
            controller. With wait, the router does not answer the turn yet, because the caller did not finish. With ignore,
            the router drops speech that is not for the agent. With answer, the agent replies to the turn. With queue, the
            router holds the turn until the agent stops talking. With interrupt, the agent stops the reply that it says now.
            With shorten, the agent ends the reply early. With backchannel, the agent makes a short listening sound. With
            supersede, the router drops a decision about words that changed. With compact, the router replaces old history
            with a summary. With delegate, the agent gives work to the subagent. With settle, the work of the subagent comes
            back, with or without an answer. With fail, the router cannot make the decision.
        reason (str): The reason for the decision, as text.
        latency_ms (float | Unset): The time in milliseconds that the flow controller took to decide, or that the
            subagent took to answer. It is absent if the router sent no request to a model.
        participant (str | Unset): The ID of the participant that the decision is about.
        said (str | Unset): The text of the decision: the words of the caller, the reply of the agent, the task for the
            subagent, or the answer or question of the subagent.
        turn_id (str | Unset): The ID of the turn that the decision is about.
    """

    at: datetime.datetime
    kind: DecisionKind
    reason: str
    latency_ms: float | Unset = UNSET
    participant: str | Unset = UNSET
    said: str | Unset = UNSET
    turn_id: str | Unset = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        at = self.at.isoformat()

        kind = self.kind.value

        reason = self.reason

        latency_ms = self.latency_ms

        participant = self.participant

        said = self.said

        turn_id = self.turn_id

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "at": at,
                "kind": kind,
                "reason": reason,
            }
        )
        if latency_ms is not UNSET:
            field_dict["latency_ms"] = latency_ms
        if participant is not UNSET:
            field_dict["participant"] = participant
        if said is not UNSET:
            field_dict["said"] = said
        if turn_id is not UNSET:
            field_dict["turn_id"] = turn_id

        return field_dict

    @classmethod
    def from_dict(cls, src_dict: Mapping[str, Any]) -> Self:
        d = dict(src_dict)
        at = datetime.datetime.fromisoformat(d.pop("at"))

        kind = DecisionKind._decode(d.pop("kind"))

        reason = d.pop("reason")

        latency_ms = d.pop("latency_ms", UNSET)

        participant = d.pop("participant", UNSET)

        said = d.pop("said", UNSET)

        turn_id = d.pop("turn_id", UNSET)

        call_event = cls(
            at=at,
            kind=kind,
            reason=reason,
            latency_ms=latency_ms,
            participant=participant,
            said=said,
            turn_id=turn_id,
        )

        call_event.additional_properties = d
        return call_event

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
