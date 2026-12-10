from __future__ import annotations

from collections.abc import Mapping
from typing import TYPE_CHECKING, Any, Self, TypeVar, cast

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..types import UNSET, Unset

if TYPE_CHECKING:
    from ..models.policy_budget import PolicyBudget
    from ..models.policy_data_policy import PolicyDataPolicy
    from ..models.policy_tags import PolicyTags
    from ..models.quota import Quota
    from ..models.resume_history import ResumeHistory


T = TypeVar("T", bound="Policy")


@_attrs_define
class Policy:
    """The policy of an organization or an app: data handling, prompt injection, allowed models and usage labels. If you do
    not set a field, the policy has no value for it, and the value of the other level applies.

        Attributes:
            allowed_models (list[str] | Unset): The models that the router can route requests to, as provider/model, in all
                modalities. Each model must be available on this deployment or be a custom model. By default, all models are
                allowed. With an empty list, no model is allowed. The router refuses a request if all of its models are outside
                the list. A failover never uses such a model. Example: ['deepseek/DeepSeek-V4-Flash-0731'].
            balance_warning_micros (int | Unset): The balance warning threshold of the organization, in millionths of a
                dollar. At or below it, each response to a backend has the header X-Stream-Balance-Warning: low. The stream
                event destinations of the organization get one account.balance_low event. It overrides the threshold of the tier
                and the threshold that Stream set for the organization. By default, one of those applies. You can set it only in
                the organization policy. Example: 20000000.
            budget (PolicyBudget | Unset): Deprecated: use /v1/spend/limits. If you set it, the response is a 400
                budget_moved.
            data_policy (PolicyDataPolicy | Unset): The data rules of an organization or an app for its requests. They apply
                to each routed request with the rules of the request. The router routes a request only to a model whose declared
                data handling meets both, and refuses it otherwise. These rules do not set the region: it comes from the agent
                or from data_policy.region of a direct call. The object must not have region or other unknown fields.
            prompt_injection (bool | Unset): If true, the router checks the input of each LLM response for prompt injection:
                the user turn and the tool results. The check runs while the model answers and adds no time to the first token.
                If it finds an injection, the response fails with prompt_injection before the router acts on its tool calls. The
                router also removes each knowledge passage that is an injection before the model reads it. The check cannot read
                images, so a response with an image in its newest input fails with prompt_injection. Images include photos,
                camera and video frames, and tool screenshots. Do not turn it on for an agent that must see images.
            quota (Quota | Unset): The maximum use of one end user in a UTC day. For each value, the first level with a
                value applies: the user policy (/v1/policies/users/{user_id}), the app policy, the organization policy, then the
                default of the router. A quota in a policy counts only by user, and counts all use of the user: from their
                devices and from the app backend for the user. The default of the router counts only the requests of devices. It
                also counts by device IP address, and an IPv6 address by its /64. In a session that the app backend opened, a
                turn counts toward the quota of its sender, on the UTC day of the turn. A request over the quota gets a 429
                rate_limited with Retry-After, and its message gives the quota. A counted request has the headers X-Quota-Limit,
                X-Quota-Remaining and X-Quota-Reset.
            require_own_stream_app (bool | Unset): If true, the router never writes the data of the app to the Stream app of
                the router in app mode, also when the app has no registered Stream app of its own. The app can only read the
                data that it wrote there before. A true value in the organization policy or the app policy applies to the app.
                In the organization policy, only the operator of the router can change it. If you do not set it in an update of
                the organization policy, the stored value does not change.
            resume_history (ResumeHistory | Unset): How the router gives a conversation back to the model when a session
                continues it.
            tags (PolicyTags | Unset): Labels that the router records on each usage row. They override the labels of the
                request with the same keys. The tags of the request and these tags together must have 16 tags or fewer. Example:
                {'application': 'support'}.
            tool_output_retention (str | Unset): How long a session stores the tool data of its recorded turns: the tool
                arguments and result, the search query and the tool error text. With none, the session stores no tool data. With
                a duration from 1h to 3650d, such as 12h or 30d, the router removes the data within minutes after that time from
                the call. The item still has its tool name, time, call ID and failure state, so the item order and the tool
                usage do not change. By default, or with an empty string, the session stores the data for its full life. The
                shortest value of the organization policy, the app policy and the output_retention of the tool group or
                connector binding applies. A change applies to the tool calls that the router records after it. When you delete
                a session, the router deletes all its data at once. Example: 30d.
            prompt_injection_fail_closed (bool | Unset): If true, the router refuses a response when the prompt injection
                check cannot finish, for example because the decision model is not available or too slow. The response fails
                with prompt_injection_unchecked, a 503, and the router does not act on its tool calls. You can send the request
                again. On a deployment with no decision model, the router refuses all checked responses. It applies only when
                prompt_injection is on. A true value in the organization policy or the app policy applies to the app.
    """

    allowed_models: list[str] | Unset = UNSET
    balance_warning_micros: int | Unset = UNSET
    budget: PolicyBudget | Unset = UNSET
    data_policy: PolicyDataPolicy | Unset = UNSET
    prompt_injection: bool | Unset = UNSET
    quota: Quota | Unset = UNSET
    require_own_stream_app: bool | Unset = UNSET
    resume_history: ResumeHistory | Unset = UNSET
    tags: PolicyTags | Unset = UNSET
    tool_output_retention: str | Unset = UNSET
    prompt_injection_fail_closed: bool | Unset = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        allowed_models: list[str] | Unset = UNSET
        if not isinstance(self.allowed_models, Unset):
            allowed_models = self.allowed_models

        balance_warning_micros = self.balance_warning_micros

        budget: dict[str, Any] | Unset = UNSET
        if not isinstance(self.budget, Unset):
            budget = self.budget.to_dict()

        data_policy: dict[str, Any] | Unset = UNSET
        if not isinstance(self.data_policy, Unset):
            data_policy = self.data_policy.to_dict()

        prompt_injection = self.prompt_injection

        quota: dict[str, Any] | Unset = UNSET
        if not isinstance(self.quota, Unset):
            quota = self.quota.to_dict()

        require_own_stream_app = self.require_own_stream_app

        resume_history: dict[str, Any] | Unset = UNSET
        if not isinstance(self.resume_history, Unset):
            resume_history = self.resume_history.to_dict()

        tags: dict[str, Any] | Unset = UNSET
        if not isinstance(self.tags, Unset):
            tags = self.tags.to_dict()

        tool_output_retention = self.tool_output_retention

        prompt_injection_fail_closed = self.prompt_injection_fail_closed

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({})
        if allowed_models is not UNSET:
            field_dict["allowed_models"] = allowed_models
        if balance_warning_micros is not UNSET:
            field_dict["balance_warning_micros"] = balance_warning_micros
        if budget is not UNSET:
            field_dict["budget"] = budget
        if data_policy is not UNSET:
            field_dict["data_policy"] = data_policy
        if prompt_injection is not UNSET:
            field_dict["prompt_injection"] = prompt_injection
        if quota is not UNSET:
            field_dict["quota"] = quota
        if require_own_stream_app is not UNSET:
            field_dict["require_own_stream_app"] = require_own_stream_app
        if resume_history is not UNSET:
            field_dict["resume_history"] = resume_history
        if tags is not UNSET:
            field_dict["tags"] = tags
        if tool_output_retention is not UNSET:
            field_dict["tool_output_retention"] = tool_output_retention
        if prompt_injection_fail_closed is not UNSET:
            field_dict["prompt_injection_fail_closed"] = prompt_injection_fail_closed

        return field_dict

    @classmethod
    def from_dict(cls, src_dict: Mapping[str, Any]) -> Self:
        from ..models.policy_budget import PolicyBudget
        from ..models.policy_data_policy import PolicyDataPolicy
        from ..models.policy_tags import PolicyTags
        from ..models.quota import Quota
        from ..models.resume_history import ResumeHistory

        d = dict(src_dict)
        allowed_models = cast(list[str], d.pop("allowed_models", UNSET))

        balance_warning_micros = d.pop("balance_warning_micros", UNSET)

        _budget = d.pop("budget", UNSET)
        budget: PolicyBudget | Unset
        if isinstance(_budget, Unset):
            budget = UNSET
        else:
            budget = PolicyBudget.from_dict(_budget)

        _data_policy = d.pop("data_policy", UNSET)
        data_policy: PolicyDataPolicy | Unset
        if isinstance(_data_policy, Unset):
            data_policy = UNSET
        else:
            data_policy = PolicyDataPolicy.from_dict(_data_policy)

        prompt_injection = d.pop("prompt_injection", UNSET)

        _quota = d.pop("quota", UNSET)
        quota: Quota | Unset
        if isinstance(_quota, Unset):
            quota = UNSET
        else:
            quota = Quota.from_dict(_quota)

        require_own_stream_app = d.pop("require_own_stream_app", UNSET)

        _resume_history = d.pop("resume_history", UNSET)
        resume_history: ResumeHistory | Unset
        if isinstance(_resume_history, Unset):
            resume_history = UNSET
        else:
            resume_history = ResumeHistory.from_dict(_resume_history)

        _tags = d.pop("tags", UNSET)
        tags: PolicyTags | Unset
        if isinstance(_tags, Unset):
            tags = UNSET
        else:
            tags = PolicyTags.from_dict(_tags)

        tool_output_retention = d.pop("tool_output_retention", UNSET)

        prompt_injection_fail_closed = d.pop("prompt_injection_fail_closed", UNSET)

        policy = cls(
            allowed_models=allowed_models,
            balance_warning_micros=balance_warning_micros,
            budget=budget,
            data_policy=data_policy,
            prompt_injection=prompt_injection,
            quota=quota,
            require_own_stream_app=require_own_stream_app,
            resume_history=resume_history,
            tags=tags,
            tool_output_retention=tool_output_retention,
            prompt_injection_fail_closed=prompt_injection_fail_closed,
        )

        policy.additional_properties = d
        return policy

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
