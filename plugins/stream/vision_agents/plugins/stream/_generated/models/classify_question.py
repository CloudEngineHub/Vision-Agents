from __future__ import annotations

from collections.abc import Mapping
from typing import TYPE_CHECKING, Any, Self, TypeVar, cast

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..models.classify_question_type import ClassifyQuestionType
from ..types import UNSET, Unset

if TYPE_CHECKING:
    from ..models.classify_question_options import ClassifyQuestionOptions


T = TypeVar("T", bound="ClassifyQuestion")


@_attrs_define
class ClassifyQuestion:
    """A question about state, with its type and the criteria of its answers.

    Attributes:
        instructions (str): The question that the model gets. Example: Is the customer asking for a refund?.
        type_ (ClassifyQuestionType): The type of a question. With noul, the question is a yes or no question, and the
            answer is the probability of yes. With choice, the answer is one of the options. With score, the answer is a
            position on the levels. The position can be between two levels.
        levels (list[str] | Unset): The levels of a score question, in order. Describe a concrete situation in each
            level. A score question must have 2 or more levels.
        no (str | Unset): The meaning of no, for a question of type noul. Set it if the instructions do not state the
            meaning.
        options (ClassifyQuestionOptions | Unset): The options of a choice question, keyed by name. Each value is a
            description of the option, or an empty string if the name is clear. A choice question must have 2 or more
            options. If the options do not cover all inputs, add an option for "none of these".
        yes (str | Unset): The meaning of yes, for a question of type noul. Set it if the instructions do not state the
            meaning.
    """

    instructions: str
    type_: ClassifyQuestionType
    levels: list[str] | Unset = UNSET
    no: str | Unset = UNSET
    options: ClassifyQuestionOptions | Unset = UNSET
    yes: str | Unset = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        instructions = self.instructions

        type_ = self.type_.value

        levels: list[str] | Unset = UNSET
        if not isinstance(self.levels, Unset):
            levels = self.levels

        no = self.no

        options: dict[str, Any] | Unset = UNSET
        if not isinstance(self.options, Unset):
            options = self.options.to_dict()

        yes = self.yes

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "instructions": instructions,
                "type": type_,
            }
        )
        if levels is not UNSET:
            field_dict["levels"] = levels
        if no is not UNSET:
            field_dict["no"] = no
        if options is not UNSET:
            field_dict["options"] = options
        if yes is not UNSET:
            field_dict["yes"] = yes

        return field_dict

    @classmethod
    def from_dict(cls, src_dict: Mapping[str, Any]) -> Self:
        from ..models.classify_question_options import ClassifyQuestionOptions

        d = dict(src_dict)
        instructions = d.pop("instructions")

        type_ = ClassifyQuestionType._decode(d.pop("type"))

        levels = cast(list[str], d.pop("levels", UNSET))

        no = d.pop("no", UNSET)

        _options = d.pop("options", UNSET)
        options: ClassifyQuestionOptions | Unset
        if isinstance(_options, Unset):
            options = UNSET
        else:
            options = ClassifyQuestionOptions.from_dict(_options)

        yes = d.pop("yes", UNSET)

        classify_question = cls(
            instructions=instructions,
            type_=type_,
            levels=levels,
            no=no,
            options=options,
            yes=yes,
        )

        classify_question.additional_properties = d
        return classify_question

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
