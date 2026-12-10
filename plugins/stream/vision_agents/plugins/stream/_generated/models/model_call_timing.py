from __future__ import annotations

import datetime
from collections.abc import Mapping
from typing import Any, Self, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..types import UNSET, Unset

T = TypeVar("T", bound="ModelCallTiming")


@_attrs_define
class ModelCallTiming:
    """
    Attributes:
        model (str):
        provider (str):
        started_at (datetime.datetime):
        success (bool):
        duration_ms (float | Unset): The time from the request to the complete response or to the failure.
        error_code (str | Unset): The reason that the request did not complete. It is absent if success is true. With
            cancelled, the router stopped the request before its end, for example after a barge-in. With timeout, the
            request did not complete in its time limit. With key_refused, the vendor refused the key of the app (BYOK), and
            the router then used its own instance of the model. With refused, the prompt injection screen refused the
            response. The codes cancelled, refused and key_refused do not count against the health of the provider. A
            failure on a key of the app does not count either. Every other code counts against the health of the provider.
        error_message (str | Unset): The text of the failure. It is absent if success is true. For a provider that
            answered with an error, it is the start of the response body. The router removes bearer tokens, API keys,
            authorization headers and URL credentials, and cuts a long text. It is absent for a failure with no text and for
            old requests.
        input_tokens (int | Unset):
        operation_id (str | Unset): The response ID of the operation. Retries can have the same ID.
        output_tokens (int | Unset):
        purpose (str | Unset): The purpose of the request, for example "reply", "flow" or "subagent".
        ttft_ms (float | Unset): The time from the request to the first token.
    """

    model: str
    provider: str
    started_at: datetime.datetime
    success: bool
    duration_ms: float | Unset = UNSET
    error_code: str | Unset = UNSET
    error_message: str | Unset = UNSET
    input_tokens: int | Unset = UNSET
    operation_id: str | Unset = UNSET
    output_tokens: int | Unset = UNSET
    purpose: str | Unset = UNSET
    ttft_ms: float | Unset = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        model = self.model

        provider = self.provider

        started_at = self.started_at.isoformat()

        success = self.success

        duration_ms = self.duration_ms

        error_code = self.error_code

        error_message = self.error_message

        input_tokens = self.input_tokens

        operation_id = self.operation_id

        output_tokens = self.output_tokens

        purpose = self.purpose

        ttft_ms = self.ttft_ms

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "model": model,
                "provider": provider,
                "started_at": started_at,
                "success": success,
            }
        )
        if duration_ms is not UNSET:
            field_dict["duration_ms"] = duration_ms
        if error_code is not UNSET:
            field_dict["error_code"] = error_code
        if error_message is not UNSET:
            field_dict["error_message"] = error_message
        if input_tokens is not UNSET:
            field_dict["input_tokens"] = input_tokens
        if operation_id is not UNSET:
            field_dict["operation_id"] = operation_id
        if output_tokens is not UNSET:
            field_dict["output_tokens"] = output_tokens
        if purpose is not UNSET:
            field_dict["purpose"] = purpose
        if ttft_ms is not UNSET:
            field_dict["ttft_ms"] = ttft_ms

        return field_dict

    @classmethod
    def from_dict(cls, src_dict: Mapping[str, Any]) -> Self:
        d = dict(src_dict)
        model = d.pop("model")

        provider = d.pop("provider")

        started_at = datetime.datetime.fromisoformat(d.pop("started_at"))

        success = d.pop("success")

        duration_ms = d.pop("duration_ms", UNSET)

        error_code = d.pop("error_code", UNSET)

        error_message = d.pop("error_message", UNSET)

        input_tokens = d.pop("input_tokens", UNSET)

        operation_id = d.pop("operation_id", UNSET)

        output_tokens = d.pop("output_tokens", UNSET)

        purpose = d.pop("purpose", UNSET)

        ttft_ms = d.pop("ttft_ms", UNSET)

        model_call_timing = cls(
            model=model,
            provider=provider,
            started_at=started_at,
            success=success,
            duration_ms=duration_ms,
            error_code=error_code,
            error_message=error_message,
            input_tokens=input_tokens,
            operation_id=operation_id,
            output_tokens=output_tokens,
            purpose=purpose,
            ttft_ms=ttft_ms,
        )

        model_call_timing.additional_properties = d
        return model_call_timing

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
