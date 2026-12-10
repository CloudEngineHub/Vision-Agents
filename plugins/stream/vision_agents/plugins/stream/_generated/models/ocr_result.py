from __future__ import annotations

from collections.abc import Mapping
from typing import Any, Self, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..models.ocr_error_code import OcrErrorCode
from ..models.ocr_status import OcrStatus
from ..types import UNSET, Unset

T = TypeVar("T", bound="OcrResult")


@_attrs_define
class OcrResult:
    """
    Attributes:
        cost_micros (int): The cost of the reading, in millionths of a US dollar. It is 0 if the reading failed.
        id (str): The ID of the response, for your logs. The router does not store the response. Example: ocr_1b9d6bcd-
            bbfd-4b2d-9b5d-ab8dfbbd4bed.
        markdown (str): The text of the page as Markdown, with its headings, lists and tables. It is empty if the page
            has no text or the reading failed.
        status (OcrStatus): The status of the reading. With completed, the reading is done. With failed, error_code and
            error contain the reason.
        error (str | Unset): Why the reading failed.
        error_code (OcrErrorCode | Unset): The reason why a reading failed. With provider_failed, all models failed or
            did not end in time. Each model has a limit of 45 seconds. With timeout, the reading did not end in time. A
            reading has a limit of 150 seconds. With cancelled, the caller stopped the request.
        model (str | Unset):  Example: mistral-ocr-4-1.
        provider (str | Unset): The provider of the model that read the page or that failed. It is absent if all models
            failed. Example: mistral.
    """

    cost_micros: int
    id: str
    markdown: str
    status: OcrStatus
    error: str | Unset = UNSET
    error_code: OcrErrorCode | Unset = UNSET
    model: str | Unset = UNSET
    provider: str | Unset = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        cost_micros = self.cost_micros

        id = self.id

        markdown = self.markdown

        status = self.status.value

        error = self.error

        error_code: str | Unset = UNSET
        if not isinstance(self.error_code, Unset):
            error_code = self.error_code.value

        model = self.model

        provider = self.provider

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "cost_micros": cost_micros,
                "id": id,
                "markdown": markdown,
                "status": status,
            }
        )
        if error is not UNSET:
            field_dict["error"] = error
        if error_code is not UNSET:
            field_dict["error_code"] = error_code
        if model is not UNSET:
            field_dict["model"] = model
        if provider is not UNSET:
            field_dict["provider"] = provider

        return field_dict

    @classmethod
    def from_dict(cls, src_dict: Mapping[str, Any]) -> Self:
        d = dict(src_dict)
        cost_micros = d.pop("cost_micros")

        id = d.pop("id")

        markdown = d.pop("markdown")

        status = OcrStatus._decode(d.pop("status"))

        error = d.pop("error", UNSET)

        _error_code = d.pop("error_code", UNSET)
        error_code: OcrErrorCode | Unset
        if isinstance(_error_code, Unset):
            error_code = UNSET
        else:
            error_code = OcrErrorCode._decode(_error_code)

        model = d.pop("model", UNSET)

        provider = d.pop("provider", UNSET)

        ocr_result = cls(
            cost_micros=cost_micros,
            id=id,
            markdown=markdown,
            status=status,
            error=error,
            error_code=error_code,
            model=model,
            provider=provider,
        )

        ocr_result.additional_properties = d
        return ocr_result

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
