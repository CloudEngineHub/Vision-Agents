package store

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/uptrace/bun/dialect/pgdialect"

	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/core"
)

func TestConnectorToolPinValidate(t *testing.T) {
	valid := func() ConnectorToolPin {
		return ConnectorToolPin{ConnectionID: "connection", ToolName: "create_issue", SchemaDigest: "d1"}
	}
	pin := valid()
	require.NoError(t, pin.Validate())

	for field, broken := range map[string]func(*ConnectorToolPin){
		"connection_id": func(p *ConnectorToolPin) { p.ConnectionID = "" },
		"tool_name":     func(p *ConnectorToolPin) { p.ToolName = "" },
		"schema_digest": func(p *ConnectorToolPin) { p.SchemaDigest = "" },
	} {
		pin := valid()
		broken(&pin)
		var invalid *ValidationError
		require.True(t, errors.As(pin.Validate(), &invalid), field)
		require.Equal(t, field, invalid.Field)
	}
}

var pinnedDefinition = PinnedDefinition{SchemaDigest: "d1", Description: "Searches the issues."}

func TestAPinKeepsTheDefinitionOfItsOwnDigest(t *testing.T) {
	kept, found := ConnectorToolPin{SchemaDigest: "d1", Definition: &pinnedDefinition}.KeptDefinition()
	require.True(t, found)
	require.Equal(t, pinnedDefinition, kept)
}

func TestAPinWhoseDigestMovedWithoutItsDefinitionKeepsNoDefinition(t *testing.T) {
	_, found := ConnectorToolPin{SchemaDigest: "d2", Definition: &pinnedDefinition}.KeptDefinition()
	require.False(t, found, "a router of the release before moved the digest without the definition")
}

func TestAPinWithNoDefinitionKeepsNoDefinition(t *testing.T) {
	_, found := ConnectorToolPin{SchemaDigest: "d1"}.KeptDefinition()
	require.False(t, found, "a pin from before pins kept definitions")
}

func TestTakenToolsTakesEachChangedToolAtTheVersionListedNow(t *testing.T) {
	specs := []core.ToolSpec{{Name: "a", Description: "A, edited.", SchemaDigest: "a2"}, {Name: "b", Description: "B, edited.", SchemaDigest: "b2"},
		{Name: "c", SchemaDigest: "c1"}}
	pins := map[string]ConnectorToolPin{"a": {SchemaDigest: "a1"}, "b": {SchemaDigest: "b1"}, "c": {SchemaDigest: "c1"}}

	taken := TakenTools([]string{"c", "a", "b"}, specs, pins)

	require.Equal(t, []ApprovedTool{
		{Name: "a", SchemaDigest: "a2", PreviousSchemaDigest: "a1", Description: "A, edited."},
		{Name: "b", SchemaDigest: "b2", PreviousSchemaDigest: "b1", Description: "B, edited."}}, taken)
}

func TestTakenToolsTakesAToolListedTwiceAtItsLastCopy(t *testing.T) {
	pins := map[string]ConnectorToolPin{"a": {SchemaDigest: "a1"}}
	atThePin, edited := core.ToolSpec{Name: "a", SchemaDigest: "a1"}, core.ToolSpec{Name: "a", SchemaDigest: "a2"}

	require.Equal(t, []ApprovedTool{{Name: "a", SchemaDigest: "a2", PreviousSchemaDigest: "a1"}},
		TakenTools([]string{"a"}, []core.ToolSpec{atThePin, edited}, pins))
	require.Empty(t, TakenTools([]string{"a"}, []core.ToolSpec{edited, atThePin}, pins))
}

func TestTakenToolsTakesAToolNamedTwiceOnce(t *testing.T) {
	pins := map[string]ConnectorToolPin{"a": {SchemaDigest: "a1"}}
	names := []string{"a", "a"}

	taken := TakenTools(names, []core.ToolSpec{{Name: "a", SchemaDigest: "a2"}}, pins)

	require.Len(t, taken, 1)
	require.Equal(t, []string{"a", "a"}, names, "the caller's names stay as they are")
}

func TestTakenToolsTakesAToolNamedAgainLaterOnce(t *testing.T) {
	specs := []core.ToolSpec{{Name: "a", SchemaDigest: "a2"}, {Name: "b", SchemaDigest: "b2"}, {Name: "c", SchemaDigest: "c2"}}
	pins := map[string]ConnectorToolPin{"a": {SchemaDigest: "a1"}, "b": {SchemaDigest: "b1"}, "c": {SchemaDigest: "c1"}}
	names := []string{"a", "b", "a", "c", "b"}

	taken := TakenTools(names, specs, pins)

	require.Equal(t, []ApprovedTool{{Name: "a", SchemaDigest: "a2", PreviousSchemaDigest: "a1"},
		{Name: "b", SchemaDigest: "b2", PreviousSchemaDigest: "b1"}, {Name: "c", SchemaDigest: "c2", PreviousSchemaDigest: "c1"}}, taken)
	require.Equal(t, []string{"a", "b", "a", "c", "b"}, names, "the caller's names stay as they are")
}

func TestTakenToolsLeavesAToolThatIsNotListedOrNotPinned(t *testing.T) {
	specs := []core.ToolSpec{{Name: "unpinned", SchemaDigest: "u1"}, {Name: "a", SchemaDigest: "a2"}}
	pins := map[string]ConnectorToolPin{"gone": {SchemaDigest: "g1"}, "a": {SchemaDigest: "a1"}}

	require.Equal(t, []ApprovedTool{{Name: "a", SchemaDigest: "a2", PreviousSchemaDigest: "a1"}},
		TakenTools([]string{"gone", "unpinned", "a"}, specs, pins))
}

func TestTakenToolsKeepsTheDefinitionThePinKept(t *testing.T) {
	kept := PinnedDefinition{SchemaDigest: "a1", Description: "A."}
	pins := map[string]ConnectorToolPin{"a": {SchemaDigest: "a1", Definition: &kept}}

	taken := TakenTools([]string{"a"}, []core.ToolSpec{{Name: "a", SchemaDigest: "a2"}}, pins)

	require.Equal(t, []ApprovedTool{{Name: "a", SchemaDigest: "a2", PreviousSchemaDigest: "a1", Previous: &kept}}, taken)
}

// TestAPinMoveWritesADefinitionAsBunWritesJSONB: a NUL becomes the text \u0000, and a description
// that holds that text already keeps it as it is.
func TestAPinMoveWritesADefinitionAsBunWritesJSONB(t *testing.T) {
	for _, description := range []string{"Searches the docs.", "Searches\x00 the docs.", `Searches\u0000 the docs.`,
		`C:\\docs`, "Quotes \"ids\" whole.", "Trailing \\", "Two\x00\x00 in a row.", "Tab\there.", "Bell\x01 and\x1f unit.", `\\u0000 after a backslash`} {
		raw, err := json.Marshal(PinnedDefinition{SchemaDigest: "d1", Description: description})
		require.NoError(t, err)
		bun := string(pgdialect.New().AppendJSON(nil, raw))

		require.Equal(t, strings.TrimSuffix(strings.TrimPrefix(bun, "'"), "'"), jsonbText(raw), description)
	}
}

func TestAPinMoveWritesALoneTrailingBackslashAsBunDoes(t *testing.T) {
	require.Equal(t, strings.TrimSuffix(strings.TrimPrefix(string(pgdialect.New().AppendJSON(nil, []byte(`\`))), "'"), "'"),
		jsonbText([]byte(`\`)))
}

// TestTheAuditCapCountsANulCharacterAsTheSixBytesTheRowStores: a NUL is stored as the text \u0000,
// so 10922 of them and 4 bytes are 65536 stored bytes and keep their text, and 5 bytes lose it.
func TestTheAuditCapCountsANulCharacterAsTheSixBytesTheRowStores(t *testing.T) {
	nuls := strings.Repeat("\x00", 10922)
	for _, test := range []struct {
		name, text string
		kept       bool
	}{
		{"plain text at the cap", strings.Repeat("a", 65536), true},
		{"plain text one byte over", strings.Repeat("a", 65537), false},
		{"nul text at the cap", nuls + "aaaa", true},
		{"nul text one byte over", nuls + "aaaaa", false},
	} {
		t.Run(test.name, func(t *testing.T) {
			tool := ApprovedTool{Previous: &PinnedDefinition{Description: "Searches."}, Taken: &PinnedDefinition{Description: test.text}}

			require.NoError(t, keepTextWithinTheAuditCap(&tool))

			require.Equal(t, test.kept, tool.Taken != nil)
			require.Equal(t, test.kept, tool.Previous != nil)
		})
	}
}
