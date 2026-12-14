package providers_test

import (
	"io/fs"
	"maps"
	"path"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/suite"

	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/core"
	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/providers"
)

// OwnersSuite reads who may own a connection of each built-in.
type OwnersSuite struct {
	suite.Suite
}

func TestOwnersSuite(t *testing.T) {
	suite.Run(t, new(OwnersSuite))
}

// builtInIDs are the ids of every manifest file in providers.
func (s *OwnersSuite) builtInIDs() []string {
	files, err := fs.Glob(providers.FS, "*.yaml")
	s.Require().NoError(err)
	ids := make([]string, 0, len(files))
	for _, file := range files {
		ids = append(ids, strings.TrimSuffix(path.Base(file), ".yaml"))
	}
	return ids
}

// Each built-in names the owners it takes here, so a new one gets them by a choice someone wrote
// down. A slack token is one person's, and a channel delivers messages only to an app connection.
func (s *OwnersSuite) TestEachBuiltInTakesTheOwnersItsConnectionsWorkWith() {
	both := []string{"app", "user"}
	owners := map[string][]string{
		"bigquery":        both,
		"calcom":          both,
		"calendly":        both,
		"github":          both,
		"gmail":           both,
		"gong":            both,
		"google_calendar": both,
		"google_docs":     both,
		"google_drive":    both,
		"hubspot":         both,
		"instacart":       both,
		"linear":          both,
		"linear_app":      both,
		"linq":            {"app"},
		"metabase":        both,
		"notion":          both,
		"salesforce":      both,
		"sentry":          both,
		"shopify":         both,
		"slack":           {"user"},
		"slack_bot":       {"app"},
		"telnyx":          {"app"},
		"whatsapp":        {"app"},
	}
	ids := s.builtInIDs()

	s.ElementsMatch(ids, slices.Collect(maps.Keys(owners)), "a built-in file without a row here, or a row without a file")
	for _, id := range ids {
		s.Equal(owners[id], builtInManifest(s.T(), id).AllowedOwners(), id)
	}
}

// A channel delivers messages only to an app connection, so every channel built-in lists only app.
// Leaving the line out would let a user connection be made that never gets a message.
func (s *OwnersSuite) TestEveryChannelBuiltInListsOnlyTheApp() {
	channels := 0
	for _, id := range s.builtInIDs() {
		manifest := builtInManifest(s.T(), id)
		if !manifest.IsChannel() {
			continue
		}
		channels++
		s.Equal([]string{core.OwnerApp}, manifest.Owners, id)
	}
	s.GreaterOrEqual(channels, 4, "slack_bot, telnyx, whatsapp and linq are channel built-ins")
}
