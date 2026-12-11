//! One method per HTTP operation in the spec.
#![allow(clippy::too_many_arguments)]
use crate::client::{Client, segment};
use crate::error::Result;
use crate::types;
use reqwest::Method;
use serde::Serialize;
impl Client {
    /// Get the OAuth client metadata of the router
    ///
    /// `GET /.well-known/oauth-client-metadata` (`getConnectorClientMetadata`).
    pub async fn get_connector_client_metadata(&self) -> Result<serde_json::Value> {
        self.send(
            Method::GET,
            "/.well-known/oauth-client-metadata",
            None::<&()>,
            None::<&()>,
            "getConnectorClientMetadata",
        )
        .await
    }
    /// Check the health of the router
    ///
    /// `GET /health` (`getHealth`).
    pub async fn get_health(&self) -> Result<types::HealthStatus> {
        self.send(
            Method::GET,
            "/health",
            None::<&()>,
            None::<&()>,
            "getHealth",
        )
        .await
    }
    /// Get the account of the organization
    ///
    /// `GET /v1/account` (`getAccount`).
    pub async fn get_account(&self) -> Result<types::Account> {
        self.send(
            Method::GET,
            "/v1/account",
            None::<&()>,
            None::<&()>,
            "getAccount",
        )
        .await
    }
    /// List the credit entries
    ///
    /// `GET /v1/account/credits` (`listCredits`).
    pub async fn list_credits(&self, query: &ListCreditsQuery) -> Result<types::CreditPage> {
        self.send(
            Method::GET,
            "/v1/account/credits",
            Some(query),
            None::<&()>,
            "listCredits",
        )
        .await
    }
    /// List the calls
    ///
    /// `GET /v1/agents/calls` (`listCalls`).
    pub async fn list_calls(&self, query: &ListCallsQuery) -> Result<Vec<types::Call>> {
        self.send(
            Method::GET,
            "/v1/agents/calls",
            Some(query),
            None::<&()>,
            "listCalls",
        )
        .await
    }
    /// Analyze the calls with bad reviews
    ///
    /// `POST /v1/agents/calls/reviews/analysis` (`analyzeReviews`).
    pub async fn analyze_reviews(
        &self,
        body: &types::AnalyzeReviewsRequest,
    ) -> Result<types::ReviewAnalysis> {
        self.send(
            Method::POST,
            "/v1/agents/calls/reviews/analysis",
            None::<&()>,
            Some(body),
            "analyzeReviews",
        )
        .await
    }
    /// Get a call
    ///
    /// `GET /v1/agents/calls/{id}` (`getCall`).
    pub async fn get_call(&self, id: &str) -> Result<types::Call> {
        self.send(
            Method::GET,
            &format!("/v1/agents/calls/{id}", id = segment(id)),
            None::<&()>,
            None::<&()>,
            "getCall",
        )
        .await
    }
    /// List the decisions of a call
    ///
    /// `GET /v1/agents/calls/{id}/events` (`getCallEvents`).
    pub async fn get_call_events(
        &self,
        id: &str,
        query: &GetCallEventsQuery,
    ) -> Result<Vec<types::CallEvent>> {
        self.send(
            Method::GET,
            &format!("/v1/agents/calls/{id}/events", id = segment(id)),
            Some(query),
            None::<&()>,
            "getCallEvents",
        )
        .await
    }
    /// Get the timeline of a call
    ///
    /// `GET /v1/agents/calls/{id}/timeline` (`getCallTimeline`).
    pub async fn get_call_timeline(&self, id: &str) -> Result<Vec<types::TimelineEntry>> {
        self.send(
            Method::GET,
            &format!("/v1/agents/calls/{id}/timeline", id = segment(id)),
            None::<&()>,
            None::<&()>,
            "getCallTimeline",
        )
        .await
    }
    /// Create a call token
    ///
    /// `POST /v1/agents/calls/{id}/token` (`createCallToken`).
    pub async fn create_call_token(
        &self,
        id: &str,
        body: Option<&types::CallTokenRequest>,
    ) -> Result<types::CallToken> {
        self.send(
            Method::POST,
            &format!("/v1/agents/calls/{id}/token", id = segment(id)),
            None::<&()>,
            body,
            "createCallToken",
        )
        .await
    }
    /// Get the tokens of a call
    ///
    /// `GET /v1/agents/calls/{id}/tokens` (`getCallTokens`).
    pub async fn get_call_tokens(&self, id: &str) -> Result<types::CallTokens> {
        self.send(
            Method::GET,
            &format!("/v1/agents/calls/{id}/tokens", id = segment(id)),
            None::<&()>,
            None::<&()>,
            "getCallTokens",
        )
        .await
    }
    /// Get the transcript of a call
    ///
    /// `GET /v1/agents/calls/{id}/transcript` (`getCallTranscript`).
    pub async fn get_call_transcript(&self, id: &str) -> Result<Vec<types::TranscriptMessage>> {
        self.send(
            Method::GET,
            &format!("/v1/agents/calls/{id}/transcript", id = segment(id)),
            None::<&()>,
            None::<&()>,
            "getCallTranscript",
        )
        .await
    }
    /// List the campaigns
    ///
    /// `GET /v1/agents/campaigns` (`listCampaigns`).
    pub async fn list_campaigns(&self, query: &ListCampaignsQuery) -> Result<types::CampaignPage> {
        self.send(
            Method::GET,
            "/v1/agents/campaigns",
            Some(query),
            None::<&()>,
            "listCampaigns",
        )
        .await
    }
    /// Create a campaign
    ///
    /// `POST /v1/agents/campaigns` (`createCampaign`).
    pub async fn create_campaign(&self, body: &types::CampaignRequest) -> Result<types::Campaign> {
        self.send(
            Method::POST,
            "/v1/agents/campaigns",
            None::<&()>,
            Some(body),
            "createCampaign",
        )
        .await
    }
    /// Get a campaign
    ///
    /// `GET /v1/agents/campaigns/{id}` (`getCampaign`).
    pub async fn get_campaign(&self, id: &str) -> Result<types::Campaign> {
        self.send(
            Method::GET,
            &format!("/v1/agents/campaigns/{id}", id = segment(id)),
            None::<&()>,
            None::<&()>,
            "getCampaign",
        )
        .await
    }
    /// Update a campaign
    ///
    /// `PATCH /v1/agents/campaigns/{id}` (`updateCampaign`).
    pub async fn update_campaign(
        &self,
        id: &str,
        body: &types::CampaignRequest,
    ) -> Result<types::Campaign> {
        self.send(
            Method::PATCH,
            &format!("/v1/agents/campaigns/{id}", id = segment(id)),
            None::<&()>,
            Some(body),
            "updateCampaign",
        )
        .await
    }
    /// Delete a campaign
    ///
    /// `DELETE /v1/agents/campaigns/{id}` (`deleteCampaign`).
    pub async fn delete_campaign(&self, id: &str) -> Result<()> {
        self.send(
            Method::DELETE,
            &format!("/v1/agents/campaigns/{id}", id = segment(id)),
            None::<&()>,
            None::<&()>,
            "deleteCampaign",
        )
        .await
    }
    /// Get the analytics of a campaign
    ///
    /// `GET /v1/agents/campaigns/{id}/analytics` (`getCampaignAnalytics`).
    pub async fn get_campaign_analytics(&self, id: &str) -> Result<types::CampaignAnalytics> {
        self.send(
            Method::GET,
            &format!("/v1/agents/campaigns/{id}/analytics", id = segment(id)),
            None::<&()>,
            None::<&()>,
            "getCampaignAnalytics",
        )
        .await
    }
    /// List the contacts of a campaign
    ///
    /// `GET /v1/agents/campaigns/{id}/contacts` (`listCampaignContacts`).
    pub async fn list_campaign_contacts(
        &self,
        id: &str,
        query: &ListCampaignContactsQuery,
    ) -> Result<types::ContactPage> {
        self.send(
            Method::GET,
            &format!("/v1/agents/campaigns/{id}/contacts", id = segment(id)),
            Some(query),
            None::<&()>,
            "listCampaignContacts",
        )
        .await
    }
    /// Add contacts to a campaign
    ///
    /// `POST /v1/agents/campaigns/{id}/contacts` (`addCampaignContacts`).
    pub async fn add_campaign_contacts(
        &self,
        id: &str,
        body: &types::AddContactsRequest,
    ) -> Result<types::AddContactsResponse> {
        self.send(
            Method::POST,
            &format!("/v1/agents/campaigns/{id}/contacts", id = segment(id)),
            None::<&()>,
            Some(body),
            "addCampaignContacts",
        )
        .await
    }
    /// Delete all contacts of a campaign
    ///
    /// `DELETE /v1/agents/campaigns/{id}/contacts` (`deleteCampaignContacts`).
    pub async fn delete_campaign_contacts(&self, id: &str) -> Result<()> {
        self.send(
            Method::DELETE,
            &format!("/v1/agents/campaigns/{id}/contacts", id = segment(id)),
            None::<&()>,
            None::<&()>,
            "deleteCampaignContacts",
        )
        .await
    }
    /// Get a contact of a campaign
    ///
    /// `GET /v1/agents/campaigns/{id}/contacts/{contact_id}` (`getCampaignContact`).
    pub async fn get_campaign_contact(&self, id: &str, contact_id: &str) -> Result<types::Contact> {
        self.send(
            Method::GET,
            &format!(
                "/v1/agents/campaigns/{id}/contacts/{contact_id}",
                id = segment(id),
                contact_id = segment(contact_id)
            ),
            None::<&()>,
            None::<&()>,
            "getCampaignContact",
        )
        .await
    }
    /// Update a contact of a campaign
    ///
    /// `PATCH /v1/agents/campaigns/{id}/contacts/{contact_id}` (`updateCampaignContact`).
    pub async fn update_campaign_contact(
        &self,
        id: &str,
        contact_id: &str,
        body: &types::ContactUpdateRequest,
    ) -> Result<types::Contact> {
        self.send(
            Method::PATCH,
            &format!(
                "/v1/agents/campaigns/{id}/contacts/{contact_id}",
                id = segment(id),
                contact_id = segment(contact_id)
            ),
            None::<&()>,
            Some(body),
            "updateCampaignContact",
        )
        .await
    }
    /// Delete a contact of a campaign
    ///
    /// `DELETE /v1/agents/campaigns/{id}/contacts/{contact_id}` (`deleteCampaignContact`).
    pub async fn delete_campaign_contact(&self, id: &str, contact_id: &str) -> Result<()> {
        self.send(
            Method::DELETE,
            &format!(
                "/v1/agents/campaigns/{id}/contacts/{contact_id}",
                id = segment(id),
                contact_id = segment(contact_id)
            ),
            None::<&()>,
            None::<&()>,
            "deleteCampaignContact",
        )
        .await
    }
    /// Stop a contact of a campaign
    ///
    /// `POST /v1/agents/campaigns/{id}/contacts/{contact_id}/stop` (`stopCampaignContact`).
    pub async fn stop_campaign_contact(
        &self,
        id: &str,
        contact_id: &str,
    ) -> Result<types::Contact> {
        self.send(
            Method::POST,
            &format!(
                "/v1/agents/campaigns/{id}/contacts/{contact_id}/stop",
                id = segment(id),
                contact_id = segment(contact_id)
            ),
            None::<&()>,
            None::<&()>,
            "stopCampaignContact",
        )
        .await
    }
    /// Duplicate a campaign
    ///
    /// `POST /v1/agents/campaigns/{id}/duplicate` (`duplicateCampaign`).
    pub async fn duplicate_campaign(
        &self,
        id: &str,
        body: &types::DuplicateCampaignRequest,
    ) -> Result<types::Campaign> {
        self.send(
            Method::POST,
            &format!("/v1/agents/campaigns/{id}/duplicate", id = segment(id)),
            None::<&()>,
            Some(body),
            "duplicateCampaign",
        )
        .await
    }
    /// Launch a campaign
    ///
    /// `POST /v1/agents/campaigns/{id}/launch` (`launchCampaign`).
    pub async fn launch_campaign(
        &self,
        id: &str,
        body: &types::LaunchCampaignRequest,
    ) -> Result<types::Campaign> {
        self.send(
            Method::POST,
            &format!("/v1/agents/campaigns/{id}/launch", id = segment(id)),
            None::<&()>,
            Some(body),
            "launchCampaign",
        )
        .await
    }
    /// Pause a campaign
    ///
    /// `POST /v1/agents/campaigns/{id}/pause` (`pauseCampaign`).
    pub async fn pause_campaign(&self, id: &str) -> Result<types::Campaign> {
        self.send(
            Method::POST,
            &format!("/v1/agents/campaigns/{id}/pause", id = segment(id)),
            None::<&()>,
            None::<&()>,
            "pauseCampaign",
        )
        .await
    }
    /// Resume a campaign
    ///
    /// `POST /v1/agents/campaigns/{id}/resume` (`resumeCampaign`).
    pub async fn resume_campaign(&self, id: &str) -> Result<types::Campaign> {
        self.send(
            Method::POST,
            &format!("/v1/agents/campaigns/{id}/resume", id = segment(id)),
            None::<&()>,
            None::<&()>,
            "resumeCampaign",
        )
        .await
    }
    /// Stop a campaign
    ///
    /// `POST /v1/agents/campaigns/{id}/stop` (`stopCampaign`).
    pub async fn stop_campaign(&self, id: &str) -> Result<types::Campaign> {
        self.send(
            Method::POST,
            &format!("/v1/agents/campaigns/{id}/stop", id = segment(id)),
            None::<&()>,
            None::<&()>,
            "stopCampaign",
        )
        .await
    }
    /// List channel lines
    ///
    /// `GET /v1/agents/channels` (`listChannelAccounts`).
    pub async fn list_channel_accounts(&self) -> Result<Vec<types::ChannelAccount>> {
        self.send(
            Method::GET,
            "/v1/agents/channels",
            None::<&()>,
            None::<&()>,
            "listChannelAccounts",
        )
        .await
    }
    /// Connect a channel line
    ///
    /// `POST /v1/agents/channels` (`connectChannel`).
    pub async fn connect_channel(
        &self,
        body: &types::ConnectChannelRequest,
    ) -> Result<types::ChannelAccount> {
        self.send(
            Method::POST,
            "/v1/agents/channels",
            None::<&()>,
            Some(body),
            "connectChannel",
        )
        .await
    }
    /// Receive a message on a channel
    ///
    /// `POST /v1/agents/channels/hooks/{token}` (`receiveChannelMessage`).
    pub async fn receive_channel_message(&self, token: &str) -> Result<()> {
        self.send(
            Method::POST,
            &format!("/v1/agents/channels/hooks/{token}", token = segment(token)),
            None::<&()>,
            None::<&()>,
            "receiveChannelMessage",
        )
        .await
    }
    /// Create a link code
    ///
    /// `POST /v1/agents/channels/links` (`linkChannelNumber`).
    pub async fn link_channel_number(
        &self,
        body: &types::LinkChannelRequest,
    ) -> Result<types::ChannelLink> {
        self.send(
            Method::POST,
            "/v1/agents/channels/links",
            None::<&()>,
            Some(body),
            "linkChannelNumber",
        )
        .await
    }
    /// Disconnect a channel line
    ///
    /// `DELETE /v1/agents/channels/{id}` (`disconnectChannel`).
    pub async fn disconnect_channel(&self, id: &str) -> Result<()> {
        self.send(
            Method::DELETE,
            &format!("/v1/agents/channels/{id}", id = segment(id)),
            None::<&()>,
            None::<&()>,
            "disconnectChannel",
        )
        .await
    }
    /// Create a chat token
    ///
    /// `POST /v1/agents/chat-token` (`createChatToken`).
    pub async fn create_chat_token(
        &self,
        body: &types::ChatTokenRequest,
    ) -> Result<types::ChatToken> {
        self.send(
            Method::POST,
            "/v1/agents/chat-token",
            None::<&()>,
            Some(body),
            "createChatToken",
        )
        .await
    }
    /// List the agent configs
    ///
    /// `GET /v1/agents/configs` (`listAgentConfigs`).
    pub async fn list_agent_configs(
        &self,
        query: &ListAgentConfigsQuery,
    ) -> Result<Vec<types::AgentConfig>> {
        self.send(
            Method::GET,
            "/v1/agents/configs",
            Some(query),
            None::<&()>,
            "listAgentConfigs",
        )
        .await
    }
    /// Create an agent config
    ///
    /// `POST /v1/agents/configs` (`createAgentConfig`).
    pub async fn create_agent_config(
        &self,
        body: &types::AgentConfigRequest,
    ) -> Result<types::AgentConfig> {
        self.send(
            Method::POST,
            "/v1/agents/configs",
            None::<&()>,
            Some(body),
            "createAgentConfig",
        )
        .await
    }
    /// Get an agent config
    ///
    /// `GET /v1/agents/configs/{id}` (`getAgentConfig`).
    pub async fn get_agent_config(&self, id: &str) -> Result<types::AgentConfig> {
        self.send(
            Method::GET,
            &format!("/v1/agents/configs/{id}", id = segment(id)),
            None::<&()>,
            None::<&()>,
            "getAgentConfig",
        )
        .await
    }
    /// Update an agent config
    ///
    /// `PUT /v1/agents/configs/{id}` (`updateAgentConfig`).
    pub async fn update_agent_config(
        &self,
        id: &str,
        body: &types::AgentConfigRequest,
    ) -> Result<types::AgentConfig> {
        self.send(
            Method::PUT,
            &format!("/v1/agents/configs/{id}", id = segment(id)),
            None::<&()>,
            Some(body),
            "updateAgentConfig",
        )
        .await
    }
    /// Update fields of an agent config
    ///
    /// `PATCH /v1/agents/configs/{id}` (`patchAgentConfig`).
    pub async fn patch_agent_config(
        &self,
        id: &str,
        body: &types::AgentConfigPatch,
    ) -> Result<types::AgentConfig> {
        self.send(
            Method::PATCH,
            &format!("/v1/agents/configs/{id}", id = segment(id)),
            None::<&()>,
            Some(body),
            "patchAgentConfig",
        )
        .await
    }
    /// Delete an agent config
    ///
    /// `DELETE /v1/agents/configs/{id}` (`deleteAgentConfig`).
    pub async fn delete_agent_config(&self, id: &str) -> Result<()> {
        self.send(
            Method::DELETE,
            &format!("/v1/agents/configs/{id}", id = segment(id)),
            None::<&()>,
            None::<&()>,
            "deleteAgentConfig",
        )
        .await
    }
    /// List the changes after the last sync
    ///
    /// `GET /v1/agents/configs/{id}/changes` (`getAgentChanges`).
    pub async fn get_agent_changes(&self, id: &str) -> Result<types::AgentChanges> {
        self.send(
            Method::GET,
            &format!("/v1/agents/configs/{id}/changes", id = segment(id)),
            None::<&()>,
            None::<&()>,
            "getAgentChanges",
        )
        .await
    }
    /// List connections
    ///
    /// `GET /v1/agents/connections` (`listConnections`).
    pub async fn list_connections(
        &self,
        query: &ListConnectionsQuery,
    ) -> Result<types::ConnectionPage> {
        self.send(
            Method::GET,
            "/v1/agents/connections",
            Some(query),
            None::<&()>,
            "listConnections",
        )
        .await
    }
    /// Create a connection
    ///
    /// `POST /v1/agents/connections` (`createConnection`).
    pub async fn create_connection(
        &self,
        body: &types::ConnectionRequest,
    ) -> Result<types::Connection> {
        self.send(
            Method::POST,
            "/v1/agents/connections",
            None::<&()>,
            Some(body),
            "createConnection",
        )
        .await
    }
    /// Get a connection
    ///
    /// `GET /v1/agents/connections/{id}` (`getConnection`).
    pub async fn get_connection(&self, id: &str) -> Result<types::Connection> {
        self.send(
            Method::GET,
            &format!("/v1/agents/connections/{id}", id = segment(id)),
            None::<&()>,
            None::<&()>,
            "getConnection",
        )
        .await
    }
    /// Delete a connection
    ///
    /// `DELETE /v1/agents/connections/{id}` (`deleteConnection`).
    pub async fn delete_connection(&self, id: &str, query: &DeleteConnectionQuery) -> Result<()> {
        self.send(
            Method::DELETE,
            &format!("/v1/agents/connections/{id}", id = segment(id)),
            Some(query),
            None::<&()>,
            "deleteConnection",
        )
        .await
    }
    /// Start a consent
    ///
    /// `POST /v1/agents/connections/{id}/authorizations` (`createAuthorization`).
    pub async fn create_authorization(
        &self,
        id: &str,
        body: Option<&types::AuthorizationRequest>,
    ) -> Result<types::Authorization> {
        self.send(
            Method::POST,
            &format!(
                "/v1/agents/connections/{id}/authorizations",
                id = segment(id)
            ),
            None::<&()>,
            body,
            "createAuthorization",
        )
        .await
    }
    /// Set the credentials of a connection
    ///
    /// `PUT /v1/agents/connections/{id}/credentials` (`putConnectionCredentials`).
    pub async fn put_connection_credentials(
        &self,
        id: &str,
        body: &types::ConnectionCredentials,
    ) -> Result<types::Connection> {
        self.send(
            Method::PUT,
            &format!("/v1/agents/connections/{id}/credentials", id = segment(id)),
            None::<&()>,
            Some(body),
            "putConnectionCredentials",
        )
        .await
    }
    /// List the tool calls of a connection
    ///
    /// `GET /v1/agents/connections/{id}/invocations` (`listConnectionInvocations`).
    pub async fn list_connection_invocations(
        &self,
        id: &str,
        query: &ListConnectionInvocationsQuery,
    ) -> Result<types::ConnectionInvocationPage> {
        self.send(
            Method::GET,
            &format!("/v1/agents/connections/{id}/invocations", id = segment(id)),
            Some(query),
            None::<&()>,
            "listConnectionInvocations",
        )
        .await
    }
    /// Call the provider of a connection (GET)
    ///
    /// `GET /v1/agents/connections/{id}/proxy/{path}` (`proxyConnectionGet`).
    pub async fn proxy_connection_get(&self, id: &str, path: &str) -> Result<()> {
        self.send(
            Method::GET,
            &format!(
                "/v1/agents/connections/{id}/proxy/{path}",
                id = segment(id),
                path = segment(path)
            ),
            None::<&()>,
            None::<&()>,
            "proxyConnectionGet",
        )
        .await
    }
    /// Call the provider of a connection (POST)
    ///
    /// `POST /v1/agents/connections/{id}/proxy/{path}` (`proxyConnectionPost`).
    pub async fn proxy_connection_post(
        &self,
        id: &str,
        path: &str,
        body: Option<&serde_json::Value>,
    ) -> Result<()> {
        self.send(
            Method::POST,
            &format!(
                "/v1/agents/connections/{id}/proxy/{path}",
                id = segment(id),
                path = segment(path)
            ),
            None::<&()>,
            body,
            "proxyConnectionPost",
        )
        .await
    }
    /// Call the provider of a connection (PUT)
    ///
    /// `PUT /v1/agents/connections/{id}/proxy/{path}` (`proxyConnectionPut`).
    pub async fn proxy_connection_put(
        &self,
        id: &str,
        path: &str,
        body: Option<&serde_json::Value>,
    ) -> Result<()> {
        self.send(
            Method::PUT,
            &format!(
                "/v1/agents/connections/{id}/proxy/{path}",
                id = segment(id),
                path = segment(path)
            ),
            None::<&()>,
            body,
            "proxyConnectionPut",
        )
        .await
    }
    /// Call the provider of a connection (PATCH)
    ///
    /// `PATCH /v1/agents/connections/{id}/proxy/{path}` (`proxyConnectionPatch`).
    pub async fn proxy_connection_patch(
        &self,
        id: &str,
        path: &str,
        body: Option<&serde_json::Value>,
    ) -> Result<()> {
        self.send(
            Method::PATCH,
            &format!(
                "/v1/agents/connections/{id}/proxy/{path}",
                id = segment(id),
                path = segment(path)
            ),
            None::<&()>,
            body,
            "proxyConnectionPatch",
        )
        .await
    }
    /// Call the provider of a connection (DELETE)
    ///
    /// `DELETE /v1/agents/connections/{id}/proxy/{path}` (`proxyConnectionDelete`).
    pub async fn proxy_connection_delete(&self, id: &str, path: &str) -> Result<()> {
        self.send(
            Method::DELETE,
            &format!(
                "/v1/agents/connections/{id}/proxy/{path}",
                id = segment(id),
                path = segment(path)
            ),
            None::<&()>,
            None::<&()>,
            "proxyConnectionDelete",
        )
        .await
    }
    /// Export the access token of a connection
    ///
    /// `POST /v1/agents/connections/{id}/token` (`exportConnectionToken`).
    pub async fn export_connection_token(&self, id: &str) -> Result<types::ConnectionToken> {
        self.send(
            Method::POST,
            &format!("/v1/agents/connections/{id}/token", id = segment(id)),
            None::<&()>,
            None::<&()>,
            "exportConnectionToken",
        )
        .await
    }
    /// List the tools of a connection
    ///
    /// `GET /v1/agents/connections/{id}/tools` (`listConnectionTools`).
    pub async fn list_connection_tools(&self, id: &str) -> Result<types::ConnectionTools> {
        self.send(
            Method::GET,
            &format!("/v1/agents/connections/{id}/tools", id = segment(id)),
            None::<&()>,
            None::<&()>,
            "listConnectionTools",
        )
        .await
    }
    /// Approve the tools of a connection again
    ///
    /// `POST /v1/agents/connections/{id}/tools/approve` (`approveConnectionTools`).
    pub async fn approve_connection_tools(
        &self,
        id: &str,
        body: &types::ConnectionToolsApproval,
    ) -> Result<types::ApprovedConnectionTools> {
        self.send(
            Method::POST,
            &format!(
                "/v1/agents/connections/{id}/tools/approve",
                id = segment(id)
            ),
            None::<&()>,
            Some(body),
            "approveConnectionTools",
        )
        .await
    }
    /// Validate a connection
    ///
    /// `POST /v1/agents/connections/{id}/validate` (`validateConnection`).
    pub async fn validate_connection(
        &self,
        id: &str,
        body: Option<&types::ConnectionValidationRequest>,
    ) -> Result<types::ConnectionValidation> {
        self.send(
            Method::POST,
            &format!("/v1/agents/connections/{id}/validate", id = segment(id)),
            None::<&()>,
            body,
            "validateConnection",
        )
        .await
    }
    /// List the connector audit
    ///
    /// `GET /v1/agents/connector-audit` (`listConnectorAudit`).
    pub async fn list_connector_audit(
        &self,
        query: &ListConnectorAuditQuery,
    ) -> Result<types::ConnectorAuditPage> {
        self.send(
            Method::GET,
            "/v1/agents/connector-audit",
            Some(query),
            None::<&()>,
            "listConnectorAudit",
        )
        .await
    }
    /// List connectors
    ///
    /// `GET /v1/agents/connectors` (`listConnectors`).
    pub async fn list_connectors(
        &self,
        query: &ListConnectorsQuery,
    ) -> Result<types::ConnectorPage> {
        self.send(
            Method::GET,
            "/v1/agents/connectors",
            Some(query),
            None::<&()>,
            "listConnectors",
        )
        .await
    }
    /// Create a custom connector
    ///
    /// `POST /v1/agents/connectors` (`createConnector`).
    pub async fn create_connector(
        &self,
        body: &types::CustomConnectorRequest,
    ) -> Result<types::Connector> {
        self.send(
            Method::POST,
            "/v1/agents/connectors",
            None::<&()>,
            Some(body),
            "createConnector",
        )
        .await
    }
    /// Finish a consent
    ///
    /// `GET /v1/agents/connectors/oauth/callback` (`finishConnectorConsent`).
    pub async fn finish_connector_consent(
        &self,
        query: &FinishConnectorConsentQuery,
    ) -> Result<()> {
        self.send(
            Method::GET,
            "/v1/agents/connectors/oauth/callback",
            Some(query),
            None::<&()>,
            "finishConnectorConsent",
        )
        .await
    }
    /// Bind a consent to the browser
    ///
    /// `POST /v1/agents/connectors/oauth/launch/{id}` (`handOffConnectorLaunch`).
    pub async fn hand_off_connector_launch(&self, id: &str) -> Result<()> {
        self.send(
            Method::POST,
            &format!("/v1/agents/connectors/oauth/launch/{id}", id = segment(id)),
            None::<&()>,
            None::<&()>,
            "handOffConnectorLaunch",
        )
        .await
    }
    /// Get a connector
    ///
    /// `GET /v1/agents/connectors/{id}` (`getConnector`).
    pub async fn get_connector(&self, id: &str) -> Result<types::Connector> {
        self.send(
            Method::GET,
            &format!("/v1/agents/connectors/{id}", id = segment(id)),
            None::<&()>,
            None::<&()>,
            "getConnector",
        )
        .await
    }
    /// Delete a custom connector
    ///
    /// `DELETE /v1/agents/connectors/{id}` (`deleteConnector`).
    pub async fn delete_connector(&self, id: &str, query: &DeleteConnectorQuery) -> Result<()> {
        self.send(
            Method::DELETE,
            &format!("/v1/agents/connectors/{id}", id = segment(id)),
            Some(query),
            None::<&()>,
            "deleteConnector",
        )
        .await
    }
    /// List the event destinations of a connector
    ///
    /// `GET /v1/agents/connectors/{id}/event-destinations` (`listConnectorEventDestinations`).
    pub async fn list_connector_event_destinations(
        &self,
        id: &str,
        query: &ListConnectorEventDestinationsQuery,
    ) -> Result<types::ConnectorEventDestinationPage> {
        self.send(
            Method::GET,
            &format!(
                "/v1/agents/connectors/{id}/event-destinations",
                id = segment(id)
            ),
            Some(query),
            None::<&()>,
            "listConnectorEventDestinations",
        )
        .await
    }
    /// Create an event destination
    ///
    /// `POST /v1/agents/connectors/{id}/event-destinations` (`createConnectorEventDestination`).
    pub async fn create_connector_event_destination(
        &self,
        id: &str,
        body: &types::ConnectorEventDestinationRequest,
    ) -> Result<types::ConnectorEventDestinationSecret> {
        self.send(
            Method::POST,
            &format!(
                "/v1/agents/connectors/{id}/event-destinations",
                id = segment(id)
            ),
            None::<&()>,
            Some(body),
            "createConnectorEventDestination",
        )
        .await
    }
    /// Delete an event destination
    ///
    /// `DELETE /v1/agents/connectors/{id}/event-destinations/{destination_id}` (`deleteConnectorEventDestination`).
    pub async fn delete_connector_event_destination(
        &self,
        id: &str,
        destination_id: &str,
    ) -> Result<()> {
        self.send(
            Method::DELETE,
            &format!(
                "/v1/agents/connectors/{id}/event-destinations/{destination_id}",
                id = segment(id),
                destination_id = segment(destination_id)
            ),
            None::<&()>,
            None::<&()>,
            "deleteConnectorEventDestination",
        )
        .await
    }
    /// Rotate the signing secret of an event destination
    ///
    /// `POST /v1/agents/connectors/{id}/event-destinations/{destination_id}/rotate-secret` (`rotateConnectorEventDestinationSecret`).
    pub async fn rotate_connector_event_destination_secret(
        &self,
        id: &str,
        destination_id: &str,
    ) -> Result<types::ConnectorEventDestinationSecret> {
        self.send(
            Method::POST,
            &format!(
                "/v1/agents/connectors/{id}/event-destinations/{destination_id}/rotate-secret",
                id = segment(id),
                destination_id = segment(destination_id)
            ),
            None::<&()>,
            None::<&()>,
            "rotateConnectorEventDestinationSecret",
        )
        .await
    }
    /// Get the OAuth client of a connector
    ///
    /// `GET /v1/agents/connectors/{id}/oauth-client` (`getConnectorOAuthClient`).
    pub async fn get_connector_o_auth_client(
        &self,
        id: &str,
    ) -> Result<types::StoredConnectorOAuthClient> {
        self.send(
            Method::GET,
            &format!("/v1/agents/connectors/{id}/oauth-client", id = segment(id)),
            None::<&()>,
            None::<&()>,
            "getConnectorOAuthClient",
        )
        .await
    }
    /// Set the OAuth client of a connector
    ///
    /// `PUT /v1/agents/connectors/{id}/oauth-client` (`setConnectorOAuthClient`).
    pub async fn set_connector_o_auth_client(
        &self,
        id: &str,
        body: &types::ConnectorOAuthClientRequest,
    ) -> Result<types::ConnectorOAuthClient> {
        self.send(
            Method::PUT,
            &format!("/v1/agents/connectors/{id}/oauth-client", id = segment(id)),
            None::<&()>,
            Some(body),
            "setConnectorOAuthClient",
        )
        .await
    }
    /// Delete the OAuth client of a connector
    ///
    /// `DELETE /v1/agents/connectors/{id}/oauth-client` (`deleteConnectorOAuthClient`).
    pub async fn delete_connector_o_auth_client(&self, id: &str) -> Result<()> {
        self.send(
            Method::DELETE,
            &format!("/v1/agents/connectors/{id}/oauth-client", id = segment(id)),
            None::<&()>,
            None::<&()>,
            "deleteConnectorOAuthClient",
        )
        .await
    }
    /// Create or update a provider app
    ///
    /// `PUT /v1/agents/connectors/{id}/provider-app` (`setConnectorProviderApp`).
    pub async fn set_connector_provider_app(
        &self,
        id: &str,
        body: &types::ConnectorProviderAppRequest,
    ) -> Result<types::ConnectorProviderApp> {
        self.send(
            Method::PUT,
            &format!("/v1/agents/connectors/{id}/provider-app", id = segment(id)),
            None::<&()>,
            Some(body),
            "setConnectorProviderApp",
        )
        .await
    }
    /// Delete a provider app
    ///
    /// `DELETE /v1/agents/connectors/{id}/provider-app` (`deleteConnectorProviderApp`).
    pub async fn delete_connector_provider_app(&self, id: &str) -> Result<()> {
        self.send(
            Method::DELETE,
            &format!("/v1/agents/connectors/{id}/provider-app", id = segment(id)),
            None::<&()>,
            None::<&()>,
            "deleteConnectorProviderApp",
        )
        .await
    }
    /// Set the scopes that a connector asks for
    ///
    /// `PUT /v1/agents/connectors/{id}/scopes` (`setConnectorScopeSubset`).
    pub async fn set_connector_scope_subset(
        &self,
        id: &str,
        body: &types::ConnectorScopeSubsetRequest,
    ) -> Result<types::ConnectorScopeSubset> {
        self.send(
            Method::PUT,
            &format!("/v1/agents/connectors/{id}/scopes", id = segment(id)),
            None::<&()>,
            Some(body),
            "setConnectorScopeSubset",
        )
        .await
    }
    /// Reset the scopes that a connector asks for
    ///
    /// `DELETE /v1/agents/connectors/{id}/scopes` (`deleteConnectorScopeSubset`).
    pub async fn delete_connector_scope_subset(&self, id: &str) -> Result<()> {
        self.send(
            Method::DELETE,
            &format!("/v1/agents/connectors/{id}/scopes", id = segment(id)),
            None::<&()>,
            None::<&()>,
            "deleteConnectorScopeSubset",
        )
        .await
    }
    /// What a command in this conversation ended as
    ///
    /// `GET /v1/agents/conversations/{cid}/commands/{request_id}` (`getConversationCommand`).
    pub async fn get_conversation_command(
        &self,
        cid: &str,
        request_id: &str,
        query: &GetConversationCommandQuery,
    ) -> Result<types::CommandReceipt> {
        self.send(
            Method::GET,
            &format!(
                "/v1/agents/conversations/{cid}/commands/{request_id}",
                cid = segment(cid),
                request_id = segment(request_id)
            ),
            Some(query),
            None::<&()>,
            "getConversationCommand",
        )
        .await
    }
    /// Read a persistent text conversation
    ///
    /// `GET /v1/agents/conversations/{cid}/messages` (`getConversationMessages`).
    pub async fn get_conversation_messages(
        &self,
        cid: &str,
        query: &GetConversationMessagesQuery,
    ) -> Result<serde_json::Value> {
        self.send(
            Method::GET,
            &format!(
                "/v1/agents/conversations/{cid}/messages",
                cid = segment(cid)
            ),
            Some(query),
            None::<&()>,
            "getConversationMessages",
        )
        .await
    }
    /// Answer a call waiting for a person's approval
    ///
    /// `POST /v1/agents/conversations/{cid}/tool_approvals` (`answerConversationToolApproval`).
    pub async fn answer_conversation_tool_approval(
        &self,
        cid: &str,
        body: &types::ToolApprovalAnswer,
    ) -> Result<()> {
        self.send(
            Method::POST,
            &format!(
                "/v1/agents/conversations/{cid}/tool_approvals",
                cid = segment(cid)
            ),
            None::<&()>,
            Some(body),
            "answerConversationToolApproval",
        )
        .await
    }
    /// Create a guest
    ///
    /// `POST /v1/agents/guests` (`createGuestUser`).
    pub async fn create_guest_user(
        &self,
        body: Option<&types::GuestUserRequest>,
    ) -> Result<types::GuestUser> {
        self.send(
            Method::POST,
            "/v1/agents/guests",
            None::<&()>,
            body,
            "createGuestUser",
        )
        .await
    }
    /// Claim a guest
    ///
    /// `POST /v1/agents/guests/claim` (`claimGuestUser`).
    pub async fn claim_guest_user(
        &self,
        body: &types::ClaimGuestRequest,
    ) -> Result<types::ClaimGuestResult> {
        self.send(
            Method::POST,
            "/v1/agents/guests/claim",
            None::<&()>,
            Some(body),
            "claimGuestUser",
        )
        .await
    }
    /// Add documents to a knowledge base
    ///
    /// `POST /v1/agents/knowledge` (`ingestKnowledge`).
    pub async fn ingest_knowledge(
        &self,
        body: &types::IngestKnowledgeRequest,
    ) -> Result<types::IngestedKnowledge> {
        self.send(
            Method::POST,
            "/v1/agents/knowledge",
            None::<&()>,
            Some(body),
            "ingestKnowledge",
        )
        .await
    }
    /// Delete a knowledge base
    ///
    /// `DELETE /v1/agents/knowledge` (`deleteKnowledge`).
    pub async fn delete_knowledge(&self, query: &DeleteKnowledgeQuery) -> Result<()> {
        self.send(
            Method::DELETE,
            "/v1/agents/knowledge",
            Some(query),
            None::<&()>,
            "deleteKnowledge",
        )
        .await
    }
    /// List knowledge documents
    ///
    /// `GET /v1/agents/knowledge/documents` (`listKnowledgeDocuments`).
    pub async fn list_knowledge_documents(
        &self,
        query: &ListKnowledgeDocumentsQuery,
    ) -> Result<Vec<types::IndexedKnowledgeDocument>> {
        self.send(
            Method::GET,
            "/v1/agents/knowledge/documents",
            Some(query),
            None::<&()>,
            "listKnowledgeDocuments",
        )
        .await
    }
    /// Get a knowledge document
    ///
    /// `GET /v1/agents/knowledge/documents/{id}` (`getKnowledgeDocument`).
    pub async fn get_knowledge_document(
        &self,
        id: &str,
    ) -> Result<types::IndexedKnowledgeDocument> {
        self.send(
            Method::GET,
            &format!("/v1/agents/knowledge/documents/{id}", id = segment(id)),
            None::<&()>,
            None::<&()>,
            "getKnowledgeDocument",
        )
        .await
    }
    /// Delete a knowledge document
    ///
    /// `DELETE /v1/agents/knowledge/documents/{id}` (`deleteKnowledgeDocument`).
    pub async fn delete_knowledge_document(&self, id: &str) -> Result<()> {
        self.send(
            Method::DELETE,
            &format!("/v1/agents/knowledge/documents/{id}", id = segment(id)),
            None::<&()>,
            None::<&()>,
            "deleteKnowledgeDocument",
        )
        .await
    }
    /// List the passages of a knowledge document
    ///
    /// `GET /v1/agents/knowledge/documents/{id}/passages` (`listKnowledgeDocumentPassages`).
    pub async fn list_knowledge_document_passages(
        &self,
        id: &str,
    ) -> Result<Vec<types::KnowledgePassage>> {
        self.send(
            Method::GET,
            &format!(
                "/v1/agents/knowledge/documents/{id}/passages",
                id = segment(id)
            ),
            None::<&()>,
            None::<&()>,
            "listKnowledgeDocumentPassages",
        )
        .await
    }
    /// Upload a knowledge file
    ///
    /// `POST /v1/agents/knowledge/files` (`uploadKnowledgeFile`).
    pub async fn upload_knowledge_file(
        &self,
        query: &UploadKnowledgeFileQuery,
        body: &serde_json::Value,
    ) -> Result<types::IndexedKnowledgeDocument> {
        self.send(
            Method::POST,
            "/v1/agents/knowledge/files",
            Some(query),
            Some(body),
            "uploadKnowledgeFile",
        )
        .await
    }
    /// List knowledge URLs
    ///
    /// `GET /v1/agents/knowledge/urls` (`listKnowledgeUrls`).
    pub async fn list_knowledge_urls(
        &self,
        query: &ListKnowledgeUrlsQuery,
    ) -> Result<Vec<types::KnowledgeUrl>> {
        self.send(
            Method::GET,
            "/v1/agents/knowledge/urls",
            Some(query),
            None::<&()>,
            "listKnowledgeUrls",
        )
        .await
    }
    /// Add a web page to a knowledge base
    ///
    /// `POST /v1/agents/knowledge/urls` (`addKnowledgeUrl`).
    pub async fn add_knowledge_url(
        &self,
        body: &types::KnowledgeUrlRequest,
    ) -> Result<types::KnowledgeUrl> {
        self.send(
            Method::POST,
            "/v1/agents/knowledge/urls",
            None::<&()>,
            Some(body),
            "addKnowledgeUrl",
        )
        .await
    }
    /// Get a knowledge URL
    ///
    /// `GET /v1/agents/knowledge/urls/{id}` (`getKnowledgeUrl`).
    pub async fn get_knowledge_url(&self, id: &str) -> Result<types::KnowledgeUrl> {
        self.send(
            Method::GET,
            &format!("/v1/agents/knowledge/urls/{id}", id = segment(id)),
            None::<&()>,
            None::<&()>,
            "getKnowledgeUrl",
        )
        .await
    }
    /// Delete a knowledge URL
    ///
    /// `DELETE /v1/agents/knowledge/urls/{id}` (`deleteKnowledgeUrl`).
    pub async fn delete_knowledge_url(&self, id: &str) -> Result<()> {
        self.send(
            Method::DELETE,
            &format!("/v1/agents/knowledge/urls/{id}", id = segment(id)),
            None::<&()>,
            None::<&()>,
            "deleteKnowledgeUrl",
        )
        .await
    }
    /// Read a web page again
    ///
    /// `POST /v1/agents/knowledge/urls/{id}/index` (`indexKnowledgeUrl`).
    pub async fn index_knowledge_url(&self, id: &str) -> Result<types::KnowledgeUrl> {
        self.send(
            Method::POST,
            &format!("/v1/agents/knowledge/urls/{id}/index", id = segment(id)),
            None::<&()>,
            None::<&()>,
            "indexKnowledgeUrl",
        )
        .await
    }
    /// List the passages of a knowledge URL
    ///
    /// `GET /v1/agents/knowledge/urls/{id}/passages` (`listKnowledgeUrlPassages`).
    pub async fn list_knowledge_url_passages(
        &self,
        id: &str,
    ) -> Result<Vec<types::KnowledgePassage>> {
        self.send(
            Method::GET,
            &format!("/v1/agents/knowledge/urls/{id}/passages", id = segment(id)),
            None::<&()>,
            None::<&()>,
            "listKnowledgeUrlPassages",
        )
        .await
    }
    /// List the agent logs
    ///
    /// `GET /v1/agents/logs` (`listAgentLogs`).
    pub async fn list_agent_logs(&self, query: &ListAgentLogsQuery) -> Result<types::AgentLogPage> {
        self.send(
            Method::GET,
            "/v1/agents/logs",
            Some(query),
            None::<&()>,
            "listAgentLogs",
        )
        .await
    }
    /// Get an agent log
    ///
    /// `GET /v1/agents/logs/{id}` (`getAgentLog`).
    pub async fn get_agent_log(
        &self,
        id: &str,
        query: &GetAgentLogQuery,
    ) -> Result<types::AgentLog> {
        self.send(
            Method::GET,
            &format!("/v1/agents/logs/{id}", id = segment(id)),
            Some(query),
            None::<&()>,
            "getAgentLog",
        )
        .await
    }
    /// List the custom models
    ///
    /// `GET /v1/agents/models` (`listCustomModels`).
    pub async fn list_custom_models(
        &self,
        query: &ListCustomModelsQuery,
    ) -> Result<types::CustomModelPage> {
        self.send(
            Method::GET,
            "/v1/agents/models",
            Some(query),
            None::<&()>,
            "listCustomModels",
        )
        .await
    }
    /// Create a custom model
    ///
    /// `POST /v1/agents/models` (`createCustomModel`).
    pub async fn create_custom_model(
        &self,
        body: &types::CustomModelRequest,
    ) -> Result<types::CustomModel> {
        self.send(
            Method::POST,
            "/v1/agents/models",
            None::<&()>,
            Some(body),
            "createCustomModel",
        )
        .await
    }
    /// Get a custom model
    ///
    /// `GET /v1/agents/models/{id}` (`getCustomModel`).
    pub async fn get_custom_model(&self, id: &str) -> Result<types::CustomModel> {
        self.send(
            Method::GET,
            &format!("/v1/agents/models/{id}", id = segment(id)),
            None::<&()>,
            None::<&()>,
            "getCustomModel",
        )
        .await
    }
    /// Replace a custom model
    ///
    /// `PUT /v1/agents/models/{id}` (`updateCustomModel`).
    pub async fn update_custom_model(
        &self,
        id: &str,
        body: &types::CustomModelRequest,
    ) -> Result<types::CustomModel> {
        self.send(
            Method::PUT,
            &format!("/v1/agents/models/{id}", id = segment(id)),
            None::<&()>,
            Some(body),
            "updateCustomModel",
        )
        .await
    }
    /// Delete a custom model
    ///
    /// `DELETE /v1/agents/models/{id}` (`deleteCustomModel`).
    pub async fn delete_custom_model(&self, id: &str) -> Result<()> {
        self.send(
            Method::DELETE,
            &format!("/v1/agents/models/{id}", id = segment(id)),
            None::<&()>,
            None::<&()>,
            "deleteCustomModel",
        )
        .await
    }
    /// List the provider keys
    ///
    /// `GET /v1/agents/provider-keys` (`listProviderKeys`).
    pub async fn list_provider_keys(
        &self,
        query: &ListProviderKeysQuery,
    ) -> Result<types::ProviderKeyPage> {
        self.send(
            Method::GET,
            "/v1/agents/provider-keys",
            Some(query),
            None::<&()>,
            "listProviderKeys",
        )
        .await
    }
    /// Store a provider key
    ///
    /// `PUT /v1/agents/provider-keys` (`putProviderKey`).
    pub async fn put_provider_key(
        &self,
        body: &types::ProviderKeyRequest,
    ) -> Result<types::ProviderKey> {
        self.send(
            Method::PUT,
            "/v1/agents/provider-keys",
            None::<&()>,
            Some(body),
            "putProviderKey",
        )
        .await
    }
    /// Delete a provider key
    ///
    /// `DELETE /v1/agents/provider-keys/{provider}` (`deleteProviderKey`).
    pub async fn delete_provider_key(
        &self,
        provider: &str,
        query: &DeleteProviderKeyQuery,
    ) -> Result<()> {
        self.send(
            Method::DELETE,
            &format!(
                "/v1/agents/provider-keys/{provider}",
                provider = segment(provider)
            ),
            Some(query),
            None::<&()>,
            "deleteProviderKey",
        )
        .await
    }
    /// Run an agent on one input
    ///
    /// `POST /v1/agents/runs` (`createRun`).
    pub async fn create_run(&self, body: &types::CreateRunRequest) -> Result<types::Run> {
        self.send(
            Method::POST,
            "/v1/agents/runs",
            None::<&()>,
            Some(body),
            "createRun",
        )
        .await
    }
    /// List the scheduled tasks
    ///
    /// `GET /v1/agents/scheduled-tasks` (`listScheduledTasks`).
    pub async fn list_scheduled_tasks(
        &self,
        query: &ListScheduledTasksQuery,
    ) -> Result<types::ScheduledTaskPage> {
        self.send(
            Method::GET,
            "/v1/agents/scheduled-tasks",
            Some(query),
            None::<&()>,
            "listScheduledTasks",
        )
        .await
    }
    /// Create a scheduled task
    ///
    /// `POST /v1/agents/scheduled-tasks` (`createScheduledTask`).
    pub async fn create_scheduled_task(
        &self,
        body: &types::CreateScheduledTaskRequest,
    ) -> Result<types::ScheduledTask> {
        self.send(
            Method::POST,
            "/v1/agents/scheduled-tasks",
            None::<&()>,
            Some(body),
            "createScheduledTask",
        )
        .await
    }
    /// Get a scheduled task
    ///
    /// `GET /v1/agents/scheduled-tasks/{id}` (`getScheduledTask`).
    pub async fn get_scheduled_task(&self, id: &str) -> Result<types::ScheduledTask> {
        self.send(
            Method::GET,
            &format!("/v1/agents/scheduled-tasks/{id}", id = segment(id)),
            None::<&()>,
            None::<&()>,
            "getScheduledTask",
        )
        .await
    }
    /// Update a scheduled task
    ///
    /// `PATCH /v1/agents/scheduled-tasks/{id}` (`updateScheduledTask`).
    pub async fn update_scheduled_task(
        &self,
        id: &str,
        body: &types::UpdateScheduledTaskRequest,
    ) -> Result<types::ScheduledTask> {
        self.send(
            Method::PATCH,
            &format!("/v1/agents/scheduled-tasks/{id}", id = segment(id)),
            None::<&()>,
            Some(body),
            "updateScheduledTask",
        )
        .await
    }
    /// Delete a scheduled task
    ///
    /// `DELETE /v1/agents/scheduled-tasks/{id}` (`deleteScheduledTask`).
    pub async fn delete_scheduled_task(&self, id: &str) -> Result<()> {
        self.send(
            Method::DELETE,
            &format!("/v1/agents/scheduled-tasks/{id}", id = segment(id)),
            None::<&()>,
            None::<&()>,
            "deleteScheduledTask",
        )
        .await
    }
    /// Pause a scheduled task
    ///
    /// `POST /v1/agents/scheduled-tasks/{id}/pause` (`pauseScheduledTask`).
    pub async fn pause_scheduled_task(&self, id: &str) -> Result<types::ScheduledTask> {
        self.send(
            Method::POST,
            &format!("/v1/agents/scheduled-tasks/{id}/pause", id = segment(id)),
            None::<&()>,
            None::<&()>,
            "pauseScheduledTask",
        )
        .await
    }
    /// Resume a scheduled task
    ///
    /// `POST /v1/agents/scheduled-tasks/{id}/resume` (`resumeScheduledTask`).
    pub async fn resume_scheduled_task(&self, id: &str) -> Result<types::ScheduledTask> {
        self.send(
            Method::POST,
            &format!("/v1/agents/scheduled-tasks/{id}/resume", id = segment(id)),
            None::<&()>,
            None::<&()>,
            "resumeScheduledTask",
        )
        .await
    }
    /// Run a scheduled task now
    ///
    /// `POST /v1/agents/scheduled-tasks/{id}/run` (`runScheduledTask`).
    pub async fn run_scheduled_task(&self, id: &str) -> Result<types::ScheduledTaskRun> {
        self.send(
            Method::POST,
            &format!("/v1/agents/scheduled-tasks/{id}/run", id = segment(id)),
            None::<&()>,
            None::<&()>,
            "runScheduledTask",
        )
        .await
    }
    /// List the runs of a scheduled task
    ///
    /// `GET /v1/agents/scheduled-tasks/{id}/runs` (`listScheduledTaskRuns`).
    pub async fn list_scheduled_task_runs(
        &self,
        id: &str,
        query: &ListScheduledTaskRunsQuery,
    ) -> Result<types::ScheduledTaskRunPage> {
        self.send(
            Method::GET,
            &format!("/v1/agents/scheduled-tasks/{id}/runs", id = segment(id)),
            Some(query),
            None::<&()>,
            "listScheduledTaskRuns",
        )
        .await
    }
    /// Create a session
    ///
    /// `POST /v1/agents/sessions` (`createSession`).
    pub async fn create_session(
        &self,
        body: &types::CreateSessionRequest,
    ) -> Result<types::Session> {
        self.send(
            Method::POST,
            "/v1/agents/sessions",
            None::<&()>,
            Some(body),
            "createSession",
        )
        .await
    }
    /// Query the sessions
    ///
    /// `POST /v1/agents/sessions/query` (`querySessions`).
    pub async fn query_sessions(
        &self,
        body: Option<&types::SessionQuery>,
    ) -> Result<types::SessionPage> {
        self.send(
            Method::POST,
            "/v1/agents/sessions/query",
            None::<&()>,
            body,
            "querySessions",
        )
        .await
    }
    /// Get a session
    ///
    /// `GET /v1/agents/sessions/{id}` (`getSession`).
    pub async fn get_session(&self, id: &str) -> Result<types::Session> {
        self.send(
            Method::GET,
            &format!("/v1/agents/sessions/{id}", id = segment(id)),
            None::<&()>,
            None::<&()>,
            "getSession",
        )
        .await
    }
    /// Update a session
    ///
    /// `PATCH /v1/agents/sessions/{id}` (`updateSession`).
    pub async fn update_session(
        &self,
        id: &str,
        body: &types::UpdateSessionRequest,
    ) -> Result<types::Session> {
        self.send(
            Method::PATCH,
            &format!("/v1/agents/sessions/{id}", id = segment(id)),
            None::<&()>,
            Some(body),
            "updateSession",
        )
        .await
    }
    /// Delete a session
    ///
    /// `DELETE /v1/agents/sessions/{id}` (`deleteSession`).
    pub async fn delete_session(&self, id: &str) -> Result<()> {
        self.send(
            Method::DELETE,
            &format!("/v1/agents/sessions/{id}", id = segment(id)),
            None::<&()>,
            None::<&()>,
            "deleteSession",
        )
        .await
    }
    /// Get a command
    ///
    /// `GET /v1/agents/sessions/{id}/commands/{request_id}` (`getSessionCommand`).
    pub async fn get_session_command(
        &self,
        id: &str,
        request_id: &str,
    ) -> Result<types::CommandReceipt> {
        self.send(
            Method::GET,
            &format!(
                "/v1/agents/sessions/{id}/commands/{request_id}",
                id = segment(id),
                request_id = segment(request_id)
            ),
            None::<&()>,
            None::<&()>,
            "getSessionCommand",
        )
        .await
    }
    /// Interrupt a command
    ///
    /// `POST /v1/agents/sessions/{id}/commands/{request_id}/interrupt` (`interruptSessionCommand`).
    pub async fn interrupt_session_command(
        &self,
        id: &str,
        request_id: &str,
    ) -> Result<types::CommandReceipt> {
        self.send(
            Method::POST,
            &format!(
                "/v1/agents/sessions/{id}/commands/{request_id}/interrupt",
                id = segment(id),
                request_id = segment(request_id)
            ),
            None::<&()>,
            None::<&()>,
            "interruptSessionCommand",
        )
        .await
    }
    /// Fork a session
    ///
    /// `POST /v1/agents/sessions/{id}/fork` (`forkSession`).
    pub async fn fork_session(
        &self,
        id: &str,
        body: Option<&types::ForkSessionRequest>,
    ) -> Result<types::Session> {
        self.send(
            Method::POST,
            &format!("/v1/agents/sessions/{id}/fork", id = segment(id)),
            None::<&()>,
            body,
            "forkSession",
        )
        .await
    }
    /// Interrupt a session
    ///
    /// `POST /v1/agents/sessions/{id}/interrupt` (`interruptSession`).
    pub async fn interrupt_session(&self, id: &str) -> Result<()> {
        self.send(
            Method::POST,
            &format!("/v1/agents/sessions/{id}/interrupt", id = segment(id)),
            None::<&()>,
            None::<&()>,
            "interruptSession",
        )
        .await
    }
    /// List the memories of a session
    ///
    /// `GET /v1/agents/sessions/{id}/memories` (`listSessionMemories`).
    pub async fn list_session_memories(
        &self,
        id: &str,
        query: &ListSessionMemoriesQuery,
    ) -> Result<types::MemoryPage> {
        self.send(
            Method::GET,
            &format!("/v1/agents/sessions/{id}/memories", id = segment(id)),
            Some(query),
            None::<&()>,
            "listSessionMemories",
        )
        .await
    }
    /// Delete the memories of a session
    ///
    /// `DELETE /v1/agents/sessions/{id}/memories` (`deleteSessionMemories`).
    pub async fn delete_session_memories(&self, id: &str) -> Result<()> {
        self.send(
            Method::DELETE,
            &format!("/v1/agents/sessions/{id}/memories", id = segment(id)),
            None::<&()>,
            None::<&()>,
            "deleteSessionMemories",
        )
        .await
    }
    /// Answer a message
    ///
    /// `POST /v1/agents/sessions/{id}/respond` (`respondSession`).
    pub async fn respond_session(
        &self,
        id: &str,
        body: &types::RespondRequest,
    ) -> Result<Option<types::CommandReceipt>> {
        self.send(
            Method::POST,
            &format!("/v1/agents/sessions/{id}/respond", id = segment(id)),
            None::<&()>,
            Some(body),
            "respondSession",
        )
        .await
    }
    /// List the responses of a session
    ///
    /// `GET /v1/agents/sessions/{id}/responses` (`listResponses`).
    pub async fn list_responses(
        &self,
        id: &str,
        query: &ListResponsesQuery,
    ) -> Result<types::AgentResponsePage> {
        self.send(
            Method::GET,
            &format!("/v1/agents/sessions/{id}/responses", id = segment(id)),
            Some(query),
            None::<&()>,
            "listResponses",
        )
        .await
    }
    /// Create a response
    ///
    /// `POST /v1/agents/sessions/{id}/responses` (`createResponse`).
    pub async fn create_response(
        &self,
        id: &str,
        body: &types::CreateResponseRequest,
    ) -> Result<types::AgentResponse> {
        self.send(
            Method::POST,
            &format!("/v1/agents/sessions/{id}/responses", id = segment(id)),
            None::<&()>,
            Some(body),
            "createResponse",
        )
        .await
    }
    /// List the response items of a session
    ///
    /// `GET /v1/agents/sessions/{id}/responses/items` (`listResponseItems`).
    pub async fn list_response_items(
        &self,
        id: &str,
        query: &ListResponseItemsQuery,
    ) -> Result<types::AgentResponseItemPage> {
        self.send(
            Method::GET,
            &format!("/v1/agents/sessions/{id}/responses/items", id = segment(id)),
            Some(query),
            None::<&()>,
            "listResponseItems",
        )
        .await
    }
    /// Activate a hidden branch
    ///
    /// `POST /v1/agents/sessions/{id}/responses/{response_id}/activate` (`activateResponse`).
    pub async fn activate_response(
        &self,
        id: &str,
        response_id: &str,
    ) -> Result<types::ActivatedBranch> {
        self.send(
            Method::POST,
            &format!(
                "/v1/agents/sessions/{id}/responses/{response_id}/activate",
                id = segment(id),
                response_id = segment(response_id)
            ),
            None::<&()>,
            None::<&()>,
            "activateResponse",
        )
        .await
    }
    /// Get the messages of a hidden branch
    ///
    /// `GET /v1/agents/sessions/{id}/responses/{response_id}/branch` (`getResponseBranch`).
    pub async fn get_response_branch(
        &self,
        id: &str,
        response_id: &str,
        query: &GetResponseBranchQuery,
    ) -> Result<types::BranchMessagePage> {
        self.send(
            Method::GET,
            &format!(
                "/v1/agents/sessions/{id}/responses/{response_id}/branch",
                id = segment(id),
                response_id = segment(response_id)
            ),
            Some(query),
            None::<&()>,
            "getResponseBranch",
        )
        .await
    }
    /// List the alternatives of a response
    ///
    /// `GET /v1/agents/sessions/{id}/responses/{response_id}/siblings` (`listResponseSiblings`).
    pub async fn list_response_siblings(
        &self,
        id: &str,
        response_id: &str,
        query: &ListResponseSiblingsQuery,
    ) -> Result<types::ResponseSiblingPage> {
        self.send(
            Method::GET,
            &format!(
                "/v1/agents/sessions/{id}/responses/{response_id}/siblings",
                id = segment(id),
                response_id = segment(response_id)
            ),
            Some(query),
            None::<&()>,
            "listResponseSiblings",
        )
        .await
    }
    /// Resume a session
    ///
    /// `POST /v1/agents/sessions/{id}/resume` (`resumeSession`).
    pub async fn resume_session(
        &self,
        id: &str,
        body: Option<&types::ResumeSessionRequest>,
    ) -> Result<types::Session> {
        self.send(
            Method::POST,
            &format!("/v1/agents/sessions/{id}/resume", id = segment(id)),
            None::<&()>,
            body,
            "resumeSession",
        )
        .await
    }
    /// Rewind a session
    ///
    /// `POST /v1/agents/sessions/{id}/rewind` (`rewindSession`).
    pub async fn rewind_session(&self, id: &str, body: &types::RewindSessionRequest) -> Result<()> {
        self.send(
            Method::POST,
            &format!("/v1/agents/sessions/{id}/rewind", id = segment(id)),
            None::<&()>,
            Some(body),
            "rewindSession",
        )
        .await
    }
    /// Speak a text
    ///
    /// `POST /v1/agents/sessions/{id}/say` (`saySession`).
    pub async fn say_session(&self, id: &str, body: &types::SayRequest) -> Result<()> {
        self.send(
            Method::POST,
            &format!("/v1/agents/sessions/{id}/say", id = segment(id)),
            None::<&()>,
            Some(body),
            "saySession",
        )
        .await
    }
    /// Change the models of a session
    ///
    /// `PATCH /v1/agents/sessions/{id}/settings` (`setSessionSettings`).
    pub async fn set_session_settings(
        &self,
        id: &str,
        body: &types::SessionSettingsRequest,
    ) -> Result<types::Session> {
        self.send(
            Method::PATCH,
            &format!("/v1/agents/sessions/{id}/settings", id = segment(id)),
            None::<&()>,
            Some(body),
            "setSessionSettings",
        )
        .await
    }
    /// Stop a session
    ///
    /// `POST /v1/agents/sessions/{id}/stop` (`stopSession`).
    pub async fn stop_session(&self, id: &str) -> Result<()> {
        self.send(
            Method::POST,
            &format!("/v1/agents/sessions/{id}/stop", id = segment(id)),
            None::<&()>,
            None::<&()>,
            "stopSession",
        )
        .await
    }
    /// Get the tokens of a session
    ///
    /// `GET /v1/agents/sessions/{id}/tokens` (`getSessionTokens`).
    pub async fn get_session_tokens(&self, id: &str) -> Result<types::CallTokens> {
        self.send(
            Method::GET,
            &format!("/v1/agents/sessions/{id}/tokens", id = segment(id)),
            None::<&()>,
            None::<&()>,
            "getSessionTokens",
        )
        .await
    }
    /// List the tools of a session
    ///
    /// `GET /v1/agents/sessions/{id}/tools` (`listSessionTools`).
    pub async fn list_session_tools(&self, id: &str) -> Result<types::OfferedTools> {
        self.send(
            Method::GET,
            &format!("/v1/agents/sessions/{id}/tools", id = segment(id)),
            None::<&()>,
            None::<&()>,
            "listSessionTools",
        )
        .await
    }
    /// Add tools to a session
    ///
    /// `POST /v1/agents/sessions/{id}/tools` (`addSessionTools`).
    pub async fn add_session_tools(
        &self,
        id: &str,
        body: &types::AddSessionToolsRequest,
    ) -> Result<()> {
        self.send(
            Method::POST,
            &format!("/v1/agents/sessions/{id}/tools", id = segment(id)),
            None::<&()>,
            Some(body),
            "addSessionTools",
        )
        .await
    }
    /// Remove a tool from a session
    ///
    /// `DELETE /v1/agents/sessions/{id}/tools/{name}` (`removeSessionTool`).
    pub async fn remove_session_tool(&self, id: &str, name: &str) -> Result<()> {
        self.send(
            Method::DELETE,
            &format!(
                "/v1/agents/sessions/{id}/tools/{name}",
                id = segment(id),
                name = segment(name)
            ),
            None::<&()>,
            None::<&()>,
            "removeSessionTool",
        )
        .await
    }
    /// Start voice on a session
    ///
    /// `POST /v1/agents/sessions/{id}/voice` (`startSessionVoice`).
    pub async fn start_session_voice(
        &self,
        id: &str,
        body: Option<&types::StartSessionVoiceRequest>,
    ) -> Result<types::Session> {
        self.send(
            Method::POST,
            &format!("/v1/agents/sessions/{id}/voice", id = segment(id)),
            None::<&()>,
            body,
            "startSessionVoice",
        )
        .await
    }
    /// Stop voice on a session
    ///
    /// `DELETE /v1/agents/sessions/{id}/voice` (`stopSessionVoice`).
    pub async fn stop_session_voice(&self, id: &str) -> Result<types::Session> {
        self.send(
            Method::DELETE,
            &format!("/v1/agents/sessions/{id}/voice", id = segment(id)),
            None::<&()>,
            None::<&()>,
            "stopSessionVoice",
        )
        .await
    }
    /// List the simulation runs
    ///
    /// `GET /v1/agents/simulation-runs` (`listSimulationRuns`).
    pub async fn list_simulation_runs(
        &self,
        query: &ListSimulationRunsQuery,
    ) -> Result<Vec<types::SimulationRun>> {
        self.send(
            Method::GET,
            "/v1/agents/simulation-runs",
            Some(query),
            None::<&()>,
            "listSimulationRuns",
        )
        .await
    }
    /// Get a simulation run
    ///
    /// `GET /v1/agents/simulation-runs/{id}` (`getSimulationRun`).
    pub async fn get_simulation_run(&self, id: &str) -> Result<types::SimulationRun> {
        self.send(
            Method::GET,
            &format!("/v1/agents/simulation-runs/{id}", id = segment(id)),
            None::<&()>,
            None::<&()>,
            "getSimulationRun",
        )
        .await
    }
    /// Cancel a simulation run
    ///
    /// `POST /v1/agents/simulation-runs/{id}/cancel` (`cancelSimulationRun`).
    pub async fn cancel_simulation_run(&self, id: &str) -> Result<types::SimulationRun> {
        self.send(
            Method::POST,
            &format!("/v1/agents/simulation-runs/{id}/cancel", id = segment(id)),
            None::<&()>,
            None::<&()>,
            "cancelSimulationRun",
        )
        .await
    }
    /// List the simulations
    ///
    /// `GET /v1/agents/simulations` (`listSimulations`).
    pub async fn list_simulations(&self) -> Result<Vec<types::Simulation>> {
        self.send(
            Method::GET,
            "/v1/agents/simulations",
            None::<&()>,
            None::<&()>,
            "listSimulations",
        )
        .await
    }
    /// Create a simulation
    ///
    /// `POST /v1/agents/simulations` (`createSimulation`).
    pub async fn create_simulation(
        &self,
        body: &types::SimulationRequest,
    ) -> Result<types::Simulation> {
        self.send(
            Method::POST,
            "/v1/agents/simulations",
            None::<&()>,
            Some(body),
            "createSimulation",
        )
        .await
    }
    /// Get a simulation
    ///
    /// `GET /v1/agents/simulations/{id}` (`getSimulation`).
    pub async fn get_simulation(&self, id: &str) -> Result<types::Simulation> {
        self.send(
            Method::GET,
            &format!("/v1/agents/simulations/{id}", id = segment(id)),
            None::<&()>,
            None::<&()>,
            "getSimulation",
        )
        .await
    }
    /// Update a simulation
    ///
    /// `PUT /v1/agents/simulations/{id}` (`updateSimulation`).
    pub async fn update_simulation(
        &self,
        id: &str,
        body: &types::SimulationRequest,
    ) -> Result<types::Simulation> {
        self.send(
            Method::PUT,
            &format!("/v1/agents/simulations/{id}", id = segment(id)),
            None::<&()>,
            Some(body),
            "updateSimulation",
        )
        .await
    }
    /// Delete a simulation
    ///
    /// `DELETE /v1/agents/simulations/{id}` (`deleteSimulation`).
    pub async fn delete_simulation(&self, id: &str) -> Result<()> {
        self.send(
            Method::DELETE,
            &format!("/v1/agents/simulations/{id}", id = segment(id)),
            None::<&()>,
            None::<&()>,
            "deleteSimulation",
        )
        .await
    }
    /// Run a simulation
    ///
    /// `POST /v1/agents/simulations/{id}/run` (`runSimulation`).
    pub async fn run_simulation(&self, id: &str) -> Result<types::SimulationRun> {
        self.send(
            Method::POST,
            &format!("/v1/agents/simulations/{id}/run", id = segment(id)),
            None::<&()>,
            None::<&()>,
            "runSimulation",
        )
        .await
    }
    /// List the skills
    ///
    /// `GET /v1/agents/skills` (`listSkills`).
    pub async fn list_skills(&self, query: &ListSkillsQuery) -> Result<Vec<types::Skill>> {
        self.send(
            Method::GET,
            "/v1/agents/skills",
            Some(query),
            None::<&()>,
            "listSkills",
        )
        .await
    }
    /// Create a skill
    ///
    /// `POST /v1/agents/skills` (`createSkill`).
    pub async fn create_skill(&self, body: &types::SkillRequest) -> Result<types::Skill> {
        self.send(
            Method::POST,
            "/v1/agents/skills",
            None::<&()>,
            Some(body),
            "createSkill",
        )
        .await
    }
    /// Get a skill
    ///
    /// `GET /v1/agents/skills/{id}` (`getSkill`).
    pub async fn get_skill(&self, id: &str) -> Result<types::Skill> {
        self.send(
            Method::GET,
            &format!("/v1/agents/skills/{id}", id = segment(id)),
            None::<&()>,
            None::<&()>,
            "getSkill",
        )
        .await
    }
    /// Update a skill
    ///
    /// `PUT /v1/agents/skills/{id}` (`updateSkill`).
    pub async fn update_skill(&self, id: &str, body: &types::SkillRequest) -> Result<types::Skill> {
        self.send(
            Method::PUT,
            &format!("/v1/agents/skills/{id}", id = segment(id)),
            None::<&()>,
            Some(body),
            "updateSkill",
        )
        .await
    }
    /// Delete a skill
    ///
    /// `DELETE /v1/agents/skills/{id}` (`deleteSkill`).
    pub async fn delete_skill(&self, id: &str) -> Result<()> {
        self.send(
            Method::DELETE,
            &format!("/v1/agents/skills/{id}", id = segment(id)),
            None::<&()>,
            None::<&()>,
            "deleteSkill",
        )
        .await
    }
    /// Sync an agent directory
    ///
    /// `POST /v1/agents/sync` (`syncAgent`).
    pub async fn sync_agent(
        &self,
        body: &types::SyncAgentRequest,
    ) -> Result<types::SyncAgentResult> {
        self.send(
            Method::POST,
            "/v1/agents/sync",
            None::<&()>,
            Some(body),
            "syncAgent",
        )
        .await
    }
    /// Get the phone link of a user
    ///
    /// `GET /v1/agents/users/{user_id}` (`getUser`).
    pub async fn get_user(&self, user_id: &str) -> Result<types::AgentUser> {
        self.send(
            Method::GET,
            &format!("/v1/agents/users/{user_id}", user_id = segment(user_id)),
            None::<&()>,
            None::<&()>,
            "getUser",
        )
        .await
    }
    /// Link a user to a phone number
    ///
    /// `PUT /v1/agents/users/{user_id}` (`updateUser`).
    pub async fn update_user(
        &self,
        user_id: &str,
        body: &types::AgentUserRequest,
    ) -> Result<types::AgentUser> {
        self.send(
            Method::PUT,
            &format!("/v1/agents/users/{user_id}", user_id = segment(user_id)),
            None::<&()>,
            Some(body),
            "updateUser",
        )
        .await
    }
    /// Delete all connections of a user
    ///
    /// `DELETE /v1/agents/users/{user_id}/connections` (`deleteUserConnections`).
    pub async fn delete_user_connections(&self, user_id: &str) -> Result<()> {
        self.send(
            Method::DELETE,
            &format!(
                "/v1/agents/users/{user_id}/connections",
                user_id = segment(user_id)
            ),
            None::<&()>,
            None::<&()>,
            "deleteUserConnections",
        )
        .await
    }
    /// List the memories of a user
    ///
    /// `GET /v1/agents/users/{user_id}/memories` (`listUserMemories`).
    pub async fn list_user_memories(
        &self,
        user_id: &str,
        query: &ListUserMemoriesQuery,
    ) -> Result<types::MemoryPage> {
        self.send(
            Method::GET,
            &format!(
                "/v1/agents/users/{user_id}/memories",
                user_id = segment(user_id)
            ),
            Some(query),
            None::<&()>,
            "listUserMemories",
        )
        .await
    }
    /// Delete the memories of a user
    ///
    /// `DELETE /v1/agents/users/{user_id}/memories` (`truncateMemories`).
    pub async fn truncate_memories(&self, user_id: &str) -> Result<()> {
        self.send(
            Method::DELETE,
            &format!(
                "/v1/agents/users/{user_id}/memories",
                user_id = segment(user_id)
            ),
            None::<&()>,
            None::<&()>,
            "truncateMemories",
        )
        .await
    }
    /// List the voices
    ///
    /// `GET /v1/agents/voices` (`listVoices`).
    pub async fn list_voices(&self) -> Result<Vec<types::Voice>> {
        self.send(
            Method::GET,
            "/v1/agents/voices",
            None::<&()>,
            None::<&()>,
            "listVoices",
        )
        .await
    }
    /// Create a voice
    ///
    /// `POST /v1/agents/voices` (`createVoice`).
    pub async fn create_voice(&self, body: &types::VoiceRequest) -> Result<types::Voice> {
        self.send(
            Method::POST,
            "/v1/agents/voices",
            None::<&()>,
            Some(body),
            "createVoice",
        )
        .await
    }
    /// List the library voices
    ///
    /// `GET /v1/agents/voices/library` (`listLibraryVoices`).
    pub async fn list_library_voices(
        &self,
        query: &ListLibraryVoicesQuery,
    ) -> Result<types::LibraryVoices> {
        self.send(
            Method::GET,
            "/v1/agents/voices/library",
            Some(query),
            None::<&()>,
            "listLibraryVoices",
        )
        .await
    }
    /// Preview a library voice
    ///
    /// `GET /v1/agents/voices/library/{provider}/{voice}/preview` (`previewLibraryVoice`).
    pub async fn preview_library_voice(
        &self,
        provider: &str,
        voice: &str,
    ) -> Result<types::VoicePreview> {
        self.send(
            Method::GET,
            &format!(
                "/v1/agents/voices/library/{provider}/{voice}/preview",
                provider = segment(provider),
                voice = segment(voice)
            ),
            None::<&()>,
            None::<&()>,
            "previewLibraryVoice",
        )
        .await
    }
    /// List the voice providers
    ///
    /// `GET /v1/agents/voices/providers` (`listVoiceProviders`).
    pub async fn list_voice_providers(&self) -> Result<types::VoiceProviders> {
        self.send(
            Method::GET,
            "/v1/agents/voices/providers",
            None::<&()>,
            None::<&()>,
            "listVoiceProviders",
        )
        .await
    }
    /// Get a voice
    ///
    /// `GET /v1/agents/voices/{id}` (`getVoice`).
    pub async fn get_voice(&self, id: &str) -> Result<types::Voice> {
        self.send(
            Method::GET,
            &format!("/v1/agents/voices/{id}", id = segment(id)),
            None::<&()>,
            None::<&()>,
            "getVoice",
        )
        .await
    }
    /// Update a voice
    ///
    /// `PUT /v1/agents/voices/{id}` (`updateVoice`).
    pub async fn update_voice(&self, id: &str, body: &types::VoiceRequest) -> Result<types::Voice> {
        self.send(
            Method::PUT,
            &format!("/v1/agents/voices/{id}", id = segment(id)),
            None::<&()>,
            Some(body),
            "updateVoice",
        )
        .await
    }
    /// Delete a voice
    ///
    /// `DELETE /v1/agents/voices/{id}` (`deleteVoice`).
    pub async fn delete_voice(&self, id: &str) -> Result<()> {
        self.send(
            Method::DELETE,
            &format!("/v1/agents/voices/{id}", id = segment(id)),
            None::<&()>,
            None::<&()>,
            "deleteVoice",
        )
        .await
    }
    /// Prepare a voice
    ///
    /// `POST /v1/agents/voices/{id}/prepare` (`prepareVoice`).
    pub async fn prepare_voice(
        &self,
        id: &str,
        body: &types::PrepareVoiceRequest,
    ) -> Result<types::Voice> {
        self.send(
            Method::POST,
            &format!("/v1/agents/voices/{id}/prepare", id = segment(id)),
            None::<&()>,
            Some(body),
            "prepareVoice",
        )
        .await
    }
    /// Preview a voice
    ///
    /// `POST /v1/agents/voices/{id}/preview` (`previewVoice`).
    pub async fn preview_voice(
        &self,
        id: &str,
        body: &types::VoicePreviewRequest,
    ) -> Result<types::VoicePreview> {
        self.send(
            Method::POST,
            &format!("/v1/agents/voices/{id}/preview", id = segment(id)),
            None::<&()>,
            Some(body),
            "previewVoice",
        )
        .await
    }
    /// Add a recording to a voice
    ///
    /// `POST /v1/agents/voices/{id}/samples` (`addVoiceSample`).
    pub async fn add_voice_sample(
        &self,
        id: &str,
        body: &types::VoiceSampleRequest,
    ) -> Result<types::Voice> {
        self.send(
            Method::POST,
            &format!("/v1/agents/voices/{id}/samples", id = segment(id)),
            None::<&()>,
            Some(body),
            "addVoiceSample",
        )
        .await
    }
    /// List the changes to the app configuration
    ///
    /// `POST /v1/audit/query` (`queryAudit`).
    pub async fn query_audit(&self, body: Option<&types::AuditQuery>) -> Result<types::AuditPage> {
        self.send(
            Method::POST,
            "/v1/audit/query",
            None::<&()>,
            body,
            "queryAudit",
        )
        .await
    }
    /// Receive a Stream Chat delivery
    ///
    /// `POST /v1/chat/internal/messages` (`receiveChatDelivery`).
    pub async fn receive_chat_delivery(&self) -> Result<()> {
        self.send(
            Method::POST,
            "/v1/chat/internal/messages",
            None::<&()>,
            None::<&()>,
            "receiveChatDelivery",
        )
        .await
    }
    /// Classify text
    ///
    /// `POST /v1/classify` (`classify`).
    pub async fn classify(&self, body: &types::ClassifyRequest) -> Result<types::ClassifyResult> {
        self.send(
            Method::POST,
            "/v1/classify",
            None::<&()>,
            Some(body),
            "classify",
        )
        .await
    }
    /// Receive an MCP event of a connection
    ///
    /// `POST /v1/connectors/mcp-events/{token}` (`receiveConnectionEvent`).
    pub async fn receive_connection_event(&self, token: &str) -> Result<()> {
        self.send(
            Method::POST,
            &format!("/v1/connectors/mcp-events/{token}", token = segment(token)),
            None::<&()>,
            None::<&()>,
            "receiveConnectionEvent",
        )
        .await
    }
    /// List the data changes
    ///
    /// `GET /v1/data/changes` (`listDataChanges`).
    pub async fn list_data_changes(
        &self,
        query: &ListDataChangesQuery,
    ) -> Result<types::DataChangePage> {
        self.send(
            Method::GET,
            "/v1/data/changes",
            Some(query),
            None::<&()>,
            "listDataChanges",
        )
        .await
    }
    /// Import data
    ///
    /// `POST /v1/data/import` (`importData`).
    pub async fn import_data(
        &self,
        query: &ImportDataQuery,
        body: &serde_json::Value,
    ) -> Result<types::DataImport> {
        self.send(
            Method::POST,
            "/v1/data/import",
            Some(query),
            Some(body),
            "importData",
        )
        .await
    }
    /// Detect objects in an image
    ///
    /// `POST /v1/detection` (`detect`).
    pub async fn detect(&self, body: &types::DetectionRequest) -> Result<types::DetectionResult> {
        self.send(
            Method::POST,
            "/v1/detection",
            None::<&()>,
            Some(body),
            "detect",
        )
        .await
    }
    /// Generate images
    ///
    /// `POST /v1/image/generations` (`generateImage`).
    pub async fn generate_image(
        &self,
        body: &types::ImageGenerationRequest,
    ) -> Result<types::ImageGeneration> {
        self.send(
            Method::POST,
            "/v1/image/generations",
            None::<&()>,
            Some(body),
            "generateImage",
        )
        .await
    }
    /// List the activity of all organizations
    ///
    /// `GET /v1/manage/activity` (`listActivity`).
    pub async fn list_activity(&self, query: &ListActivityQuery) -> Result<types::ActivityPage> {
        self.send(
            Method::GET,
            "/v1/manage/activity",
            Some(query),
            None::<&()>,
            "listActivity",
        )
        .await
    }
    /// Create or update an app
    ///
    /// `PUT /v1/manage/apps/{app_id}` (`upsertApp`).
    pub async fn upsert_app(
        &self,
        app_id: &str,
        body: &types::UpsertAppRequest,
    ) -> Result<types::ManagedApp> {
        self.send(
            Method::PUT,
            &format!("/v1/manage/apps/{app_id}", app_id = segment(app_id)),
            None::<&()>,
            Some(body),
            "upsertApp",
        )
        .await
    }
    /// Set Stream's app as the provider app of a customer
    ///
    /// `PUT /v1/manage/apps/{app_id}/connectors/{id}/provider-app` (`setOperatorProviderApp`).
    pub async fn set_operator_provider_app(
        &self,
        app_id: &str,
        id: &str,
    ) -> Result<types::ConnectorProviderApp> {
        self.send(
            Method::PUT,
            &format!(
                "/v1/manage/apps/{app_id}/connectors/{id}/provider-app",
                app_id = segment(app_id),
                id = segment(id)
            ),
            None::<&()>,
            None::<&()>,
            "setOperatorProviderApp",
        )
        .await
    }
    /// Remove Stream's app as the provider app of a customer
    ///
    /// `DELETE /v1/manage/apps/{app_id}/connectors/{id}/provider-app` (`deleteOperatorProviderApp`).
    pub async fn delete_operator_provider_app(&self, app_id: &str, id: &str) -> Result<()> {
        self.send(
            Method::DELETE,
            &format!(
                "/v1/manage/apps/{app_id}/connectors/{id}/provider-app",
                app_id = segment(app_id),
                id = segment(id)
            ),
            None::<&()>,
            None::<&()>,
            "deleteOperatorProviderApp",
        )
        .await
    }
    /// Get the telephony suspension of an app
    ///
    /// `GET /v1/manage/apps/{app_id}/telephony-suspension` (`getTelephonySuspension`).
    pub async fn get_telephony_suspension(
        &self,
        app_id: &str,
    ) -> Result<types::TelephonySuspension> {
        self.send(
            Method::GET,
            &format!(
                "/v1/manage/apps/{app_id}/telephony-suspension",
                app_id = segment(app_id)
            ),
            None::<&()>,
            None::<&()>,
            "getTelephonySuspension",
        )
        .await
    }
    /// Suspend the telephony of an app
    ///
    /// `PUT /v1/manage/apps/{app_id}/telephony-suspension` (`suspendTelephony`).
    pub async fn suspend_telephony(
        &self,
        app_id: &str,
        body: &types::SuspendTelephonyRequest,
    ) -> Result<types::TelephonySuspension> {
        self.send(
            Method::PUT,
            &format!(
                "/v1/manage/apps/{app_id}/telephony-suspension",
                app_id = segment(app_id)
            ),
            None::<&()>,
            Some(body),
            "suspendTelephony",
        )
        .await
    }
    /// Lift the telephony suspension of an app
    ///
    /// `DELETE /v1/manage/apps/{app_id}/telephony-suspension` (`liftTelephonySuspension`).
    pub async fn lift_telephony_suspension(&self, app_id: &str) -> Result<()> {
        self.send(
            Method::DELETE,
            &format!(
                "/v1/manage/apps/{app_id}/telephony-suspension",
                app_id = segment(app_id)
            ),
            None::<&()>,
            None::<&()>,
            "liftTelephonySuspension",
        )
        .await
    }
    /// Create or update an organization
    ///
    /// `PUT /v1/manage/organizations/{organization_id}` (`upsertOrganization`).
    pub async fn upsert_organization(
        &self,
        organization_id: &str,
        body: &types::UpsertOrganizationRequest,
    ) -> Result<types::ManagedOrganization> {
        self.send(
            Method::PUT,
            &format!(
                "/v1/manage/organizations/{organization_id}",
                organization_id = segment(organization_id)
            ),
            None::<&()>,
            Some(body),
            "upsertOrganization",
        )
        .await
    }
    /// Get a customer policy
    ///
    /// `GET /v1/manage/organizations/{organization_id}/policies/{scope}/{id}` (`getCustomerPolicy`).
    pub async fn get_customer_policy(
        &self,
        organization_id: &str,
        scope: &str,
        id: &str,
    ) -> Result<types::Policy> {
        self.send(
            Method::GET,
            &format!(
                "/v1/manage/organizations/{organization_id}/policies/{scope}/{id}",
                organization_id = segment(organization_id),
                scope = segment(scope),
                id = segment(id)
            ),
            None::<&()>,
            None::<&()>,
            "getCustomerPolicy",
        )
        .await
    }
    /// Replace a customer policy
    ///
    /// `PUT /v1/manage/organizations/{organization_id}/policies/{scope}/{id}` (`updateCustomerPolicy`).
    pub async fn update_customer_policy(
        &self,
        organization_id: &str,
        scope: &str,
        id: &str,
        body: &types::Policy,
    ) -> Result<types::Policy> {
        self.send(
            Method::PUT,
            &format!(
                "/v1/manage/organizations/{organization_id}/policies/{scope}/{id}",
                organization_id = segment(organization_id),
                scope = segment(scope),
                id = segment(id)
            ),
            None::<&()>,
            Some(body),
            "updateCustomerPolicy",
        )
        .await
    }
    /// Get the activity of an organization
    ///
    /// `GET /v1/manage/orgs/{org_id}/activity` (`getOrganizationActivity`).
    pub async fn get_organization_activity(
        &self,
        org_id: &str,
        query: &GetOrganizationActivityQuery,
    ) -> Result<types::OrganizationActivity> {
        self.send(
            Method::GET,
            &format!(
                "/v1/manage/orgs/{org_id}/activity",
                org_id = segment(org_id)
            ),
            Some(query),
            None::<&()>,
            "getOrganizationActivity",
        )
        .await
    }
    /// Get the price list in force
    ///
    /// `GET /v1/manage/price-lists/active` (`getActivePriceList`).
    pub async fn get_active_price_list(
        &self,
        query: &GetActivePriceListQuery,
    ) -> Result<types::PriceList> {
        self.send(
            Method::GET,
            "/v1/manage/price-lists/active",
            Some(query),
            None::<&()>,
            "getActivePriceList",
        )
        .await
    }
    /// List the price changes
    ///
    /// `GET /v1/manage/price-lists/changes` (`listPriceChanges`).
    pub async fn list_price_changes(
        &self,
        query: &ListPriceChangesQuery,
    ) -> Result<types::PriceChangePage> {
        self.send(
            Method::GET,
            "/v1/manage/price-lists/changes",
            Some(query),
            None::<&()>,
            "listPriceChanges",
        )
        .await
    }
    /// Create a price change
    ///
    /// `POST /v1/manage/price-lists/changes` (`createPriceChange`).
    pub async fn create_price_change(
        &self,
        body: &types::PriceChangeInput,
    ) -> Result<types::PriceChange> {
        self.send(
            Method::POST,
            "/v1/manage/price-lists/changes",
            None::<&()>,
            Some(body),
            "createPriceChange",
        )
        .await
    }
    /// Preview a price change
    ///
    /// `POST /v1/manage/price-lists/changes/preview` (`previewPriceChange`).
    pub async fn preview_price_change(
        &self,
        body: &types::PriceChangeInput,
    ) -> Result<types::PricePreview> {
        self.send(
            Method::POST,
            "/v1/manage/price-lists/changes/preview",
            None::<&()>,
            Some(body),
            "previewPriceChange",
        )
        .await
    }
    /// Get a price change
    ///
    /// `GET /v1/manage/price-lists/changes/{name}` (`getPriceChange`).
    pub async fn get_price_change(&self, name: &str) -> Result<types::PriceChange> {
        self.send(
            Method::GET,
            &format!(
                "/v1/manage/price-lists/changes/{name}",
                name = segment(name)
            ),
            None::<&()>,
            None::<&()>,
            "getPriceChange",
        )
        .await
    }
    /// Cancel a scheduled price change
    ///
    /// `POST /v1/manage/price-lists/changes/{name}/cancel` (`cancelPriceChange`).
    pub async fn cancel_price_change(
        &self,
        name: &str,
        body: &types::CancelPriceChangeInput,
    ) -> Result<types::PriceChange> {
        self.send(
            Method::POST,
            &format!(
                "/v1/manage/price-lists/changes/{name}/cancel",
                name = segment(name)
            ),
            None::<&()>,
            Some(body),
            "cancelPriceChange",
        )
        .await
    }
    /// List the spend limits
    ///
    /// `GET /v1/manage/spend/limits` (`manageListLimits`).
    pub async fn manage_list_limits(
        &self,
        query: &ManageListLimitsQuery,
    ) -> Result<types::LimitPage> {
        self.send(
            Method::GET,
            "/v1/manage/spend/limits",
            Some(query),
            None::<&()>,
            "manageListLimits",
        )
        .await
    }
    /// Create a spend limit
    ///
    /// `POST /v1/manage/spend/limits` (`manageCreateLimit`).
    pub async fn manage_create_limit(
        &self,
        body: &types::ManageLimitInput,
    ) -> Result<types::Limit> {
        self.send(
            Method::POST,
            "/v1/manage/spend/limits",
            None::<&()>,
            Some(body),
            "manageCreateLimit",
        )
        .await
    }
    /// List the grants
    ///
    /// `GET /v1/manage/spend/limits/grants` (`manageListLimitGrants`).
    pub async fn manage_list_limit_grants(
        &self,
        query: &ManageListLimitGrantsQuery,
    ) -> Result<types::LimitGrantPage> {
        self.send(
            Method::GET,
            "/v1/manage/spend/limits/grants",
            Some(query),
            None::<&()>,
            "manageListLimitGrants",
        )
        .await
    }
    /// Create a grant
    ///
    /// `POST /v1/manage/spend/limits/grants` (`manageCreateLimitGrant`).
    pub async fn manage_create_limit_grant(
        &self,
        body: &types::ManageLimitGrantInput,
    ) -> Result<types::LimitGrant> {
        self.send(
            Method::POST,
            "/v1/manage/spend/limits/grants",
            None::<&()>,
            Some(body),
            "manageCreateLimitGrant",
        )
        .await
    }
    /// Revoke a grant
    ///
    /// `POST /v1/manage/spend/limits/grants/{grant_id}/revoke` (`manageRevokeLimitGrant`).
    pub async fn manage_revoke_limit_grant(
        &self,
        grant_id: &str,
        body: &types::LimitGrantRevocation,
    ) -> Result<types::LimitGrant> {
        self.send(
            Method::POST,
            &format!(
                "/v1/manage/spend/limits/grants/{grant_id}/revoke",
                grant_id = segment(grant_id)
            ),
            None::<&()>,
            Some(body),
            "manageRevokeLimitGrant",
        )
        .await
    }
    /// Unrevoke a grant
    ///
    /// `POST /v1/manage/spend/limits/grants/{grant_id}/unrevoke` (`manageUnrevokeLimitGrant`).
    pub async fn manage_unrevoke_limit_grant(
        &self,
        grant_id: &str,
        body: &types::LimitGrantUnrevocation,
    ) -> Result<types::LimitGrant> {
        self.send(
            Method::POST,
            &format!(
                "/v1/manage/spend/limits/grants/{grant_id}/unrevoke",
                grant_id = segment(grant_id)
            ),
            None::<&()>,
            Some(body),
            "manageUnrevokeLimitGrant",
        )
        .await
    }
    /// Get the spend of subjects against their limits
    ///
    /// `GET /v1/manage/spend/limits/usage` (`manageGetLimitUsage`).
    pub async fn manage_get_limit_usage(
        &self,
        query: &ManageGetLimitUsageQuery,
    ) -> Result<Vec<types::SubjectUsage>> {
        self.send(
            Method::GET,
            "/v1/manage/spend/limits/usage",
            Some(query),
            None::<&()>,
            "manageGetLimitUsage",
        )
        .await
    }
    /// Reset the spend of a subject for its limits
    ///
    /// `POST /v1/manage/spend/limits/usage/reset` (`manageResetLimitUsage`).
    pub async fn manage_reset_limit_usage(
        &self,
        body: &types::ManageLimitResetInput,
    ) -> Result<types::SubjectUsage> {
        self.send(
            Method::POST,
            "/v1/manage/spend/limits/usage/reset",
            None::<&()>,
            Some(body),
            "manageResetLimitUsage",
        )
        .await
    }
    /// Get a spend limit
    ///
    /// `GET /v1/manage/spend/limits/{limit_id}` (`manageGetLimit`).
    pub async fn manage_get_limit(&self, limit_id: &str) -> Result<types::Limit> {
        self.send(
            Method::GET,
            &format!(
                "/v1/manage/spend/limits/{limit_id}",
                limit_id = segment(limit_id)
            ),
            None::<&()>,
            None::<&()>,
            "manageGetLimit",
        )
        .await
    }
    /// Update a spend limit
    ///
    /// `PATCH /v1/manage/spend/limits/{limit_id}` (`manageUpdateLimit`).
    pub async fn manage_update_limit(
        &self,
        limit_id: &str,
        body: &types::LimitChange,
    ) -> Result<types::Limit> {
        self.send(
            Method::PATCH,
            &format!(
                "/v1/manage/spend/limits/{limit_id}",
                limit_id = segment(limit_id)
            ),
            None::<&()>,
            Some(body),
            "manageUpdateLimit",
        )
        .await
    }
    /// Delete a spend limit
    ///
    /// `DELETE /v1/manage/spend/limits/{limit_id}` (`manageDeleteLimit`).
    pub async fn manage_delete_limit(&self, limit_id: &str) -> Result<()> {
        self.send(
            Method::DELETE,
            &format!(
                "/v1/manage/spend/limits/{limit_id}",
                limit_id = segment(limit_id)
            ),
            None::<&()>,
            None::<&()>,
            "manageDeleteLimit",
        )
        .await
    }
    /// Run a rollup
    ///
    /// `POST /v1/manage/stats/rollup` (`runRollup`).
    pub async fn run_rollup(&self, body: &types::RollupRequest) -> Result<types::RollupResult> {
        self.send(
            Method::POST,
            "/v1/manage/stats/rollup",
            None::<&()>,
            Some(body),
            "runRollup",
        )
        .await
    }
    /// Get the actor of a management call
    ///
    /// `GET /v1/manage/status` (`getManageStatus`).
    pub async fn get_manage_status(&self) -> Result<types::ManageStatus> {
        self.send(
            Method::GET,
            "/v1/manage/status",
            None::<&()>,
            None::<&()>,
            "getManageStatus",
        )
        .await
    }
    /// List the teams of the organization
    ///
    /// `GET /v1/manage/teams` (`manageListTeams`).
    pub async fn manage_list_teams(
        &self,
        query: &ManageListTeamsQuery,
    ) -> Result<Vec<types::Team>> {
        self.send(
            Method::GET,
            "/v1/manage/teams",
            Some(query),
            None::<&()>,
            "manageListTeams",
        )
        .await
    }
    /// List use cases for review
    ///
    /// `GET /v1/manage/use-cases` (`listUseCasesForReview`).
    pub async fn list_use_cases_for_review(
        &self,
        query: &ListUseCasesForReviewQuery,
    ) -> Result<types::ReviewQueue> {
        self.send(
            Method::GET,
            "/v1/manage/use-cases",
            Some(query),
            None::<&()>,
            "listUseCasesForReview",
        )
        .await
    }
    /// Get a use case for review
    ///
    /// `GET /v1/manage/use-cases/{id}` (`getUseCaseForReview`).
    pub async fn get_use_case_for_review(&self, id: &str) -> Result<types::UseCaseForReview> {
        self.send(
            Method::GET,
            &format!("/v1/manage/use-cases/{id}", id = segment(id)),
            None::<&()>,
            None::<&()>,
            "getUseCaseForReview",
        )
        .await
    }
    /// Review a submitted use case
    ///
    /// `POST /v1/manage/use-cases/{id}/review` (`reviewUseCase`).
    pub async fn review_use_case(
        &self,
        id: &str,
        body: &types::ReviewUseCaseRequest,
    ) -> Result<types::UseCaseForReview> {
        self.send(
            Method::POST,
            &format!("/v1/manage/use-cases/{id}/review", id = segment(id)),
            None::<&()>,
            Some(body),
            "reviewUseCase",
        )
        .await
    }
    /// Read a page
    ///
    /// `POST /v1/ocr` (`readPage`).
    pub async fn read_page(&self, body: &types::OcrRequest) -> Result<types::OcrResult> {
        self.send(Method::POST, "/v1/ocr", None::<&()>, Some(body), "readPage")
            .await
    }
    /// Get the business profile
    ///
    /// `GET /v1/phone/business-profile` (`getBusinessProfile`).
    pub async fn get_business_profile(&self) -> Result<types::BusinessProfile> {
        self.send(
            Method::GET,
            "/v1/phone/business-profile",
            None::<&()>,
            None::<&()>,
            "getBusinessProfile",
        )
        .await
    }
    /// Save the business profile
    ///
    /// `PUT /v1/phone/business-profile` (`saveBusinessProfile`).
    pub async fn save_business_profile(
        &self,
        body: &types::BusinessProfileRequest,
    ) -> Result<types::BusinessProfile> {
        self.send(
            Method::PUT,
            "/v1/phone/business-profile",
            None::<&()>,
            Some(body),
            "saveBusinessProfile",
        )
        .await
    }
    /// Place a phone call
    ///
    /// `POST /v1/phone/calls` (`placePhoneCall`).
    pub async fn place_phone_call(
        &self,
        body: &types::PlaceCallRequest,
    ) -> Result<types::PlacedCall> {
        self.send(
            Method::POST,
            "/v1/phone/calls",
            None::<&()>,
            Some(body),
            "placePhoneCall",
        )
        .await
    }
    /// Transfer a phone call
    ///
    /// `POST /v1/phone/calls/transfer` (`transferPhoneCall`).
    pub async fn transfer_phone_call(
        &self,
        body: &types::TransferCallRequest,
    ) -> Result<types::PlacedCall> {
        self.send(
            Method::POST,
            "/v1/phone/calls/transfer",
            None::<&()>,
            Some(body),
            "transferPhoneCall",
        )
        .await
    }
    /// Press digits on a phone call
    ///
    /// `POST /v1/phone/calls/{vendor_call_id}/digits` (`pressPhoneDigits`).
    pub async fn press_phone_digits(
        &self,
        vendor_call_id: &str,
        body: &types::PressDigitsRequest,
    ) -> Result<()> {
        self.send(
            Method::POST,
            &format!(
                "/v1/phone/calls/{vendor_call_id}/digits",
                vendor_call_id = segment(vendor_call_id)
            ),
            None::<&()>,
            Some(body),
            "pressPhoneDigits",
        )
        .await
    }
    /// Receive a 10DLC registration report
    ///
    /// `POST /v1/phone/hooks/10dlc` (`receiveDLCReport`).
    pub async fn receive_dlc_report(&self) -> Result<()> {
        self.send(
            Method::POST,
            "/v1/phone/hooks/10dlc",
            None::<&()>,
            None::<&()>,
            "receiveDLCReport",
        )
        .await
    }
    /// Receive a Telnyx account event
    ///
    /// `POST /v1/phone/hooks/telnyx/events` (`receiveTelnyxEvent`).
    pub async fn receive_telnyx_event(&self) -> Result<()> {
        self.send(
            Method::POST,
            "/v1/phone/hooks/telnyx/events",
            None::<&()>,
            None::<&()>,
            "receiveTelnyxEvent",
        )
        .await
    }
    /// Receive a Twilio account event
    ///
    /// `POST /v1/phone/hooks/twilio/events` (`receiveTwilioEvent`).
    pub async fn receive_twilio_event(&self) -> Result<()> {
        self.send(
            Method::POST,
            "/v1/phone/hooks/twilio/events",
            None::<&()>,
            None::<&()>,
            "receiveTwilioEvent",
        )
        .await
    }
    /// Receive the answering machine result of a placed call
    ///
    /// `POST /v1/phone/machine/{token}` (`receiveCallMachine`).
    pub async fn receive_call_machine(&self, token: &str) -> Result<()> {
        self.send(
            Method::POST,
            &format!("/v1/phone/machine/{token}", token = segment(token)),
            None::<&()>,
            None::<&()>,
            "receiveCallMachine",
        )
        .await
    }
    /// List the phone numbers
    ///
    /// `GET /v1/phone/numbers` (`listPhoneNumbers`).
    pub async fn list_phone_numbers(
        &self,
        query: &ListPhoneNumbersQuery,
    ) -> Result<Vec<types::PhoneNumber>> {
        self.send(
            Method::GET,
            "/v1/phone/numbers",
            Some(query),
            None::<&()>,
            "listPhoneNumbers",
        )
        .await
    }
    /// Buy a phone number
    ///
    /// `POST /v1/phone/numbers` (`buyPhoneNumber`).
    pub async fn buy_phone_number(
        &self,
        body: &types::BuyNumberRequest,
    ) -> Result<types::PhoneNumber> {
        self.send(
            Method::POST,
            "/v1/phone/numbers",
            None::<&()>,
            Some(body),
            "buyPhoneNumber",
        )
        .await
    }
    /// Search phone numbers
    ///
    /// `GET /v1/phone/numbers/available` (`searchPhoneNumbers`).
    pub async fn search_phone_numbers(
        &self,
        query: &SearchPhoneNumbersQuery,
    ) -> Result<types::NumberSearchResult> {
        self.send(
            Method::GET,
            "/v1/phone/numbers/available",
            Some(query),
            None::<&()>,
            "searchPhoneNumbers",
        )
        .await
    }
    /// Release a phone number
    ///
    /// `DELETE /v1/phone/numbers/{e164}` (`releasePhoneNumber`).
    pub async fn release_phone_number(&self, e164: &str) -> Result<()> {
        self.send(
            Method::DELETE,
            &format!("/v1/phone/numbers/{e164}", e164 = segment(e164)),
            None::<&()>,
            None::<&()>,
            "releasePhoneNumber",
        )
        .await
    }
    /// Set the agent config of a phone number
    ///
    /// `PUT /v1/phone/numbers/{e164}/agent` (`setPhoneNumberAgent`).
    pub async fn set_phone_number_agent(
        &self,
        e164: &str,
        body: &types::SetNumberAgentRequest,
    ) -> Result<types::PhoneNumber> {
        self.send(
            Method::PUT,
            &format!("/v1/phone/numbers/{e164}/agent", e164 = segment(e164)),
            None::<&()>,
            Some(body),
            "setPhoneNumberAgent",
        )
        .await
    }
    /// Remove the agent config of a phone number
    ///
    /// `DELETE /v1/phone/numbers/{e164}/agent` (`removePhoneNumberAgent`).
    pub async fn remove_phone_number_agent(&self, e164: &str) -> Result<()> {
        self.send(
            Method::DELETE,
            &format!("/v1/phone/numbers/{e164}/agent", e164 = segment(e164)),
            None::<&()>,
            None::<&()>,
            "removePhoneNumberAgent",
        )
        .await
    }
    /// Attach a phone number
    ///
    /// `POST /v1/phone/numbers/{e164}/attach` (`attachPhoneNumber`).
    pub async fn attach_phone_number(
        &self,
        e164: &str,
        body: Option<&types::AttachNumberRequest>,
    ) -> Result<types::AttachedNumber> {
        self.send(
            Method::POST,
            &format!("/v1/phone/numbers/{e164}/attach", e164 = segment(e164)),
            None::<&()>,
            body,
            "attachPhoneNumber",
        )
        .await
    }
    /// Detach a phone number
    ///
    /// `DELETE /v1/phone/numbers/{e164}/attach` (`detachPhoneNumber`).
    pub async fn detach_phone_number(&self, e164: &str) -> Result<()> {
        self.send(
            Method::DELETE,
            &format!("/v1/phone/numbers/{e164}/attach", e164 = segment(e164)),
            None::<&()>,
            None::<&()>,
            "detachPhoneNumber",
        )
        .await
    }
    /// List opt-outs
    ///
    /// `GET /v1/phone/opt-outs` (`listOptOuts`).
    pub async fn list_opt_outs(&self, query: &ListOptOutsQuery) -> Result<types::OptOutPage> {
        self.send(
            Method::GET,
            "/v1/phone/opt-outs",
            Some(query),
            None::<&()>,
            "listOptOuts",
        )
        .await
    }
    /// Record an opt-out
    ///
    /// `POST /v1/phone/opt-outs` (`createOptOut`).
    pub async fn create_opt_out(&self, body: &types::CreateOptOutRequest) -> Result<types::OptOut> {
        self.send(
            Method::POST,
            "/v1/phone/opt-outs",
            None::<&()>,
            Some(body),
            "createOptOut",
        )
        .await
    }
    /// Revoke an opt-out
    ///
    /// `DELETE /v1/phone/opt-outs/{id}` (`revokeOptOut`).
    pub async fn revoke_opt_out(&self, id: &str) -> Result<()> {
        self.send(
            Method::DELETE,
            &format!("/v1/phone/opt-outs/{id}", id = segment(id)),
            None::<&()>,
            None::<&()>,
            "revokeOptOut",
        )
        .await
    }
    /// Get the sandbox
    ///
    /// `GET /v1/phone/sandbox` (`getPhoneSandbox`).
    pub async fn get_phone_sandbox(&self) -> Result<types::PhoneSandbox> {
        self.send(
            Method::GET,
            "/v1/phone/sandbox",
            None::<&()>,
            None::<&()>,
            "getPhoneSandbox",
        )
        .await
    }
    /// Set the sandbox recipients
    ///
    /// `PUT /v1/phone/sandbox/recipients` (`setSandboxRecipients`).
    pub async fn set_sandbox_recipients(
        &self,
        body: &types::SetSandboxRecipientsRequest,
    ) -> Result<types::PhoneSandbox> {
        self.send(
            Method::PUT,
            "/v1/phone/sandbox/recipients",
            None::<&()>,
            Some(body),
            "setSandboxRecipients",
        )
        .await
    }
    /// Receive the status of a placed call
    ///
    /// `POST /v1/phone/status/{token}` (`receiveCallStatus`).
    pub async fn receive_call_status(&self, token: &str) -> Result<()> {
        self.send(
            Method::POST,
            &format!("/v1/phone/status/{token}", token = segment(token)),
            None::<&()>,
            None::<&()>,
            "receiveCallStatus",
        )
        .await
    }
    /// List the SIP trunks
    ///
    /// `GET /v1/phone/trunks` (`listSipTrunks`).
    pub async fn list_sip_trunks(&self) -> Result<Vec<types::SipTrunk>> {
        self.send(
            Method::GET,
            "/v1/phone/trunks",
            None::<&()>,
            None::<&()>,
            "listSipTrunks",
        )
        .await
    }
    /// Create a SIP trunk
    ///
    /// `POST /v1/phone/trunks` (`createSipTrunk`).
    pub async fn create_sip_trunk(
        &self,
        body: &types::CreateSipTrunkRequest,
    ) -> Result<types::SipTrunk> {
        self.send(
            Method::POST,
            "/v1/phone/trunks",
            None::<&()>,
            Some(body),
            "createSipTrunk",
        )
        .await
    }
    /// Get a SIP trunk
    ///
    /// `GET /v1/phone/trunks/{id}` (`getSipTrunk`).
    pub async fn get_sip_trunk(&self, id: &str) -> Result<types::SipTrunk> {
        self.send(
            Method::GET,
            &format!("/v1/phone/trunks/{id}", id = segment(id)),
            None::<&()>,
            None::<&()>,
            "getSipTrunk",
        )
        .await
    }
    /// Update a SIP trunk
    ///
    /// `PATCH /v1/phone/trunks/{id}` (`updateSipTrunk`).
    pub async fn update_sip_trunk(
        &self,
        id: &str,
        body: &types::UpdateSipTrunkRequest,
    ) -> Result<types::SipTrunk> {
        self.send(
            Method::PATCH,
            &format!("/v1/phone/trunks/{id}", id = segment(id)),
            None::<&()>,
            Some(body),
            "updateSipTrunk",
        )
        .await
    }
    /// Delete a SIP trunk
    ///
    /// `DELETE /v1/phone/trunks/{id}` (`deleteSipTrunk`).
    pub async fn delete_sip_trunk(&self, id: &str) -> Result<()> {
        self.send(
            Method::DELETE,
            &format!("/v1/phone/trunks/{id}", id = segment(id)),
            None::<&()>,
            None::<&()>,
            "deleteSipTrunk",
        )
        .await
    }
    /// Add a phone number to a SIP trunk
    ///
    /// `POST /v1/phone/trunks/{id}/numbers` (`addTrunkNumber`).
    pub async fn add_trunk_number(
        &self,
        id: &str,
        body: &types::AddTrunkNumberRequest,
    ) -> Result<types::PhoneNumber> {
        self.send(
            Method::POST,
            &format!("/v1/phone/trunks/{id}/numbers", id = segment(id)),
            None::<&()>,
            Some(body),
            "addTrunkNumber",
        )
        .await
    }
    /// List 10DLC use cases
    ///
    /// `GET /v1/phone/use-cases` (`listUseCases`).
    pub async fn list_use_cases(&self, query: &ListUseCasesQuery) -> Result<types::UseCasePage> {
        self.send(
            Method::GET,
            "/v1/phone/use-cases",
            Some(query),
            None::<&()>,
            "listUseCases",
        )
        .await
    }
    /// Create a 10DLC use case
    ///
    /// `POST /v1/phone/use-cases` (`createUseCase`).
    pub async fn create_use_case(&self, body: &types::UseCaseRequest) -> Result<types::UseCase> {
        self.send(
            Method::POST,
            "/v1/phone/use-cases",
            None::<&()>,
            Some(body),
            "createUseCase",
        )
        .await
    }
    /// Get a 10DLC use case
    ///
    /// `GET /v1/phone/use-cases/{id}` (`getUseCase`).
    pub async fn get_use_case(&self, id: &str) -> Result<types::UseCase> {
        self.send(
            Method::GET,
            &format!("/v1/phone/use-cases/{id}", id = segment(id)),
            None::<&()>,
            None::<&()>,
            "getUseCase",
        )
        .await
    }
    /// Update a 10DLC use case
    ///
    /// `PUT /v1/phone/use-cases/{id}` (`updateUseCase`).
    pub async fn update_use_case(
        &self,
        id: &str,
        body: &types::UseCaseRequest,
    ) -> Result<types::UseCase> {
        self.send(
            Method::PUT,
            &format!("/v1/phone/use-cases/{id}", id = segment(id)),
            None::<&()>,
            Some(body),
            "updateUseCase",
        )
        .await
    }
    /// Delete a 10DLC use case
    ///
    /// `DELETE /v1/phone/use-cases/{id}` (`deleteUseCase`).
    pub async fn delete_use_case(&self, id: &str) -> Result<()> {
        self.send(
            Method::DELETE,
            &format!("/v1/phone/use-cases/{id}", id = segment(id)),
            None::<&()>,
            None::<&()>,
            "deleteUseCase",
        )
        .await
    }
    /// List the review history of a use case
    ///
    /// `GET /v1/phone/use-cases/{id}/reviews` (`listUseCaseReviews`).
    pub async fn list_use_case_reviews(
        &self,
        id: &str,
        query: &ListUseCaseReviewsQuery,
    ) -> Result<types::ReviewPage> {
        self.send(
            Method::GET,
            &format!("/v1/phone/use-cases/{id}/reviews", id = segment(id)),
            Some(query),
            None::<&()>,
            "listUseCaseReviews",
        )
        .await
    }
    /// Submit a 10DLC use case for review
    ///
    /// `POST /v1/phone/use-cases/{id}/submit` (`submitUseCase`).
    pub async fn submit_use_case(&self, id: &str) -> Result<types::UseCase> {
        self.send(
            Method::POST,
            &format!("/v1/phone/use-cases/{id}/submit", id = segment(id)),
            None::<&()>,
            None::<&()>,
            "submitUseCase",
        )
        .await
    }
    /// List the phone vendors
    ///
    /// `GET /v1/phone/vendors` (`listPhoneVendors`).
    pub async fn list_phone_vendors(&self) -> Result<Vec<types::PhoneVendor>> {
        self.send(
            Method::GET,
            "/v1/phone/vendors",
            None::<&()>,
            None::<&()>,
            "listPhoneVendors",
        )
        .await
    }
    /// Get the app policy
    ///
    /// `GET /v1/policies/app` (`getAppPolicy`).
    pub async fn get_app_policy(&self) -> Result<types::Policy> {
        self.send(
            Method::GET,
            "/v1/policies/app",
            None::<&()>,
            None::<&()>,
            "getAppPolicy",
        )
        .await
    }
    /// Replace the app policy
    ///
    /// `PUT /v1/policies/app` (`updateAppPolicy`).
    pub async fn update_app_policy(&self, body: &types::Policy) -> Result<types::Policy> {
        self.send(
            Method::PUT,
            "/v1/policies/app",
            None::<&()>,
            Some(body),
            "updateAppPolicy",
        )
        .await
    }
    /// Get the organization policy
    ///
    /// `GET /v1/policies/organization` (`getOrganizationPolicy`).
    pub async fn get_organization_policy(&self) -> Result<types::Policy> {
        self.send(
            Method::GET,
            "/v1/policies/organization",
            None::<&()>,
            None::<&()>,
            "getOrganizationPolicy",
        )
        .await
    }
    /// Replace the organization policy
    ///
    /// `PUT /v1/policies/organization` (`updateOrganizationPolicy`).
    pub async fn update_organization_policy(&self, body: &types::Policy) -> Result<types::Policy> {
        self.send(
            Method::PUT,
            "/v1/policies/organization",
            None::<&()>,
            Some(body),
            "updateOrganizationPolicy",
        )
        .await
    }
    /// List the users with a policy
    ///
    /// `GET /v1/policies/users` (`listUserPolicies`).
    pub async fn list_user_policies(
        &self,
        query: &ListUserPoliciesQuery,
    ) -> Result<types::UserPolicyPage> {
        self.send(
            Method::GET,
            "/v1/policies/users",
            Some(query),
            None::<&()>,
            "listUserPolicies",
        )
        .await
    }
    /// Get the quota of a user
    ///
    /// `GET /v1/policies/users/{user_id}` (`getUserPolicy`).
    pub async fn get_user_policy(&self, user_id: &str) -> Result<types::UserPolicy> {
        self.send(
            Method::GET,
            &format!("/v1/policies/users/{user_id}", user_id = segment(user_id)),
            None::<&()>,
            None::<&()>,
            "getUserPolicy",
        )
        .await
    }
    /// Replace the quota of a user
    ///
    /// `PUT /v1/policies/users/{user_id}` (`updateUserPolicy`).
    pub async fn update_user_policy(
        &self,
        user_id: &str,
        body: &types::UserPolicyInput,
    ) -> Result<types::UserPolicy> {
        self.send(
            Method::PUT,
            &format!("/v1/policies/users/{user_id}", user_id = segment(user_id)),
            None::<&()>,
            Some(body),
            "updateUserPolicy",
        )
        .await
    }
    /// Delete the quota of a user
    ///
    /// `DELETE /v1/policies/users/{user_id}` (`deleteUserPolicy`).
    pub async fn delete_user_policy(&self, user_id: &str) -> Result<()> {
        self.send(
            Method::DELETE,
            &format!("/v1/policies/users/{user_id}", user_id = segment(user_id)),
            None::<&()>,
            None::<&()>,
            "deleteUserPolicy",
        )
        .await
    }
    /// Get the price list
    ///
    /// `GET /v1/prices` (`getPrices`).
    pub async fn get_prices(&self, query: &GetPricesQuery) -> Result<types::Prices> {
        self.send(
            Method::GET,
            "/v1/prices",
            Some(query),
            None::<&()>,
            "getPrices",
        )
        .await
    }
    /// List the router configs
    ///
    /// `GET /v1/router/configs` (`listRouterConfigs`).
    pub async fn list_router_configs(&self) -> Result<Vec<types::RouterConfig>> {
        self.send(
            Method::GET,
            "/v1/router/configs",
            None::<&()>,
            None::<&()>,
            "listRouterConfigs",
        )
        .await
    }
    /// Create a router config
    ///
    /// `POST /v1/router/configs` (`createRouterConfig`).
    pub async fn create_router_config(
        &self,
        body: &types::RouterConfigRequest,
    ) -> Result<types::RouterConfig> {
        self.send(
            Method::POST,
            "/v1/router/configs",
            None::<&()>,
            Some(body),
            "createRouterConfig",
        )
        .await
    }
    /// Get a router config
    ///
    /// `GET /v1/router/configs/{id}` (`getRouterConfig`).
    pub async fn get_router_config(&self, id: &str) -> Result<types::RouterConfig> {
        self.send(
            Method::GET,
            &format!("/v1/router/configs/{id}", id = segment(id)),
            None::<&()>,
            None::<&()>,
            "getRouterConfig",
        )
        .await
    }
    /// Update a router config
    ///
    /// `PUT /v1/router/configs/{id}` (`updateRouterConfig`).
    pub async fn update_router_config(
        &self,
        id: &str,
        body: &types::RouterConfigRequest,
    ) -> Result<types::RouterConfig> {
        self.send(
            Method::PUT,
            &format!("/v1/router/configs/{id}", id = segment(id)),
            None::<&()>,
            Some(body),
            "updateRouterConfig",
        )
        .await
    }
    /// Delete a router config
    ///
    /// `DELETE /v1/router/configs/{id}` (`deleteRouterConfig`).
    pub async fn delete_router_config(&self, id: &str) -> Result<()> {
        self.send(
            Method::DELETE,
            &format!("/v1/router/configs/{id}", id = segment(id)),
            None::<&()>,
            None::<&()>,
            "deleteRouterConfig",
        )
        .await
    }
    /// Search with a query
    ///
    /// `POST /v1/search` (`search`).
    pub async fn search(&self, body: &types::SearchRequest) -> Result<types::SearchAnswer> {
        self.send(
            Method::POST,
            "/v1/search",
            None::<&()>,
            Some(body),
            "search",
        )
        .await
    }
    /// Get the app settings
    ///
    /// `GET /v1/settings/app` (`getAppSettings`).
    pub async fn get_app_settings(&self) -> Result<types::AppSettings> {
        self.send(
            Method::GET,
            "/v1/settings/app",
            None::<&()>,
            None::<&()>,
            "getAppSettings",
        )
        .await
    }
    /// Update the app settings
    ///
    /// `PATCH /v1/settings/app` (`updateAppSettings`).
    pub async fn update_app_settings(
        &self,
        body: &types::UpdateAppSettings,
    ) -> Result<types::AppSettings> {
        self.send(
            Method::PATCH,
            "/v1/settings/app",
            None::<&()>,
            Some(body),
            "updateAppSettings",
        )
        .await
    }
    /// List the spend limits
    ///
    /// `GET /v1/spend/limits` (`listLimits`).
    pub async fn list_limits(&self, query: &ListLimitsQuery) -> Result<types::LimitPage> {
        self.send(
            Method::GET,
            "/v1/spend/limits",
            Some(query),
            None::<&()>,
            "listLimits",
        )
        .await
    }
    /// Create a spend limit
    ///
    /// `POST /v1/spend/limits` (`createLimit`).
    pub async fn create_limit(&self, body: &types::LimitInput) -> Result<types::Limit> {
        self.send(
            Method::POST,
            "/v1/spend/limits",
            None::<&()>,
            Some(body),
            "createLimit",
        )
        .await
    }
    /// List the grants
    ///
    /// `GET /v1/spend/limits/grants` (`listLimitGrants`).
    pub async fn list_limit_grants(
        &self,
        query: &ListLimitGrantsQuery,
    ) -> Result<types::LimitGrantPage> {
        self.send(
            Method::GET,
            "/v1/spend/limits/grants",
            Some(query),
            None::<&()>,
            "listLimitGrants",
        )
        .await
    }
    /// Create a grant
    ///
    /// `POST /v1/spend/limits/grants` (`createLimitGrant`).
    pub async fn create_limit_grant(
        &self,
        body: &types::LimitGrantInput,
    ) -> Result<types::LimitGrant> {
        self.send(
            Method::POST,
            "/v1/spend/limits/grants",
            None::<&()>,
            Some(body),
            "createLimitGrant",
        )
        .await
    }
    /// Revoke a grant
    ///
    /// `POST /v1/spend/limits/grants/{grant_id}/revoke` (`revokeLimitGrant`).
    pub async fn revoke_limit_grant(
        &self,
        grant_id: &str,
        body: &types::LimitGrantRevocation,
    ) -> Result<types::LimitGrant> {
        self.send(
            Method::POST,
            &format!(
                "/v1/spend/limits/grants/{grant_id}/revoke",
                grant_id = segment(grant_id)
            ),
            None::<&()>,
            Some(body),
            "revokeLimitGrant",
        )
        .await
    }
    /// Unrevoke a grant
    ///
    /// `POST /v1/spend/limits/grants/{grant_id}/unrevoke` (`unrevokeLimitGrant`).
    pub async fn unrevoke_limit_grant(
        &self,
        grant_id: &str,
        body: &types::LimitGrantUnrevocation,
    ) -> Result<types::LimitGrant> {
        self.send(
            Method::POST,
            &format!(
                "/v1/spend/limits/grants/{grant_id}/unrevoke",
                grant_id = segment(grant_id)
            ),
            None::<&()>,
            Some(body),
            "unrevokeLimitGrant",
        )
        .await
    }
    /// Get the spend of subjects against their limits
    ///
    /// `GET /v1/spend/limits/usage` (`getLimitUsage`).
    pub async fn get_limit_usage(
        &self,
        query: &GetLimitUsageQuery,
    ) -> Result<Vec<types::SubjectUsage>> {
        self.send(
            Method::GET,
            "/v1/spend/limits/usage",
            Some(query),
            None::<&()>,
            "getLimitUsage",
        )
        .await
    }
    /// Reset the spend of a subject for its limits
    ///
    /// `POST /v1/spend/limits/usage/reset` (`resetLimitUsage`).
    pub async fn reset_limit_usage(
        &self,
        body: &types::LimitResetInput,
    ) -> Result<types::SubjectUsage> {
        self.send(
            Method::POST,
            "/v1/spend/limits/usage/reset",
            None::<&()>,
            Some(body),
            "resetLimitUsage",
        )
        .await
    }
    /// Get a spend limit
    ///
    /// `GET /v1/spend/limits/{limit_id}` (`getLimit`).
    pub async fn get_limit(&self, limit_id: &str) -> Result<types::Limit> {
        self.send(
            Method::GET,
            &format!("/v1/spend/limits/{limit_id}", limit_id = segment(limit_id)),
            None::<&()>,
            None::<&()>,
            "getLimit",
        )
        .await
    }
    /// Update a spend limit
    ///
    /// `PATCH /v1/spend/limits/{limit_id}` (`updateLimit`).
    pub async fn update_limit(
        &self,
        limit_id: &str,
        body: &types::LimitChange,
    ) -> Result<types::Limit> {
        self.send(
            Method::PATCH,
            &format!("/v1/spend/limits/{limit_id}", limit_id = segment(limit_id)),
            None::<&()>,
            Some(body),
            "updateLimit",
        )
        .await
    }
    /// Delete a spend limit
    ///
    /// `DELETE /v1/spend/limits/{limit_id}` (`deleteLimit`).
    pub async fn delete_limit(&self, limit_id: &str) -> Result<()> {
        self.send(
            Method::DELETE,
            &format!("/v1/spend/limits/{limit_id}", limit_id = segment(limit_id)),
            None::<&()>,
            None::<&()>,
            "deleteLimit",
        )
        .await
    }
    /// Get the activity
    ///
    /// `GET /v1/stats/activity` (`getActivity`).
    pub async fn get_activity(
        &self,
        query: &GetActivityQuery,
    ) -> Result<Vec<types::ActivityBucket>> {
        self.send(
            Method::GET,
            "/v1/stats/activity",
            Some(query),
            None::<&()>,
            "getActivity",
        )
        .await
    }
    /// Get the agent statistics
    ///
    /// `GET /v1/stats/agents` (`getAgentStats`).
    pub async fn get_agent_stats(&self, query: &GetAgentStatsQuery) -> Result<types::AgentStats> {
        self.send(
            Method::GET,
            "/v1/stats/agents",
            Some(query),
            None::<&()>,
            "getAgentStats",
        )
        .await
    }
    /// Get the spend
    ///
    /// `GET /v1/stats/spend` (`getSpend`).
    pub async fn get_spend(&self, query: &GetSpendQuery) -> Result<Vec<types::SpendBucket>> {
        self.send(
            Method::GET,
            "/v1/stats/spend",
            Some(query),
            None::<&()>,
            "getSpend",
        )
        .await
    }
    /// List the cost label keys
    ///
    /// `GET /v1/stats/tags/keys` (`getTagKeys`).
    pub async fn get_tag_keys(&self, query: &GetTagKeysQuery) -> Result<Vec<types::TagKeySummary>> {
        self.send(
            Method::GET,
            "/v1/stats/tags/keys",
            Some(query),
            None::<&()>,
            "getTagKeys",
        )
        .await
    }
    /// Transcribe a recording
    ///
    /// `POST /v1/stt/recordings` (`transcribeRecording`).
    pub async fn transcribe_recording(
        &self,
        body: &types::TranscriptionRequest,
    ) -> Result<types::Transcription> {
        self.send(
            Method::POST,
            "/v1/stt/recordings",
            None::<&()>,
            Some(body),
            "transcribeRecording",
        )
        .await
    }
    /// Get a transcription
    ///
    /// `GET /v1/stt/recordings/{id}` (`getTranscription`).
    pub async fn get_transcription(&self, id: &str) -> Result<types::Transcription> {
        self.send(
            Method::GET,
            &format!("/v1/stt/recordings/{id}", id = segment(id)),
            None::<&()>,
            None::<&()>,
            "getTranscription",
        )
        .await
    }
    /// List the teams of the organization
    ///
    /// `GET /v1/teams` (`listTeams`).
    pub async fn list_teams(&self, query: &ListTeamsQuery) -> Result<Vec<types::Team>> {
        self.send(
            Method::GET,
            "/v1/teams",
            Some(query),
            None::<&()>,
            "listTeams",
        )
        .await
    }
    /// Synthesize a text into an audio file
    ///
    /// `POST /v1/tts/recordings` (`recordSpeech`).
    pub async fn record_speech(&self, body: &types::SpeechRequest) -> Result<types::Speech> {
        self.send(
            Method::POST,
            "/v1/tts/recordings",
            None::<&()>,
            Some(body),
            "recordSpeech",
        )
        .await
    }
    /// Get a speech job
    ///
    /// `GET /v1/tts/recordings/{id}` (`getSpeech`).
    pub async fn get_speech(&self, id: &str) -> Result<types::Speech> {
        self.send(
            Method::GET,
            &format!("/v1/tts/recordings/{id}", id = segment(id)),
            None::<&()>,
            None::<&()>,
            "getSpeech",
        )
        .await
    }
    /// Get the turn latency
    ///
    /// `GET /v1/turns/stats` (`getTurnStats`).
    pub async fn get_turn_stats(
        &self,
        query: &GetTurnStatsQuery,
    ) -> Result<Vec<types::TurnStatsBucket>> {
        self.send(
            Method::GET,
            "/v1/turns/stats",
            Some(query),
            None::<&()>,
            "getTurnStats",
        )
        .await
    }
    /// List the usage events
    ///
    /// `GET /v1/usage/events` (`listUsageEvents`).
    pub async fn list_usage_events(
        &self,
        query: &ListUsageEventsQuery,
    ) -> Result<types::UsageEventPage> {
        self.send(
            Method::GET,
            "/v1/usage/events",
            Some(query),
            None::<&()>,
            "listUsageEvents",
        )
        .await
    }
    /// List the models of a modality
    ///
    /// `GET /v1/{modality}/providers` (`listProviders`).
    pub async fn list_providers(&self, modality: &str) -> Result<Vec<types::Provider>> {
        self.send(
            Method::GET,
            &format!("/v1/{modality}/providers", modality = segment(modality)),
            None::<&()>,
            None::<&()>,
            "listProviders",
        )
        .await
    }
    /// List the capability shortcuts
    ///
    /// `GET /v1/{modality}/routes` (`listRoutes`).
    pub async fn list_routes(&self, modality: &str) -> Result<Vec<types::Route>> {
        self.send(
            Method::GET,
            &format!("/v1/{modality}/routes", modality = segment(modality)),
            None::<&()>,
            None::<&()>,
            "listRoutes",
        )
        .await
    }
    /// Resolve a target
    ///
    /// `GET /v1/{modality}/routes/{target}` (`resolveTarget`).
    pub async fn resolve_target(
        &self,
        modality: &str,
        target: &str,
        query: &ResolveTargetQuery,
    ) -> Result<Vec<types::Candidate>> {
        self.send(
            Method::GET,
            &format!(
                "/v1/{modality}/routes/{target}",
                modality = segment(modality),
                target = segment(target)
            ),
            Some(query),
            None::<&()>,
            "resolveTarget",
        )
        .await
    }
    /// Get the usage of a modality
    ///
    /// `GET /v1/{modality}/stats` (`getStats`).
    pub async fn get_stats(
        &self,
        modality: &str,
        query: &GetStatsQuery,
    ) -> Result<Vec<types::StatsBucket>> {
        self.send(
            Method::GET,
            &format!("/v1/{modality}/stats", modality = segment(modality)),
            Some(query),
            None::<&()>,
            "getStats",
        )
        .await
    }
    /// Get the usage by cost label
    ///
    /// `GET /v1/{modality}/stats/tags` (`getTagStats`).
    pub async fn get_tag_stats(
        &self,
        modality: &str,
        query: &GetTagStatsQuery,
    ) -> Result<Vec<types::TagStatsBucket>> {
        self.send(
            Method::GET,
            &format!("/v1/{modality}/stats/tags", modality = segment(modality)),
            Some(query),
            None::<&()>,
            "getTagStats",
        )
        .await
    }
}
/// The query string `listCredits` takes. A field left `None` is left out.
#[derive(Debug, Clone, Default, PartialEq, Serialize)]
pub struct ListCreditsQuery {
    /// The maximum number of entries on a page. Defaults to 50.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub limit: Option<i64>,
    /// The next_cursor of the previous page.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub cursor: Option<String>,
}
/// The query string `listCalls` takes. A field left `None` is left out.
#[derive(Debug, Clone, Default, PartialEq, Serialize)]
pub struct ListCallsQuery {
    /// If true, the list has only the calls that did not end.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub running: Option<bool>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub limit: Option<i64>,
    /// Only the calls of this agent.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub agent_id: Option<String>,
    /// Only the calls of this session. A session starts a new call each time voice starts or stops.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub session_id: Option<String>,
    /// Only the calls of this campaign.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub campaign_id: Option<String>,
    /// Only the calls that started at this time or later.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub from: Option<String>,
    /// Only the calls that started before this time.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub to: Option<String>,
    /// Only the reviewed calls with a review_score of this value or lower. It must be 1 or higher and 5 or lower.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub max_review_score: Option<i64>,
}
/// The query string `getCallEvents` takes. A field left `None` is left out.
#[derive(Debug, Clone, Default, PartialEq, Serialize)]
pub struct GetCallEventsQuery {
    /// The maximum number of decisions. The oldest decisions are first. The router stores 10000 decisions or fewer for each call.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub limit: Option<i64>,
}
/// The query string `listCampaigns` takes. A field left `None` is left out.
#[derive(Debug, Clone, Default, PartialEq, Serialize)]
pub struct ListCampaignsQuery {
    /// Only the campaigns in this state.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub state: Option<String>,
    /// The maximum number of campaigns on the page. Defaults to 50.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub limit: Option<i64>,
    /// The next_cursor value of the previous page. Set the same state as for the previous page.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub cursor: Option<String>,
}
/// The query string `listCampaignContacts` takes. A field left `None` is left out.
#[derive(Debug, Clone, Default, PartialEq, Serialize)]
pub struct ListCampaignContactsQuery {
    /// The maximum number of contacts on the page. Defaults to 50.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub limit: Option<i64>,
    /// The next_cursor value of the previous page. Set the same filters as for the previous page.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub cursor: Option<String>,
    /// Only the contacts at this stage.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub stage: Option<String>,
    /// Only the contacts with a to_number that contains this text.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub number: Option<String>,
}
/// The query string `listAgentConfigs` takes. A field left `None` is left out.
#[derive(Debug, Clone, Default, PartialEq, Serialize)]
pub struct ListAgentConfigsQuery {
    /// The name of the agent config to find. If you set it, the list has one config or none.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub name: Option<String>,
    /// The role of the agent config to find. If you set it, the list has one live config or none. If you also set name, the router does not use role.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub role: Option<String>,
}
/// The query string `listConnections` takes. A field left `None` is left out.
#[derive(Debug, Clone, Default, PartialEq, Serialize)]
pub struct ListConnectionsQuery {
    /// The owner of the connections to list. With app, the response has the connections of the app. With user, it has the connections of the user in the user_id claim of the token, or of all users if the token has no user_id claim. Defaults to app.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub owner_type: Option<String>,
    /// The ID of a connector. If you set it, the response has only the connections of this connector.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub connector_id: Option<String>,
    /// The maximum number of connections on a page. Defaults to 25.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub limit: Option<i64>,
    /// The next_cursor of the previous page. Use the same filters as in the previous request. By default, the response is the first page.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub cursor: Option<String>,
}
/// The query string `deleteConnection` takes. A field left `None` is left out.
#[derive(Debug, Clone, Default, PartialEq, Serialize)]
pub struct DeleteConnectionQuery {
    /// If true, the router deletes the connection even if an agent config binds it as its fixed connection. The binding does not change. It refers to a connection that does not exist.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub force: Option<bool>,
}
/// The query string `listConnectionInvocations` takes. A field left `None` is left out.
#[derive(Debug, Clone, Default, PartialEq, Serialize)]
pub struct ListConnectionInvocationsQuery {
    /// The maximum number of calls on a page. Defaults to 25.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub limit: Option<i64>,
    /// The next_cursor of the previous page. By default, the response is the first page.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub cursor: Option<String>,
    /// The region of the calls. Each region stores the calls of the sessions that ran in it. Use the value of the X-Shard header or the region of a session. By default, the router uses its own region.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub region: Option<String>,
}
/// The query string `listConnectorAudit` takes. A field left `None` is left out.
#[derive(Debug, Clone, Default, PartialEq, Serialize)]
pub struct ListConnectorAuditQuery {
    /// The ID of a connection. If you set it, the response has only the events of this connection, even if it is deleted.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub connection_id: Option<String>,
    /// The maximum number of events on a page. Defaults to 25.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub limit: Option<i64>,
    /// The next_cursor of the previous page. Use the same connection_id as in the previous request. By default, the response is the first page.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub cursor: Option<String>,
}
/// The query string `listConnectors` takes. A field left `None` is left out.
#[derive(Debug, Clone, Default, PartialEq, Serialize)]
pub struct ListConnectorsQuery {
    /// Text to find in the ID, the name, the category or the description of a connector. The search ignores case.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub q: Option<String>,
    /// The maximum number of connectors on the page. Defaults to 25.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub limit: Option<i64>,
    /// The next_cursor of the previous page. By default, the response is the first page.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub cursor: Option<String>,
}
/// The query string `finishConnectorConsent` takes. A field left `None` is left out.
#[derive(Debug, Clone, Default, PartialEq, Serialize)]
pub struct FinishConnectorConsentQuery {
    /// The state from the authorize URL.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub state: Option<String>,
    /// The authorization code from the provider.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub code: Option<String>,
    /// The issuer that the provider sends (RFC 9207).
    #[serde(skip_serializing_if = "Option::is_none")]
    pub iss: Option<String>,
    /// The error code from the provider, for example access_denied.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub error: Option<String>,
}
/// The query string `deleteConnector` takes. A field left `None` is left out.
#[derive(Debug, Clone, Default, PartialEq, Serialize)]
pub struct DeleteConnectorQuery {
    /// If true, the router deletes the connector even if connections or agent config bindings use it. The router also deletes its connections. The bindings do not change. They refer to a connector that does not exist.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub force: Option<bool>,
}
/// The query string `listConnectorEventDestinations` takes. A field left `None` is left out.
#[derive(Debug, Clone, Default, PartialEq, Serialize)]
pub struct ListConnectorEventDestinationsQuery {
    /// The maximum number of event destinations on a page. Defaults to 25.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub limit: Option<i64>,
    /// The next_cursor of the previous page. The response is the first page by default.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub cursor: Option<String>,
}
/// The query string `getConversationCommand` takes. A field left `None` is left out.
#[derive(Debug, Clone, Default, PartialEq, Serialize)]
pub struct GetConversationCommandQuery {
    #[serde(skip_serializing_if = "Option::is_none")]
    pub agent_id: Option<String>,
}
/// The query string `getConversationMessages` takes. A field left `None` is left out.
#[derive(Debug, Clone, Default, PartialEq, Serialize)]
pub struct GetConversationMessagesQuery {
    #[serde(skip_serializing_if = "Option::is_none")]
    pub agent_id: Option<String>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub before: Option<String>,
}
/// The query string `deleteKnowledge` takes. A field left `None` is left out.
#[derive(Debug, Clone, Default, PartialEq, Serialize)]
pub struct DeleteKnowledgeQuery {
    /// The namespace of the knowledge base.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub namespace: Option<String>,
}
/// The query string `listKnowledgeDocuments` takes. A field left `None` is left out.
#[derive(Debug, Clone, Default, PartialEq, Serialize)]
pub struct ListKnowledgeDocumentsQuery {
    /// The namespace of a knowledge base. By default, the list has the documents of all knowledge bases.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub namespace: Option<String>,
}
/// The query string `uploadKnowledgeFile` takes. A field left `None` is left out.
#[derive(Debug, Clone, Default, PartialEq, Serialize)]
pub struct UploadKnowledgeFileQuery {
    /// The knowledge base of the file.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub namespace: Option<String>,
    /// The name of the document. The router stores the passages under this name. Defaults to the filename of the file part. If the file part has no filename, you must set it.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub source: Option<String>,
}
/// The query string `listKnowledgeUrls` takes. A field left `None` is left out.
#[derive(Debug, Clone, Default, PartialEq, Serialize)]
pub struct ListKnowledgeUrlsQuery {
    /// The namespace of a knowledge base. By default, the list has the pages of all knowledge bases.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub namespace: Option<String>,
}
/// The query string `listAgentLogs` takes. A field left `None` is left out.
#[derive(Debug, Clone, Default, PartialEq, Serialize)]
pub struct ListAgentLogsQuery {
    /// The ID of an agent config. The list has only the logs of this agent config.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub config_id: Option<String>,
    /// The ID of a session. The list has only the logs of this session.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub session_id: Option<String>,
    /// The ID of a user. The list has only the logs of this user.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub user_id: Option<String>,
    /// The lowest severity in the list. With info, the list has all logs. With warn, the list has warnings and errors. With error, the list has only errors.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub severity: Option<String>,
    /// The sources of the logs, separated by commas. Available sources: "user", "agent", "tool", "system".
    #[serde(skip_serializing_if = "Option::is_none")]
    pub source: Option<String>,
    /// Text to find in the log messages. The search ignores case.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub q: Option<String>,
    /// The start of the time range. The list has only the logs from this time or later.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub from: Option<String>,
    /// The end of the time range. The list has only the logs from before this time. It must be after from.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub to: Option<String>,
    /// The region of the logs. Each region stores the logs of the sessions that ran in it. Use the value of the X-Shard header or the region of a session. By default, the router uses its own region. If you set session_id, the router uses the region of the session.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub region: Option<String>,
    /// The next_cursor of the previous page.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub cursor: Option<String>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub limit: Option<i64>,
}
/// The query string `getAgentLog` takes. A field left `None` is left out.
#[derive(Debug, Clone, Default, PartialEq, Serialize)]
pub struct GetAgentLogQuery {
    /// The region of the log. Each region stores the logs of the sessions that ran in it. Use the value of the X-Shard header or the region of a session. By default, the router uses its own region.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub region: Option<String>,
}
/// The query string `listCustomModels` takes. A field left `None` is left out.
#[derive(Debug, Clone, Default, PartialEq, Serialize)]
pub struct ListCustomModelsQuery {
    /// The maximum number of models on a page. Defaults to 25.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub limit: Option<i64>,
    /// The `next_cursor` of the previous page. By default, the response has the first page.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub cursor: Option<String>,
}
/// The query string `listProviderKeys` takes. A field left `None` is left out.
#[derive(Debug, Clone, Default, PartialEq, Serialize)]
pub struct ListProviderKeysQuery {
    /// The maximum number of keys on a page. Defaults to 25.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub limit: Option<i64>,
    /// The `next_cursor` of the previous page. By default, the response has the first page.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub cursor: Option<String>,
}
/// The query string `deleteProviderKey` takes. A field left `None` is left out.
#[derive(Debug, Clone, Default, PartialEq, Serialize)]
pub struct DeleteProviderKeyQuery {
    /// The region of the key. Defaults to us.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub region: Option<String>,
}
/// The query string `listScheduledTasks` takes. A field left `None` is left out.
#[derive(Debug, Clone, Default, PartialEq, Serialize)]
pub struct ListScheduledTasksQuery {
    /// The maximum number of items on the page. Defaults to 25.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub limit: Option<i64>,
    /// The next_cursor of the previous page. By default, the response is the first page.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub cursor: Option<String>,
    /// A filter: only the tasks in this state.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub state: Option<String>,
    /// A filter: only the tasks of the agent config with this ID.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub config_id: Option<String>,
    /// A filter: only the tasks that follow up in the session with this ID.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub session_id: Option<String>,
}
/// The query string `listScheduledTaskRuns` takes. A field left `None` is left out.
#[derive(Debug, Clone, Default, PartialEq, Serialize)]
pub struct ListScheduledTaskRunsQuery {
    /// The maximum number of items on the page. Defaults to 25.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub limit: Option<i64>,
    /// The next_cursor of the previous page. By default, the response is the first page.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub cursor: Option<String>,
}
/// The query string `listSessionMemories` takes. A field left `None` is left out.
#[derive(Debug, Clone, Default, PartialEq, Serialize)]
pub struct ListSessionMemoriesQuery {
    /// The maximum number of memories on a page. Defaults to 50. With a cursor, it must be the same as the limit of the previous page.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub limit: Option<i64>,
    /// The next_cursor of the previous page.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub cursor: Option<String>,
}
/// The query string `listResponses` takes. A field left `None` is left out.
#[derive(Debug, Clone, Default, PartialEq, Serialize)]
pub struct ListResponsesQuery {
    /// The maximum number of responses on the page. Defaults to 25.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub limit: Option<i64>,
    /// The next_cursor value of the previous page.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub cursor: Option<String>,
}
/// The query string `listResponseItems` takes. A field left `None` is left out.
#[derive(Debug, Clone, Default, PartialEq, Serialize)]
pub struct ListResponseItemsQuery {
    /// The ID of a response. If you set it, the list has only the items of this response.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub response_id: Option<String>,
    /// The maximum number of items on the page. Defaults to 200.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub limit: Option<i64>,
    /// The next_cursor value of the previous page. Set the same filters as for the previous page.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub cursor: Option<String>,
}
/// The query string `getResponseBranch` takes. A field left `None` is left out.
#[derive(Debug, Clone, Default, PartialEq, Serialize)]
pub struct GetResponseBranchQuery {
    /// The maximum number of messages on the page. Defaults to 100.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub limit: Option<i64>,
    /// The next_cursor value of the previous page.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub cursor: Option<String>,
}
/// The query string `listResponseSiblings` takes. A field left `None` is left out.
#[derive(Debug, Clone, Default, PartialEq, Serialize)]
pub struct ListResponseSiblingsQuery {
    /// The kind of alternatives. With reply, the list has the answers to the question of the response, the response included. With question, the list has the original question and its edits. Defaults to reply.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub of: Option<String>,
    /// The maximum number of alternatives on the page. Defaults to 25.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub limit: Option<i64>,
    /// The next_cursor value of the previous page. Set the same filters as for the previous page.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub cursor: Option<String>,
}
/// The query string `listSimulationRuns` takes. A field left `None` is left out.
#[derive(Debug, Clone, Default, PartialEq, Serialize)]
pub struct ListSimulationRunsQuery {
    /// The ID of a simulation. If you set it, the list has only the runs of this simulation.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub simulation_id: Option<String>,
    /// If you set it, the list has only the runs in this state.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub state: Option<String>,
    /// The maximum number of runs in the list. Defaults to 50.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub limit: Option<i64>,
}
/// The query string `listSkills` takes. A field left `None` is left out.
#[derive(Debug, Clone, Default, PartialEq, Serialize)]
pub struct ListSkillsQuery {
    /// The ID of the agent config whose skills to list. By default, the list has all your skills.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub config_id: Option<String>,
}
/// The query string `listUserMemories` takes. A field left `None` is left out.
#[derive(Debug, Clone, Default, PartialEq, Serialize)]
pub struct ListUserMemoriesQuery {
    /// The maximum number of memories on a page. Defaults to 50. With a cursor, it must be the same as the limit of the previous page.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub limit: Option<i64>,
    /// The next_cursor of the previous page.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub cursor: Option<String>,
}
/// The query string `listLibraryVoices` takes. A field left `None` is left out.
#[derive(Debug, Clone, Default, PartialEq, Serialize)]
pub struct ListLibraryVoicesQuery {
    /// The provider of the voices to list. By default, the router lists the voices of all providers.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub provider: Option<String>,
}
/// The query string `listDataChanges` takes. A field left `None` is left out.
#[derive(Debug, Clone, Default, PartialEq, Serialize)]
pub struct ListDataChangesQuery {
    /// The cursor of the previous page, or the cursor of the export. Defaults to 0.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub after: Option<i64>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub limit: Option<i64>,
}
/// The query string `importData` takes. A field left `None` is left out.
#[derive(Debug, Clone, Default, PartialEq, Serialize)]
pub struct ImportDataQuery {
    /// If true, the router writes the rows of an export over the stored data of the app.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub full: Option<bool>,
}
/// The query string `listActivity` takes. A field left `None` is left out.
#[derive(Debug, Clone, Default, PartialEq, Serialize)]
pub struct ListActivityQuery {
    /// The first UTC day, as YYYY-MM-DD.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub from: Option<String>,
    /// The last UTC day, as YYYY-MM-DD. It must not be before from. The range between from and to must have 400 days or fewer.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub to: Option<String>,
    /// Only the rows of the organization with this ID. If the value is empty, the router does not filter the rows.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub org_id: Option<String>,
    /// Only the rows of the app with this ID. If the value is empty, the router does not filter the rows.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub app_id: Option<String>,
    /// The maximum number of items on the page. Defaults to 500.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub limit: Option<i64>,
    /// The next_cursor of the previous page. Set the same from, to, org_id and app_id as for the previous page.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub cursor: Option<String>,
}
/// The query string `getOrganizationActivity` takes. A field left `None` is left out.
#[derive(Debug, Clone, Default, PartialEq, Serialize)]
pub struct GetOrganizationActivityQuery {
    /// The start of the time range. It must be 90 days ago or later. Defaults to 30 days ago.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub since: Option<String>,
}
/// The query string `getActivePriceList` takes. A field left `None` is left out.
#[derive(Debug, Clone, Default, PartialEq, Serialize)]
pub struct GetActivePriceListQuery {
    /// The time of the list, in RFC 3339. Defaults to now.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub at: Option<String>,
}
/// The query string `listPriceChanges` takes. A field left `None` is left out.
#[derive(Debug, Clone, Default, PartialEq, Serialize)]
pub struct ListPriceChangesQuery {
    /// Only the price changes of this kind. By default, the list has all kinds.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub kind: Option<String>,
    /// The maximum number of price changes on a page. Defaults to 25.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub limit: Option<i64>,
    /// The next_cursor of the previous page. Set the same kind as for the previous page.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub cursor: Option<String>,
}
/// The query string `manageListLimits` takes. A field left `None` is left out.
#[derive(Debug, Clone, Default, PartialEq, Serialize)]
pub struct ManageListLimitsQuery {
    /// Only the limits on this subject. With team, the list has the limits of teams. With category, it has the limits of the other categories.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub subject: Option<String>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub level: Option<String>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub app_id: Option<String>,
    /// Only the limits on this key. The name is api_key_id because api_key in the query is the credential of the caller.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub api_key_id: Option<String>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub user_id: Option<String>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub team: Option<String>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub category: Option<String>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub interval: Option<String>,
    /// The maximum number of limits on a page. Defaults to 50.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub limit: Option<i64>,
    /// The next_cursor of the previous page. Set the same filters as for the previous page.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub cursor: Option<String>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub organization_id: Option<String>,
}
/// The query string `manageListLimitGrants` takes. A field left `None` is left out.
#[derive(Debug, Clone, Default, PartialEq, Serialize)]
pub struct ManageListLimitGrantsQuery {
    #[serde(skip_serializing_if = "Option::is_none")]
    pub subject: Option<String>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub app_id: Option<String>,
    /// Returns only the grants with this api_key.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub api_key_id: Option<String>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub user_id: Option<String>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub team: Option<String>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub category: Option<String>,
    /// Returns only the grants in this state. The list has grants in all states by default.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub state: Option<String>,
    /// The maximum number of grants on a page. Defaults to 50.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub limit: Option<i64>,
    /// The next_cursor of the previous page. Set the same filters as for the previous page.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub cursor: Option<String>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub organization_id: Option<String>,
}
/// The query string `manageGetLimitUsage` takes. A field left `None` is left out.
#[derive(Debug, Clone, Default, PartialEq, Serialize)]
pub struct ManageGetLimitUsageQuery {
    #[serde(skip_serializing_if = "Option::is_none")]
    pub subject: Option<String>,
    /// The ID of the app of each subject, for all subjects except organization, category and team. With one value, it applies to all subjects.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub app_id: Option<String>,
    /// The key of each subject, for subject api_key. The name is api_key_id because api_key in the query is the credential of the caller.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub api_key_id: Option<String>,
    /// The ID of the end user of each subject, for subject user.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub user_id: Option<String>,
    /// The team of each subject, for subject team or app_team.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub team: Option<String>,
    /// The usage category of each subject, for subject category or app_category.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub category: Option<String>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub organization_id: Option<String>,
}
/// The query string `manageListTeams` takes. A field left `None` is left out.
#[derive(Debug, Clone, Default, PartialEq, Serialize)]
pub struct ManageListTeamsQuery {
    /// The ID of an app. If you set it, the list has only the teams with work or limits in this app, with their spend and limits in this app.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub app_id: Option<String>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub organization_id: Option<String>,
}
/// The query string `listUseCasesForReview` takes. A field left `None` is left out.
#[derive(Debug, Clone, Default, PartialEq, Serialize)]
pub struct ListUseCasesForReviewQuery {
    /// The status of the use cases. Defaults to submitted.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub status: Option<String>,
    /// The maximum number of use cases in a page. Defaults to 50.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub limit: Option<i64>,
    /// The next_cursor of the previous page. The status must be the same as in the previous request. By default, the response is the first page.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub cursor: Option<String>,
}
/// The query string `listPhoneNumbers` takes. A field left `None` is left out.
#[derive(Debug, Clone, Default, PartialEq, Serialize)]
pub struct ListPhoneNumbersQuery {
    /// If true, the list also has the released numbers.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub include_released: Option<bool>,
}
/// The query string `searchPhoneNumbers` takes. A field left `None` is left out.
#[derive(Debug, Clone, Default, PartialEq, Serialize)]
pub struct SearchPhoneNumbersQuery {
    #[serde(skip_serializing_if = "Option::is_none")]
    pub limit: Option<i64>,
    /// The vendor to search. By default, the router searches all vendors that have credentials.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub vendor: Option<String>,
    /// The ISO 3166-1 alpha-2 code of the country. Available countries: "US", "CA".
    #[serde(skip_serializing_if = "Option::is_none")]
    pub country: Option<String>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub area_code: Option<String>,
    /// Digits that the number must contain at any position.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub contains: Option<String>,
    /// Digits that the number must start with, after the country calling code.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub prefix: Option<String>,
    /// A city, a region or a rate center.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub locality: Option<String>,
    /// A US state or a Canadian province.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub administrative_area: Option<String>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub number_type: Option<String>,
    /// The capabilities that each number must have. To set more than one, repeat the parameter. Each number always has voice.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub features: Option<String>,
}
/// The query string `listOptOuts` takes. A field left `None` is left out.
#[derive(Debug, Clone, Default, PartialEq, Serialize)]
pub struct ListOptOutsQuery {
    /// The maximum number of opt-outs in a page. Defaults to 50.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub limit: Option<i64>,
    /// The next_cursor of the previous page. By default, the response is the first page.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub cursor: Option<String>,
}
/// The query string `listUseCases` takes. A field left `None` is left out.
#[derive(Debug, Clone, Default, PartialEq, Serialize)]
pub struct ListUseCasesQuery {
    /// The maximum number of use cases in a page. Defaults to 50.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub limit: Option<i64>,
    /// The next_cursor of the previous page. By default, the response is the first page.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub cursor: Option<String>,
}
/// The query string `listUseCaseReviews` takes. A field left `None` is left out.
#[derive(Debug, Clone, Default, PartialEq, Serialize)]
pub struct ListUseCaseReviewsQuery {
    /// The maximum number of status changes in a page. Defaults to 50.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub limit: Option<i64>,
    /// The next_cursor of the previous page. By default, the response is the first page.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub cursor: Option<String>,
}
/// The query string `listUserPolicies` takes. A field left `None` is left out.
#[derive(Debug, Clone, Default, PartialEq, Serialize)]
pub struct ListUserPoliciesQuery {
    /// The maximum number of users on a page. Defaults to 100.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub limit: Option<i64>,
    /// The next_cursor of the previous page.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub cursor: Option<String>,
}
/// The query string `getPrices` takes. A field left `None` is left out.
#[derive(Debug, Clone, Default, PartialEq, Serialize)]
pub struct GetPricesQuery {
    /// Only the items of this modality, for example llm, stt, tts, sms or phone.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub modality: Option<String>,
    /// Only the items of this region, for example us or eu.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub region: Option<String>,
}
/// The query string `listLimits` takes. A field left `None` is left out.
#[derive(Debug, Clone, Default, PartialEq, Serialize)]
pub struct ListLimitsQuery {
    /// Only the limits on this subject. With team, the list has the limits of teams. With category, it has the limits of the other categories.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub subject: Option<String>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub level: Option<String>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub app_id: Option<String>,
    /// Only the limits on this key. The name is api_key_id because api_key in the query is the credential of the caller.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub api_key_id: Option<String>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub user_id: Option<String>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub team: Option<String>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub category: Option<String>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub interval: Option<String>,
    /// The maximum number of limits on a page. Defaults to 50.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub limit: Option<i64>,
    /// The next_cursor of the previous page. Set the same filters as for the previous page.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub cursor: Option<String>,
}
/// The query string `listLimitGrants` takes. A field left `None` is left out.
#[derive(Debug, Clone, Default, PartialEq, Serialize)]
pub struct ListLimitGrantsQuery {
    #[serde(skip_serializing_if = "Option::is_none")]
    pub subject: Option<String>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub app_id: Option<String>,
    /// Returns only the grants with this api_key.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub api_key_id: Option<String>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub user_id: Option<String>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub team: Option<String>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub category: Option<String>,
    /// Returns only the grants in this state. The list has grants in all states by default.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub state: Option<String>,
    /// The maximum number of grants on a page. Defaults to 50.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub limit: Option<i64>,
    /// The next_cursor of the previous page. Set the same filters as for the previous page.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub cursor: Option<String>,
}
/// The query string `getLimitUsage` takes. A field left `None` is left out.
#[derive(Debug, Clone, Default, PartialEq, Serialize)]
pub struct GetLimitUsageQuery {
    #[serde(skip_serializing_if = "Option::is_none")]
    pub subject: Option<String>,
    /// The ID of the app of each subject, for all subjects except organization, category and team. With one value, it applies to all subjects.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub app_id: Option<String>,
    /// The key of each subject, for subject api_key. The name is api_key_id because api_key in the query is the credential of the caller.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub api_key_id: Option<String>,
    /// The ID of the end user of each subject, for subject user.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub user_id: Option<String>,
    /// The team of each subject, for subject team or app_team.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub team: Option<String>,
    /// The usage category of each subject, for subject category or app_category.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub category: Option<String>,
}
/// The query string `getActivity` takes. A field left `None` is left out.
#[derive(Debug, Clone, Default, PartialEq, Serialize)]
pub struct GetActivityQuery {
    #[serde(skip_serializing_if = "Option::is_none")]
    pub granularity: Option<String>,
    /// The start of the window. The window includes this time.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub from: Option<String>,
    /// The end of the window. The window does not include this time.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub to: Option<String>,
}
/// The query string `getAgentStats` takes. A field left `None` is left out.
#[derive(Debug, Clone, Default, PartialEq, Serialize)]
pub struct GetAgentStatsQuery {
    /// The start of the window. The window includes this time.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub from: Option<String>,
    /// The end of the window. The window does not include this time.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub to: Option<String>,
    /// The ID of an agent config. Only its sessions count. By default, the sessions of all agents count.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub agent: Option<String>,
}
/// The query string `getSpend` takes. A field left `None` is left out.
#[derive(Debug, Clone, Default, PartialEq, Serialize)]
pub struct GetSpendQuery {
    /// The grouping of the spend: "modality", "who:app", "who:origin", "who:user", "who:team", "who:category" or a cost label key.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub group_by: Option<String>,
    /// The number of values that have their own series.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub limit: Option<i64>,
    /// The apps that the result covers. With app, the result covers only the calling app. With organization, it covers all apps of the organization of the calling app. Defaults to app.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub scope: Option<String>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub granularity: Option<String>,
    /// The start of the window. The window includes this time.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub from: Option<String>,
    /// The end of the window. The window does not include this time. With granularity hourly, the window must be 31 days or shorter. With daily, it must be 400 days or shorter. The part of the window after now does not count toward this limit. If from or to is not at the start of a bucket, the response can include all of that bucket.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub to: Option<String>,
    /// Cost labels, each in the format key:value. Only requests with all these labels count. Repeat the parameter for each label.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub tag: Option<String>,
    /// An origin: a public API key, or the source of work that no key started, for example hook:chat. Only usage of this origin counts.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub origin: Option<String>,
    /// The ID of an end user of the app. Only usage of this user counts.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub user_id: Option<String>,
    /// The team. The team claim of the user tokens sets it. Only usage of this team counts.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub team: Option<String>,
    /// The usage categories that the tokens set. Only usage with all these categories counts. Repeat the parameter for each category.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub category: Option<String>,
}
/// The query string `getTagKeys` takes. A field left `None` is left out.
#[derive(Debug, Clone, Default, PartialEq, Serialize)]
pub struct GetTagKeysQuery {
    /// The start of the window. The window includes this time.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub from: Option<String>,
    /// The end of the window. The window does not include this time.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub to: Option<String>,
    /// Cost labels, each in the format key:value. Only requests with all these labels count. Repeat the parameter for each label.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub tag: Option<String>,
}
/// The query string `listTeams` takes. A field left `None` is left out.
#[derive(Debug, Clone, Default, PartialEq, Serialize)]
pub struct ListTeamsQuery {
    /// The ID of an app. If you set it, the list has only the teams with work or limits in this app, with their spend and limits in this app.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub app_id: Option<String>,
}
/// The query string `getTurnStats` takes. A field left `None` is left out.
#[derive(Debug, Clone, Default, PartialEq, Serialize)]
pub struct GetTurnStatsQuery {
    /// The ID of an agent. Only its turns count. By default, the turns of all agents count.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub agent_id: Option<String>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub granularity: Option<String>,
    /// The start of the window. The window includes this time.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub from: Option<String>,
    /// The end of the window. The window does not include this time. With granularity hourly, the window must be 31 days or shorter. With daily, it must be 400 days or shorter. The part of the window after now does not count toward this limit. If from or to is not at the start of a bucket, the response can include all of that bucket.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub to: Option<String>,
}
/// The query string `listUsageEvents` takes. A field left `None` is left out.
#[derive(Debug, Clone, Default, PartialEq, Serialize)]
pub struct ListUsageEventsQuery {
    /// The scope of the events. With app, the list has the events of the calling app. With organization, it has the events of all apps of the organization. Defaults to app.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub scope: Option<String>,
    /// The ID of an app. With scope=organization, the list has only the events of this app. With scope=app, it must be the ID of the calling app.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub app_id: Option<String>,
    /// The start of the time range, inclusive.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub from: Option<String>,
    /// The end of the time range, exclusive. It must be after from.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub to: Option<String>,
    /// Only the events of this type of work, for example llm or runtime.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub meter: Option<String>,
    /// Only the events of this origin: a public API key, or an origin such as hook:chat for work that no key started.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub origin: Option<String>,
    /// Only the events of this end user of the app. With scope=organization, you must also set app_id.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub user_id: Option<String>,
    /// Only the events of this team, from the team claim of the user tokens. You cannot set both team and category.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub team: Option<String>,
    /// Only the events with this usage category, from the user tokens. You cannot set both team and category.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub category: Option<String>,
    /// The maximum number of events on a page.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub limit: Option<i64>,
    /// The next_cursor of the previous page. Set the same filters as for the previous page.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub cursor: Option<String>,
}
/// The query string `resolveTarget` takes. A field left `None` is left out.
#[derive(Debug, Clone, Default, PartialEq, Serialize)]
pub struct ResolveTargetQuery {
    /// The languages that each candidate must support. It applies to a capability shortcut. Repeat the parameter for each language.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub language: Option<String>,
}
/// The query string `getStats` takes. A field left `None` is left out.
#[derive(Debug, Clone, Default, PartialEq, Serialize)]
pub struct GetStatsQuery {
    #[serde(skip_serializing_if = "Option::is_none")]
    pub granularity: Option<String>,
    /// The start of the window. The window includes this time.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub from: Option<String>,
    /// The end of the window. The window does not include this time. With granularity hourly, the window must be 31 days or shorter. With daily, it must be 400 days or shorter. The part of the window after now does not count toward this limit. If from or to is not at the start of a bucket, the response can include all of that bucket.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub to: Option<String>,
    /// Cost labels, each in the format key:value. Only requests with all these labels count. Repeat the parameter for each label.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub tag: Option<String>,
}
/// The query string `getTagStats` takes. A field left `None` is left out.
#[derive(Debug, Clone, Default, PartialEq, Serialize)]
pub struct GetTagStatsQuery {
    /// The cost label key to group by.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub key: Option<String>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub granularity: Option<String>,
    /// The start of the window. The window includes this time.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub from: Option<String>,
    /// The end of the window. The window does not include this time. With granularity hourly, the window must be 31 days or shorter. With daily, it must be 400 days or shorter. The part of the window after now does not count toward this limit. If from or to is not at the start of a bucket, the response can include all of that bucket.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub to: Option<String>,
}
