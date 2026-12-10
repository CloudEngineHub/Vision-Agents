from __future__ import annotations

from collections.abc import Mapping
from typing import TYPE_CHECKING, Any, Self, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..models.classify_question_type import ClassifyQuestionType
from ..types import UNSET, Unset

if TYPE_CHECKING:
    from ..models.classify_answer_legend import ClassifyAnswerLegend
    from ..models.classify_answer_probabilities import ClassifyAnswerProbabilities


T = TypeVar("T", bound="ClassifyAnswer")


@_attrs_define
class ClassifyAnswer:
    """An answer to one question. A noul answer has yes. A choice answer has chosen, probabilities and confidence. A score
    answer has level, legend, probabilities and confidence.

        Attributes:
            type_ (ClassifyQuestionType): The type of a question. With noul, the question is a yes or no question, and the
                answer is the probability of yes. With choice, the answer is one of the options. With score, the answer is a
                position on the levels. The position can be between two levels.
            chosen (str | Unset): The most probable option of a choice question.
            confidence (float | Unset): How strongly the probabilities point to one answer.
            legend (ClassifyAnswerLegend | Unset): The levels of a score question, keyed by their index as a decimal string.
            level (float | Unset): The position of the answer on the levels of a score question. It can be between two
                levels.
            probabilities (ClassifyAnswerProbabilities | Unset): The probabilities of the possible answers. For a choice
                question, the keys are the options. For a score question, the keys are the level indexes. The sum is 1.
            yes (float | Unset): The probability, from 0 to 1, that the answer is yes. Only an answer of type noul (a yes or
                no question) has it.
    """

    type_: ClassifyQuestionType
    chosen: str | Unset = UNSET
    confidence: float | Unset = UNSET
    legend: ClassifyAnswerLegend | Unset = UNSET
    level: float | Unset = UNSET
    probabilities: ClassifyAnswerProbabilities | Unset = UNSET
    yes: float | Unset = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        type_ = self.type_.value

        chosen = self.chosen

        confidence = self.confidence

        legend: dict[str, Any] | Unset = UNSET
        if not isinstance(self.legend, Unset):
            legend = self.legend.to_dict()

        level = self.level

        probabilities: dict[str, Any] | Unset = UNSET
        if not isinstance(self.probabilities, Unset):
            probabilities = self.probabilities.to_dict()

        yes = self.yes

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "type": type_,
            }
        )
        if chosen is not UNSET:
            field_dict["chosen"] = chosen
        if confidence is not UNSET:
            field_dict["confidence"] = confidence
        if legend is not UNSET:
            field_dict["legend"] = legend
        if level is not UNSET:
            field_dict["level"] = level
        if probabilities is not UNSET:
            field_dict["probabilities"] = probabilities
        if yes is not UNSET:
            field_dict["yes"] = yes

        return field_dict

    @classmethod
    def from_dict(cls, src_dict: Mapping[str, Any]) -> Self:
        from ..models.classify_answer_legend import ClassifyAnswerLegend
        from ..models.classify_answer_probabilities import ClassifyAnswerProbabilities

        d = dict(src_dict)
        type_ = ClassifyQuestionType._decode(d.pop("type"))

        chosen = d.pop("chosen", UNSET)

        confidence = d.pop("confidence", UNSET)

        _legend = d.pop("legend", UNSET)
        legend: ClassifyAnswerLegend | Unset
        if isinstance(_legend, Unset):
            legend = UNSET
        else:
            legend = ClassifyAnswerLegend.from_dict(_legend)

        level = d.pop("level", UNSET)

        _probabilities = d.pop("probabilities", UNSET)
        probabilities: ClassifyAnswerProbabilities | Unset
        if isinstance(_probabilities, Unset):
            probabilities = UNSET
        else:
            probabilities = ClassifyAnswerProbabilities.from_dict(_probabilities)

        yes = d.pop("yes", UNSET)

        classify_answer = cls(
            type_=type_,
            chosen=chosen,
            confidence=confidence,
            legend=legend,
            level=level,
            probabilities=probabilities,
            yes=yes,
        )

        classify_answer.additional_properties = d
        return classify_answer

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
