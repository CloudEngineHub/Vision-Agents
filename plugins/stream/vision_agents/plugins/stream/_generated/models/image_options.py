from __future__ import annotations

from collections.abc import Mapping
from typing import Any, Self, TypeVar, cast

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..models.image_options_output_format import ImageOptionsOutputFormat
from ..types import UNSET, Unset

T = TypeVar("T", bound="ImageOptions")


@_attrs_define
class ImageOptions:
    """Options for the image generation. If you set size, aspect_ratio, seed, negative_prompt or output_format, the router
    uses only models that support it. If no model supports it, the response has the status failed and the error_code
    unsupported_option.

        Attributes:
            aspect_ratio (str | Unset): The aspect ratio of the images. Example: 1:1.
            n (int | Unset): The number of images to generate. Default: 1.
            negative_prompt (str | Unset): A description of what the images must not show.
            output_format (ImageOptionsOutputFormat | Unset): The file format of the images. By default, the format depends
                on the model.
            providers (list[str] | Unset): Models to try, in order. Each item is a provider name, a provider/model name or a
                shortcut. If the list is not empty, the router ignores target. The list must have 16 items or fewer.
            seed (int | Unset): The seed of the generation. With the same prompt and seed, the model makes the same images.
            size (str | Unset): The size of the images in pixels, as width x height. Each side must be 1 to 4096 pixels.
                Example: 1024x1024.
            target (str | Unset): The model, as a provider/model or a shortcut. Defaults to image-fast. Example: image-fast.
    """

    aspect_ratio: str | Unset = UNSET
    n: int | Unset = 1
    negative_prompt: str | Unset = UNSET
    output_format: ImageOptionsOutputFormat | Unset = UNSET
    providers: list[str] | Unset = UNSET
    seed: int | Unset = UNSET
    size: str | Unset = UNSET
    target: str | Unset = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        aspect_ratio = self.aspect_ratio

        n = self.n

        negative_prompt = self.negative_prompt

        output_format: str | Unset = UNSET
        if not isinstance(self.output_format, Unset):
            output_format = self.output_format.value

        providers: list[str] | Unset = UNSET
        if not isinstance(self.providers, Unset):
            providers = self.providers

        seed = self.seed

        size = self.size

        target = self.target

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({})
        if aspect_ratio is not UNSET:
            field_dict["aspect_ratio"] = aspect_ratio
        if n is not UNSET:
            field_dict["n"] = n
        if negative_prompt is not UNSET:
            field_dict["negative_prompt"] = negative_prompt
        if output_format is not UNSET:
            field_dict["output_format"] = output_format
        if providers is not UNSET:
            field_dict["providers"] = providers
        if seed is not UNSET:
            field_dict["seed"] = seed
        if size is not UNSET:
            field_dict["size"] = size
        if target is not UNSET:
            field_dict["target"] = target

        return field_dict

    @classmethod
    def from_dict(cls, src_dict: Mapping[str, Any]) -> Self:
        d = dict(src_dict)
        aspect_ratio = d.pop("aspect_ratio", UNSET)

        n = d.pop("n", UNSET)

        negative_prompt = d.pop("negative_prompt", UNSET)

        _output_format = d.pop("output_format", UNSET)
        output_format: ImageOptionsOutputFormat | Unset
        if isinstance(_output_format, Unset):
            output_format = UNSET
        else:
            output_format = ImageOptionsOutputFormat._decode(_output_format)

        providers = cast(list[str], d.pop("providers", UNSET))

        seed = d.pop("seed", UNSET)

        size = d.pop("size", UNSET)

        target = d.pop("target", UNSET)

        image_options = cls(
            aspect_ratio=aspect_ratio,
            n=n,
            negative_prompt=negative_prompt,
            output_format=output_format,
            providers=providers,
            seed=seed,
            size=size,
            target=target,
        )

        image_options.additional_properties = d
        return image_options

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
