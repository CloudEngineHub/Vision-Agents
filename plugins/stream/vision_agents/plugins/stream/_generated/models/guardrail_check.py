from __future__ import annotations

from collections.abc import Mapping
from typing import Any, Self, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..models.guardrail_check_kind import GuardrailCheckKind
from ..models.guardrail_check_mode import GuardrailCheckMode
from ..types import UNSET, Unset

T = TypeVar("T", bound="GuardrailCheck")


@_attrs_define
class GuardrailCheck:
    """
    Attributes:
        allowed (bool): If true, the agent answered the turn. It is true for a check that failed, because the agent then
            answers the turn.
        kind (GuardrailCheckKind): The type of the check, from the type of guardrail.md.
        latency_ms (float): The duration of the check, from the request to the result or the failure.
        mode (GuardrailCheckMode): When the check ran. With parallel, the check ran at the same time as the model. With
            blocking, the check ran before the request to the model.
        failed (bool | Unset): If true, the check failed, because the model or the webhook failed or was too slow. The
            agent answered the turn. A failed check has no probability.
        held_ms (float | Unset): The time that a reply of the model waited for the result of a parallel check. It is
            absent if the reply did not wait, and in blocking mode.
        model (str | Unset): The model that made the check, as provider/model. It is absent for a webhook, for a
            decision_model check and for a check that failed. A decision_model check has label instead.
        probability (float | Unset): The probability, from the model, that the turn is against the policy. It is absent
            for a webhook and for a check that failed.
        threshold (float | Unset): The threshold of guardrail.md. If the probability is equal to or higher than the
            threshold, the guardrail refuses the turn. It is absent for a webhook.
        label (str | Unset): The name of the check to show in place of its model. Only a decision_model check has it.
    """

    allowed: bool
    kind: GuardrailCheckKind
    latency_ms: float
    mode: GuardrailCheckMode
    failed: bool | Unset = UNSET
    held_ms: float | Unset = UNSET
    model: str | Unset = UNSET
    probability: float | Unset = UNSET
    threshold: float | Unset = UNSET
    label: str | Unset = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        allowed = self.allowed

        kind = self.kind.value

        latency_ms = self.latency_ms

        mode = self.mode.value

        failed = self.failed

        held_ms = self.held_ms

        model = self.model

        probability = self.probability

        threshold = self.threshold

        label = self.label

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "allowed": allowed,
                "kind": kind,
                "latency_ms": latency_ms,
                "mode": mode,
            }
        )
        if failed is not UNSET:
            field_dict["failed"] = failed
        if held_ms is not UNSET:
            field_dict["held_ms"] = held_ms
        if model is not UNSET:
            field_dict["model"] = model
        if probability is not UNSET:
            field_dict["probability"] = probability
        if threshold is not UNSET:
            field_dict["threshold"] = threshold
        if label is not UNSET:
            field_dict["label"] = label

        return field_dict

    @classmethod
    def from_dict(cls, src_dict: Mapping[str, Any]) -> Self:
        d = dict(src_dict)
        allowed = d.pop("allowed")

        kind = GuardrailCheckKind._decode(d.pop("kind"))

        latency_ms = d.pop("latency_ms")

        mode = GuardrailCheckMode._decode(d.pop("mode"))

        failed = d.pop("failed", UNSET)

        held_ms = d.pop("held_ms", UNSET)

        model = d.pop("model", UNSET)

        probability = d.pop("probability", UNSET)

        threshold = d.pop("threshold", UNSET)

        label = d.pop("label", UNSET)

        guardrail_check = cls(
            allowed=allowed,
            kind=kind,
            latency_ms=latency_ms,
            mode=mode,
            failed=failed,
            held_ms=held_ms,
            model=model,
            probability=probability,
            threshold=threshold,
            label=label,
        )

        guardrail_check.additional_properties = d
        return guardrail_check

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
