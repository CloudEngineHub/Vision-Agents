from __future__ import annotations

from collections.abc import Mapping
from typing import TYPE_CHECKING, Any, Self, TypeVar, cast

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..models.tool_loading import ToolLoading
from ..types import UNSET, Unset

if TYPE_CHECKING:
    from ..models.agent_connector_selection import AgentConnectorSelection
    from ..models.connector_binding_event import ConnectorBindingEvent
    from ..models.connector_binding_policy import ConnectorBindingPolicy
    from ..models.connector_tool_grant import ConnectorToolGrant
    from ..models.whats_app_template import WhatsAppTemplate


T = TypeVar("T", bound="AgentConnectorBinding")


@_attrs_define
class AgentConnectorBinding:
    """A connector whose tools an agent config can use, under an alias. The binding allows the tools in tools, each pinned
    to a schema digest, or the tools that match tool_patterns.

        Attributes:
            connection (AgentConnectorSelection): The connection that the tools of a binding use.
            connector_id (str): The ID of a connector that the app can see. It is a built-in connector or one of your custom
                connectors, whose ID starts with custom_.
            name (str): The alias of the binding. It must be unique in the config, must not contain __ and must not end with
                _. The model gets each tool as <name>__<tool>.
            tools (list[ConnectorToolGrant]): The tools that the binding allows. The tool names must be unique. If you set
                tool_patterns, the list must be empty. The list must not be empty unless the binding has tool_patterns, events
                or sandbox, or the connector is a channel.
            events (list[ConnectorBindingEvent] | Unset): The MCP events that the fixed connection of the binding subscribes
                to. Each event opens a text conversation of the config. Only a fixed binding can have events.
            policy (ConnectorBindingPolicy | Unset): How the tool calls of a binding behave during speech and interruptions.
            require_approval (list[str] | Unset): The names or glob patterns of the tools of the binding that a person must
                approve for each call, for example create_issue or delete_*. The session user approves with tool_approval on the
                session socket. In a channel of a chat_channels type, the writer of the message that the reply answers approves.
                If nobody can approve, for example in an incognito session or a session for an MCP event, the router refuses the
                call at once. If the person declines or does not answer in 10 minutes, the router does not send the call. Each
                entry must match a tool of the binding. If sandbox is true, the list must be empty.
            required (bool | Unset): If true, a session fails if it cannot open the connector. Default: False.
            sandbox (bool | Unset): If true, code in the sandbox of the session can call the API of the connector with the
                connection of the binding. The sandbox gets the environment variable of the sandbox block of the connector with
                a placeholder. It puts in the credential only in a request to a host of that block. The agent config must set
                sandbox, the connector must have a sandbox block, and require_approval must be empty. Two sandbox bindings must
                not have connectors with the same environment variable.
            timeout_ms (int | Unset): The maximum duration of one tool call, in milliseconds. By default, the session sets
                the limit.
            tool_patterns (list[str] | Unset): The names or glob patterns of the tools that the binding allows, for example
                search or linear_*. If you set it, tools must be empty. The first session of a connection pins the schema digest
                of each matching tool. A later session gets the tool only while the digest is the same.
            loading (ToolLoading | Unset): How the router gives a tool to the model. With full, the router sends the full
                description and input schema at the start. With summary, the router sends the first line of the description and
                the arguments without their descriptions. The first call then returns the full description and schema and does
                not run the tool. With deferred, the router sends nothing at the start. The model finds the tool with
                search_tool and gets it with load_tool.
            output_retention (str | Unset): How long the sessions of the agent store the arguments, results and error texts
                of the tools of this binding. It has the same values as output_retention of a tool group. By default, the router
                stores them as long as the session. Example: 30d.
            templates (list[WhatsAppTemplate] | Unset): The approved WhatsApp message templates that the agent can send
                through this binding. The agent sends only utility templates, not marketing or other categories. The binding
                must be a fixed binding of the whatsapp connector, and its connection must have a waba_id. By default, the agent
                sends no template.
    """

    connection: AgentConnectorSelection
    connector_id: str
    name: str
    tools: list[ConnectorToolGrant]
    events: list[ConnectorBindingEvent] | Unset = UNSET
    policy: ConnectorBindingPolicy | Unset = UNSET
    require_approval: list[str] | Unset = UNSET
    required: bool | Unset = False
    sandbox: bool | Unset = UNSET
    timeout_ms: int | Unset = UNSET
    tool_patterns: list[str] | Unset = UNSET
    loading: ToolLoading | Unset = UNSET
    output_retention: str | Unset = UNSET
    templates: list[WhatsAppTemplate] | Unset = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)

    def to_dict(self) -> dict[str, Any]:
        connection = self.connection.to_dict()

        connector_id = self.connector_id

        name = self.name

        tools = []
        for tools_item_data in self.tools:
            tools_item = tools_item_data.to_dict()
            tools.append(tools_item)

        events: list[dict[str, Any]] | Unset = UNSET
        if not isinstance(self.events, Unset):
            events = []
            for events_item_data in self.events:
                events_item = events_item_data.to_dict()
                events.append(events_item)

        policy: dict[str, Any] | Unset = UNSET
        if not isinstance(self.policy, Unset):
            policy = self.policy.to_dict()

        require_approval: list[str] | Unset = UNSET
        if not isinstance(self.require_approval, Unset):
            require_approval = self.require_approval

        required = self.required

        sandbox = self.sandbox

        timeout_ms = self.timeout_ms

        tool_patterns: list[str] | Unset = UNSET
        if not isinstance(self.tool_patterns, Unset):
            tool_patterns = self.tool_patterns

        loading: str | Unset = UNSET
        if not isinstance(self.loading, Unset):
            loading = self.loading.value

        output_retention = self.output_retention

        templates: list[dict[str, Any]] | Unset = UNSET
        if not isinstance(self.templates, Unset):
            templates = []
            for templates_item_data in self.templates:
                templates_item = templates_item_data.to_dict()
                templates.append(templates_item)

        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update(
            {
                "connection": connection,
                "connector_id": connector_id,
                "name": name,
                "tools": tools,
            }
        )
        if events is not UNSET:
            field_dict["events"] = events
        if policy is not UNSET:
            field_dict["policy"] = policy
        if require_approval is not UNSET:
            field_dict["require_approval"] = require_approval
        if required is not UNSET:
            field_dict["required"] = required
        if sandbox is not UNSET:
            field_dict["sandbox"] = sandbox
        if timeout_ms is not UNSET:
            field_dict["timeout_ms"] = timeout_ms
        if tool_patterns is not UNSET:
            field_dict["tool_patterns"] = tool_patterns
        if loading is not UNSET:
            field_dict["loading"] = loading
        if output_retention is not UNSET:
            field_dict["output_retention"] = output_retention
        if templates is not UNSET:
            field_dict["templates"] = templates

        return field_dict

    @classmethod
    def from_dict(cls, src_dict: Mapping[str, Any]) -> Self:
        from ..models.agent_connector_selection import AgentConnectorSelection
        from ..models.connector_binding_event import ConnectorBindingEvent
        from ..models.connector_binding_policy import ConnectorBindingPolicy
        from ..models.connector_tool_grant import ConnectorToolGrant
        from ..models.whats_app_template import WhatsAppTemplate

        d = dict(src_dict)
        connection = AgentConnectorSelection.from_dict(d.pop("connection"))

        connector_id = d.pop("connector_id")

        name = d.pop("name")

        tools = []
        _tools = d.pop("tools")
        for tools_item_data in _tools:
            tools_item = ConnectorToolGrant.from_dict(tools_item_data)

            tools.append(tools_item)

        _events = d.pop("events", UNSET)
        events: list[ConnectorBindingEvent] | Unset = UNSET
        if _events is not UNSET:
            events = []
            for events_item_data in _events:
                events_item = ConnectorBindingEvent.from_dict(events_item_data)

                events.append(events_item)

        _policy = d.pop("policy", UNSET)
        policy: ConnectorBindingPolicy | Unset
        if isinstance(_policy, Unset):
            policy = UNSET
        else:
            policy = ConnectorBindingPolicy.from_dict(_policy)

        require_approval = cast(list[str], d.pop("require_approval", UNSET))

        required = d.pop("required", UNSET)

        sandbox = d.pop("sandbox", UNSET)

        timeout_ms = d.pop("timeout_ms", UNSET)

        tool_patterns = cast(list[str], d.pop("tool_patterns", UNSET))

        _loading = d.pop("loading", UNSET)
        loading: ToolLoading | Unset
        if isinstance(_loading, Unset):
            loading = UNSET
        else:
            loading = ToolLoading._decode(_loading)

        output_retention = d.pop("output_retention", UNSET)

        _templates = d.pop("templates", UNSET)
        templates: list[WhatsAppTemplate] | Unset = UNSET
        if _templates is not UNSET:
            templates = []
            for templates_item_data in _templates:
                templates_item = WhatsAppTemplate.from_dict(templates_item_data)

                templates.append(templates_item)

        agent_connector_binding = cls(
            connection=connection,
            connector_id=connector_id,
            name=name,
            tools=tools,
            events=events,
            policy=policy,
            require_approval=require_approval,
            required=required,
            sandbox=sandbox,
            timeout_ms=timeout_ms,
            tool_patterns=tool_patterns,
            loading=loading,
            output_retention=output_retention,
            templates=templates,
        )

        agent_connector_binding.additional_properties = d
        return agent_connector_binding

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
