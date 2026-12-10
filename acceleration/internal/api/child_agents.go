package api

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"

	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/sensitive"
	"github.com/GetStream/Vision-Agents/acceleration/internal/quote"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
	"github.com/danielgtaylor/huma/v2"
)

// childToolName is what a model provider takes as a tool's name.
var childToolName = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,64}$`)

// ChildAgent is the ChildAgent schema.
type ChildAgent struct {
	Config        string  `json:"config" minLength:"1" doc:"The agent config that gets the work, by name or ID. It must be a text agent of the same app. The router stores its name."`
	Tool          string  `json:"tool" pattern:"^[a-zA-Z0-9_-]{1,64}$" patternDescription:"1 to 64 letters, digits, underscores or hyphens" doc:"The tool name that the model uses to call the agent. The tool names in agents must be unique."`
	Description   *string `json:"description,omitempty" doc:"The description of the agent for the model. The model uses it to decide when to call the agent."`
	TimeoutMs     *int    `json:"timeout_ms,omitempty" minimum:"1000" maximum:"600000" doc:"The maximum duration of one call, in milliseconds. Defaults to 120000. A call cannot continue after the end of the run that made it. If the call times out or the agent fails, the model gets a failed tool call and the run continues."`
	MaxToolRounds *int    `json:"max_tool_rounds,omitempty" doc:"The maximum number of tool rounds after the agent gets its input. After them, the agent gets no tools and must answer. All tool calls of one reply are one round. Defaults to 8. The value 0 means 8. With a negative value, the agent always gets tools."`
}

// toStoreChildAgents is agents as stored: nil when there are none.
func toStoreChildAgents(sent *[]ChildAgent) []store.ChildAgent {
	if sent == nil || len(*sent) == 0 {
		return nil
	}
	stored := make([]store.ChildAgent, 0, len(*sent))
	for _, child := range *sent {
		stored = append(stored, store.ChildAgent{
			Config: child.Config, Tool: child.Tool, Description: value(child.Description), TimeoutMs: value(child.TimeoutMs),
			MaxToolRounds: value(child.MaxToolRounds),
		})
	}
	return stored
}

// renderedChildAgents is agents for the wire: absent when there are none.
func renderedChildAgents(stored []store.ChildAgent) *[]ChildAgent {
	if len(stored) == 0 {
		return nil
	}
	rendered := make([]ChildAgent, 0, len(stored))
	for _, child := range stored {
		one := ChildAgent{Config: child.Config, Tool: child.Tool, Description: optional(child.Description)}
		if child.TimeoutMs > 0 {
			timeout := child.TimeoutMs
			one.TimeoutMs = &timeout
		}
		if child.MaxToolRounds != 0 {
			rounds := child.MaxToolRounds
			one.MaxToolRounds = &rounds
		}
		rendered = append(rendered, one)
	}
	return &rendered
}

// childAgentsComplaint refuses agents a config may not hand work to, and names each by the
// config's name as it is stored. Children are one level deep: a parent is a text agent, and a
// child is another of the app's text agents with no agents of its own. That is held from both
// sides, so an agent another one calls can neither gain agents nor stop being a text agent.
// existing is the config before this save, nil for a new one. A list the save leaves as it was
// is not asked about again, as llmFallbacksComplaint leaves a list. Every save, whatever it
// changes, is also held to the sensitive-connector rule over each set of agents the config is
// part of (sensitiveGraphComplaint).
func (s *Server) childAgentsComplaint(ctx context.Context, customerID string, config *store.AgentConfig, existing *store.AgentConfig) (string, bool, error) {
	var was []store.ChildAgent
	wasText := false
	if existing != nil {
		was, wasText = existing.Agents, existing.Mode == store.AgentModeText
	}
	if len(config.Agents) > 0 && config.Mode != store.AgentModeText {
		return "only a text agent can have agents: set mode to text", false, nil
	}
	if !slices.Equal(config.Agents, was) {
		tools := map[string]bool{}
		for i, child := range config.Agents {
			if !childToolName.MatchString(child.Tool) {
				return fmt.Sprintf("agents[%d].tool must have 1 to 64 characters: letters, digits, underscores or hyphens", i), false, nil
			}
			if tools[child.Tool] {
				return fmt.Sprintf("the tool names in agents must be unique: %q occurs more than once", child.Tool), false, nil
			}
			tools[child.Tool] = true
			found, exists, err := s.childConfig(ctx, customerID, child.Config)
			switch {
			case err != nil:
				return "", false, err
			case !exists:
				return fmt.Sprintf("the agent config %q in agents[%d] does not exist", quote.Value(child.Config), i), false, nil
			case found.ID == config.ID || found.Name == config.Name:
				return fmt.Sprintf("agents[%d] must not be this agent config", i), false, nil
			case found.Mode != store.AgentModeText:
				return fmt.Sprintf("the agent config %q in agents[%d] must be a text agent", found.Name, i), false, nil
			case len(found.Agents) > 0:
				return fmt.Sprintf("the agent config %q in agents[%d] has agents: a child agent cannot have agents", found.Name, i), false, nil
			}
			config.Agents[i].Config = found.Name
		}
	}
	if existing != nil && existing.Name != config.Name {
		if parent, err := s.findParentAgent(ctx, customerID, existing.Name, config.ID); err != nil {
			return "", false, err
		} else if parent != "" {
			return fmt.Sprintf("this agent config is in the agents of the agent config %q: remove it from agents first, then change the name", parent), false, nil
		}
	}
	// Every save reads the configs that call it by the name it is about to have: it runs as
	// their child, beside their other children.
	parents, err := s.store.AgentConfigs.Calling(ctx, customerID, config.Name, config.ID)
	if err != nil {
		return "", false, err
	}
	if len(parents) > 0 {
		parent := parents[0].Name
		switch {
		case len(config.Agents) > 0:
			return fmt.Sprintf("this agent config is in the agents of the agent config %q: a child agent cannot have agents", parent), false, nil
		case wasText && config.Mode != store.AgentModeText:
			return fmt.Sprintf("this agent config is in the agents of the agent config %q: a child agent must be a text agent", parent), false, nil
		}
	}
	return s.sensitiveGraphComplaint(ctx, customerID, *config, parents)
}

// sensitiveGraphComplaint is sensitive.GraphComplaint over each set of agents the config is
// about to be part of: itself with its children, and each of parents with all of its children.
// The config is weighed as it is about to be stored, each other one as stored, so a save that
// leaves the agents as they were still refuses a set that breaks the rule.
func (s *Server) sensitiveGraphComplaint(ctx context.Context, customerID string, config store.AgentConfig, parents []store.AgentConfig) (string, bool, error) {
	if len(config.Agents) > 0 {
		parents = append([]store.AgentConfig{config}, parents...)
	}
	for _, parent := range parents {
		configs := []store.AgentConfig{parent}
		for _, child := range parent.Agents {
			if child.Config == config.Name {
				configs = append(configs, config)
				continue
			}
			found, err := s.store.AgentConfigs.GetByName(ctx, customerID, child.Config)
			// A child deleted since runs nothing (childRunner.Run).
			if errors.Is(err, store.ErrNoAgentConfig) {
				continue
			}
			if err != nil {
				return "", false, err
			}
			configs = append(configs, found)
		}
		if message, ok, err := sensitive.GraphComplaint(ctx, s.store.ConnectorDefinitions, customerID, configs); err != nil || !ok {
			if !ok {
				message += ": the router checks the other agents in agents as they are stored, so change them first"
			}
			return message, ok, err
		}
	}
	return "", true, nil
}

// childConfig is the app's config named, by name or else by id, that the caller may see.
// Only a config that is not there, or that the caller's teams keep from it, is not found;
// a failure to read is returned.
func (s *Server) childConfig(ctx context.Context, customerID, named string) (store.AgentConfig, bool, error) {
	teams, err := s.teamsGateFor(ctx, customerID)
	if err != nil {
		return store.AgentConfig{}, false, err
	}
	found, err := s.store.AgentConfigs.GetByName(ctx, customerID, named)
	if err != nil && !errors.Is(err, store.ErrNoAgentConfig) {
		return store.AgentConfig{}, false, err
	}
	if err != nil {
		found, err = s.store.AgentConfigs.Get(ctx, customerID, named)
		if errors.Is(err, store.ErrNoAgentConfig) {
			return store.AgentConfig{}, false, nil
		}
		if err != nil {
			return store.AgentConfig{}, false, err
		}
	}
	return found, !teams.Refuses(ctx, found), nil
}

// findParentAgent is the name of a config of the app, other than self, that hands work to the
// config called name, and empty when none does.
func (s *Server) findParentAgent(ctx context.Context, customerID, name, self string) (string, error) {
	parents, err := s.store.AgentConfigs.Calling(ctx, customerID, name, self)
	if err != nil || len(parents) == 0 {
		return "", err
	}
	return parents[0].Name, nil
}

func (*ChildAgent) TransformSchema(_ huma.Registry, schema *huma.Schema) *huma.Schema {
	schema.Description = "A text agent of the same app that a text agent can give work to. Its model gets it as a tool."
	return schema
}
