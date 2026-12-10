from __future__ import annotations

from collections.abc import Mapping
from typing import TYPE_CHECKING, Any, Self, TypeVar, cast

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..types import UNSET, Unset

if TYPE_CHECKING:
    from ..models.detection_box import DetectionBox


T = TypeVar("T", bound="DetectedObject")


@_attrs_define
class DetectedObject:
    """
    Attributes:
        box (DetectionBox): A rectangle, in fractions of the image size. The point 0,0 is the top-left corner of the
            image. The point 1,1 is the bottom-right corner.
        confidence (float): The confidence of the model, from 0 to 1. It is 1 for a model that returns no confidence.
        label (str):  Example: person.
        embedding (list[float] | Unset): An embedding of the object in the box. It is present only if embeddings is true
            in the request.
    """

    box: DetectionBox
    confidence: float
    label: str
    embedding: list[float] | Unset = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        box = self.box.to_dict()

        confidence = self.confidence

        label = self.label

        embedding: list[float] | Unset = UNSET
        if not isinstance(self.embedding, Unset):
            embedding = self.embedding

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "box": box,
                "confidence": confidence,
                "label": label,
            }
        )
        if embedding is not UNSET:
            field_dict["embedding"] = embedding

        return field_dict

    @classmethod
    def from_dict(cls, src_dict: Mapping[str, Any]) -> Self:
        from ..models.detection_box import DetectionBox

        d = dict(src_dict)
        box = DetectionBox.from_dict(d.pop("box"))

        confidence = d.pop("confidence")

        label = d.pop("label")

        embedding = cast(list[float], d.pop("embedding", UNSET))

        detected_object = cls(
            box=box,
            confidence=confidence,
            label=label,
            embedding=embedding,
        )

        detected_object.additional_properties = d
        return detected_object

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
