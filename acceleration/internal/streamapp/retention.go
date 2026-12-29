package streamapp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	getstream "github.com/GetStream/getstream-go/v5"
	"github.com/golang-jwt/jwt/v5"
)

// RetentionPolicyInactiveChannelsByType is Stream Chat's per-channel-type inactive-channel
// retention policy name.
const RetentionPolicyInactiveChannelsByType = "inactive-channels-by-type"

const (
	chatRetentionPath       = "/api/v2/chat/retention_policy"
	chatRetentionDeletePath = "/api/v2/chat/retention_policy/delete"
	chatRetentionTimeout    = 10 * time.Second
	minChatRetentionHours   = 24
)

type chatRetentionGetResponse struct {
	ChannelTypeRules []struct {
		ChannelType string `json:"channel_type"`
		MaxAgeHours int    `json:"max_age_hours"`
	} `json:"channel_type_rules"`
}

type chatRetentionSetRequest struct {
	Policy           string `json:"policy"`
	ChannelType      string `json:"channel_type"`
	MaxAgeHours      int    `json:"max_age_hours"`
	SkipNotification bool   `json:"skip_notification,omitempty"`
}

type chatRetentionDeleteRequest struct {
	Policy      string `json:"policy"`
	ChannelType string `json:"channel_type"`
}

// GetAgentRetentionRule reads the current inactive-channels-by-type rule for channel type
// "agent" from the Stream Chat app bound to this client.
func (c *Clients) GetAgentRetentionRule(ctx context.Context, bound Bound) (maxAgeHours int, exists bool, err error) {
	body, err := c.doChatRetentionRequest(ctx, bound, http.MethodGet, chatRetentionPath, nil)
	if err != nil {
		return 0, false, err
	}
	var parsed chatRetentionGetResponse
	if err := json.Unmarshal(body, &parsed); err != nil {
		return 0, false, fmt.Errorf("streamapp: decode chat retention policy: %w", err)
	}
	for _, rule := range parsed.ChannelTypeRules {
		if rule.ChannelType == AgentChannelType {
			return rule.MaxAgeHours, true, nil
		}
	}
	return 0, false, nil
}

// SetAgentRetentionRule upserts Stream Chat's inactive-channels-by-type rule for channel type
// "agent". Setting skipNotification suppresses the org-admin warning email on initial automated
// default provisioning.
func (c *Clients) SetAgentRetentionRule(ctx context.Context, bound Bound, maxAgeHours int, skipNotification bool) error {
	if maxAgeHours < minChatRetentionHours {
		maxAgeHours = minChatRetentionHours
	}
	payload := chatRetentionSetRequest{
		Policy:           RetentionPolicyInactiveChannelsByType,
		ChannelType:      AgentChannelType,
		MaxAgeHours:      maxAgeHours,
		SkipNotification: skipNotification,
	}
	_, err := c.doChatRetentionRequest(ctx, bound, http.MethodPost, chatRetentionPath, payload)
	return err
}

// DeleteAgentRetentionRule removes Stream Chat's inactive-channels-by-type rule for channel type
// "agent".
func (c *Clients) DeleteAgentRetentionRule(ctx context.Context, bound Bound) error {
	payload := chatRetentionDeleteRequest{
		Policy:      RetentionPolicyInactiveChannelsByType,
		ChannelType: AgentChannelType,
	}
	_, err := c.doChatRetentionRequest(ctx, bound, http.MethodPost, chatRetentionDeletePath, payload)
	return err
}

// SyncAgentRetention brings Stream Chat's inactive-channels-by-type rule for channel type
// "agent" into agreement with the app's effective conversation_retention setting.
//
// When enabled is true and no "agent" rule exists yet, skipNotification is sent as true so
// initial automated default provisioning and pre-GA backfill do not send spurious admin warning
// emails. When an existing rule's max_age_hours changes or when a rule is deleted, notifications
// are kept enabled.
func (c *Clients) SyncAgentRetention(ctx context.Context, bound Bound, window time.Duration, enabled bool) (changed bool, err error) {
	currentHours, exists, err := c.GetAgentRetentionRule(ctx, bound)
	if err != nil {
		return false, err
	}
	if !enabled {
		if !exists {
			return false, nil
		}
		if err := c.DeleteAgentRetentionRule(ctx, bound); err != nil {
			return false, err
		}
		return true, nil
	}
	wantHours := int(window / time.Hour)
	if wantHours < minChatRetentionHours {
		wantHours = minChatRetentionHours
	}
	if exists && currentHours == wantHours {
		return false, nil
	}
	skipNotification := !exists
	if err := c.SetAgentRetentionRule(ctx, bound, wantHours, skipNotification); err != nil {
		return false, err
	}
	return true, nil
}

func (c *Clients) doChatRetentionRequest(ctx context.Context, bound Bound, method, path string, body any) ([]byte, error) {
	reqCtx, cancel := context.WithTimeout(ctx, chatRetentionTimeout)
	defer cancel()

	baseURL := strings.TrimRight(bound.Identity.BaseURL, "/")
	if baseURL == "" {
		baseURL = strings.TrimRight(getstream.DefaultBaseURL, "/")
	}
	endpoint, err := url.Parse(baseURL + path)
	if err != nil {
		return nil, fmt.Errorf("streamapp: build chat retention URL: %w", err)
	}
	q := endpoint.Query()
	q.Set("api_key", bound.Identity.APIKey)
	endpoint.RawQuery = q.Encode()

	var reader io.Reader
	var encoded []byte
	if body != nil {
		encoded, err = json.Marshal(body)
		if err != nil {
			return nil, fmt.Errorf("streamapp: marshal chat retention request: %w", err)
		}
		reader = bytes.NewReader(encoded)
	}
	req, err := http.NewRequestWithContext(reqCtx, method, endpoint.String(), reader)
	if err != nil {
		return nil, fmt.Errorf("streamapp: new chat retention request: %w", err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
		req.GetBody = func() (io.ReadCloser, error) {
			return io.NopCloser(bytes.NewReader(encoded)), nil
		}
	}
	req.Header.Set("stream-auth-type", "jwt")

	httpClient := c.http
	switch {
	case !bound.Identity.Secret.Empty():
		token, err := jwt.NewWithClaims(jwt.SigningMethodHS256, jwt.MapClaims{
			"server": true,
			"exp":    c.now().Add(5 * time.Minute).Unix(),
		}).SignedString([]byte(bound.Identity.Secret.Reveal()))
		if err != nil {
			return nil, fmt.Errorf("streamapp: sign server jwt: %w", err)
		}
		req.Header.Set("Authorization", token)
	case !bound.Identity.Token.Empty():
		httpClient = c.withToken(bound.Identity)
	default:
		return nil, errors.New("streamapp: no Stream Chat credential available for retention sync")
	}

	resp, err := httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("streamapp: chat retention %s %s: %w", method, path, err)
	}
	defer resp.Body.Close()
	respBody, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, fmt.Errorf("streamapp: read chat retention response: %w", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("streamapp: chat retention %s %s failed with status %d: %s",
			method, path, resp.StatusCode, strings.TrimSpace(string(respBody)))
	}
	return respBody, nil
}
