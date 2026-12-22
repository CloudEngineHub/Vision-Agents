package core

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/stretchr/testify/suite"

	"github.com/GetStream/Vision-Agents/acceleration/internal/quote"
)

// ManifestSuite runs the manifest model against the 12 stress-test manifests in
// testdata/manifests and the recorded responses in testdata/recorded. Every token, code
// and id in testdata/recorded, and every id_token built here, is synthetic.
type ManifestSuite struct {
	suite.Suite
}

func TestManifestSuite(t *testing.T) {
	suite.Run(t, new(ManifestSuite))
}

func (s *ManifestSuite) load(id string) Manifest {
	raw, err := os.ReadFile(filepath.Join("testdata", "manifests", id+".yaml"))
	s.Require().NoError(err)
	m, err := ParseManifest(raw)
	s.Require().NoError(err)
	return m
}

func (s *ManifestSuite) recorded(name string) []byte {
	raw, err := os.ReadFile(filepath.Join("testdata", "recorded", name))
	s.Require().NoError(err)
	return raw
}

func (s *ManifestSuite) callback(name string) url.Values {
	query, err := url.ParseQuery(strings.TrimSpace(string(s.recorded(name))))
	s.Require().NoError(err)
	return query
}

// withIDToken puts a synthetic, unsigned id_token carrying claims into a recorded token
// response, the way a provider's token endpoint returns one.
func (s *ManifestSuite) withIDToken(tokenResponse []byte, claims map[string]any) json.RawMessage {
	header := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"none","typ":"JWT"}`))
	payload, err := json.Marshal(claims)
	s.Require().NoError(err)
	var body map[string]any
	s.Require().NoError(json.Unmarshal(tokenResponse, &body))
	body["id_token"] = header + "." + base64.RawURLEncoding.EncodeToString(payload) + "."
	out, err := json.Marshal(body)
	s.Require().NoError(err)
	return out
}

// minimal is a valid manifest with the fields under test appended.
func minimal(extra string) []byte {
	return []byte("id: example\nrevision: 1\nname: Example\nschemes: [oauth2_code]\n" + extra)
}

// A manifest that leaves owners out, or sets it to null, takes both owners, as every manifest did
// before the field. Defect caught: a missing list read as "nobody", which would refuse every connection.
func (s *ManifestSuite) TestAManifestWithoutOwnersTakesBothOwners() {
	for _, extra := range []string{"", "owners:\n", "owners: null\n"} {
		parsed, err := ParseManifest(minimal(extra))
		s.Require().NoError(err, extra)

		s.Nil(parsed.Owners, extra)
		s.Equal([]string{"app", "user"}, parsed.AllowedOwners(), extra)
		s.True(parsed.AllowsOwner("app"), extra)
		s.True(parsed.AllowsOwner("user"), extra)
		s.False(parsed.AllowsOwner("org"), extra)
	}
}

func (s *ManifestSuite) TestAManifestListingOneOwnerTakesOnlyThatOwner() {
	user, err := ParseManifest(minimal("owners: [user]\n"))
	s.Require().NoError(err)
	app, err := ParseManifest(minimal("owners: [app]\n"))
	s.Require().NoError(err)

	s.Equal([]string{"user"}, user.AllowedOwners())
	s.True(user.AllowsOwner("user"))
	s.False(user.AllowsOwner("app"))
	s.Equal([]string{"app"}, app.AllowedOwners())
	s.True(app.AllowsOwner("app"))
	s.False(app.AllowsOwner("user"))
}

func (s *ManifestSuite) TestAManifestListingBothOwnersTakesBothInItsOrder() {
	parsed, err := ParseManifest(minimal("owners: [user, app]\n"))
	s.Require().NoError(err)

	s.Equal([]string{"user", "app"}, parsed.AllowedOwners())
	s.True(parsed.AllowsOwner("app"))
	s.True(parsed.AllowsOwner("user"))
}

// AllowedOwners hands out a copy, so a caller that changes it changes no manifest.
func (s *ManifestSuite) TestAllowedOwnersIsACopy() {
	listed, err := ParseManifest(minimal("owners: [user]\n"))
	s.Require().NoError(err)
	both, err := ParseManifest(minimal(""))
	s.Require().NoError(err)

	listed.AllowedOwners()[0] = "app"
	both.AllowedOwners()[0] = "user"

	s.Equal([]string{"user"}, listed.AllowedOwners())
	s.Equal([]string{"app", "user"}, both.AllowedOwners())
}

// A fixed binding uses the app's connection and a session binding the session user's own, so
// each is refused only where the manifest leaves out that owner.
func (s *ManifestSuite) TestOwnerComplaintRefusesTheBindingWhoseOwnerTheManifestLeavesOut() {
	user, err := ParseManifest(minimal("owners: [user]\n"))
	s.Require().NoError(err)
	app, err := ParseManifest(minimal("owners: [app]\n"))
	s.Require().NoError(err)
	both, err := ParseManifest(minimal(""))
	s.Require().NoError(err)

	fixed, fixedOK := user.OwnerComplaint("chat", "inbox", "fixed")
	session, sessionOK := app.OwnerComplaint("line", "sms", "session")

	s.False(fixedOK)
	s.Equal(`the connector with ID "chat" takes only connections with owner.type "user": `+
		`set connection.type of the connector binding "inbox" to session`, fixed)
	s.False(sessionOK)
	s.Equal(`the connector with ID "line" takes only connections with owner.type "app": `+
		`set connection.type of the connector binding "sms" to fixed and connection.connection_id to an app connection`, session)
	for name, kept := range map[string]struct {
		manifest  Manifest
		selection string
	}{
		"a session binding of a user-only connector": {user, "session"},
		"a fixed binding of an app-only connector":   {app, "fixed"},
		"a fixed binding of a connector taking both": {both, "fixed"},
		"a session binding of one taking both":       {both, "session"},
	} {
		message, ok := kept.manifest.OwnerComplaint("chat", "inbox", kept.selection)
		s.True(ok, name)
		s.Empty(message, name)
	}
}

// An empty list would refuse every connection, so it is refused rather than read as "both".
func (s *ManifestSuite) TestAnEmptyOwnersListIsRefused() {
	_, err := ParseManifest(minimal("owners: []\n"))

	s.ErrorContains(err, `manifest "example": owners: must list app, user or both: leave it out to allow both`)
}

func (s *ManifestSuite) TestAnOwnerThatIsNotAppOrUserIsRefused() {
	for value, want := range map[string]string{
		"[app, org]": `owners[1]: "org" is not one of [app user]`,
		"[App]":      `owners[0]: "App" is not one of [app user]`,
		`[""]`:       `owners[0]: "" is not one of [app user]`,
		"[1]":        `owners[0]: "1" is not one of [app user]`,
	} {
		_, err := ParseManifest(minimal("owners: " + value + "\n"))

		s.ErrorContains(err, want, value)
	}
}

// owners is a list of names: a bare name or an object is not one.
func (s *ManifestSuite) TestOwnersThatIsNotAListOfNamesIsRefused() {
	for _, value := range []string{"app", "{app: true}", "[{type: app}]", "[[app]]"} {
		_, err := ParseManifest(minimal("owners: " + value + "\n"))

		s.ErrorContains(err, "cannot unmarshal", value)
	}
}

func (s *ManifestSuite) TestAnOwnerListedTwiceIsRefused() {
	_, err := ParseManifest(minimal("owners: [app, user, app]\n"))

	s.ErrorContains(err, `owners[2]: "app" is listed twice`)
	s.NotContains(err.Error(), "owners[0]")
	s.NotContains(err.Error(), "owners[1]")
}

// A stored manifest keeps owners in its JSON and reads it back, and one without owners has no
// owners key, so its JSON is the bytes it was stored with.
func (s *ManifestSuite) TestOwnersIsStoredOnlyWhenTheManifestListsThem() {
	listed, err := ParseManifest(minimal("owners: [app]\n"))
	s.Require().NoError(err)
	both, err := ParseManifest(minimal(""))
	s.Require().NoError(err)

	stored, err := json.Marshal(listed)
	s.Require().NoError(err)
	var read Manifest
	s.Require().NoError(json.Unmarshal(stored, &read))
	plain, err := json.Marshal(both)
	s.Require().NoError(err)

	s.Contains(string(stored), `"owners":["app"]`)
	s.Equal([]string{"app"}, read.Owners)
	s.NotContains(string(plain), "owners")
}

func (s *ManifestSuite) TestASetupPageIsHTTPSAndEveryStepHasATitleAndADescription() {
	parsed, err := ParseManifest(minimal("setup:\n  url: https://example.com/apps\n  steps:\n    - title: Create an app\n      description: Make one.\n"))
	s.Require().NoError(err)
	s.Equal(Setup{URL: "https://example.com/apps", Steps: []SetupStep{{Title: "Create an app", Description: "Make one."}}}, parsed.Setup)

	_, err = ParseManifest(minimal("setup:\n  url: http://example.com/apps\n"))
	s.ErrorContains(err, `setup.url: "http://example.com/apps" is not an https URL`)
	_, err = ParseManifest(minimal("setup:\n  steps:\n    - title: Create an app\n"))
	s.ErrorContains(err, "setup.steps[0]: a step needs a title and a description")
}

// An endpoint whose template names an input points where the connection's value says, as
// Metabase's {host}; a fixed one, or one that names only a vars entry, does not.
func (s *ManifestSuite) TestAnEndpointTakesAnInputOnlyWhenItsTemplateNamesOne() {
	parsed, err := ParseManifest([]byte("id: example\nrevision: 1\nname: Example\nschemes: [oauth2_code]\n" +
		"inputs:\n  - name: host\n    pattern: \"[a-z.]+\"\n  - name: region\n    enum: [eu, us]\n" +
		"vars:\n  login:\n    from: region\n    values: {eu: login.eu.example.com, us: login.us.example.com}\n" +
		"endpoints:\n  mcp: https://{host}/mcp\n  issuer: https://{login}/oauth\n  token: https://example.com/token\n"))
	s.Require().NoError(err)

	s.True(parsed.EndpointTakesInput("mcp"))
	s.False(parsed.EndpointTakesInput("issuer"), "a vars entry is the manifest's, whatever input picks it")
	s.False(parsed.EndpointTakesInput("token"))
	s.False(parsed.EndpointTakesInput("revoke"), "no such endpoint")
}

// A manifest without setup marshals as it did before the field existed, so the seeder finds
// a stored built-in unchanged (store.sameManifest).
func (s *ManifestSuite) TestAManifestWithoutSetupMarshalsWithoutIt() {
	parsed, err := ParseManifest(minimal(""))
	s.Require().NoError(err)
	raw, err := json.Marshal(parsed)
	s.Require().NoError(err)
	s.NotContains(string(raw), "setup")
}

// A source that says nothing may write, and a tool that writes sends data out; only
// outbound: false says otherwise.
func (s *ManifestSuite) TestASourceSendsDataOutUnlessItSaysOutboundFalse() {
	endpoints := "endpoints:\n  mcp: https://example.com/mcp\ntool_sources:\n  - kind: mcp\n    endpoint: mcp\n"
	for written, sends := range map[string]bool{"": true, "    outbound: true\n": true, "    outbound: false\n": false} {
		parsed, err := ParseManifest(minimal("sensitive: true\n" + endpoints + written))
		s.Require().NoError(err)

		s.True(parsed.Sensitive)
		s.Equal(sends, MCPSource(parsed.ToolSources).SendsOut(), written)
	}
}

// A source that offers tools that write beside ones that read sends out only the ones it does
// not list in read_only_tools, and a source that says outbound: false sends out none.
func (s *ManifestSuite) TestASourceSendsOutEveryToolItDoesNotListAsReadOnly() {
	endpoints := "endpoints:\n  mcp: https://example.com/mcp\ntool_sources:\n  - kind: mcp\n    endpoint: mcp\n" +
		"    read_only_tools: [read_doc]\n"
	parsed, err := ParseManifest(minimal(endpoints))
	s.Require().NoError(err)
	source := MCPSource(parsed.ToolSources)

	s.False(source.SendsOutTool("read_doc"))
	s.True(source.SendsOutTool("update_doc"))
	s.True(source.SendsOut())

	parsed, err = ParseManifest(minimal(endpoints + "    outbound: false\n"))
	s.Require().NoError(err)
	s.False(MCPSource(parsed.ToolSources).SendsOutTool("update_doc"))
}

// A tool granted by name does not say which source it comes from, so a manifest sends it out
// when any of its sources may, and one with no source sends none.
func (s *ManifestSuite) TestAManifestSendsOutAToolAnyOfItsSourcesMaySend() {
	reads := SourceRule{Kind: "mcp", ReadOnlyTools: []string{"read_doc"}}
	writes := SourceRule{Kind: "mcp"}
	closed := SourceRule{Kind: "mcp", Outbound: new(false)}
	for name, test := range map[string]struct {
		sources []SourceRule
		sends   bool
	}{
		"no source":                         {nil, false},
		"listed in read_only_tools":         {[]SourceRule{reads}, false},
		"of a source saying outbound false": {[]SourceRule{closed}, false},
		"of a source that may write":        {[]SourceRule{writes}, true},
		"listed by one source, not another": {[]SourceRule{reads, writes}, true},
		"not listed by the first source":    {[]SourceRule{writes, reads}, true},
		"read only in every source":         {[]SourceRule{reads, closed}, false},
	} {
		s.Equal(test.sends, Manifest{ToolSources: test.sources}.SendsOutTool("read_doc"), name)
	}
}

func (s *ManifestSuite) TestAnEmptyReadOnlyToolIsRejected() {
	_, err := ParseManifest(minimal("endpoints:\n  mcp: https://example.com/mcp\ntool_sources:\n  - kind: mcp\n" +
		"    endpoint: mcp\n    read_only_tools: [read_doc, \"\"]\n"))
	s.ErrorContains(err, "tool_sources[0].read_only_tools[1]: is empty")
}

func (s *ManifestSuite) TestAReadOnlyToolNamedTwiceIsRejected() {
	_, err := ParseManifest(minimal("endpoints:\n  mcp: https://example.com/mcp\ntool_sources:\n  - kind: mcp\n" +
		"    endpoint: mcp\n    read_only_tools: [read_doc, read_doc]\n"))
	s.ErrorContains(err, `tool_sources[0].read_only_tools[1]: "read_doc" is named twice`)
}

// readsAsConnection is a connector at revision 1 with a source that lists a tool that only
// reads, as bigquery.yaml revision 2 did.
const readsAsConnection = "endpoints:\n  mcp: https://example.com/mcp\nscopes:\n  list: [read]\n" +
	"tool_sources:\n  - kind: mcp\n    endpoint: mcp\n    read_only_tools: [list_tables, run_select]\n"

// revisedFrom is the pinned manifest with old replaced by new, at revision 2.
func (s *ManifestSuite) revisedFrom(old, new string) Manifest {
	raw := strings.Replace(string(minimal(readsAsConnection)), "revision: 1", "revision: 2", 1)
	s.Require().Contains(raw, old)
	parsed, err := ParseManifest([]byte(strings.Replace(raw, old, new, 1)))
	s.Require().NoError(err)
	return parsed
}

func (s *ManifestSuite) pinned() Manifest {
	parsed, err := ParseManifest(minimal(readsAsConnection))
	s.Require().NoError(err)
	return parsed
}

// Only the sensitive-connector check reads sensitive, outbound and read_only_tools, and it
// reads the latest revision; only the seeder reads broken_revisions. A later revision that
// changes only those reads, for a connection, as the one it pins.
func (s *ManifestSuite) TestARevisionChangingOnlyWhatAConfigIsCheckedAgainstReadsAsTheOneBefore() {
	later := s.revisedFrom("    read_only_tools: [list_tables, run_select]\n",
		"    read_only_tools: [list_tables]\n    outbound: true\nsensitive: true\n"+
			"broken_revisions:\n  - revisions: [1]\n    reason: lists run_select\n")
	s.Require().NotEqual(s.pinned(), later)

	s.True(s.pinned().ReadsAsConnection(later))
	s.True(later.ReadsAsConnection(s.pinned()))
}

func (s *ManifestSuite) TestARevisionAskingForOtherScopesReadsOtherwise() {
	s.False(s.pinned().ReadsAsConnection(s.revisedFrom("list: [read]", "list: [read, write]")))
}

func (s *ManifestSuite) TestARevisionWithAnotherSchemeReadsOtherwise() {
	s.False(s.pinned().ReadsAsConnection(s.revisedFrom("schemes: [oauth2_code]", "schemes: [bearer]")))
}

func (s *ManifestSuite) TestARevisionWithAnotherEndpointReadsOtherwise() {
	s.False(s.pinned().ReadsAsConnection(s.revisedFrom("https://example.com/mcp", "https://example.com/v2/mcp")))
}

// A field of a source other than outbound and read_only_tools counts: a tool's needs_scopes
// decides whether the source offers the tool.
func (s *ManifestSuite) TestARevisionChangingAnotherFieldOfASourceReadsOtherwise() {
	s.False(s.pinned().ReadsAsConnection(s.revisedFrom("    read_only_tools:",
		"    tools:\n      - name: run_select\n        needs_scopes: [read]\n    read_only_tools:")))
}

// The connector's name counts, which a consent started from a session shows
// (ConnectorConsents, internal/api/authorizations.go).
func (s *ManifestSuite) TestARevisionWithAnotherNameReadsOtherwise() {
	s.False(s.pinned().ReadsAsConnection(s.revisedFrom("name: Example\n", "name: Renamed\n")))
}

// Category, description and setup only the catalog shows, from the latest revision.
func (s *ManifestSuite) TestARevisionChangingOnlyWhatTheCatalogShowsReadsAsTheOneBefore() {
	later := s.revisedFrom("name: Example\n", "name: Example\ncategory: Data\ndescription: Renamed.\n"+
		"setup:\n  url: https://example.com/setup\n")
	s.Require().NotEqual(s.pinned(), later)

	s.True(s.pinned().ReadsAsConnection(later))
}

// An input's label and description and the provider app's text only the catalog shows too
// (AI-2915); the input's name, pattern and default still count.
func (s *ManifestSuite) TestARevisionChangingOnlyAnInputsOrTheProviderAppsTextReadsAsTheOneBefore() {
	const input = "inputs:\n  - name: shop\n    pattern: \"[a-z]+\"\n"
	pinned, err := ParseManifest(minimal(input))
	s.Require().NoError(err)
	labelled := ProviderAppText{IDLabel: "App ID", IDDescription: "Where the id is.", SecretLabel: "App Secret", SecretDescription: "Where the secret is."}
	later := pinned
	later.Revision, later.ProviderApp = 2, labelled
	later.Inputs = []Input{{Name: "shop", Pattern: "[a-z]+", Label: "Shop", Description: "The shop's name."}}

	s.True(pinned.ReadsAsConnection(later))
	s.True(later.ReadsAsConnection(pinned))
	s.Equal("Shop", later.Inputs[0].Label, "the comparison changes neither manifest")
	s.Equal(labelled, later.ProviderApp)

	later.Inputs[0].Pattern = "[a-z0-9]+"
	s.False(pinned.ReadsAsConnection(later))
}

// registeredBy is the pinned manifest with client.registration methods, and the same at
// revision 2 with later.
func (s *ManifestSuite) registeredBy(methods, later []ClientRegistrationMethod) (Manifest, Manifest) {
	pinned := s.pinned()
	pinned.Client.Registration = methods
	revised := pinned
	revised.Revision, revised.Client.Registration = 2, later
	return pinned, revised
}

// A connection keeps the client its grant came from, so a later revision that only adds a way
// to register one reads the same, in any order.
func (s *ManifestSuite) TestARevisionThatOnlyAddsAClientRegistrationReadsAsTheOneBefore() {
	pinned, later := s.registeredBy([]ClientRegistrationMethod{ClientOperator, ClientDCR},
		[]ClientRegistrationMethod{ClientCustomer, ClientDCR, ClientOperator})

	s.True(pinned.ReadsAsConnection(later))
	s.Equal([]ClientRegistrationMethod{ClientCustomer, ClientDCR, ClientOperator}, later.Client.Registration,
		"the comparison changes neither manifest")
}

func (s *ManifestSuite) TestARevisionThatDropsAClientRegistrationReadsOtherwise() {
	pinned, later := s.registeredBy([]ClientRegistrationMethod{ClientOperator, ClientCustomer},
		[]ClientRegistrationMethod{ClientOperator})

	s.False(pinned.ReadsAsConnection(later))
}

func (s *ManifestSuite) TestARevisionThatReplacesAClientRegistrationReadsOtherwise() {
	pinned, later := s.registeredBy([]ClientRegistrationMethod{ClientOperator, ClientDCR},
		[]ClientRegistrationMethod{ClientOperator, ClientCustomer})

	s.False(pinned.ReadsAsConnection(later))
}

// readsAsConnectionIgnores is every field ReadsAsConnection leaves out, by name. Any other
// field of Manifest, Input, SourceRule or ToolRule counts, so one added later counts until it is named here
// with the check that reads it.
var readsAsConnectionIgnores = map[string]bool{
	"Revision": true, "BrokenRevisions": true, "Sensitive": true, "Owners": true,
	"Category": true, "Description": true, "Setup": true, "ProviderApp": true,
	"Input.Label": true, "Input.Description": true,
	"SourceRule.Outbound": true, "SourceRule.ReadOnlyTools": true, "SourceRule.MaskedCaptures": true,
	"ToolRule.ApprovedDigests": true, "SandboxRule.Reads": true, "ReplyRule.Flags": true,
}

// filled is a non-zero value of t, every field of a struct set.
func filled(t reflect.Type) reflect.Value {
	v := reflect.New(t).Elem()
	switch t.Kind() {
	case reflect.String:
		v.SetString("x")
	case reflect.Bool:
		v.SetBool(true)
	case reflect.Int, reflect.Int64:
		v.SetInt(7)
	case reflect.Float64:
		v.SetFloat(7)
	case reflect.Interface:
		v.Set(reflect.ValueOf("x"))
	case reflect.Pointer:
		v.Set(reflect.New(t.Elem()))
		v.Elem().Set(filled(t.Elem()))
	case reflect.Slice:
		v.Set(reflect.Append(v, filled(t.Elem())))
	case reflect.Map:
		v.Set(reflect.MakeMap(t))
		v.SetMapIndex(filled(t.Key()), filled(t.Elem()))
	case reflect.Struct:
		for i := range t.NumField() {
			v.Field(i).Set(filled(t.Field(i).Type))
		}
	default:
		panic("filled: unsupported kind " + t.Kind().String())
	}
	return v
}

// Every field of a manifest, of each input and of each source, counts for a connection unless named in
// readsAsConnectionIgnores: a connection reads the rest from its pinned revision (headers
// sources/mcp/source.go, refresh schemes/oauth2cc/scheme.go, channel channelbridge/bridge.go,
// sandbox per google_drive.yaml revision 5).
func (s *ManifestSuite) TestEveryFieldCountsForAConnectionUnlessItIsNamedAsIgnored() {
	base := Manifest{ToolSources: []SourceRule{{}}}
	seen := map[string]bool{}
	check := func(name string, change func(*Manifest)) {
		seen[name] = true
		changed := Manifest{ToolSources: []SourceRule{{}}}
		change(&changed)
		s.Equal(readsAsConnectionIgnores[name], base.ReadsAsConnection(changed), name)
		s.Equal(readsAsConnectionIgnores[name], changed.ReadsAsConnection(base), name)
	}
	mt := reflect.TypeFor[Manifest]()
	for i := range mt.NumField() {
		f := mt.Field(i)
		s.Require().True(f.IsExported(), f.Name)
		if f.Name == "Sources" {
			continue
		}
		check(f.Name, func(m *Manifest) { reflect.ValueOf(m).Elem().Field(i).Set(filled(f.Type)) })
	}
	st := reflect.TypeFor[SourceRule]()
	for i := range st.NumField() {
		f := st.Field(i)
		s.Require().True(f.IsExported(), f.Name)
		check("SourceRule."+f.Name, func(m *Manifest) {
			reflect.ValueOf(&m.ToolSources[0]).Elem().Field(i).Set(filled(f.Type))
		})
	}
	// A tool rule of a later revision that needs no scope only approves digests, so each case
	// starts from a rule that needs one.
	tt := reflect.TypeFor[ToolRule]()
	for i := range tt.NumField() {
		f := tt.Field(i)
		name := "ToolRule." + f.Name
		seen[name] = true
		rule := func() Manifest {
			return Manifest{ToolSources: []SourceRule{{Tools: []ToolRule{{NeedsScopes: []string{"read"}}}}}}
		}
		base, changed := rule(), rule()
		reflect.ValueOf(&changed.ToolSources[0].Tools[0]).Elem().Field(i).Set(filled(f.Type))
		s.Equal(readsAsConnectionIgnores[name], base.ReadsAsConnection(changed), name)
		s.Equal(readsAsConnectionIgnores[name], changed.ReadsAsConnection(base), name)
	}
	it := reflect.TypeFor[Input]()
	for i := range it.NumField() {
		f := it.Field(i)
		name := "Input." + f.Name
		seen[name] = true
		base, changed := Manifest{Inputs: []Input{{}}}, Manifest{Inputs: []Input{{}}}
		reflect.ValueOf(&changed.Inputs[0]).Elem().Field(i).Set(filled(f.Type))
		s.Equal(readsAsConnectionIgnores[name], base.ReadsAsConnection(changed), name)
		s.Equal(readsAsConnectionIgnores[name], changed.ReadsAsConnection(base), name)
	}
	sb := reflect.TypeFor[SandboxRule]()
	for i := range sb.NumField() {
		f := sb.Field(i)
		name := "SandboxRule." + f.Name
		seen[name] = true
		base, changed := Manifest{Sandbox: &SandboxRule{}}, Manifest{Sandbox: &SandboxRule{}}
		reflect.ValueOf(changed.Sandbox).Elem().Field(i).Set(filled(f.Type))
		s.Equal(readsAsConnectionIgnores[name], base.ReadsAsConnection(changed), name)
		s.Equal(readsAsConnectionIgnores[name], changed.ReadsAsConnection(base), name)
	}
	rt := reflect.TypeFor[ReplyRule]()
	for i := range rt.NumField() {
		f := rt.Field(i)
		name := "ReplyRule." + f.Name
		seen[name] = true
		base, changed := Manifest{Channel: &ChannelRule{}}, Manifest{Channel: &ChannelRule{}}
		reflect.ValueOf(&changed.Channel.Reply).Elem().Field(i).Set(filled(f.Type))
		s.Equal(readsAsConnectionIgnores[name], base.ReadsAsConnection(changed), name)
		s.Equal(readsAsConnectionIgnores[name], changed.ReadsAsConnection(base), name)
	}
	for name := range readsAsConnectionIgnores {
		s.True(seen[name], "%s is named as ignored but is no field", name)
	}
}

// The comparison changes neither manifest: each source keeps what it lists.
func (s *ManifestSuite) TestReadsAsConnectionLeavesBothManifestsAsTheyWere() {
	pinned := s.pinned()
	later := s.revisedFrom("list_tables, run_select", "list_tables")

	pinned.ReadsAsConnection(later)

	s.Equal(s.pinned(), pinned)
	s.Equal([]string{"list_tables"}, later.ToolSources[0].ReadOnlyTools)

	reads := []SandboxRead{{Host: "api.example.com", Method: "POST", Path: "/search"}}
	sandboxed := Manifest{Sandbox: &SandboxRule{Env: "EXAMPLE_TOKEN", Hosts: []string{"api.example.com"}, Reads: reads}}
	s.True(sandboxed.ReadsAsConnection(Manifest{Sandbox: &SandboxRule{Env: "EXAMPLE_TOKEN", Hosts: []string{"api.example.com"}}}))
	s.Equal(reads, sandboxed.Sandbox.Reads)

	flags := BodyFlags{"preview": false}
	flagged := Manifest{Channel: &ChannelRule{Reply: ReplyRule{URL: "https://api.example.com/reply", Flags: flags}}}
	s.True(flagged.ReadsAsConnection(Manifest{Channel: &ChannelRule{Reply: ReplyRule{URL: "https://api.example.com/reply"}}}))
	s.Equal(flags, flagged.Channel.Reply.Flags)
}

// A manifest that says neither marshals as it did before the fields existed, so the seeder
// finds a stored built-in unchanged (store.sameManifest).
func (s *ManifestSuite) TestAManifestWithoutSensitiveOrOutboundMarshalsWithoutThem() {
	parsed, err := ParseManifest(minimal("endpoints:\n  mcp: https://example.com/mcp\ntool_sources:\n  - kind: mcp\n    endpoint: mcp\n"))
	s.Require().NoError(err)
	raw, err := json.Marshal(parsed)
	s.Require().NoError(err)
	s.NotContains(string(raw), "sensitive")
	s.NotContains(string(raw), "outbound")
	s.NotContains(string(raw), "read_only_tools")
}

func (s *ManifestSuite) TestRevokeTokenAcceptsEmptyAndAccessAndCopiesOnResolve() {
	plain, err := ParseManifest(minimal(""))
	s.Require().NoError(err)
	s.Empty(plain.RevokeToken)
	plainJSON, err := json.Marshal(plain)
	s.Require().NoError(err)
	s.NotContains(string(plainJSON), "revoke_token")
	plainResolved, err := plain.Resolve("oauth2_code", nil, nil)
	s.Require().NoError(err)
	s.Empty(plainResolved.RevokeToken)

	access, err := ParseManifest(minimal("revoke_token: access\n"))
	s.Require().NoError(err)
	s.Equal(RevokeTokenAccess, access.RevokeToken)
	accessJSON, err := json.Marshal(access)
	s.Require().NoError(err)
	s.Contains(string(accessJSON), `"revoke_token":"access"`)
	var decoded Manifest
	s.Require().NoError(json.Unmarshal(accessJSON, &decoded))
	s.Equal(RevokeTokenAccess, decoded.RevokeToken)
	accessResolved, err := access.Resolve("oauth2_code", nil, nil)
	s.Require().NoError(err)
	s.Equal(RevokeTokenAccess, accessResolved.RevokeToken)
}

func (s *ManifestSuite) TestRevokeTokenRefusesUnknownValues() {
	for _, value := range []string{"refresh", "Access", "all", "1"} {
		_, err := ParseManifest(minimal("revoke_token: " + value + "\n"))
		s.ErrorContains(err, `manifest "example": revoke_token: "`+value+`" is not one of [access]`, value)
	}
}

func (s *ManifestSuite) TestAManifestNamesItsEarlierBrokenRevisionsWithAReason() {
	parsed, err := ParseManifest([]byte("id: example\nrevision: 6\nname: Example\nschemes: [oauth2_code]\n" +
		"broken_revisions:\n  - revisions: [1, 2]\n    reason: reads the wrong path\n  - revisions: [4]\n    reason: no scopes\n"))

	s.Require().NoError(err)
	s.Equal(map[int]string{1: "reads the wrong path", 2: "reads the wrong path", 4: "no scopes"}, parsed.Broken())
}

func (s *ManifestSuite) TestOnlyAnEarlierRevisionCanBeBroken() {
	for _, revisions := range []string{"[2]", "[3]", "[0]"} {
		_, err := ParseManifest([]byte("id: example\nrevision: 2\nname: Example\nschemes: [oauth2_code]\n" +
			"broken_revisions:\n  - revisions: " + revisions + "\n    reason: wrong\n"))

		s.ErrorContains(err, "broken_revisions[0].revisions:", revisions)
		s.ErrorContains(err, "is not an earlier revision: it must be from 1 to 1", revisions)
	}
}

func (s *ManifestSuite) TestABrokenRevisionNeedsAReason() {
	_, err := ParseManifest([]byte("id: example\nrevision: 2\nname: Example\nschemes: [oauth2_code]\n" +
		"broken_revisions:\n  - revisions: [1]\n    reason: \" \"\n"))

	s.ErrorContains(err, "broken_revisions[0].reason: is required")
}

func (s *ManifestSuite) TestABrokenRevisionEntryNeedsRevisions() {
	_, err := ParseManifest([]byte("id: example\nrevision: 2\nname: Example\nschemes: [oauth2_code]\n" +
		"broken_revisions:\n  - revisions: []\n    reason: wrong\n"))

	s.ErrorContains(err, "broken_revisions[0].revisions: is empty")
}

func (s *ManifestSuite) TestABrokenRevisionIsListedOnce() {
	_, err := ParseManifest([]byte("id: example\nrevision: 3\nname: Example\nschemes: [oauth2_code]\n" +
		"broken_revisions:\n  - revisions: [1]\n    reason: one\n  - revisions: [1, 2]\n    reason: two\n"))

	s.ErrorContains(err, "broken_revisions[1].revisions: 1 is listed twice")
}

// A manifest without broken_revisions marshals as it did before the field existed, so the
// seeder finds every stored built-in unchanged (store.sameManifest); and a stored manifest
// that has them decodes in a build from before the field: a stored manifest is read with
// encoding/json and no custom decoder, which ignores a member the model does not know, as
// this one ignores a member from the future.
func (s *ManifestSuite) TestBrokenRevisionsAreInvisibleToAModelWithoutThem() {
	parsed, err := ParseManifest(minimal(""))
	s.Require().NoError(err)
	raw, err := json.Marshal(parsed)
	s.Require().NoError(err)
	s.NotContains(string(raw), "broken_revisions")

	var stored Manifest
	s.Require().NoError(json.Unmarshal([]byte(`{"id":"example","revision":2,"a_member_from_the_future":[{"revisions":[1]}]}`), &stored))
	s.Equal(2, stored.Revision)
}

// The 12 stress-test manifests and the 4 channel ones (channel_test.go).
func (s *ManifestSuite) TestEveryFixtureManifestLoads() {
	paths, err := filepath.Glob(filepath.Join("testdata", "manifests", "*.yaml"))
	s.Require().NoError(err)
	s.Require().Len(paths, 16)
	for _, path := range paths {
		raw, err := os.ReadFile(path)
		s.Require().NoError(err)
		m, err := ParseManifest(raw)
		s.Require().NoError(err, path)
		s.Equal(strings.TrimSuffix(filepath.Base(path), ".yaml"), m.ID)
	}
}

func (s *ManifestSuite) TestSalesforceUsesTheProductionHostsByDefault() {
	resolved, err := s.load("salesforce").Resolve("oauth2_code", nil, nil)
	s.Require().NoError(err)
	s.Equal("https://login.salesforce.com/services/oauth2/authorize", resolved.Endpoints["authorize"])
	s.Equal("https://login.salesforce.com/services/oauth2/token", resolved.Endpoints["token"])
	s.Equal("https://api.salesforce.com/platform/mcp/v1/platform/sobject-all", resolved.Endpoints["mcp"])
	s.Equal(map[string]string{"environment": "production"}, resolved.Inputs)
}

func (s *ManifestSuite) TestSalesforceSandboxUsesTheSandboxHosts() {
	resolved, err := s.load("salesforce").Resolve("oauth2_code", map[string]string{"environment": "sandbox"}, nil)
	s.Require().NoError(err)
	s.Equal("https://test.salesforce.com/services/oauth2/authorize", resolved.Endpoints["authorize"])
	s.Equal("https://test.salesforce.com/services/oauth2/token", resolved.Endpoints["token"])
	s.Equal("https://api.salesforce.com/platform/mcp/v1/sandbox/platform/sobject-all", resolved.Endpoints["mcp"])
}

func (s *ManifestSuite) TestSalesforceRefusesAnEnvironmentOutsideTheEnum() {
	_, err := s.load("salesforce").Resolve("oauth2_code", map[string]string{"environment": "staging"}, nil)
	s.ErrorContains(err, `inputs.environment must be "production" or "sandbox"`)
}

func (s *ManifestSuite) TestSalesforceAPIBaseIsTheInstanceURLOnceCaptured() {
	m := s.load("salesforce")
	before, err := m.Resolve("oauth2_code", nil, nil)
	s.Require().NoError(err)
	s.NotContains(before.Endpoints, "api_base")

	account, err := before.Apply(nil, s.recorded("salesforce.token.json"))
	s.Require().NoError(err)
	s.Equal("https://login.salesforce.com/id/00D000000000001AAA/005000000000001AAA", account.AccountID)
	s.Empty(account.Unverified)

	after, err := m.Resolve("oauth2_code", nil, account.Metadata)
	s.Require().NoError(err)
	s.Equal("https://example-org.my.salesforce.com", after.Endpoints["api_base"])
}

func (s *ManifestSuite) TestQuickBooksCapturesTheRealmIDFromTheCallbackQuery() {
	m := s.load("quickbooks")
	resolved, err := m.Resolve("oauth2_code", nil, nil)
	s.Require().NoError(err)

	account, err := resolved.Apply(s.callback("quickbooks.callback"), s.recorded("quickbooks.token.json"))
	s.Require().NoError(err)
	s.Equal("9130350000000001", account.Metadata["realm_id"])
	s.Equal("8726400", account.Metadata["refresh_token_expires_in"])
	s.Equal("9130350000000001", account.AccountID)
	s.Equal([]string{"realm_id"}, account.Unverified)

	connected, err := m.Resolve("oauth2_code", nil, account.Metadata)
	s.Require().NoError(err)
	s.Equal("https://quickbooks.api.intuit.com/v3/company/9130350000000001", connected.Endpoints["api_base"])
}

func (s *ManifestSuite) TestQuickBooksRefusesACallbackWithTwoRealmIDs() {
	resolved, err := s.load("quickbooks").Resolve("oauth2_code", nil, nil)
	s.Require().NoError(err)
	query := s.callback("quickbooks.callback")
	query.Add("realmId", "9130350000000002")
	_, err = resolved.Apply(query, s.recorded("quickbooks.token.json"))
	s.ErrorContains(err, "capture realm_id: callback query has 2 values for realmId")
}

func (s *ManifestSuite) TestACallbackWithoutARequiredValueNamesTheRule() {
	resolved, err := s.load("quickbooks").Resolve("oauth2_code", nil, nil)
	s.Require().NoError(err)
	_, err = resolved.Apply(url.Values{"code": {"synthetic-code"}}, s.recorded("quickbooks.token.json"))
	s.ErrorContains(err, "capture realm_id: callback_query has no realmId")
}

const nonURLPlaceholder = "1/../../other"

func (s *ManifestSuite) TestACapturedValueCannotAddAPathSegment() {
	_, err := s.load("quickbooks").Resolve("oauth2_code", nil, map[string]string{"realm_id": nonURLPlaceholder})
	s.ErrorContains(err, `{metadata.realm_id}: "`+nonURLPlaceholder+`" has characters outside RFC 3986 unreserved`)
}

// A dot segment is all unreserved characters, so it gets past the character check, and a
// client that normalizes the path (RFC 3986 section 5.2.4) would send the credential to
// the shortened path.
func (s *ManifestSuite) TestADotSegmentCannotRemoveAPathSegment() {
	for _, value := range []string{"..", "."} {
		_, err := s.load("quickbooks").Resolve("oauth2_code", nil, map[string]string{"realm_id": value})
		s.ErrorContains(err, `{metadata.realm_id}: "`+value+`" is a dot segment`)

		_, err = s.load("microsoft").Resolve("oauth2_code", map[string]string{"tenant": value}, nil)
		s.ErrorContains(err, `{tenant}: "`+value+`" is a dot segment`)
	}

	// Apply refuses it too, so a caller that stores AccountInfo before the next Resolve never
	// keeps ".." as metadata or as the account id.
	resolved, err := s.load("github").Resolve("github_app", nil, nil)
	s.Require().NoError(err)
	for _, value := range []string{"..", "."} {
		account, err := resolved.Apply(url.Values{"installation_id": {value}}, nil)
		s.ErrorContains(err, `capture installation_id: "`+value+`" is a dot segment`)
		s.Empty(account.AccountID)
	}
}

func (s *ManifestSuite) TestSalesforceIdentityURLStaysUnderSalesforce() {
	resolved, err := s.load("salesforce").Resolve("oauth2_code", nil, nil)
	s.Require().NoError(err)
	for _, id := range []string{
		"https://evil.example/id/00D/005",
		"https://login.salesforce.com.evil.example/id/00D/005",
		"https://login.salesforce.com:8443/id/00D/005",
		"https://user@login.salesforce.com/id/00D/005",
		"https://login.salesforce.com/id/00D/005?x=1",
		"https://login.salesforce.com/id/00D/005#x",
		"http://login.salesforce.com/id/00D/005",
		"https://login.salesforce.com/id/../00D/005",
		"https://login.salesforce.com/id/%2e%2e/00D/005",
		"https://127.0.0.1/id/00D/005",
	} {
		token, err := json.Marshal(map[string]string{"instance_url": "https://example-org.my.salesforce.com", "id": id})
		s.Require().NoError(err)
		_, err = resolved.Apply(nil, token)
		s.ErrorContains(err, "capture identity_url", id)
	}

	account, err := resolved.Apply(nil, []byte(`{"instance_url":"https://example-org.my.salesforce.com","id":"https://Login.Salesforce.com/id/00D000000000001AAA/005000000000001AAA"}`))
	s.Require().NoError(err)
	s.Equal("https://login.salesforce.com/id/00D000000000001AAA/005000000000001AAA", account.AccountID)
}

func (s *ManifestSuite) TestAKeepPathCaptureIsNeverPartOfATemplate() {
	capture := "capture:\n  - name: identity_url\n    from: token_response\n    path: $.id\n" +
		"    host_suffixes: [.example.com]\n    keep_path: true\n"
	for _, template := range []string{`"{metadata.identity_url}"`, `"{metadata.identity_url}/v1"`, "https://api.example.com/{metadata.identity_url}"} {
		_, err := ParseManifest(minimal("endpoints:\n  api_base: " + template + "\n" + capture))
		s.ErrorContains(err, `{metadata.identity_url}: capture "identity_url" keeps its path`, template)
	}
}

func (s *ManifestSuite) TestKeepPathNeedsHostSuffixes() {
	_, err := ParseManifest(minimal("capture:\n  - name: identity_url\n    from: token_response\n    path: $.id\n    keep_path: true\n"))
	s.ErrorContains(err, "capture[0].keep_path: keep_path needs host_suffixes")
}

// owner_email compares an email only an id_token the scheme checked can carry: one from the
// token response's own JSON or the callback would be the provider's or the browser's word.
func (s *ManifestSuite) TestOwnerEmailNeedsARequiredEmailFromTheIDToken() {
	parsed, err := ParseManifest(minimal("owner_email: true\ncapture:\n  - name: email\n    from: id_token\n    path: $.email\n"))
	s.Require().NoError(err)
	s.True(parsed.OwnerEmail)

	for name, capture := range map[string]string{
		"none":           "",
		"token response": "capture:\n  - name: email\n    from: token_response\n    path: $.email\n",
		"callback":       "capture:\n  - name: email\n    from: callback_query\n    key: email\n",
		"optional":       "capture:\n  - name: email\n    from: id_token\n    path: $.email\n    optional: true\n",
		"another name":   "capture:\n  - name: mail\n    from: id_token\n    path: $.email\n",
	} {
		_, err := ParseManifest(minimal("owner_email: true\n" + capture))
		s.ErrorContains(err, "owner_email: needs a capture rule named email, from the id_token and not optional", name)
	}
}

// The consent refuses an email_verified that is not true, so that flag is the id_token's
// word too: from the callback the browser would set it.
func (s *ManifestSuite) TestOwnerEmailVerifiedComesFromTheIDToken() {
	email := "capture:\n  - name: email\n    from: id_token\n    path: $.email\n"
	for name, verified := range map[string]string{
		"left out": "",
		"required": "  - name: email_verified\n    from: id_token\n    path: $.email_verified\n",
		"optional": "  - name: email_verified\n    from: id_token\n    path: $.email_verified\n    optional: true\n",
	} {
		_, err := ParseManifest(minimal("owner_email: true\n" + email + verified))
		s.NoError(err, name)
	}

	for name, verified := range map[string]string{
		"token response": "  - name: email_verified\n    from: token_response\n    path: $.email_verified\n",
		"callback":       "  - name: email_verified\n    from: callback_query\n    key: email_verified\n",
	} {
		_, err := ParseManifest(minimal("owner_email: true\n" + email + verified))
		s.ErrorContains(err, "owner_email: a capture rule named email_verified must come from the id_token", name)

		_, err = ParseManifest(minimal(email + verified))
		s.NoError(err, "%s: without owner_email nothing reads it", name)
	}
}

func (s *ManifestSuite) TestGoogleReadsTheAccountFromTheIDTokenSub() {
	resolved, err := s.load("google").Resolve("oauth2_code", nil, nil)
	s.Require().NoError(err)
	token := s.withIDToken(s.recorded("google.token.json"), map[string]any{
		"iss": "https://accounts.google.com", "sub": "110169484474386276334", "hd": "example.com",
	})

	account, err := resolved.Apply(nil, token)
	s.Require().NoError(err)
	s.Equal("110169484474386276334", account.AccountID)
	s.Equal(map[string]string{"sub": "110169484474386276334", "hd": "example.com"}, account.Metadata)
	s.Equal(map[string]string{"access_type": "offline", "prompt": "consent", "include_granted_scopes": "true"}, resolved.AuthorizeParams)
}

func (s *ManifestSuite) TestGoogleConnectsAnAccountWithoutAHostedDomain() {
	resolved, err := s.load("google").Resolve("oauth2_code", nil, nil)
	s.Require().NoError(err)
	account, err := resolved.Apply(nil, s.withIDToken(s.recorded("google.token.json"), map[string]any{"sub": "110169484474386276334"}))
	s.Require().NoError(err)
	s.Equal(map[string]string{"sub": "110169484474386276334"}, account.Metadata)
}

func (s *ManifestSuite) TestGoogleWithoutAnIDTokenFails() {
	resolved, err := s.load("google").Resolve("oauth2_code", nil, nil)
	s.Require().NoError(err)
	_, err = resolved.Apply(nil, s.recorded("google.token.json"))
	s.ErrorContains(err, "capture sub: token response has no id_token")
}

func (s *ManifestSuite) TestMicrosoftAccountIsTheTenantAndTheObjectID() {
	resolved, err := s.load("microsoft").Resolve("oauth2_code", map[string]string{"tenant": "contoso.onmicrosoft.com"}, nil)
	s.Require().NoError(err)
	s.Equal("https://login.microsoftonline.com/contoso.onmicrosoft.com/oauth2/v2.0/token", resolved.Endpoints["token"])
	s.Equal(AuthPrivateKeyJWT, resolved.Client.AuthMethod)
	s.Equal("PS256", resolved.Client.Alg)

	account, err := resolved.Apply(nil, s.withIDToken(s.recorded("microsoft.token.json"), map[string]any{
		"tid": "aaaabbbb-0000-cccc-1111-dddd2222eeee", "oid": "00000000-0000-0000-66f3-3332eca7ea81",
	}))
	s.Require().NoError(err)
	s.Equal("aaaabbbb-0000-cccc-1111-dddd2222eeee:00000000-0000-0000-66f3-3332eca7ea81", account.AccountID)
}

func (s *ManifestSuite) TestSlackAccountIsTheTeamAndTheUser() {
	resolved, err := s.load("slack").Resolve("oauth2_code", nil, nil)
	s.Require().NoError(err)
	s.Equal(",", resolved.Scopes.Separator)

	account, err := resolved.Apply(nil, s.recorded("slack.token.json"))
	s.Require().NoError(err)
	s.Equal("T0000TEAM:U0000USER", account.AccountID)
	s.NotContains(account.Metadata, "enterprise_id")
}

func (s *ManifestSuite) TestZohoRegionPicksTheAccountsHost() {
	m := s.load("zoho")
	resolved, err := m.Resolve("oauth2_code", map[string]string{"region": "eu"}, nil)
	s.Require().NoError(err)
	s.Equal("https://accounts.zoho.eu/oauth/v2/auth", resolved.Endpoints["authorize"])
	s.Equal("https://accounts.zoho.eu/oauth/v2/token", resolved.Endpoints["token"])

	account, err := resolved.Apply(s.callback("zoho.callback"), s.recorded("zoho.token.json"))
	s.Require().NoError(err)
	s.Equal("https://accounts.zoho.eu", account.Metadata["accounts_server"])
	s.Equal([]string{"location", "accounts_server"}, account.Unverified)

	connected, err := m.Resolve("oauth2_code", map[string]string{"region": "eu"}, account.Metadata)
	s.Require().NoError(err)
	s.Equal("https://www.zohoapis.eu", connected.Endpoints["api_base"])
}

func (s *ManifestSuite) TestZohoNeedsARegion() {
	_, err := s.load("zoho").Resolve("oauth2_code", nil, nil)
	s.ErrorContains(err, `inputs.region must not be empty`)
}

func (s *ManifestSuite) TestShopifyRefusesAShopOutsideMyshopify() {
	_, err := s.load("shopify").Resolve("oauth2_code", map[string]string{"shop": "example.com"}, nil)
	s.ErrorContains(err, `inputs.shop must match the pattern`)
}

func (s *ManifestSuite) TestShopifyAccountIsTheShopAndItsCallbackGoesThroughTheHook() {
	resolved, err := s.load("shopify").Resolve("oauth2_code", map[string]string{"shop": "example-shop.myshopify.com"}, nil)
	s.Require().NoError(err)
	s.Equal("https://example-shop.myshopify.com/admin/oauth/authorize", resolved.Endpoints["authorize"])
	s.Equal(map[string]string{HookBeforeComplete: "shopify.callback_hmac"}, resolved.Hooks)
	s.Equal(map[string]string{"expiring": "1"}, resolved.TokenParams)

	account, err := resolved.Apply(s.callback("shopify.callback"), nil)
	s.Require().NoError(err)
	s.Equal("example-shop.myshopify.com", account.AccountID)
	s.Equal([]string{"callback_shop"}, account.Unverified)
}

// The callback's shop is what the browser sent; the account is the shop the connection was
// created for, and the hook compares the two.
func (s *ManifestSuite) TestShopifyAccountIsTheInputShopNotTheCallbackShop() {
	resolved, err := s.load("shopify").Resolve("oauth2_code", map[string]string{"shop": "example-shop.myshopify.com"}, nil)
	s.Require().NoError(err)
	query := s.callback("shopify.callback")
	query.Set("shop", "evil.example")

	account, err := resolved.Apply(query, nil)
	s.Require().NoError(err)
	s.Equal("example-shop.myshopify.com", account.AccountID)
	s.Equal("evil.example", account.Metadata["callback_shop"])
	s.Equal([]string{"callback_shop"}, account.Unverified)
}

func (s *ManifestSuite) TestACaptureCannotShareAnInputsName() {
	_, err := ParseManifest(minimal("inputs:\n  - name: shop\n    pattern: \"[a-z]+\"\n" +
		"capture:\n  - name: shop\n    from: callback_query\n    key: shop\n"))
	s.ErrorContains(err, `capture[0].name: "shop" is also an input`)
}

func (s *ManifestSuite) TestGitHubInstallationIDIsUnverifiedUntilConfirmed() {
	m := s.load("github")
	resolved, err := m.Resolve("github_app", nil, nil)
	s.Require().NoError(err)
	account, err := resolved.Apply(s.callback("github.callback"), nil)
	s.Require().NoError(err)
	s.Equal("12345678", account.AccountID)
	s.Equal([]string{"installation_id"}, account.Unverified)

	connected, err := m.Resolve("github_app", nil, account.Metadata)
	s.Require().NoError(err)
	s.Equal("https://api.github.com/app/installations/12345678/access_tokens", connected.Endpoints["installation_token"])
}

func (s *ManifestSuite) TestASchemeTheManifestDoesNotListIsRefused() {
	_, err := s.load("twilio").Resolve("oauth2_code", map[string]string{"account_sid": "AC" + strings.Repeat("0", 32)}, nil)
	s.ErrorContains(err, `the connector with ID "twilio" has no auth scheme "oauth2_code"`)
}

func (s *ManifestSuite) TestAnUndeclaredVarIsRejectedWithItsName() {
	_, err := ParseManifest(minimal("endpoints:\n  token: https://{regoin}.example.com/token\n"))
	s.ErrorContains(err, `endpoints.token: must not have the placeholder "{regoin}"`)
}

func (s *ManifestSuite) TestAMetadataVarThatIsNotCapturedIsRejected() {
	_, err := ParseManifest(minimal("endpoints:\n  api_base: \"{metadata.instance_url}\"\n"))
	s.ErrorContains(err, `endpoints.api_base: {metadata.instance_url}: "instance_url" is not a captured name`)
}

func (s *ManifestSuite) TestACallbackValueCannotPickTheHost() {
	for _, template := range []string{"\"{metadata.server}\"", "https://{metadata.server}/v1", "https://{metadata.server}.example.com/v1"} {
		_, err := ParseManifest(minimal("endpoints:\n  api_base: " + template + "\n" +
			"capture:\n  - name: server\n    from: callback_query\n    key: server\n"))
		s.ErrorContains(err, "endpoints.api_base: {metadata.server} would pick the host from the callback query", template)
	}
}

func (s *ManifestSuite) TestATokenResponseValueIsTheWholeOriginOrOutsideTheHost() {
	_, err := ParseManifest(minimal("endpoints:\n  api_base: https://{metadata.region}.example.com/v1\n" +
		"capture:\n  - name: region\n    from: token_response\n    path: $.region\n"))
	s.ErrorContains(err, "endpoints.api_base: {metadata.region} is in the host")
}

func (s *ManifestSuite) TestAWholeOriginCaptureNeedsHostSuffixes() {
	_, err := ParseManifest(minimal("endpoints:\n  api_base: \"{metadata.instance_url}\"\n" +
		"capture:\n  - name: instance_url\n    from: token_response\n    path: $.instance_url\n"))
	s.ErrorContains(err, `endpoints.api_base: {metadata.instance_url} is the whole origin, so capture "instance_url" needs host_suffixes`)
}

func (s *ManifestSuite) TestACallbackValueCannotHaveHostSuffixes() {
	_, err := ParseManifest(minimal("capture:\n  - name: server\n    from: callback_query\n    key: server\n" +
		"    host_suffixes: [.example.com]\n"))
	s.ErrorContains(err, "capture[0].host_suffixes: a callback_query value is never an origin")
}

func (s *ManifestSuite) TestAnInputCannotBeTheWholeOrigin() {
	_, err := ParseManifest(minimal("inputs:\n  - name: base\n    pattern: \"https://.+\"\n" +
		"endpoints:\n  api_base: \"{base}/v1\"\n"))
	s.ErrorContains(err, "endpoints.api_base: {base}: only a captured value with host_suffixes can be the whole origin")
}

// instance_url arrives in the token response and becomes api_base whole, so a hostile or
// broken token endpoint could otherwise point the bearer token at any host.
func (s *ManifestSuite) TestAnOriginCaptureStaysUnderItsHostSuffixes() {
	m := s.load("salesforce")
	resolved, err := m.Resolve("oauth2_code", nil, nil)
	s.Require().NoError(err)
	for _, value := range []string{
		"https://evil.example",
		"https://login.salesforce.com.evil.example",
		"https://evil.example?",
		"https://evil.example#",
		"https://127.0.0.1",
		"https://[::1]",
		"https://169.254.169.254",
		"https://.my.salesforce.com",
		"https://example-org.my.salesforce.com:8443",
		"https://example-org.my.salesforce.com/services",
		"http://example-org.my.salesforce.com",
	} {
		_, err := m.Resolve("oauth2_code", nil, map[string]string{"instance_url": value, "identity_url": "x"})
		s.ErrorContains(err, "{metadata.instance_url}", value)

		token, err := json.Marshal(map[string]string{"instance_url": value, "id": "https://login.salesforce.com/id/00D/005"})
		s.Require().NoError(err)
		_, err = resolved.Apply(nil, token)
		s.ErrorContains(err, "capture instance_url", value)
	}
}

func (s *ManifestSuite) TestAnOriginCaptureIsStoredAsSchemeAndHost() {
	resolved, err := s.load("salesforce").Resolve("oauth2_code", nil, nil)
	s.Require().NoError(err)
	account, err := resolved.Apply(nil, []byte(`{"instance_url":"https://Example-Org.my.salesforce.com/","id":"https://login.salesforce.com/id/00D/005"}`))
	s.Require().NoError(err)
	s.Equal("https://example-org.my.salesforce.com", account.Metadata["instance_url"])
}

func (s *ManifestSuite) TestAVarMustCoverEveryValueOfItsInput() {
	_, err := ParseManifest(minimal("inputs:\n  - name: env\n    enum: [prod, test]\n" +
		"vars:\n  host:\n    from: env\n    values:\n      prod: example.com\n"))
	s.ErrorContains(err, `vars.host.values: no value for env "test"`)
}

func (s *ManifestSuite) TestAnInputWithoutAnEnumOrAPatternIsRejected() {
	_, err := ParseManifest(minimal("inputs:\n  - name: host\n"))
	s.ErrorContains(err, `inputs[0]: input "host" needs an enum or a pattern`)
}

// optionalInputs is a required region beside an optional account id, the shape of WhatsApp's
// phone_number_id and waba_id.
const optionalInputs = "inputs:\n  - name: region\n    enum: [eu, us]\n" +
	"  - name: account\n    pattern: \"[0-9]{1,32}\"\n    optional: true\n"

// A connection made without an optional input has no value for it, not an empty one, so a
// later reader can tell a connection without the account from one with it.
func (s *ManifestSuite) TestAnOptionalInputTheConnectionDoesNotGiveIsLeftOut() {
	m, err := ParseManifest(minimal(optionalInputs))
	s.Require().NoError(err)

	resolved, err := m.Resolve("oauth2_code", map[string]string{"region": "eu"}, nil)

	s.Require().NoError(err)
	s.Equal(map[string]string{"region": "eu"}, resolved.Inputs)
}

func (s *ManifestSuite) TestAnOptionalInputThatIsGivenIsKept() {
	m, err := ParseManifest(minimal(optionalInputs))
	s.Require().NoError(err)

	resolved, err := m.Resolve("oauth2_code", map[string]string{"region": "eu", "account": "102290129340398"}, nil)

	s.Require().NoError(err)
	s.Equal(map[string]string{"region": "eu", "account": "102290129340398"}, resolved.Inputs)
}

// Optional says only that the value may be absent: one that is sent, empty included, still has
// to match the pattern or the enum.
func (s *ManifestSuite) TestAnOptionalInputThatIsGivenIsCheckedLikeAnyOther() {
	m, err := ParseManifest(minimal(optionalInputs +
		"  - name: plan\n    enum: [basic, pro]\n    optional: true\n"))
	s.Require().NoError(err)

	for value, want := range map[string]string{
		"12a":                               `inputs.account must match the pattern "[0-9]{1,32}"`,
		"":                                  `inputs.account must match the pattern "[0-9]{1,32}"`,
		"../123":                            `inputs.account must match the pattern "[0-9]{1,32}"`,
		"123 456":                           `inputs.account must match the pattern "[0-9]{1,32}"`,
		"123456789012345678901234567890123": `inputs.account must match the pattern`,
	} {
		_, err := m.Resolve("oauth2_code", map[string]string{"region": "eu", "account": value}, nil)
		s.ErrorContains(err, want, value)
	}
	_, err = m.Resolve("oauth2_code", map[string]string{"region": "eu", "plan": "free"}, nil)
	s.ErrorContains(err, `inputs.plan must be "basic" or "pro"`)
}

// The control: an input that is not optional is still required beside one that is.
func (s *ManifestSuite) TestARequiredInputBesideAnOptionalOneIsStillRequired() {
	m, err := ParseManifest(minimal(optionalInputs))
	s.Require().NoError(err)

	_, err = m.Resolve("oauth2_code", map[string]string{"account": "102290129340398"}, nil)

	s.ErrorContains(err, `inputs.region must not be empty`)
}

// A default fills the value whenever the connection gives none, so the input is never absent.
func (s *ManifestSuite) TestAnOptionalInputCannotHaveADefault() {
	_, err := ParseManifest(minimal("inputs:\n  - name: region\n    enum: [eu, us]\n    default: eu\n    optional: true\n"))
	s.ErrorContains(err, `inputs[0].optional: input "region" has a default, so it is never absent`)
}

// A template, an identity and a vars entry each need a value on every connection, so none of
// them may name an input a connection can leave out.
func (s *ManifestSuite) TestAnEndpointCannotNameAnOptionalInput() {
	_, err := ParseManifest(minimal(optionalInputs + "endpoints:\n  token: https://example.com/{account}/token\n"))
	s.ErrorContains(err, "endpoints.token: {account} is an optional input, and a connection made without it has no value here: remove optional or the placeholder")
}

func (s *ManifestSuite) TestAnEndpointMayNameARequiredInputBesideAnOptionalOne() {
	_, err := ParseManifest(minimal(optionalInputs + "endpoints:\n  token: https://example.com/{region}/token\n"))
	s.NoError(err)
}

func (s *ManifestSuite) TestAnIdentityCannotNameAnOptionalInput() {
	_, err := ParseManifest(minimal(optionalInputs + "identity: [account]\n"))
	s.ErrorContains(err, `identity[0]: "account" is optional, and an account id cannot be`)
}

func (s *ManifestSuite) TestAVarCannotComeFromAnOptionalInput() {
	_, err := ParseManifest(minimal("inputs:\n  - name: env\n    enum: [prod, test]\n    optional: true\n" +
		"vars:\n  host:\n    from: env\n    values:\n      prod: example.com\n      test: test.example.com\n"))
	s.ErrorContains(err, `vars.host.from: "env" is optional, and a connection made without it has no value for this entry: remove optional or the entry`)
}

// schemeEndpoints is a manifest where client credentials take tokens on a host each connection
// gives, as Salesforce's do, and oauth2_code keeps the login host.
func schemeEndpoints(extra string) []byte {
	return []byte("id: example\nrevision: 1\nname: Example\nschemes: [oauth2_code, oauth2_client_credentials]\n" +
		"inputs:\n  - name: org\n    pattern: '[a-z]+\\.example\\.com'\n    optional: true\n" +
		"endpoints:\n  token: https://login.example.com/token\n  resource: https://mcp.example.com/mcp\n" +
		"  mcp: https://mcp.example.com/mcp\n" + extra)
}

const orgTokens = "scheme_endpoints:\n  oauth2_client_credentials:\n    token: https://{org}/token\n" +
	"    mcp: https://mcp.example.com/mcp\ntool_sources:\n  - kind: mcp\n    endpoint: mcp\n"

// A scheme's own set replaces endpoints whole: a role it leaves out, such as resource, is not
// taken from endpoints. The other scheme's connection gets endpoints as written.
func (s *ManifestSuite) TestASchemesOwnEndpointsAreAllItsConnectionGets() {
	m, err := ParseManifest(schemeEndpoints(orgTokens))
	s.Require().NoError(err)

	credentials, err := m.Resolve("oauth2_client_credentials", map[string]string{"org": "acme.example.com"}, nil)
	s.Require().NoError(err)
	code, err := m.Resolve("oauth2_code", nil, nil)
	s.Require().NoError(err)

	s.Equal(map[string]string{"token": "https://acme.example.com/token", "mcp": "https://mcp.example.com/mcp"}, credentials.Endpoints)
	s.Equal(map[string]string{"token": "https://login.example.com/token", "resource": "https://mcp.example.com/mcp",
		"mcp": "https://mcp.example.com/mcp"}, code.Endpoints)
	s.Equal(map[string]string{}, code.Inputs)
}

// The optional input a scheme's own endpoints name is required for a connection of that scheme,
// so the connection is refused when it is created rather than at its first token.
func (s *ManifestSuite) TestAConnectionWithoutTheInputItsSchemesEndpointsNameIsRefused() {
	m, err := ParseManifest(schemeEndpoints(orgTokens))
	s.Require().NoError(err)

	_, err = m.Resolve("oauth2_client_credentials", nil, nil)

	s.EqualError(err, `inputs.org is required when auth_scheme is "oauth2_client_credentials"`)
}

func (s *ManifestSuite) TestSchemeEndpointsOfASchemeTheManifestDoesNotHaveAreRefused() {
	_, err := ParseManifest(schemeEndpoints("scheme_endpoints:\n  bearer:\n    mcp: https://mcp.example.com/mcp\n"))
	s.ErrorContains(err, `scheme_endpoints.bearer: "bearer" is not in schemes`)
}

// A scheme's endpoints follow the same rules as endpoints, except that they may name an optional input.
func (s *ManifestSuite) TestASchemeEndpointIsCheckedAsAnEndpointIs() {
	for extra, want := range map[string]string{
		"    Token: https://{org}/token\n":       `scheme_endpoints.oauth2_client_credentials.Token: "Token" is not a lowercase identifier`,
		"    token: http://{org}/token\n":        `scheme_endpoints.oauth2_client_credentials.token: must start with https://`,
		"    token: https://{tenant}/token\n":    `scheme_endpoints.oauth2_client_credentials.token: must not have the placeholder "{tenant}"`,
		"    token: https://login.{org}/token\n": "",
	} {
		_, err := ParseManifest(schemeEndpoints("scheme_endpoints:\n  oauth2_client_credentials:\n" + extra))
		if want == "" {
			s.NoError(err, extra)
			continue
		}
		s.ErrorContains(err, want, extra)
	}
}

// A scheme's endpoints may name a captured value as endpoints may, under the same rule.
func (s *ManifestSuite) TestASchemeEndpointMayNameACapturedValueUnderTheRuleOfEndpoints() {
	set := "scheme_endpoints:\n  oauth2_client_credentials:\n    token: https://{org}/token\n    api_base: \"{metadata.instance_url}\"\n" +
		"capture:\n  - name: instance_url\n    from: token_response\n    path: $.instance_url\n"
	_, err := ParseManifest(schemeEndpoints(set + "    host_suffixes: [.example.com]\n"))
	s.NoError(err)
	_, err = ParseManifest(schemeEndpoints(set))
	s.ErrorContains(err, `scheme_endpoints.oauth2_client_credentials.api_base: {metadata.instance_url} is the whole origin, so capture "instance_url" needs host_suffixes`)
}

// A connection of the scheme reads its tools at the source's endpoint, so the scheme's set must
// have that role too.
func (s *ManifestSuite) TestASourceEndpointMissingFromASchemesEndpointsIsRefused() {
	_, err := ParseManifest(schemeEndpoints("scheme_endpoints:\n  oauth2_client_credentials:\n    token: https://{org}/token\n" +
		"tool_sources:\n  - kind: mcp\n    endpoint: mcp\n"))
	s.ErrorContains(err, `tool_sources[0].endpoint: "mcp" is not declared in scheme_endpoints.oauth2_client_credentials`)
}

// A source endpoint missing from two schemes is reported for each scheme, not only the first.
func (s *ManifestSuite) TestASourceEndpointMissingFromEverySchemeIsReportedForEach() {
	_, err := ParseManifest(schemeEndpoints("scheme_endpoints:\n  oauth2_client_credentials:\n    token: https://{org}/token\n" +
		"  oauth2_code:\n    token: https://login.example.com/token\n" +
		"tool_sources:\n  - kind: mcp\n    endpoint: mcp\n"))
	s.ErrorContains(err, `"mcp" is not declared in scheme_endpoints.oauth2_client_credentials`)
	s.ErrorContains(err, `"mcp" is not declared in scheme_endpoints.oauth2_code`)
}

// The set of every scheme is checked, not only the first one by name.
func (s *ManifestSuite) TestASchemeEndpointsOfEverySchemeAreChecked() {
	_, err := ParseManifest(schemeEndpoints("scheme_endpoints:\n  oauth2_client_credentials:\n    token: https://{org}/token\n" +
		"  oauth2_code:\n    token: http://login.example.com/token\n"))
	s.ErrorContains(err, `scheme_endpoints.oauth2_code.token: must start with https://`)
	_, err = ParseManifest(schemeEndpoints("scheme_endpoints:\n  oauth2_client_credentials:\n    token: https://{org}/token\n" +
		"  oauth2_jwt_bearer:\n    token: https://login.example.com/token\n"))
	s.ErrorContains(err, `scheme_endpoints.oauth2_jwt_bearer: "oauth2_jwt_bearer" is not in schemes`)
}

// Every role of a scheme's endpoints is checked, not only the first one by name.
func (s *ManifestSuite) TestASchemeEndpointsEveryRoleIsChecked() {
	_, err := ParseManifest(schemeEndpoints("scheme_endpoints:\n  oauth2_client_credentials:\n    mcp: https://mcp.example.com/mcp\n    token: http://{org}/token\n"))
	s.ErrorContains(err, `scheme_endpoints.oauth2_client_credentials.token: must start with https://`)
}

// The check reads every placeholder of every role: zone is the second placeholder of the first
// role, tier is named only by a role in the middle, and org is the only one the last role names.
func (s *ManifestSuite) TestEveryInputASchemesEndpointsNameIsRequired() {
	m, err := ParseManifest([]byte("id: example\nrevision: 1\nname: Example\nschemes: [oauth2_code, oauth2_client_credentials]\n" +
		"inputs:\n  - name: org\n    pattern: '[a-z]+\\.example\\.com'\n    optional: true\n  - name: zone\n    pattern: '[a-z]+'\n    optional: true\n  - name: tier\n    pattern: '[a-z]+'\n    optional: true\n" +
		"endpoints:\n  token: https://login.example.com/token\n  mcp: https://mcp.example.com/mcp\n" +
		"scheme_endpoints:\n  oauth2_client_credentials:\n    api: https://{org}/{zone}\n    token: https://login.example.com/token\n" +
		"    mcp: https://mcp.example.com/mcp\n    mid: https://login.example.com/{tier}\n    web: https://{org}/web\n"))
	s.Require().NoError(err)

	_, err = m.Resolve("oauth2_client_credentials", map[string]string{"zone": "eu", "tier": "gold"}, nil)
	s.EqualError(err, `inputs.org is required when auth_scheme is "oauth2_client_credentials"`)
	_, err = m.Resolve("oauth2_client_credentials", map[string]string{"org": "acme.example.com", "tier": "gold"}, nil)
	s.EqualError(err, `inputs.zone is required when auth_scheme is "oauth2_client_credentials"`)
	_, err = m.Resolve("oauth2_client_credentials", map[string]string{"org": "acme.example.com", "zone": "eu"}, nil)
	s.EqualError(err, `inputs.tier is required when auth_scheme is "oauth2_client_credentials"`)
	_, err = m.Resolve("oauth2_client_credentials", map[string]string{"org": "acme.example.com", "zone": "eu", "tier": "gold"}, nil)
	s.NoError(err)
}

// The source's endpoint must be in the set of every scheme, not only the first one by name.
func (s *ManifestSuite) TestASourceEndpointMissingFromALaterSchemesEndpointsIsRefused() {
	_, err := ParseManifest(schemeEndpoints("scheme_endpoints:\n  oauth2_client_credentials:\n    token: https://{org}/token\n    mcp: https://mcp.example.com/mcp\n" +
		"  oauth2_code:\n    token: https://login.example.com/token\ntool_sources:\n  - kind: mcp\n    endpoint: mcp\n"))
	s.ErrorContains(err, `tool_sources[0].endpoint: "mcp" is not declared in scheme_endpoints.oauth2_code`)
}

// An input that is not optional marshals as it did before the field existed, so the seeder
// finds every stored built-in with inputs unchanged (store.sameManifest).
func (s *ManifestSuite) TestAnInputThatIsNotOptionalMarshalsWithoutIt() {
	raw, err := json.Marshal(Input{Name: "region", Enum: []string{"eu"}})
	s.Require().NoError(err)
	s.JSONEq(`{"name":"region","enum":["eu"]}`, string(raw))
}

func (s *ManifestSuite) TestAHookNameThatIsNotAStringIsRejected() {
	_, err := ParseManifest(minimal("hooks:\n  before_complete: 5\n"))
	s.ErrorContains(err, "a hook name must be a string, not !!int")
}

func (s *ManifestSuite) TestAnchorsAndAliasesAreRejected() {
	_, err := ParseManifest(minimal("hooks:\n  before_complete: &h shopify.check\n  after_token: *h\n"))
	s.ErrorContains(err, "manifest: line 6: anchors and aliases are not allowed")
}

func (s *ManifestSuite) TestAnUnknownHookPointIsRejected() {
	_, err := ParseManifest(minimal("hooks:\n  after_callback: example.check\n"))
	s.ErrorContains(err, `hooks.after_callback: "after_callback" is not one of [before_authorize before_complete after_token]`)
}

func (s *ManifestSuite) TestAnUnknownCaptureSourceIsRejected() {
	_, err := ParseManifest(minimal("capture:\n  - name: team\n    from: header\n    path: $.team\n"))
	s.ErrorContains(err, `capture[0].from: "header" is not one of [token_response id_token callback_query]`)
}

// toolSource is a manifest with two scopes and an mcp source whose tools are extra.
func toolSource(extra string) []byte {
	return minimal("endpoints:\n  mcp: https://mcp.example.com/mcp\nscopes:\n  list: [chat:write, channels:read]\n" +
		"tool_sources:\n  - kind: mcp\n    endpoint: mcp\n    tools:\n" + extra)
}

func (s *ManifestSuite) TestTheScopesAToolNeedsReachTheResolvedManifest() {
	m, err := ParseManifest(toolSource("      - name: list_channels\n        needs_scopes: [channels:read]\n"))
	s.Require().NoError(err)

	resolved, err := m.Resolve("oauth2_code", nil, nil)

	s.Require().NoError(err)
	s.Equal([]SourceRule{{Kind: "mcp", Endpoint: "mcp", Tools: []ToolRule{{Name: "list_channels", NeedsScopes: []string{"channels:read"}}}}}, resolved.ToolSources)
}

// TestAToolMayNeedAScopeTheManifestNeverAsksFor: the source leaves such a tool out (AI-1394),
// so saying so is how a manifest hides a tool no consent can grant.
func (s *ManifestSuite) TestAToolMayNeedAScopeTheManifestNeverAsksFor() {
	m, err := ParseManifest(toolSource("      - name: delete_channel\n        needs_scopes: [channels:read, channels:manage]\n"))
	s.Require().NoError(err)

	resolved, err := m.Resolve("oauth2_code", nil, nil)

	s.Require().NoError(err)
	s.Equal([]ToolRule{{Name: "delete_channel", NeedsScopes: []string{"channels:read", "channels:manage"}}}, resolved.ToolSources[0].Tools)
}

// TestUnaskedScopesAreTheOnesScopesListLeavesOut: what both the mcp source and a config save
// read to leave a tool out.
func (s *ManifestSuite) TestUnaskedScopesAreTheOnesScopesListLeavesOut() {
	m, err := ParseManifest(toolSource("      - name: delete_channel\n        needs_scopes: [channels:read, channels:manage]\n" +
		"      - name: list_channels\n        needs_scopes: [channels:read]\n"))
	s.Require().NoError(err)
	rule := m.ToolSources[0]

	s.Equal([]string{"channels:manage"}, rule.UnaskedScopes(m.Scopes, "delete_channel"))
	s.Empty(rule.UnaskedScopes(m.Scopes, "list_channels"), "every scope it needs is asked for")
	s.Empty(rule.UnaskedScopes(m.Scopes, "post_message"), "the manifest does not name it")
}

// A subset asks for the listed scopes it names, in the list's order, and drops a scope the
// list does not hold.
func (s *ManifestSuite) TestANarrowedPolicyAsksForTheSubsetInTheListsOrder() {
	policy := ScopePolicy{List: []string{"search:read", "chat:write", "files:read"}, Separator: ","}

	narrowed := policy.Narrowed([]string{"files:read", "admin", "search:read"})

	s.Equal(ScopePolicy{List: []string{"search:read", "files:read"}, Separator: ","}, narrowed)
	s.Equal([]string{"search:read", "chat:write", "files:read"}, policy.List, "the policy it was made from is unchanged")
}

// A consent refuses such a subset (consents.askedScopes), so it never falls back to every scope.
func (s *ManifestSuite) TestASubsetThatNamesNoListedScopeLeavesNothingToAskFor() {
	policy := ScopePolicy{List: []string{"search:read", "chat:write"}, Narrowable: true}

	s.Empty(policy.Narrowed([]string{"admin"}).List)
	s.Empty(policy.Asked([]string{"admin"}).List)
}

func (s *ManifestSuite) TestANarrowablePolicyAsksForTheAppsSubset() {
	policy := ScopePolicy{List: []string{"search:read", "chat:write"}, Narrowable: true}

	s.Equal([]string{"chat:write"}, policy.Asked([]string{"chat:write"}).List)
	s.Equal(policy, policy.Asked(nil), "no subset asks for every scope")
}

func (s *ManifestSuite) TestAPolicyThatIsNotNarrowableAsksForItsListWhateverTheSubset() {
	policy := ScopePolicy{List: []string{"search:read", "chat:write"}}

	s.Equal(policy, policy.Asked([]string{"chat:write"}))
	s.Equal(policy, policy.Offered([]string{"chat:write"}, []string{"chat:write"}))
}

// An app that asks for no subset is offered every tool the list covers, whatever the grant.
func (s *ManifestSuite) TestWithoutASubsetTheGrantCutsNoTool() {
	policy := ScopePolicy{List: []string{"search:read", "chat:write"}, Narrowable: true}

	s.Equal(policy, policy.Offered(nil, []string{"chat:write"}))
}

// A grant can hold more than the subset, so the tools follow the scopes both hold.
func (s *ManifestSuite) TestASubsetOffersTheScopesItAndTheGrantBothHold() {
	policy := ScopePolicy{List: []string{"search:read", "chat:write", "files:read"}, Narrowable: true}

	offered := policy.Offered([]string{"search:read", "chat:write"}, []string{"files:read", "chat:write", "search:read.im"})

	s.Equal([]string{"chat:write"}, offered.List)
}

// A connection with no stored grant is unknown, not one granted nothing, so only the subset
// cuts its tools.
func (s *ManifestSuite) TestASubsetWithNoStoredGrantOffersTheSubset() {
	policy := ScopePolicy{List: []string{"search:read", "chat:write"}, Narrowable: true}

	s.Equal([]string{"chat:write"}, policy.Offered([]string{"chat:write"}, nil).List)
}

func (s *ManifestSuite) TestNarrowableReachesTheResolvedManifest() {
	m, err := ParseManifest(minimal("scopes:\n  list: [chat:write]\n  narrowable: true\n"))
	s.Require().NoError(err)

	resolved, err := m.Resolve("oauth2_code", nil, nil)

	s.Require().NoError(err)
	s.True(resolved.Scopes.Narrowable)
}

func (s *ManifestSuite) TestANarrowablePolicyWithoutAListIsRejected() {
	_, err := ParseManifest(minimal("scopes:\n  narrowable: true\n"))

	s.ErrorContains(err, "scopes.narrowable: must be false if scopes.list is empty")
}

// coveredSource is a manifest asking for files.readonly and files.all, whose create_file needs
// files.own, which files.all covers; more YAML under scopes.covered_by in extra.
func coveredSource(extra string) []byte {
	return minimal("endpoints:\n  mcp: https://mcp.example.com/mcp\nscopes:\n  list: [files.readonly, files.all]\n" +
		"  covered_by:\n" + extra + "tool_sources:\n  - kind: mcp\n    endpoint: mcp\n    tools:\n" +
		"      - name: create_file\n        needs_scopes: [files.own]\n")
}

// TestAScopeIsMetByItselfOrByAScopeThatCoversIt: a grant of files.all meets files.own, one of
// files.readonly does not, and covered_by reaches the resolved manifest a validate reads.
func (s *ManifestSuite) TestAScopeIsMetByItselfOrByAScopeThatCoversIt() {
	m, err := ParseManifest(coveredSource("    files.own: [files.all]\n"))
	s.Require().NoError(err)

	resolved, err := m.Resolve("oauth2_code", nil, nil)

	s.Require().NoError(err)
	s.Equal(map[string][]string{"files.own": {"files.all"}}, resolved.Scopes.CoveredBy)
	s.True(resolved.Scopes.Meets([]string{"files.all"}, "files.own"))
	s.True(resolved.Scopes.Meets([]string{"files.own"}, "files.own"))
	s.False(resolved.Scopes.Meets([]string{"files.readonly"}, "files.own"))
	s.False(resolved.Scopes.Meets(nil, "files.own"))
	s.False(resolved.Scopes.Meets([]string{"files.own"}, "files.all"), "covering goes one way")
}

// TestAScopeNoEntryCoversIsMetOnlyByItself: with no covered_by, Meets is the plain membership
// check validate made before it.
func (s *ManifestSuite) TestAScopeNoEntryCoversIsMetOnlyByItself() {
	var none ScopePolicy

	s.True(none.Meets([]string{"files.own"}, "files.own"))
	s.False(none.Meets([]string{"files.all"}, "files.own"))
}

// TestAToolWhoseScopeAnAskedScopeCoversIsAsked: scopes.list asks for files.all, which covers the
// files.own create_file needs, so a consent can grant what it needs.
func (s *ManifestSuite) TestAToolWhoseScopeAnAskedScopeCoversIsAsked() {
	m, err := ParseManifest(coveredSource("    files.own: [files.all]\n"))
	s.Require().NoError(err)
	rule := m.ToolSources[0]

	s.Empty(rule.UnaskedScopes(m.Scopes, "create_file"))
	m.Scopes.CoveredBy = nil
	s.Equal([]string{"files.own"}, rule.UnaskedScopes(m.Scopes, "create_file"))
}

// TestACoveringScopeTheManifestNeverAsksForIsAccepted: a grant may hold a broader scope no
// consent of this connector asks for, such as one moved from a plugin that asked for it.
func (s *ManifestSuite) TestACoveringScopeTheManifestNeverAsksForIsAccepted() {
	m, err := ParseManifest(coveredSource("    files.own: [files.everything]\n"))
	s.Require().NoError(err)

	s.True(m.Scopes.Meets([]string{"files.everything"}, "files.own"))
	s.Equal([]string{"files.own"}, m.ToolSources[0].UnaskedScopes(m.Scopes, "create_file"), "no consent asks for it")
}

func (s *ManifestSuite) TestACoveredByEntryForAScopeNoToolNeedsIsRejected() {
	_, err := ParseManifest(coveredSource("    files.own: [files.all]\n    files.other: [files.all]\n"))
	s.ErrorContains(err, `scopes.covered_by.files.other: "files.other" is a scope no tool needs`)
}

func (s *ManifestSuite) TestAnEmptyCoveredByListIsRejected() {
	_, err := ParseManifest(coveredSource("    files.own: []\n"))
	s.ErrorContains(err, "scopes.covered_by.files.own: is empty")
}

func (s *ManifestSuite) TestANullCoveredByListIsRejected() {
	_, err := ParseManifest(coveredSource("    files.own: null\n"))
	s.ErrorContains(err, "scopes.covered_by.files.own: is empty")
}

func (s *ManifestSuite) TestAnEmptyCoveringScopeIsRejected() {
	_, err := ParseManifest(coveredSource("    files.own: [files.all, \"\"]\n"))
	s.ErrorContains(err, "scopes.covered_by.files.own[1]: is empty")
}

func (s *ManifestSuite) TestAScopeCannotCoverItself() {
	_, err := ParseManifest(coveredSource("    files.own: [files.own]\n"))
	s.ErrorContains(err, "scopes.covered_by.files.own[0]: is the scope it covers")
}

func (s *ManifestSuite) TestACoveringScopeListedTwiceIsRejected() {
	_, err := ParseManifest(coveredSource("    files.own: [files.all, files.all]\n"))
	s.ErrorContains(err, `scopes.covered_by.files.own[1]: "files.all" is listed twice`)
}

func (s *ManifestSuite) TestCoveredByThatIsNotAMapIsRejected() {
	_, err := ParseManifest(coveredSource("    - files.all\n"))
	s.ErrorContains(err, "cannot unmarshal !!seq into map[string][]string")
}

func (s *ManifestSuite) TestACoveringScopeThatIsNotAListIsRejected() {
	_, err := ParseManifest(coveredSource("    files.own: files.all\n"))
	s.ErrorContains(err, "cannot unmarshal !!str `files.all` into []string")
}

// TestAnEmptyOrNullCoveredByIsNoEntry: it parses, covers nothing, and marshals as a manifest
// without it does, so a stored manifest's JSON stays as it was.
func (s *ManifestSuite) TestAnEmptyOrNullCoveredByIsNoEntry() {
	without, err := ParseManifest(toolSource("      - name: send\n        needs_scopes: [chat:write]\n"))
	s.Require().NoError(err)
	want, err := json.Marshal(without)
	s.Require().NoError(err)
	for _, value := range []string{"{}", "null"} {
		m, err := ParseManifest([]byte(strings.Replace(string(toolSource("      - name: send\n        needs_scopes: [chat:write]\n")),
			"tool_sources:", "  covered_by: "+value+"\ntool_sources:", 1)))
		s.Require().NoError(err, value)
		got, err := json.Marshal(m)
		s.Require().NoError(err)

		s.JSONEq(string(want), string(got), value)
		s.False(m.Scopes.Meets([]string{"channels:read"}, "chat:write"), value)
	}
}

// TestTheMCPSourceIsTheFirstOfThatKind: a source of another kind is not the one whose tool rules
// leave a tool out, wherever it sits.
func (s *ManifestSuite) TestTheMCPSourceIsTheFirstOfThatKind() {
	other := SourceRule{Kind: "rest", Tools: []ToolRule{{Name: "t", NeedsScopes: []string{"a"}}}}
	first := SourceRule{Kind: SourceKindMCP, Endpoint: "first"}
	second := SourceRule{Kind: SourceKindMCP, Endpoint: "second"}

	s.Equal(&first, MCPSource([]SourceRule{other, first, second}))
	s.Nil(MCPSource([]SourceRule{other}))
}

func (s *ManifestSuite) TestAToolNamedTwiceIsRejected() {
	_, err := ParseManifest(toolSource("      - name: send\n        needs_scopes: [chat:write]\n      - name: send\n        needs_scopes: [chat:write]\n"))
	s.ErrorContains(err, `tool_sources[0].tools[1].name: "send" is named twice`)
}

func (s *ManifestSuite) TestAToolNeedingNoScopeIsRejected() {
	_, err := ParseManifest(toolSource("      - name: send\n        needs_scopes: []\n"))
	s.ErrorContains(err, "tool_sources[0].tools[0].needs_scopes: is required")
}

// headerSource is a manifest with an mcp source whose headers are extra.
func headerSource(extra string) []byte {
	return minimal("endpoints:\n  mcp: https://mcp.example.com/mcp\ntool_sources:\n  - kind: mcp\n    endpoint: mcp\n    headers:\n" + extra)
}

func (s *ManifestSuite) TestASourcesHeadersReachTheResolvedManifest() {
	m, err := ParseManifest(headerSource("      X-MCP-Toolsets: default,actions\n"))
	s.Require().NoError(err)

	resolved, err := m.Resolve("oauth2_code", nil, nil)

	s.Require().NoError(err)
	s.Equal(map[string]string{"X-MCP-Toolsets": "default,actions"}, resolved.ToolSources[0].Headers)
}

func (s *ManifestSuite) TestASourceCannotSetAHeaderTheCredentialTheConnectionOrMCPWrites() {
	for _, name := range []string{"Authorization", "Proxy-Authorization", "cookie", "Host", "Content-Length", "Connection", "Proxy-Connection", "Keep-Alive", "TE", "Trailer", "Transfer-Encoding", "Upgrade", "Accept", "Content-Type", "Last-Event-ID", "Mcp-Session-Id", "MCP-Protocol-Version", "Mcp-Method"} {
		_, err := ParseManifest(headerSource("      " + name + ": x\n"))
		s.ErrorContains(err, "tool_sources[0].headers."+name+": is written by the credential, the HTTP connection or the MCP transport", name)
	}
}

func (s *ManifestSuite) TestASourceHeaderNamedTwiceInAnotherCaseIsRejected() {
	_, err := ParseManifest(headerSource("      X-Toolsets: a\n      x-toolsets: b\n"))
	s.ErrorContains(err, "tool_sources[0].headers.x-toolsets: is named twice, in another case")
}

func (s *ManifestSuite) TestASourceHeaderNeedsAHeaderNameAndAOneLineValue() {
	_, err := ParseManifest(headerSource("      \"X Toolsets\": a\n"))
	s.ErrorContains(err, `tool_sources[0].headers.X Toolsets: "X Toolsets" is not a header name`)
	for _, value := range []string{`""`, `"a\r\nX-Injected: b"`, `" a"`, `"a\tb"`, `"a  b"`} {
		_, err = ParseManifest(headerSource("      X-Toolsets: " + value + "\n"))
		s.ErrorContains(err, "tool_sources[0].headers.X-Toolsets: is not visible ASCII words separated by single spaces", value)
	}
}

func (s *ManifestSuite) TestAnUnknownClientAuthMethodIsRejected() {
	_, err := ParseManifest(minimal("client:\n  auth_method: client_secret_jwt\n"))
	s.ErrorContains(err, `client.auth_method: "client_secret_jwt" is not one of`)
}

func (s *ManifestSuite) TestAProviderAppTheRouterCreatesIsAClientRegistration() {
	m, err := ParseManifest(minimal("client:\n  registration: [managed, customer]\n"))
	s.Require().NoError(err)
	s.Equal([]ClientRegistrationMethod{ClientManaged, ClientCustomer}, m.Client.Registration)
}

func (s *ManifestSuite) TestAnUnknownClientRegistrationIsRejected() {
	_, err := ParseManifest(minimal("client:\n  registration: [brokered]\n"))
	s.ErrorContains(err, `client.registration[0]: "brokered" is not one of [operator customer managed dcr cimd]`)
}

func (s *ManifestSuite) TestACapOnCallsInFlightReachesTheResolvedManifest() {
	parsed, err := ParseManifest(minimal("rate_limit:\n  max_concurrent_calls: 4\n"))
	s.Require().NoError(err)
	resolved, err := parsed.Resolve("oauth2_code", nil, nil)
	s.Require().NoError(err)
	s.Equal(4, resolved.RateLimit.MaxConcurrentCalls)
}

func (s *ManifestSuite) TestANegativeCapOnCallsInFlightIsRejected() {
	_, err := ParseManifest(minimal("rate_limit:\n  max_concurrent_calls: -1\n"))
	s.ErrorContains(err, "rate_limit.max_concurrent_calls: cannot be negative")
}

// A manifest without a cap marshals as it did before the field existed, so the seeder finds
// a stored built-in unchanged (store.sameManifest).
func (s *ManifestSuite) TestAManifestWithoutACapOnCallsInFlightMarshalsWithoutIt() {
	parsed, err := ParseManifest(minimal("rate_limit:\n  per: app\n"))
	s.Require().NoError(err)
	raw, err := json.Marshal(parsed)
	s.Require().NoError(err)
	s.Contains(string(raw), `"rate_limit":{"per":"app"}`)
}

func (s *ManifestSuite) TestAnUnknownFieldIsRejected() {
	_, err := ParseManifest(minimal("scope_separator: \",\"\n"))
	s.ErrorContains(err, "field scope_separator not found")
}

// toolSources is one mcp source, as the YAML of minimal's manifest writes it under a field name.
func toolSources(field string) string {
	return "endpoints:\n  mcp: https://example.com/mcp\n" + field + ":\n  - kind: mcp\n    endpoint: mcp\n"
}

func (s *ManifestSuite) TestAManifestWithTheOldNameSourcesReadsAsOneWithToolSources() {
	current, err := ParseManifest(minimal(toolSources("tool_sources")))
	s.Require().NoError(err)
	s.Equal([]SourceRule{{Kind: SourceKindMCP, Endpoint: "mcp"}}, current.ToolSources)

	old, err := ParseManifest(minimal(toolSources("sources")))
	s.Require().NoError(err)
	s.Equal(current, old)
}

func (s *ManifestSuite) TestAManifestWithBothSourcesAndToolSourcesIsRefused() {
	for name, extra := range map[string]string{
		"both lists":         toolSources("tool_sources") + "sources:\n  - kind: mcp\n    endpoint: mcp\n",
		"an empty new list":  toolSources("sources") + "tool_sources: []\n",
		"an empty old list":  toolSources("tool_sources") + "sources: []\n",
		"the old name first": toolSources("sources") + "tool_sources:\n  - kind: mcp\n    endpoint: mcp\n",
	} {
		_, err := ParseManifest(minimal(extra))
		s.EqualError(err, "manifest: sources and tool_sources are both set: sources is the old name, so keep only tool_sources", name)
	}
}

func (s *ManifestSuite) TestAnOldNameThatIsNotAListIsRefused() {
	for name, extra := range map[string]string{
		"a string":  "sources: mcp\n",
		"an object": "sources: {kind: mcp}\n",
	} {
		_, err := ParseManifest(minimal(extra))
		s.ErrorContains(err, "cannot unmarshal", name)
	}
	// A null is no list, as a null tool_sources is.
	m, err := ParseManifest(minimal("sources: null\n"))
	s.Require().NoError(err)
	s.Nil(m.ToolSources)
}

// A manifest is stored under the JSON key sources, so a router from before the rename, an older pod in a rolling
// deploy or a rollback, reads its tool sources. That router's Manifest is this one with ToolSources named Sources and
// tagged json:"sources"; every other field is the same, so the one field is the shape to check.
func (s *ManifestSuite) TestAStoredManifestReadsWithItsToolSourcesOnARouterFromBeforeTheRename() {
	current := s.load("github")
	s.Require().NotEmpty(current.ToolSources)
	stored, err := json.Marshal(current)
	s.Require().NoError(err)

	var before struct {
		Sources []SourceRule `json:"sources"`
	}
	s.Require().NoError(json.Unmarshal(stored, &before))
	s.Equal(current.ToolSources, before.Sources)
	s.NotContains(string(stored), "tool_sources")
}

func (s *ManifestSuite) TestAStoredManifestWithTheNewNameToolSourcesReadsAsOneWithSources() {
	current := s.load("github")
	stored, err := json.Marshal(current)
	s.Require().NoError(err)
	s.Require().Contains(string(stored), `"sources":[`)

	var renamed Manifest
	s.Require().NoError(json.Unmarshal([]byte(strings.Replace(string(stored), `"sources":`, `"tool_sources":`, 1)), &renamed))
	s.Equal(current, renamed)
}

func (s *ManifestSuite) TestAStoredManifestWithBothSourcesAndToolSourcesIsRefused() {
	source := `[{"kind":"mcp","endpoint":"mcp"}]`
	for name, raw := range map[string]string{
		"both lists":        `{"id":"example","tool_sources":` + source + `,"sources":` + source + `}`,
		"an empty new list": `{"id":"example","tool_sources":[],"sources":` + source + `}`,
		"an empty old list": `{"id":"example","tool_sources":` + source + `,"sources":[]}`,
	} {
		var m Manifest
		s.EqualError(json.Unmarshal([]byte(raw), &m),
			"sources and tool_sources are both set: sources is the old name, so keep only tool_sources", name)
	}
	// A null is no list, so it names nothing twice.
	var m Manifest
	s.Require().NoError(json.Unmarshal([]byte(`{"id":"example","tool_sources":`+source+`,"sources":null}`), &m))
	s.Equal([]SourceRule{{Kind: SourceKindMCP, Endpoint: "mcp"}}, m.ToolSources)
	s.Error(json.Unmarshal([]byte(`{"id":"example","sources":"mcp"}`), &m), "a string")
}

func (s *ManifestSuite) TestAManifestStoredAsJSONReadsBackTheSame() {
	for _, id := range []string{"salesforce", "shopify", "microsoft"} {
		m := s.load(id)
		raw, err := json.Marshal(m)
		s.Require().NoError(err)
		back, err := ParseManifest(raw)
		s.Require().NoError(err, id)
		s.Equal(m, back, id)
	}
}

func (s *ManifestSuite) TestASandboxBlockIsReadAndEveryConnectionResolvesIt() {
	parsed, err := ParseManifest(minimal("sandbox:\n  env: _EXAMPLE_TOKEN2\n  hosts: [api.example.com, \"*.example.org\"]\n"))
	s.Require().NoError(err)
	want := &SandboxRule{Env: "_EXAMPLE_TOKEN2", Hosts: []string{"api.example.com", "*.example.org"}}
	s.Equal(want, parsed.Sandbox)

	resolved, err := parsed.Resolve("oauth2_code", nil, nil)
	s.Require().NoError(err)
	s.Equal(want, resolved.Sandbox)
}

func (s *ManifestSuite) TestASandboxEnvIsAnUpperCaseEnvVarName() {
	for _, env := range []string{`""`, "example_token", "Example_TOKEN", "1TOKEN", "EXAMPLE-TOKEN", "EXAMPLE.TOKEN"} {
		_, err := ParseManifest(minimal("sandbox:\n  env: " + env + "\n  hosts: [api.example.com]\n"))

		s.ErrorContains(err, "sandbox.env:", env)
		s.ErrorContains(err, "is not an env var name", env)
	}
	_, err := ParseManifest(minimal("sandbox:\n  hosts: [api.example.com]\n"))
	s.ErrorContains(err, "sandbox.env:", "a block without env")
}

func (s *ManifestSuite) TestASandboxNeedsAHost() {
	for _, hosts := range []string{"\n  hosts: []\n", "\n"} {
		_, err := ParseManifest(minimal("sandbox:\n  env: EXAMPLE_TOKEN" + hosts))

		s.ErrorContains(err, "sandbox.hosts: is empty", hosts)
	}
}

// Daytona's allowlist takes hostnames only and exact or *. ones
// (https://www.daytona.io/docs/en/secrets.md); a wildcard over a top-level domain or a
// one-label name would send the credential to hosts nobody listed.
func (s *ManifestSuite) TestASandboxHostIsALowercaseHostNameOrAWildcardDomain() {
	for _, host := range []string{
		"https://api.example.com", "api.example.com:443", "api.example.com/v1", "api.example.com?a=1",
		"user@api.example.com", "API.example.com", "Api.example.com", "aPi.example.com", "apI.example.com", "api.Example.com", "api.eXample.com", "api.examplE.com",
		"api.*.example.com", "*example.com", "**.example.com",
		"*", "*.com", "localhost", "api.example.com.", "-api.example.com", "api-.example.com", "api..example.com",
		"api.example.com ", "",
		"*.*.example.com",
		"1.2.3.4", "127.0.0.1", "169.254.169.254", "10.0.0.1", "10.0.0.9", "0x7f.0.0.1", "1.2.3.0x4", "0x7f.0x0.0x0.0x1", "a.0x7f000001", "*.0.0.1", "example.123",
		"::1", "2001:db8::1", "[::1]", "[2001:db8::1]",
	} {
		_, err := ParseManifest(minimal("sandbox:\n  env: EXAMPLE_TOKEN\n  hosts: [api.example.org, \"" + host + "\"]\n"))

		s.ErrorContains(err, "sandbox.hosts[1]:", host)
		s.ErrorContains(err, "is not a lowercase host name or *. and a domain", host)
		s.NotContains(err.Error(), "sandbox.hosts[0]", host)
	}
	for _, host := range []string{"example.com", "a.b.example.com", "x-1.example.com", "*.example.com", "*.api.example.com"} {
		_, err := ParseManifest(minimal("sandbox:\n  env: EXAMPLE_TOKEN\n  hosts: [\"" + host + "\"]\n"))

		s.NoError(err, host)
	}
}

// A read names a host of the block, a method in upper case as a client sends it (RFC 9110
// section 9.1), and a path.Match pattern from the path's leading slash. A GraphQL read takes a
// POST and leaves its method out, so a router that predates it matches it to no request; a SQL
// read and an LFS read do the same, and a read is one of them at most.
func (s *ManifestSuite) TestASandboxReadIsAMethodToAPathOfOneOfItsHosts() {
	block := "sandbox:\n  env: EXAMPLE_TOKEN\n  hosts: [api.example.com, \"*.example.org\"]\n  reads:\n"
	parsed, err := ParseManifest(minimal(block + "    - {host: api.example.com, method: POST, path: /*/*/git-upload-pack}\n" +
		"    - {host: \"*.example.org\", method: QUERY, path: /search}\n" +
		"    - {host: api.example.com, path: /graphql, graphql: true}\n" +
		"    - {host: api.example.com, path: /v2/projects/*/queries, sql: true}\n" +
		"    - {host: api.example.com, path: /*/*/info/lfs/objects/batch, lfs: true}\n"))
	s.Require().NoError(err)
	s.Equal([]SandboxRead{{Host: "api.example.com", Method: "POST", Path: "/*/*/git-upload-pack"},
		{Host: "*.example.org", Method: "QUERY", Path: "/search"},
		{Host: "api.example.com", Path: "/graphql", GraphQL: true},
		{Host: "api.example.com", Path: "/v2/projects/*/queries", SQL: true},
		{Host: "api.example.com", Path: "/*/*/info/lfs/objects/batch", LFS: true}}, parsed.Sandbox.Reads)

	for read, field := range map[string]string{
		"{host: other.example.com, method: POST, path: /x}":                    "sandbox.reads[0].host:",
		"{host: example.org, method: POST, path: /x}":                          "sandbox.reads[0].host:",
		"{host: \"\", method: POST, path: /x}":                                 "sandbox.reads[0].host:",
		"{method: POST, path: /x}":                                             "sandbox.reads[0].host:",
		"{host: api.example.com, method: post, path: /x}":                      "sandbox.reads[0].method:",
		"{host: api.example.com, method: \"PO ST\", path: /x}":                 "sandbox.reads[0].method:",
		"{host: api.example.com, method: \"\", path: /x}":                      "sandbox.reads[0].method:",
		"{host: api.example.com, path: /x}":                                    "sandbox.reads[0].method:",
		"{host: api.example.com, method: POST, path: x/y}":                     "sandbox.reads[0].path:",
		"{host: api.example.com, method: POST, path: \"\"}":                    "sandbox.reads[0].path:",
		"{host: api.example.com, method: POST, path: \"/[\"}":                  "sandbox.reads[0].path:",
		"{host: api.example.com, method: POST}":                                "sandbox.reads[0].path:",
		"{host: api.example.com, method: POST, path: /graphql, graphql: true}": "sandbox.reads[0].method:",
		"{host: api.example.com, method: GET, path: /graphql, graphql: true}":  "sandbox.reads[0].method:",
		"{host: api.example.com, path: /graphql, graphql: false}":              "sandbox.reads[0].method:",
		"{host: other.example.com, path: /graphql, graphql: true}":             "sandbox.reads[0].host:",
		"{host: api.example.com, path: graphql, graphql: true}":                "sandbox.reads[0].path:",
		"{host: api.example.com, method: POST, path: /q, sql: true}":           "sandbox.reads[0].method:",
		"{host: api.example.com, path: /q, sql: false}":                        "sandbox.reads[0].method:",
		"{host: other.example.com, path: /q, sql: true}":                       "sandbox.reads[0].host:",
		"{host: api.example.com, path: q, sql: true}":                          "sandbox.reads[0].path:",
		"{host: api.example.com, path: /q, sql: true, graphql: true}":          "sandbox.reads[0].sql:",
		"{host: api.example.com, method: POST, path: /b, lfs: true}":           "sandbox.reads[0].method:",
		"{host: api.example.com, path: /b, lfs: false}":                        "sandbox.reads[0].method:",
		"{host: other.example.com, path: /b, lfs: true}":                       "sandbox.reads[0].host:",
		"{host: api.example.com, path: b, lfs: true}":                          "sandbox.reads[0].path:",
		"{host: api.example.com, path: /b, lfs: true, graphql: true}":          "sandbox.reads[0].lfs:",
		"{host: api.example.com, path: /b, lfs: true, sql: true}":              "sandbox.reads[0].lfs:",
	} {
		_, err := ParseManifest(minimal(block + "    - " + read + "\n"))

		s.ErrorContains(err, field, read)
	}
	_, err = ParseManifest(minimal(block + "    - {host: api.example.com, method: POST, path: /x, body: query}\n"))
	s.ErrorContains(err, "field body not found", "an unknown field")
	_, err = ParseManifest(minimal(block + "    - {host: api.example.com, method: [POST], path: /x}\n"))
	s.Error(err, "a method that is no string")
	_, err = ParseManifest(minimal(block + "    - {host: api.example.com, path: /x, graphql: queries}\n"))
	s.Error(err, "graphql that is no bool")
	_, err = ParseManifest(minimal(block + "    - {host: api.example.com, path: /x, sql: select}\n"))
	s.Error(err, "sql that is no bool")
	_, err = ParseManifest(minimal(block + "    - {host: api.example.com, path: /x, lfs: download}\n"))
	s.Error(err, "lfs that is no bool")
}

// An LFS read's downloads are hosts written as sandbox.hosts are, which the egress reaches with no
// token: none may be a host sandbox.hosts cover, which get it, and only an LFS read has them.
func (s *ManifestSuite) TestAnLFSReadsDownloadsAreHostsThatGetNoCredential() {
	block := "sandbox:\n  env: EXAMPLE_TOKEN\n  hosts: [api.example.com, \"*.example.org\"]\n  reads:\n"
	parsed, err := ParseManifest(minimal(block + "    - {host: api.example.com, path: /b, lfs: true, downloads: [media.example.net, \"*.cdn.example.net\"]}\n"))
	s.Require().NoError(err)
	s.Equal([]SandboxRead{{Host: "api.example.com", Path: "/b", LFS: true, Downloads: []string{"media.example.net", "*.cdn.example.net"}}},
		parsed.Sandbox.Reads)

	for read, field := range map[string]string{
		"{host: api.example.com, method: POST, path: /b, downloads: [media.example.net]}":          "sandbox.reads[0].downloads:",
		"{host: api.example.com, path: /b, graphql: true, downloads: [media.example.net]}":         "sandbox.reads[0].downloads:",
		"{host: api.example.com, path: /b, lfs: true, downloads: [api.example.com]}":               "sandbox.reads[0].downloads[0]:",
		"{host: api.example.com, path: /b, lfs: true, downloads: [\"*.example.org\"]}":             "sandbox.reads[0].downloads[0]:",
		"{host: api.example.com, path: /b, lfs: true, downloads: [media.example.org]}":             "sandbox.reads[0].downloads[0]:",
		"{host: api.example.com, path: /b, lfs: true, downloads: [example.org]}":                   "sandbox.reads[0].downloads[0]:",
		"{host: api.example.com, path: /b, lfs: true, downloads: [\"*.a.example.org\"]}":           "sandbox.reads[0].downloads[0]:",
		"{host: api.example.com, path: /b, lfs: true, downloads: [\"https://media.example.net\"]}": "sandbox.reads[0].downloads[0]:",
		"{host: api.example.com, path: /b, lfs: true, downloads: [Media.example.net]}":             "sandbox.reads[0].downloads[0]:",
		"{host: api.example.com, path: /b, lfs: true, downloads: [\"1.2.3.4\"]}":                   "sandbox.reads[0].downloads[0]:",
		"{host: api.example.com, path: /b, lfs: true, downloads: [\"media.example.net:443\"]}":     "sandbox.reads[0].downloads[0]:",
		"{host: api.example.com, path: /b, lfs: true, downloads: [\"\"]}":                          "sandbox.reads[0].downloads[0]:",
		"{host: api.example.com, path: /b, lfs: true, downloads: [com]}":                           "sandbox.reads[0].downloads[0]:",
	} {
		_, err := ParseManifest(minimal(block + "    - " + read + "\n"))

		s.ErrorContains(err, field, read)
	}
}

// A block without reads marshals as it did before the field existed, so the seeder finds
// Google Drive's revision 6 unchanged (store.sameManifest).
func (s *ManifestSuite) TestASandboxWithoutReadsMarshalsWithoutThem() {
	parsed, err := ParseManifest(minimal("sandbox:\n  env: EXAMPLE_TOKEN\n  hosts: [api.example.com]\n"))
	s.Require().NoError(err)
	raw, err := json.Marshal(parsed.Sandbox)
	s.Require().NoError(err)
	s.JSONEq(`{"env":"EXAMPLE_TOKEN","hosts":["api.example.com"]}`, string(raw))
}

// A manifest without sandbox marshals as it did before the field existed, so the seeder finds
// every stored built-in unchanged (store.sameManifest), and resolves without one.
func (s *ManifestSuite) TestAManifestWithoutSandboxMarshalsAndResolvesWithoutIt() {
	parsed, err := ParseManifest(minimal(""))
	s.Require().NoError(err)
	raw, err := json.Marshal(parsed)
	s.Require().NoError(err)
	s.NotContains(string(raw), "sandbox")

	resolved, err := parsed.Resolve("oauth2_code", nil, nil)
	s.Require().NoError(err)
	s.Nil(resolved.Sandbox)
}

// credential_check may carry a fixed query string, both plain and after a path placeholder,
// and in scheme_endpoints too.
func (s *ManifestSuite) TestCredentialCheckMayCarryAFixedQueryString() {
	plain, err := ParseManifest(minimal("endpoints:\n  credential_check: https://api.example.com/v1/retailers?postal_code=94107&country_code=US\n"))
	s.Require().NoError(err)
	resolved, err := plain.Resolve("oauth2_code", nil, nil)
	s.Require().NoError(err)
	s.Equal("https://api.example.com/v1/retailers?postal_code=94107&country_code=US", resolved.Endpoints[CredentialCheck])

	withPath, err := ParseManifest(minimal("inputs:\n  - name: account\n    pattern: '[0-9]+'\n" +
		"endpoints:\n  credential_check: https://api.example.com/v1/{account}/profile?fields=id\n"))
	s.Require().NoError(err)
	resolved, err = withPath.Resolve("oauth2_code", map[string]string{"account": "42"}, nil)
	s.Require().NoError(err)
	s.Equal("https://api.example.com/v1/42/profile?fields=id", resolved.Endpoints[CredentialCheck])

	perScheme, err := ParseManifest(schemeEndpoints("scheme_endpoints:\n  oauth2_client_credentials:\n" +
		"    mcp: https://mcp.example.com/mcp\n    credential_check: https://{org}/check?scope=read\n" +
		"tool_sources:\n  - kind: mcp\n    endpoint: mcp\n"))
	s.Require().NoError(err)
	resolved, err = perScheme.Resolve("oauth2_client_credentials", map[string]string{"org": "acme.example.com"}, nil)
	s.Require().NoError(err)
	s.Equal("https://acme.example.com/check?scope=read", resolved.Endpoints[CredentialCheck])
}

// Endpoints other than credential_check refuse a query string at Resolve, both when written in
// the template and when a vars entry would add one.
func (s *ManifestSuite) TestOtherEndpointsRefuseAQueryString() {
	for role, raw := range map[string]string{
		"mcp":      "https://mcp.example.com/mcp?a=1",
		"token":    "https://api.example.com/token?a=1",
		"api_base": "https://api.example.com/v1?",
	} {
		parsed, err := ParseManifest(minimal("endpoints:\n  " + role + ": " + raw + "\n"))
		s.Require().NoError(err, role)
		_, err = parsed.Resolve("oauth2_code", nil, nil)
		s.ErrorContains(err, "endpoints."+role, role)
		s.ErrorContains(err, "is not an https URL without userinfo, query or fragment", role)
	}

	viaVar, err := ParseManifest(minimal("inputs:\n  - name: env\n    enum: [prod]\n" +
		"vars:\n  path:\n    from: env\n    values: {prod: 'check?a=1'}\n" +
		"endpoints:\n  token: https://api.example.com/{path}\n"))
	s.Require().NoError(err)
	_, err = viaVar.Resolve("oauth2_code", map[string]string{"env": "prod"}, nil)
	s.ErrorContains(err, "endpoints.token")
	s.ErrorContains(err, "is not an https URL without userinfo, query or fragment")
}

// A tool source cannot point at credential_check, because credential_check may carry a fixed
// query string and a tool source's base URL must not.
func (s *ManifestSuite) TestAToolSourceCannotNameCredentialCheck() {
	for _, kind := range []string{SourceKindMCP, SourceKindHTTP} {
		extra := "endpoints:\n  credential_check: https://api.example.com/check?a=1\n" +
			"tool_sources:\n  - kind: " + kind + "\n    endpoint: credential_check\n"
		if kind == SourceKindHTTP {
			extra += "    http_tools:\n      - name: list\n        description: List items.\n        method: GET\n        path: /items\n"
		}
		_, err := ParseManifest(minimal(extra))
		s.ErrorContains(err, `tool_sources[0].endpoint: "credential_check" is only for credential checks, not a tool source`, kind)
	}
}

// A vars entry cannot add a query string to credential_check or alter the fixed query string
// written in the template.
func (s *ManifestSuite) TestCredentialCheckRefusesAVarThatAddsOrChangesTheQueryString() {
	for name, tc := range map[string]struct {
		template string
		val      string
		want     string
	}{
		"adds query to plain template": {
			template: "https://api.example.com/{path}",
			val:      "'check?a=1'",
			want:     "changed the template's query string",
		},
		"smuggles query before fixed query": {
			template: "https://api.example.com/{path}?postal_code=94107&country_code=US",
			val:      "'retailers?evil=1'",
			want:     "changed the template's query string",
		},
		"smuggles bare question mark before fixed query": {
			template: "https://api.example.com/{path}?postal_code=94107&country_code=US",
			val:      "'retailers?'",
			want:     "changed the template's query string",
		},
		"plain var with fixed query passes": {
			template: "https://api.example.com/{path}?postal_code=94107&country_code=US",
			val:      "'retailers'",
		},
	} {
		viaVar, err := ParseManifest(minimal("inputs:\n  - name: env\n    enum: [prod]\n" +
			"vars:\n  path:\n    from: env\n    values: {prod: " + tc.val + "}\n" +
			"endpoints:\n  credential_check: " + tc.template + "\n"))
		s.Require().NoError(err, name)

		resolved, err := viaVar.Resolve("oauth2_code", map[string]string{"env": "prod"}, nil)
		if tc.want == "" {
			s.Require().NoError(err, name)
			s.Equal("https://api.example.com/retailers?postal_code=94107&country_code=US", resolved.Endpoints[CredentialCheck], name)
			continue
		}
		s.ErrorContains(err, "endpoints.credential_check", name)
		s.ErrorContains(err, tc.want, name)
	}
}

// A placeholder after ? in credential_check is refused so no connection input or captured value
// can sit in the query string, and a captured value directly before ? is still refused as in the host.
func (s *ManifestSuite) TestCredentialCheckRefusesAPlaceholderInItsQueryString() {
	for name, body := range map[string]string{
		"input": "inputs:\n  - name: account\n    pattern: '[0-9]+'\n" +
			"endpoints:\n  credential_check: https://api.example.com/check?account={account}\n",
		"capture": "capture:\n  - name: account\n    from: token_response\n    path: $.account\n" +
			"endpoints:\n  credential_check: https://api.example.com/check?account={metadata.account}\n",
		"var": "inputs:\n  - name: env\n    enum: [prod]\n" +
			"vars:\n  code:\n    from: env\n    values: {prod: US}\n" +
			"endpoints:\n  credential_check: https://api.example.com/check?country={code}\n",
	} {
		_, err := ParseManifest(minimal(body))
		s.ErrorContains(err, "is in the query string: a query string must be fixed", name)
	}

	_, err := ParseManifest(minimal("capture:\n  - name: region\n    from: token_response\n    path: $.region\n" +
		"endpoints:\n  credential_check: https://{metadata.region}?a=1\n"))
	s.ErrorContains(err, "endpoints.credential_check: {metadata.region} is in the host")
}

// credential_check still refuses an empty trailing ?, a fragment, and userinfo.
func (s *ManifestSuite) TestCredentialCheckRefusesAnEmptyQueryOrFragmentOrUserinfo() {
	_, err := ParseManifest(minimal("endpoints:\n  credential_check: https://api.example.com/check?\n"))
	s.ErrorContains(err, "endpoints.credential_check: must not end with an empty query")

	for _, raw := range []string{
		"https://api.example.com/check?a=1#top",
		"https://api.example.com/check#",
	} {
		_, err := ParseManifest(minimal("endpoints:\n  credential_check: " + raw + "\n"))
		s.ErrorContains(err, "endpoints.credential_check: must not have a fragment", raw)
	}

	withUserinfo, err := ParseManifest(minimal("endpoints:\n  credential_check: https://user:pass@api.example.com/check?a=1\n"))
	s.Require().NoError(err)
	_, err = withUserinfo.Resolve("oauth2_code", nil, nil)
	s.ErrorContains(err, "endpoints.credential_check")
	s.ErrorContains(err, "is not an https URL without userinfo or fragment")

	for name, val := range map[string]string{
		"trailing question mark": "'check?'",
		"empty fragment":         "'check?a=1#'",
		"fragment":               "'check?a=1#top'",
	} {
		viaVar, err := ParseManifest(minimal("inputs:\n  - name: env\n    enum: [prod]\n" +
			"vars:\n  path:\n    from: env\n    values: {prod: " + val + "}\n" +
			"endpoints:\n  credential_check: https://api.example.com/{path}\n"))
		s.Require().NoError(err, name)
		_, err = viaVar.Resolve("oauth2_code", map[string]string{"env": "prod"}, nil)
		s.ErrorContains(err, "endpoints.credential_check", name)
		s.ErrorContains(err, "is not an https URL without userinfo or fragment", name)
	}
}

func (s *ManifestSuite) TestRenderAndHTTPSUnderRedactAndBoundURLs() {
	longLabel := strings.Repeat("a", quote.Limit+40)
	longHost := "https://" + longLabel + ".example"
	longSF := "https://" + longLabel + ".salesforce.com"
	validSFOrigin := "https://example-org.my.salesforce.com"
	validSFID := "https://login.salesforce.com/id/1"
	sf := s.load("salesforce")
	resolved, err := sf.Resolve("oauth2_code", nil, nil)
	s.Require().NoError(err)

	cases := map[string]struct {
		instance string
		id       string
		want     string
	}{
		"invalidWithUserinfo": {"https://user:pass@example-org.my.salesforce.com:8443/p?tok=secret-val", validSFID, `capture instance_url: "https://example-org.my.salesforce.com:8443" is not an https URL without userinfo, port, query or fragment`},
		"opaque":              {"data:text/plain;base64,secret-val", validSFID, `capture instance_url: "<url>" is not an https URL without userinfo, port, query or fragment`},
		"schemeRelative":      {"//example-org.my.salesforce.com/p?tok=secret-val", validSFID, `capture instance_url: "<url>" is not an https URL without userinfo, port, query or fragment`},
		"originWithPath":      {"https://example-org.my.salesforce.com/services/secret-val", validSFID, `capture instance_url: "https://example-org.my.salesforce.com" is not an https origin of a host alone`},
		"originLong":          {longSF + "/services/secret-val", validSFID, `capture instance_url: "` + longSF[:quote.Limit] + `" is not an https origin of a host alone`},
		"dotSegment":          {validSFOrigin, "https://login.salesforce.com/id/../secret-val", `capture identity_url: "https://login.salesforce.com" has a dot segment in its path (RFC 3986 section 3.3)`},
		"dotLong":             {validSFOrigin, longSF + "/id/../secret-val", `capture identity_url: "` + longSF[:quote.Limit] + `" has a dot segment in its path (RFC 3986 section 3.3)`},
		"ipAddress":           {validSFOrigin, "https://127.0.0.1/id/secret-val", `capture identity_url: "https://127.0.0.1" is an IP address, not a host name`},
		"ipLongZone":          {validSFOrigin, "https://[fe80::1%25" + longLabel + "]", `capture identity_url: "<url>" is an IP address, not a host name`},
		"wrongSuffix":         {validSFOrigin, "https://evil.example/id/secret-val", `capture identity_url: "https://evil.example" is not under [.salesforce.com]`},
		"oversizedHost":       {validSFOrigin, longHost + "/id/secret-val", `capture identity_url: "` + longHost[:quote.Limit] + `" is not under [.salesforce.com]`},
	}
	for name, raw := range unsafeHostTestCases {
		cases["unsafeHost_"+name] = struct {
			instance string
			id       string
			want     string
		}{raw, validSFID, `capture instance_url: "<url>" is not an https origin of a host alone`}
	}
	for name, tc := range cases {
		token, err := json.Marshal(map[string]string{"instance_url": tc.instance, "id": tc.id})
		s.Require().NoError(err, name)
		_, err = resolved.Apply(nil, token)
		s.EqualError(err, tc.want, name)
	}

	qb := s.load("quickbooks")
	checkRealm := func(name, value, want string) {
		_, err = qb.Resolve("oauth2_code", nil, map[string]string{"realm_id": value})
		s.ErrorContains(err, fmt.Sprintf(`{metadata.realm_id}: %q has characters outside RFC 3986 unreserved`, want), name)
	}
	for name, tc := range map[string]struct {
		value string
		want  string
	}{
		"validURL":         {"https://evil.example/cb?tok=secret-val", "https://evil.example"},
		"spacedQuery":      {"https://evil.example/cb?a=b c&tok=secret-val", "https://evil.example"},
		"spacedHost":       {"https://bad host/cb?tok=secret-val", "<url>"},
		"schemeRelative":   {"//evil.example/cb?tok=secret-val", "<url>"},
		"relativePath":     {"/cb?tok=secret-val", "<url>"},
		"opaqueURL":        {"data:text/plain;base64,qb-secret", "<url>"},
		"ipv6ZoneURL":      {"https://[fe80::1%25qb-zone]/cb?tok=secret-val", "<url>"},
		"nbspHostURL":      {"https://qb.example\u00a0secret/cb?tok=secret-val", "<url>"},
		"invalidParse":     {":bad", ":bad"},
		"nonURLDiagnostic": {nonURLPlaceholder, nonURLPlaceholder},
	} {
		checkRealm(name, tc.value, tc.want)
	}
	for name, value := range map[string]string{
		"singleSlashHTTPS":  "https:/evil.example/cb?tok=secret-val",
		"singleSlashHTTP":   "http:/evil.example/cb?tok=secret-val",
		"opaqueNullByte":    "data:text/plain;base64,secret-val\x00",
		"opaqueNewline":     "mailto:user@example.com?tok=secret-val\n",
		"schemeNullByte":    "https:evil.example/cb?tok=secret-val\x00",
		"leadingSpacePath":  "   /cb?tok=secret-val",
		"leadingSpaceSlash": "   https:/evil.example/cb?tok=secret-val",
		"embeddedScheme":    "prefix https://evil.example/cb?tok=secret-val",
		"mixedScheme":       "H2+.-:secret-val",
		"upperScheme":       "A:secret-val",
		"lowerUpperScheme":  "aB:secret-val",
		"upperLowerScheme":  "Ab:secret-val",
		"digitScheme":       "a9:secret-val",
		"plusScheme":        "a+:secret-val",
		"dotScheme":         "a.:secret-val",
		"dashScheme":        "a-:secret-val",
	} {
		checkRealm(name, value, "<url>")
	}
	for name, value := range map[string]string{
		"numericPrefixColon": "123:456",
		"spacedPrefixColon":  "foo bar:baz",
	} {
		checkRealm(name, value, value)
	}
	longBad := strings.Repeat("!", quote.Limit+40)
	_, err = qb.Resolve("oauth2_code", nil, map[string]string{"realm_id": longBad})
	s.ErrorContains(err, `{metadata.realm_id}: "`+longBad[:quote.Limit]+`" has characters outside RFC 3986 unreserved`)

	for name, tc := range map[string]struct {
		extra string
		want  string
	}{
		"allowQueryUserinfo": {
			extra: "endpoints:\n  credential_check: https://user:pass@api.example.com/check/secret-path?tok=secret-val\n",
			want:  `manifest "example": endpoints.credential_check: "https://api.example.com" is not an https URL without userinfo or fragment`,
		},
		"allowQueryUserinfoLong": {
			extra: "endpoints:\n  credential_check: https://user:pass@" + longLabel + ".example/check\n",
			want:  fmt.Sprintf(`manifest "example": endpoints.credential_check: %q is not an https URL without userinfo or fragment`, longHost[:quote.Limit]),
		},
		"noQueryUserinfo": {
			extra: "endpoints:\n  token: https://user:pass@api.example.com/token/secret-path\n",
			want:  `manifest "example": endpoints.token: "https://api.example.com" is not an https URL without userinfo, query or fragment`,
		},
		"noQueryUserinfoLong": {
			extra: "endpoints:\n  token: https://user:pass@" + longLabel + ".example/token\n",
			want:  fmt.Sprintf(`manifest "example": endpoints.token: %q is not an https URL without userinfo, query or fragment`, longHost[:quote.Limit]),
		},
		"allowQueryChanged": {
			extra: "inputs:\n  - name: env\n    enum: [prod]\nvars:\n  path:\n    from: env\n    values: {prod: 'retailers?tok=secret-val'}\nendpoints:\n  credential_check: https://api.example.com/{path}?postal_code=94107\n",
			want:  `manifest "example": endpoints.credential_check: "https://api.example.com" changed the template's query string`,
		},
		"allowQueryChangedSpaceAndLong": {
			extra: "inputs:\n  - name: env\n    enum: [prod]\nvars:\n  path:\n    from: env\n    values: {prod: 'check a?tok=secret-val'}\nendpoints:\n  credential_check: " + longHost + "/{path}?postal_code=94107\n",
			want:  fmt.Sprintf(`manifest "example": endpoints.credential_check: %q changed the template's query string`, longHost[:quote.Limit]),
		},
		"noQueryAdded": {
			extra: "inputs:\n  - name: env\n    enum: [prod]\nvars:\n  path:\n    from: env\n    values: {prod: 'token?tok=secret-val'}\nendpoints:\n  token: https://api.example.com/{path}\n",
			want:  `manifest "example": endpoints.token: "https://api.example.com" is not an https URL without userinfo, query or fragment`,
		},
		"noQueryAddedLong": {
			extra: "inputs:\n  - name: env\n    enum: [prod]\nvars:\n  path:\n    from: env\n    values: {prod: 'token?tok=secret-val'}\nendpoints:\n  token: " + longHost + "/{path}\n",
			want:  fmt.Sprintf(`manifest "example": endpoints.token: %q is not an https URL without userinfo, query or fragment`, longHost[:quote.Limit]),
		},
		"invalidRendered": {
			extra: "inputs:\n  - name: env\n    enum: [prod]\nvars:\n  path:\n    from: env\n    values: {prod: '%zz?tok=secret-val'}\nendpoints:\n  token: https://api.example.com/{path}\n",
			want:  `manifest "example": endpoints.token: "<url>" is not an https URL without userinfo, query or fragment`,
		},
	} {
		parsed, err := ParseManifest(minimal(tc.extra))
		s.Require().NoError(err, name)
		var inputs map[string]string
		if len(parsed.Inputs) > 0 {
			inputs = map[string]string{"env": "prod"}
		}
		_, err = parsed.Resolve("oauth2_code", inputs, nil)
		s.EqualError(err, tc.want, name)
	}
}
