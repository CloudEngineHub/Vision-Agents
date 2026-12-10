from __future__ import annotations

from collections.abc import Mapping
from typing import TYPE_CHECKING, Any, Self, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..types import UNSET, Unset

if TYPE_CHECKING:
    from ..models.audio_source import AudioSource
    from ..models.image_source import ImageSource


T = TypeVar("T", bound="RespondRequest")


@_attrs_define
class RespondRequest:
    """
    Attributes:
        text (str): The text to answer, as a message from the user. If you set images or audio, it can be empty.
        audio (AudioSource | Unset):
        client_id (str | Unset): The install that sent the command. The router writes it as client_id on the message of
            the person. The router sends the client tool calls of this answer to this install.
        request_id (str | Unset): A unique ID for each question. The SDKs make it. A retry with the same ID and content
            starts no new turn. You must set it in a text conversation that is personal and persistent. A session with no
            Stream Chat conversation ignores it.
        images (list[ImageSource] | Unset): Photos for the question, as on createResponse. The model sees them only with
            this question. In a Stream Chat session, with a request_id or with no text, the router shows them on the message
            of the person.
    """

    text: str
    audio: AudioSource | Unset = UNSET
    client_id: str | Unset = UNSET
    request_id: str | Unset = UNSET
    images: list[ImageSource] | Unset = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        text = self.text

        audio: dict[str, Any] | Unset = UNSET
        if not isinstance(self.audio, Unset):
            audio = self.audio.to_dict()

        client_id = self.client_id

        request_id = self.request_id

        images: list[dict[str, Any]] | Unset = UNSET
        if not isinstance(self.images, Unset):
            images = []
            for images_item_data in self.images:
                images_item = images_item_data.to_dict()
                images.append(images_item)

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "text": text,
            }
        )
        if audio is not UNSET:
            field_dict["audio"] = audio
        if client_id is not UNSET:
            field_dict["client_id"] = client_id
        if request_id is not UNSET:
            field_dict["request_id"] = request_id
        if images is not UNSET:
            field_dict["images"] = images

        return field_dict

    @classmethod
    def from_dict(cls, src_dict: Mapping[str, Any]) -> Self:
        from ..models.audio_source import AudioSource
        from ..models.image_source import ImageSource

        d = dict(src_dict)
        text = d.pop("text")

        _audio = d.pop("audio", UNSET)
        audio: AudioSource | Unset
        if isinstance(_audio, Unset):
            audio = UNSET
        else:
            audio = AudioSource.from_dict(_audio)

        client_id = d.pop("client_id", UNSET)

        request_id = d.pop("request_id", UNSET)

        _images = d.pop("images", UNSET)
        images: list[ImageSource] | Unset = UNSET
        if _images is not UNSET:
            images = []
            for images_item_data in _images:
                images_item = ImageSource.from_dict(images_item_data)

                images.append(images_item)

        respond_request = cls(
            text=text,
            audio=audio,
            client_id=client_id,
            request_id=request_id,
            images=images,
        )

        respond_request.additional_properties = d
        return respond_request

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
