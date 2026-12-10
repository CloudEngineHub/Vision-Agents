from __future__ import annotations

from collections.abc import Mapping
from typing import TYPE_CHECKING, Any, Self, TypeVar, cast

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..types import UNSET, Unset

if TYPE_CHECKING:
    from ..models.data_policy import DataPolicy


T = TypeVar("T", bound="OcrOptions")


@_attrs_define
class OcrOptions:
    """The model, the data policy and the options of a reading.

    Attributes:
        data_policy (DataPolicy | Unset): The data rules of a request. The router sends the request only to a model
            whose declared data handling meets these rules and the rules of your organization and app. Otherwise, it refuses
            the request.
        figures (bool | Unset): If true, the Markdown also has a summary of each chart, diagram and picture of the page,
            at its position. Only a vision language model can make these summaries, so the router tries these models first.
            An OCR model, tried last, returns only the text.
        providers (list[str] | Unset): Models to try, in order. Each item is a provider name, a provider/model name or a
            shortcut. If the list is not empty, the router ignores target. The list must have 16 items or fewer.
        target (str | Unset): A provider/model name or a shortcut. Defaults to ocr-default. Example: ocr-vision.
    """

    data_policy: DataPolicy | Unset = UNSET
    figures: bool | Unset = UNSET
    providers: list[str] | Unset = UNSET
    target: str | Unset = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        data_policy: dict[str, Any] | Unset = UNSET
        if not isinstance(self.data_policy, Unset):
            data_policy = self.data_policy.to_dict()

        figures = self.figures

        providers: list[str] | Unset = UNSET
        if not isinstance(self.providers, Unset):
            providers = self.providers

        target = self.target

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({})
        if data_policy is not UNSET:
            field_dict["data_policy"] = data_policy
        if figures is not UNSET:
            field_dict["figures"] = figures
        if providers is not UNSET:
            field_dict["providers"] = providers
        if target is not UNSET:
            field_dict["target"] = target

        return field_dict

    @classmethod
    def from_dict(cls, src_dict: Mapping[str, Any]) -> Self:
        from ..models.data_policy import DataPolicy

        d = dict(src_dict)
        _data_policy = d.pop("data_policy", UNSET)
        data_policy: DataPolicy | Unset
        if isinstance(_data_policy, Unset):
            data_policy = UNSET
        else:
            data_policy = DataPolicy.from_dict(_data_policy)

        figures = d.pop("figures", UNSET)

        providers = cast(list[str], d.pop("providers", UNSET))

        target = d.pop("target", UNSET)

        ocr_options = cls(
            data_policy=data_policy,
            figures=figures,
            providers=providers,
            target=target,
        )

        ocr_options.additional_properties = d
        return ocr_options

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
