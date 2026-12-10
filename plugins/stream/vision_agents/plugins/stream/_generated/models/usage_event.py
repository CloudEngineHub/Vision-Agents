from __future__ import annotations

import datetime
from collections.abc import Mapping
from typing import TYPE_CHECKING, Any, Self, TypeVar, cast
from uuid import UUID

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..types import UNSET, Unset

if TYPE_CHECKING:
    from ..models.usage_event_attributes import UsageEventAttributes
    from ..models.usage_event_quantities import UsageEventQuantities
    from ..models.usage_event_tags import UsageEventTags


T = TypeVar("T", bound="UsageEvent")


@_attrs_define
class UsageEvent:
    """A unit of work that the router recorded for the organization.

    Attributes:
        app_id (str): The ID of the app of the work.
        billable (bool): If true, cost_micros counts against the credit and the limits of the organization.
        cost_micros (int): The charge to the organization for the work, in millionths of a dollar.
        meter (str): The type of work: a modality such as llm, stt, tts, sts, search, image, detection, decision_model,
            memory, knowledge or phone, or runtime or sandbox. More values can be added.
        occurred_at (datetime.datetime): The time of the work.
        origin (str): The origin of the work: the public API key that started it, or an origin such as hook:chat,
            phone:inbound or job:<name> for work that no key started.
        quantities (UsageEventQuantities): The quantities of the work, by price unit, for example input_tokens,
            output_tokens, audio_ms, seconds or bytes.
        success (bool): If true, the work succeeded.
        usage_categories (list[str]): The usage categories in the token. The team is one of them, as team:<name>.
        usage_id (UUID): The ID of the usage event. The router records each unit of work once, with this ID.
        agent_id (str | Unset): The ID of the agent of the work.
        attributes (UsageEventAttributes | Unset): The attributes that select the price or describe the work, for
            example country or direction.
        call_id (str | Unset): The ID of the call of the work.
        error_code (str | Unset): The error code if the work failed. With key_refused, the vendor refused the API key
            that the app stores for it (BYOK).
        model (str | Unset): The model of the work.
        provider (str | Unset): The provider of the work, for example openai.
        purpose (str | Unset): The purpose of the work in the request, for example subagent.
        session_id (str | Unset): The ID of the session of the work.
        sku (str | Unset): The SKU of the price item of the work, as in getPrices. It does not change when the price
            changes. It is absent for work with no price item and for old work.
        tags (UsageEventTags | Unset): The cost labels of the request.
        team (str | Unset): The team in the token of the user: the name in the team:<name> category of usage_categories.
            It is absent if the token has no team.
        user_id (str | Unset): The ID of the end user of the work, from the token of the app. It is unique only in the
            app. It is absent if there was no user or the caller was anonymous.
        label (str | Unset): The name to show in place of provider and model. Only the model that the router selects for
            its own checks has it: guardrails, the prompt injection screen and turn-taking.
    """

    app_id: str
    billable: bool
    cost_micros: int
    meter: str
    occurred_at: datetime.datetime
    origin: str
    quantities: UsageEventQuantities
    success: bool
    usage_categories: list[str]
    usage_id: UUID
    agent_id: str | Unset = UNSET
    attributes: UsageEventAttributes | Unset = UNSET
    call_id: str | Unset = UNSET
    error_code: str | Unset = UNSET
    model: str | Unset = UNSET
    provider: str | Unset = UNSET
    purpose: str | Unset = UNSET
    session_id: str | Unset = UNSET
    sku: str | Unset = UNSET
    tags: UsageEventTags | Unset = UNSET
    team: str | Unset = UNSET
    user_id: str | Unset = UNSET
    label: str | Unset = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        app_id = self.app_id

        billable = self.billable

        cost_micros = self.cost_micros

        meter = self.meter

        occurred_at = self.occurred_at.isoformat()

        origin = self.origin

        quantities = self.quantities.to_dict()

        success = self.success

        usage_categories = self.usage_categories

        usage_id = str(self.usage_id)

        agent_id = self.agent_id

        attributes: dict[str, Any] | Unset = UNSET
        if not isinstance(self.attributes, Unset):
            attributes = self.attributes.to_dict()

        call_id = self.call_id

        error_code = self.error_code

        model = self.model

        provider = self.provider

        purpose = self.purpose

        session_id = self.session_id

        sku = self.sku

        tags: dict[str, Any] | Unset = UNSET
        if not isinstance(self.tags, Unset):
            tags = self.tags.to_dict()

        team = self.team

        user_id = self.user_id

        label = self.label

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "app_id": app_id,
                "billable": billable,
                "cost_micros": cost_micros,
                "meter": meter,
                "occurred_at": occurred_at,
                "origin": origin,
                "quantities": quantities,
                "success": success,
                "usage_categories": usage_categories,
                "usage_id": usage_id,
            }
        )
        if agent_id is not UNSET:
            field_dict["agent_id"] = agent_id
        if attributes is not UNSET:
            field_dict["attributes"] = attributes
        if call_id is not UNSET:
            field_dict["call_id"] = call_id
        if error_code is not UNSET:
            field_dict["error_code"] = error_code
        if model is not UNSET:
            field_dict["model"] = model
        if provider is not UNSET:
            field_dict["provider"] = provider
        if purpose is not UNSET:
            field_dict["purpose"] = purpose
        if session_id is not UNSET:
            field_dict["session_id"] = session_id
        if sku is not UNSET:
            field_dict["sku"] = sku
        if tags is not UNSET:
            field_dict["tags"] = tags
        if team is not UNSET:
            field_dict["team"] = team
        if user_id is not UNSET:
            field_dict["user_id"] = user_id
        if label is not UNSET:
            field_dict["label"] = label

        return field_dict

    @classmethod
    def from_dict(cls, src_dict: Mapping[str, Any]) -> Self:
        from ..models.usage_event_attributes import UsageEventAttributes
        from ..models.usage_event_quantities import UsageEventQuantities
        from ..models.usage_event_tags import UsageEventTags

        d = dict(src_dict)
        app_id = d.pop("app_id")

        billable = d.pop("billable")

        cost_micros = d.pop("cost_micros")

        meter = d.pop("meter")

        occurred_at = datetime.datetime.fromisoformat(d.pop("occurred_at"))

        origin = d.pop("origin")

        quantities = UsageEventQuantities.from_dict(d.pop("quantities"))

        success = d.pop("success")

        usage_categories = cast(list[str], d.pop("usage_categories"))

        usage_id = UUID(d.pop("usage_id"))

        agent_id = d.pop("agent_id", UNSET)

        _attributes = d.pop("attributes", UNSET)
        attributes: UsageEventAttributes | Unset
        if isinstance(_attributes, Unset):
            attributes = UNSET
        else:
            attributes = UsageEventAttributes.from_dict(_attributes)

        call_id = d.pop("call_id", UNSET)

        error_code = d.pop("error_code", UNSET)

        model = d.pop("model", UNSET)

        provider = d.pop("provider", UNSET)

        purpose = d.pop("purpose", UNSET)

        session_id = d.pop("session_id", UNSET)

        sku = d.pop("sku", UNSET)

        _tags = d.pop("tags", UNSET)
        tags: UsageEventTags | Unset
        if isinstance(_tags, Unset):
            tags = UNSET
        else:
            tags = UsageEventTags.from_dict(_tags)

        team = d.pop("team", UNSET)

        user_id = d.pop("user_id", UNSET)

        label = d.pop("label", UNSET)

        usage_event = cls(
            app_id=app_id,
            billable=billable,
            cost_micros=cost_micros,
            meter=meter,
            occurred_at=occurred_at,
            origin=origin,
            quantities=quantities,
            success=success,
            usage_categories=usage_categories,
            usage_id=usage_id,
            agent_id=agent_id,
            attributes=attributes,
            call_id=call_id,
            error_code=error_code,
            model=model,
            provider=provider,
            purpose=purpose,
            session_id=session_id,
            sku=sku,
            tags=tags,
            team=team,
            user_id=user_id,
            label=label,
        )

        usage_event.additional_properties = d
        return usage_event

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
