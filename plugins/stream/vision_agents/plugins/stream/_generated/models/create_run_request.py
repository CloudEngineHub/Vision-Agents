from __future__ import annotations

from collections.abc import Mapping
from typing import TYPE_CHECKING, Any, Self, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..types import UNSET, Unset

if TYPE_CHECKING:
    from ..models.create_run_request_tags import CreateRunRequestTags
    from ..models.image_source import ImageSource


T = TypeVar("T", bound="CreateRunRequest")


@_attrs_define
class CreateRunRequest:
    """
    Attributes:
        config_id (str): The ID of the agent config.
        input_ (Any): The input of the agent: a string or any JSON value. The router gives it to the agent as data. It
            must not be null or a string with only spaces.
        images (list[ImageSource] | Unset): Images for the input, in order. The input can refer to an image by its
            position in the list. The list must have 8 items or fewer. The router downloads each URL before the run. A
            downloaded image must be a JPEG, PNG, WebP or GIF of 5 MB or less.
        instructions (str | Unset): Instructions for this run only. The router adds them after the instructions of the
            agent config.
        tags (CreateRunRequestTags | Unset): Cost tags for all requests of the run. A tag replaces the tag of the agent
            config with the same key.
        timeout_ms (int | Unset): The maximum duration of the run, in milliseconds. Defaults to 120000. If the run does
            not end before this time, the response is a 504.
    """

    config_id: str
    input_: Any
    images: list[ImageSource] | Unset = UNSET
    instructions: str | Unset = UNSET
    tags: CreateRunRequestTags | Unset = UNSET
    timeout_ms: int | Unset = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        config_id = self.config_id

        input_ = self.input_

        images: list[dict[str, Any]] | Unset = UNSET
        if not isinstance(self.images, Unset):
            images = []
            for images_item_data in self.images:
                images_item = images_item_data.to_dict()
                images.append(images_item)

        instructions = self.instructions

        tags: dict[str, Any] | Unset = UNSET
        if not isinstance(self.tags, Unset):
            tags = self.tags.to_dict()

        timeout_ms = self.timeout_ms

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "config_id": config_id,
                "input": input_,
            }
        )
        if images is not UNSET:
            field_dict["images"] = images
        if instructions is not UNSET:
            field_dict["instructions"] = instructions
        if tags is not UNSET:
            field_dict["tags"] = tags
        if timeout_ms is not UNSET:
            field_dict["timeout_ms"] = timeout_ms

        return field_dict

    @classmethod
    def from_dict(cls, src_dict: Mapping[str, Any]) -> Self:
        from ..models.create_run_request_tags import CreateRunRequestTags
        from ..models.image_source import ImageSource

        d = dict(src_dict)
        config_id = d.pop("config_id")

        input_ = d.pop("input")

        _images = d.pop("images", UNSET)
        images: list[ImageSource] | Unset = UNSET
        if _images is not UNSET:
            images = []
            for images_item_data in _images:
                images_item = ImageSource.from_dict(images_item_data)

                images.append(images_item)

        instructions = d.pop("instructions", UNSET)

        _tags = d.pop("tags", UNSET)
        tags: CreateRunRequestTags | Unset
        if isinstance(_tags, Unset):
            tags = UNSET
        else:
            tags = CreateRunRequestTags.from_dict(_tags)

        timeout_ms = d.pop("timeout_ms", UNSET)

        create_run_request = cls(
            config_id=config_id,
            input_=input_,
            images=images,
            instructions=instructions,
            tags=tags,
            timeout_ms=timeout_ms,
        )

        create_run_request.additional_properties = d
        return create_run_request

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
