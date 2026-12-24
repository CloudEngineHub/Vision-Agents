package schema

import (
	"github.com/danielgtaylor/huma/v2"

	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/core"
)

// ConnectorClientRegistrationMethod is one way an OAuth client is registered.
type ConnectorClientRegistrationMethod string

func (ConnectorClientRegistrationMethod) Schema(registry huma.Registry) *huma.Schema {
	return NamedEnum(registry, "ConnectorClientRegistrationMethod",
		"How an OAuth client is registered. With operator, the client is the client of this deployment. "+
			"With customer, you registered the client. With managed, the router created the client for you "+
			"(PUT /v1/agents/connectors/{id}/provider-app). With dcr, the router registers a client at the "+
			"consent (RFC 7591). With cimd, a client ID metadata document identifies the client.",
		string(core.ClientOperator), string(core.ClientCustomer), string(core.ClientManaged), string(core.ClientDCR), string(core.ClientCIMD))
}
