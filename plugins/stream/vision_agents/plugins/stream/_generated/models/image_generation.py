from __future__ import annotations

from collections.abc import Mapping
from typing import TYPE_CHECKING, Any, Self, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..models.image_error_code import ImageErrorCode
from ..models.image_generation_status import ImageGenerationStatus
from ..types import UNSET, Unset

if TYPE_CHECKING:
    from ..models.generated_image import GeneratedImage


T = TypeVar("T", bound="ImageGeneration")


@_attrs_define
class ImageGeneration:
    """
    Attributes:
        cost_micros (int): The cost of the image generation, in millionths of a US dollar. It is 0 if the generation
            failed.
        id (str): The ID of the response, for your logs. The router does not store the response. Example: img_1b9d6bcd-
            bbfd-4b2d-9b5d-ab8dfbbd4bed.
        images (list[GeneratedImage]): The images. The list is empty if the generation failed.
        status (ImageGenerationStatus): The status of the image generation. With completed, the generation is done. With
            failed, error_code and error contain the reason.
        error (str | Unset): Why the image generation failed.
        error_code (ImageErrorCode | Unset): The reason why an image generation failed. With content_filtered, a safety
            filter blocked the prompt or the image. With unsupported_option, no model can use the options of the request.
            With provider_failed, the provider failed. With timeout, the generation did not end in time. A generation has a
            limit of 240 seconds. With cancelled, the caller stopped the request.
        model (str | Unset):  Example: alibaba/qwen-image-3/text-to-image.
        provider (str | Unset): The provider of the model that made the images. If a safety filter blocked the prompt or
            the image, it is the provider of that filter. It is absent if no provider got the request. Example: fal.
    """

    cost_micros: int
    id: str
    images: list[GeneratedImage]
    status: ImageGenerationStatus
    error: str | Unset = UNSET
    error_code: ImageErrorCode | Unset = UNSET
    model: str | Unset = UNSET
    provider: str | Unset = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        cost_micros = self.cost_micros

        id = self.id

        images = []
        for images_item_data in self.images:
            images_item = images_item_data.to_dict()
            images.append(images_item)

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
                "images": images,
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
        from ..models.generated_image import GeneratedImage

        d = dict(src_dict)
        cost_micros = d.pop("cost_micros")

        id = d.pop("id")

        images = []
        _images = d.pop("images")
        for images_item_data in _images:
            images_item = GeneratedImage.from_dict(images_item_data)

            images.append(images_item)

        status = ImageGenerationStatus._decode(d.pop("status"))

        error = d.pop("error", UNSET)

        _error_code = d.pop("error_code", UNSET)
        error_code: ImageErrorCode | Unset
        if isinstance(_error_code, Unset):
            error_code = UNSET
        else:
            error_code = ImageErrorCode._decode(_error_code)

        model = d.pop("model", UNSET)

        provider = d.pop("provider", UNSET)

        image_generation = cls(
            cost_micros=cost_micros,
            id=id,
            images=images,
            status=status,
            error=error,
            error_code=error_code,
            model=model,
            provider=provider,
        )

        image_generation.additional_properties = d
        return image_generation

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
