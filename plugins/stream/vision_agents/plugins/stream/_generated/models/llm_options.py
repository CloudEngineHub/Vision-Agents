from __future__ import annotations

from collections.abc import Mapping
from typing import TYPE_CHECKING, Any, Self, TypeVar, cast

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..models.llm_options_format import LlmOptionsFormat
from ..models.llm_options_reasoning_effort import LlmOptionsReasoningEffort
from ..models.llm_options_verbosity import LlmOptionsVerbosity
from ..types import UNSET, Unset

if TYPE_CHECKING:
    from ..models.llm_options_metadata import LlmOptionsMetadata


T = TypeVar("T", bound="LlmOptions")


@_attrs_define
class LlmOptions:
    """Options for the responses of an LLM.

    Attributes:
        format_ (LlmOptionsFormat | Unset): The format of the answer. With text, the answer is text. With json_object,
            the answer is one JSON object.
        max_output_tokens (int | Unset):
        metadata (LlmOptionsMetadata | Unset): Key-value pairs for the provider. Only some providers get them.
        prompt_cache_key (str | Unset): The key of the prompt cache. Requests with the same key and the same prompt
            prefix can use the cache of the provider. Only some providers use it.
        providers (list[str] | Unset): Models to try in order, if a model fails: provider names, provider/model names or
            shortcuts. If the list is not empty, the router ignores target. The list must have 16 items or fewer. In a
            router config, each item must exist in this deployment, except custom/<name> for one of your own models.
        reasoning_effort (LlmOptionsReasoningEffort | Unset): The reasoning effort of the model before it answers. The
            model must support reasoning and this value.
        store (bool | Unset): Deprecated: the router ignores it.
        target (str | Unset): A provider/model or a capability shortcut. Example: llm-fast.
        temperature (float | Unset):
        tool_choice (str | Unset): How the model uses the tools. Available values: "auto", "none", "required". The model
            must support the value.
        verbosity (LlmOptionsVerbosity | Unset):
    """

    format_: LlmOptionsFormat | Unset = UNSET
    max_output_tokens: int | Unset = UNSET
    metadata: LlmOptionsMetadata | Unset = UNSET
    prompt_cache_key: str | Unset = UNSET
    providers: list[str] | Unset = UNSET
    reasoning_effort: LlmOptionsReasoningEffort | Unset = UNSET
    store: bool | Unset = UNSET
    target: str | Unset = UNSET
    temperature: float | Unset = UNSET
    tool_choice: str | Unset = UNSET
    verbosity: LlmOptionsVerbosity | Unset = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        format_: str | Unset = UNSET
        if not isinstance(self.format_, Unset):
            format_ = self.format_.value

        max_output_tokens = self.max_output_tokens

        metadata: dict[str, Any] | Unset = UNSET
        if not isinstance(self.metadata, Unset):
            metadata = self.metadata.to_dict()

        prompt_cache_key = self.prompt_cache_key

        providers: list[str] | Unset = UNSET
        if not isinstance(self.providers, Unset):
            providers = self.providers

        reasoning_effort: str | Unset = UNSET
        if not isinstance(self.reasoning_effort, Unset):
            reasoning_effort = self.reasoning_effort.value

        store = self.store

        target = self.target

        temperature = self.temperature

        tool_choice = self.tool_choice

        verbosity: str | Unset = UNSET
        if not isinstance(self.verbosity, Unset):
            verbosity = self.verbosity.value

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({})
        if format_ is not UNSET:
            field_dict["format"] = format_
        if max_output_tokens is not UNSET:
            field_dict["max_output_tokens"] = max_output_tokens
        if metadata is not UNSET:
            field_dict["metadata"] = metadata
        if prompt_cache_key is not UNSET:
            field_dict["prompt_cache_key"] = prompt_cache_key
        if providers is not UNSET:
            field_dict["providers"] = providers
        if reasoning_effort is not UNSET:
            field_dict["reasoning_effort"] = reasoning_effort
        if store is not UNSET:
            field_dict["store"] = store
        if target is not UNSET:
            field_dict["target"] = target
        if temperature is not UNSET:
            field_dict["temperature"] = temperature
        if tool_choice is not UNSET:
            field_dict["tool_choice"] = tool_choice
        if verbosity is not UNSET:
            field_dict["verbosity"] = verbosity

        return field_dict

    @classmethod
    def from_dict(cls, src_dict: Mapping[str, Any]) -> Self:
        from ..models.llm_options_metadata import LlmOptionsMetadata

        d = dict(src_dict)
        _format_ = d.pop("format", UNSET)
        format_: LlmOptionsFormat | Unset
        if isinstance(_format_, Unset):
            format_ = UNSET
        else:
            format_ = LlmOptionsFormat._decode(_format_)

        max_output_tokens = d.pop("max_output_tokens", UNSET)

        _metadata = d.pop("metadata", UNSET)
        metadata: LlmOptionsMetadata | Unset
        if isinstance(_metadata, Unset):
            metadata = UNSET
        else:
            metadata = LlmOptionsMetadata.from_dict(_metadata)

        prompt_cache_key = d.pop("prompt_cache_key", UNSET)

        providers = cast(list[str], d.pop("providers", UNSET))

        _reasoning_effort = d.pop("reasoning_effort", UNSET)
        reasoning_effort: LlmOptionsReasoningEffort | Unset
        if isinstance(_reasoning_effort, Unset):
            reasoning_effort = UNSET
        else:
            reasoning_effort = LlmOptionsReasoningEffort._decode(_reasoning_effort)

        store = d.pop("store", UNSET)

        target = d.pop("target", UNSET)

        temperature = d.pop("temperature", UNSET)

        tool_choice = d.pop("tool_choice", UNSET)

        _verbosity = d.pop("verbosity", UNSET)
        verbosity: LlmOptionsVerbosity | Unset
        if isinstance(_verbosity, Unset):
            verbosity = UNSET
        else:
            verbosity = LlmOptionsVerbosity._decode(_verbosity)

        llm_options = cls(
            format_=format_,
            max_output_tokens=max_output_tokens,
            metadata=metadata,
            prompt_cache_key=prompt_cache_key,
            providers=providers,
            reasoning_effort=reasoning_effort,
            store=store,
            target=target,
            temperature=temperature,
            tool_choice=tool_choice,
            verbosity=verbosity,
        )

        llm_options.additional_properties = d
        return llm_options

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
