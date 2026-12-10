package store

import (
	"bytes"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/stretchr/testify/require"

	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/core"
	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/providers"
)

// acmeManifest is a built-in for tests: the smallest manifest that validates. acme.example
// is a reserved name (RFC 2606), so it is nobody's provider.
const acmeManifest = `
id: acme
revision: 1
name: Acme
category: Testing
endpoints:
  mcp: https://mcp.acme.example/mcp
schemes: [oauth2_code, test_key, test_mtls]
scopes:
  list: [read, write]
tool_sources:
  - kind: mcp
    endpoint: mcp
`

// acmeReformatted says what acmeManifest says at the same revision, written differently:
// comments, key order, block lists and quotes.
const acmeReformatted = `
# The same connector, written by somebody else.
name: "Acme"
id: acme
revision: 1
tool_sources:
  - endpoint: mcp
    kind: mcp
category: 'Testing'
scopes:
  list:
    - read   # what it reads
    - write
schemes:
  - oauth2_code
  - test_key
  - test_mtls
endpoints: {mcp: "https://mcp.acme.example/mcp"}
`

// acmeEditedInPlace asks for one scope fewer without a new revision.
var acmeEditedInPlace = strings.Replace(acmeManifest, "list: [read, write]", "list: [read]", 1)

// acmeChanged is that change, given revision 2 as a built-in's author does.
var acmeChanged = strings.Replace(acmeEditedInPlace, "revision: 1", "revision: 2", 1)

// acmeReverted takes acmeManifest's content back as revision 3.
var acmeReverted = strings.Replace(acmeManifest, "revision: 1", "revision: 3", 1)

// parsed is a manifest from YAML that must be valid.
func parsed(t require.TestingT, raw string) core.Manifest {
	manifest, err := core.ParseManifest([]byte(raw))
	require.NoError(t, err)
	return manifest
}

// publicBuiltInIDs parses every manifest in fsys and returns the ids of those that are not
// internal: the public catalog. A release build may add internal manifests to the tree, so
// only the public ones are pinned.
func publicBuiltInIDs(fsys fs.FS) ([]string, error) {
	manifests, err := builtinManifests(fsys)
	if err != nil {
		return nil, err
	}
	ids := make([]string, 0, len(manifests))
	for _, manifest := range manifests {
		if !manifest.Internal {
			ids = append(ids, manifest.ID)
		}
	}
	return ids, nil
}

var publicBuiltInCatalog = []string{"bigquery", "calcom", "calendly", "github", "gmail", "gong", "google_calendar", "google_docs", "google_drive", "hubspot", "instacart", "linear", "linear_app", "linq", "metabase", "notion", "salesforce", "sentry", "shopify", "slack", "slack_bot", "telnyx", "whatsapp"}

// shippedPlus is providers.FS with one more manifest file, as a release build adds one.
func shippedPlus(t *testing.T, name, raw string) fs.FS {
	t.Helper()
	files := fstest.MapFS{name: {Data: []byte(raw)}}
	entries, err := fs.ReadDir(providers.FS, ".")
	require.NoError(t, err)
	for _, entry := range entries {
		if filepath.Ext(entry.Name()) != ".yaml" {
			continue
		}
		data, err := fs.ReadFile(providers.FS, entry.Name())
		require.NoError(t, err)
		files[entry.Name()] = &fstest.MapFile{Data: data}
	}
	return files
}

// A release build copies its internal manifests into providers/ and runs this test by name
// before it builds, so it must not pin the ids of an internal manifest.
func TestEveryShippedBuiltInParses(t *testing.T) {
	ids, err := publicBuiltInIDs(providers.FS)
	require.NoError(t, err)
	require.Equal(t, publicBuiltInCatalog, ids)
}

func TestAnInternalManifestAddedToTheTreeKeepsThePublicCatalog(t *testing.T) {
	internal := strings.Replace(acmeManifest, "id: acme", "id: acme_internal\ninternal: true", 1)

	ids, err := publicBuiltInIDs(shippedPlus(t, "acme_internal.yaml", internal))

	require.NoError(t, err)
	require.Equal(t, publicBuiltInCatalog, ids)
}

func TestAPublicManifestAddedToTheTreeChangesThePublicCatalog(t *testing.T) {
	ids, err := publicBuiltInIDs(shippedPlus(t, "acme.yaml", acmeManifest))

	require.NoError(t, err)
	require.NotEqual(t, publicBuiltInCatalog, ids)
	require.Contains(t, ids, "acme")
}

func TestAnInvalidBuiltInIsRefusedNamingTheFileAndTheField(t *testing.T) {
	broken := strings.Replace(acmeManifest, "scopes:\n", "scopes:\n  separator: \";\"\n", 1)

	_, err := builtinManifests(fstest.MapFS{"acme.yaml": {Data: []byte(broken)}})

	require.ErrorContains(t, err, "acme.yaml")
	require.ErrorContains(t, err, "scopes.separator")
}

func TestABuiltInIsNamedForItsID(t *testing.T) {
	_, err := builtinManifests(fstest.MapFS{"other.yaml": {Data: []byte(acmeManifest)}})

	require.ErrorContains(t, err, `id "acme" is not the file name "other"`)
}

func TestABuiltInCannotTakeTheCustomPrefix(t *testing.T) {
	custom := strings.Replace(acmeManifest, "id: acme", "id: custom_acme", 1)

	_, err := builtinManifests(fstest.MapFS{"custom_acme.yaml": {Data: []byte(custom)}})

	require.ErrorContains(t, err, "prefix kept for custom definitions")
}

func TestAManifestWrittenDifferentlyIsTheSameManifest(t *testing.T) {
	renumbered := strings.Replace(acmeReformatted, "revision: 1", "revision: 7", 1)
	same, err := sameManifest(parsed(t, acmeManifest), parsed(t, renumbered))
	require.NoError(t, err)
	require.True(t, same, "comments, order, quoting and the revision are not what a manifest says")
}

func TestAManifestWithAnotherScopeIsNotTheSameManifest(t *testing.T) {
	same, err := sameManifest(parsed(t, acmeManifest), parsed(t, acmeChanged))
	require.NoError(t, err)
	require.False(t, same)
}

// TestTheBaseBuiltInsMarshalAsTheyWereStored pins the JSON each built-in on accelerate before
// AI-900 marshals to (testdata/builtins, written by that code at a8d4b664): what the seeder
// compares with the revision it stored. A change to core.Manifest that moves those bytes would
// otherwise stop every router whose database holds them from starting ("already stored with
// other content"). A new revision of one of these files is new bytes: write its golden again.
func TestTheBaseBuiltInsMarshalAsTheyWereStored(t *testing.T) {
	goldens, err := filepath.Glob(filepath.Join("testdata", "builtins", "*.json"))
	require.NoError(t, err)
	require.Len(t, goldens, 8)
	for _, golden := range goldens {
		id := strings.TrimSuffix(filepath.Base(golden), ".json")
		want, err := os.ReadFile(golden)
		require.NoError(t, err)
		raw, err := fs.ReadFile(providers.FS, id+".yaml")
		require.NoError(t, err)
		manifest, err := core.ParseManifest(raw)
		require.NoError(t, err)

		got, err := json.Marshal(manifest)
		require.NoError(t, err)

		require.Equal(t, string(bytes.TrimSpace(want)), string(got), "%s marshals to other bytes than it was stored with", id)
	}
}

// A built-in stored before the rename holds its tool sources under sources, and so does one this build stores
// (testdata/builtins, which TestTheBaseBuiltInsMarshalAsTheyWereStored pins). Each reads back as the manifest its
// file says, so a connection pinned to one reads what it read before.
func TestABuiltInStoredUnderTheOldNameSourcesReadsAsItsFile(t *testing.T) {
	stored, err := filepath.Glob(filepath.Join("testdata", "builtins", "*.json"))
	require.NoError(t, err)
	require.Len(t, stored, 8)
	for _, path := range stored {
		id := strings.TrimSuffix(filepath.Base(path), ".json")
		raw, err := os.ReadFile(path)
		require.NoError(t, err)
		var old core.Manifest
		require.NoError(t, json.Unmarshal(raw, &old), id)
		file, err := fs.ReadFile(providers.FS, id+".yaml")
		require.NoError(t, err)

		require.Equal(t, parsed(t, string(file)), old, id)
	}
}

func TestConnectorDefinitionValidate(t *testing.T) {
	require.NoError(t, (&ConnectorDefinition{CustomerID: BuiltinCustomer, ID: "acme", Revision: 1, Name: "Acme"}).Validate())
	require.NoError(t, (&ConnectorDefinition{CustomerID: "acme-app", ID: "custom_acme", Revision: 3, Name: "Acme"}).Validate())

	for _, tc := range []struct {
		field      string
		definition ConnectorDefinition
	}{
		{"id", ConnectorDefinition{CustomerID: "acme-app", ID: "", Revision: 1, Name: "Acme"}},
		{"id", ConnectorDefinition{CustomerID: "acme-app", ID: "acme", Revision: 1, Name: "Acme"}},
		{"id", ConnectorDefinition{CustomerID: BuiltinCustomer, ID: "custom_acme", Revision: 1, Name: "Acme"}},
		{"revision", ConnectorDefinition{CustomerID: BuiltinCustomer, ID: "acme", Revision: 0, Name: "Acme"}},
		{"name", ConnectorDefinition{CustomerID: BuiltinCustomer, ID: "acme", Revision: 1, Name: " "}},
	} {
		var invalid *ValidationError
		require.True(t, errors.As(tc.definition.Validate(), &invalid), "%+v", tc.definition)
		require.Equal(t, tc.field, invalid.Field, "%+v", tc.definition)
	}
}
