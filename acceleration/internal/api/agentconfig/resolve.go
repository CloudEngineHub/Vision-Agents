// Package agentconfig finds the agent config a request names and reads the fields of one.
package agentconfig

import (
	"context"
	"errors"
	"fmt"

	"github.com/GetStream/Vision-Agents/acceleration/internal/api/apierr"
	"github.com/GetStream/Vision-Agents/acceleration/internal/api/reqctx"
	"github.com/GetStream/Vision-Agents/acceleration/internal/api/schema"
	"github.com/GetStream/Vision-Agents/acceleration/internal/api/userteams"
	"github.com/GetStream/Vision-Agents/acceleration/internal/quote"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
)

// Resolve finds the config of appID that the caller named by id or by name, and nil when they named none.
//
// userTeams says which configs the caller's teams let them open. It is asked before any config is looked up, so a
// caller whose teams could not be read gets the same answer whether the config exists or not.
//
// A name is the one a person actually knows the agent by, so it is worth supporting even
// though it costs a lookup. Both at once is refused rather than picking one: there is no
// sensible answer when they disagree, and quietly preferring the id would leave a caller
// wondering why the name they wrote had no effect.
func Resolve(
	ctx context.Context, st *store.Store, userTeams *userteams.Resolver, appID string, configID, name *string,
) (*store.AgentConfig, error) {
	id, named := schema.Value(configID), schema.Value(name)
	switch {
	case id == "" && named == "":
		return nil, nil
	case id != "" && named != "":
		return nil, apierr.InvalidRequest("config_id and agent are both set: set only one of them")
	case st == nil:
		return nil, apierr.ErrNoConfigs
	}

	teams, err := TeamsAnswer(userTeams.For(ctx, appID, reqctx.CallerFrom(ctx), reqctx.ServerSideFrom(ctx)))
	if err != nil {
		return nil, err
	}
	if id != "" {
		found, err := st.AgentConfigs.Get(ctx, appID, id)
		if err != nil {
			return nil, apierr.UnknownOr(err, store.ErrNoAgentConfig, apierr.AgentConfigNotFound(quote.Value(id)))
		}
		if teams.Refuses(ctx, found) {
			return nil, apierr.AgentConfigNotFound(quote.Value(id))
		}
		return &found, nil
	}

	found, err := st.AgentConfigs.GetByName(ctx, appID, named)
	if errors.Is(err, store.ErrNoAgentConfig) {
		// Refused rather than started unconfigured. A typo in a name would otherwise get a
		// working session with default instructions, which is far harder to notice than an
		// error: the agent answers, just not as the agent that was asked for.
		return nil, unknownName(named)
	}
	if err != nil {
		return nil, err
	}
	if teams.Refuses(ctx, found) {
		return nil, unknownName(named)
	}
	return &found, nil
}

func unknownName(name string) apierr.APIError {
	return apierr.NotFound(fmt.Sprintf("the agent config with the name %q does not exist", quote.Value(name)))
}

// TeamsAnswer turns ErrUnreadable into the API's own error, because any other error would reach
// the caller as a 500.
func TeamsAnswer(teams userteams.Scope, err error) (userteams.Scope, error) {
	if errors.Is(err, userteams.ErrUnreadable) {
		return userteams.Scope{}, apierr.ErrTeamsUnreadable
	}
	return teams, err
}
