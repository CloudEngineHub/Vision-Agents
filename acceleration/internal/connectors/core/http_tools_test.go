package core

import (
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/suite"
)

// HTTPSourceSuite runs the rules of an http source's tools (checkHTTPSource) through Validate.
type HTTPSourceSuite struct {
	suite.Suite
}

func TestHTTPSourceSuite(t *testing.T) {
	suite.Run(t, new(HTTPSourceSuite))
}

// forecast is a valid http tool, which each case changes in one place.
func forecast() HTTPTool {
	return HTTPTool{Name: "get_forecast", Description: "The forecast for a city.", Method: "GET", Path: "/forecast/{city}",
		Parameters: map[string]HTTPParameter{
			"city": {Type: "string", Description: "The city.", Required: true},
			"days": {Type: "integer"},
		}, ReadOnly: true}
}

// httpManifest is a valid manifest whose one source is an http one with tools.
func httpManifest(tools ...HTTPTool) Manifest {
	return Manifest{ID: "example", Revision: 1, Name: "Example", Schemes: []string{"bearer"},
		Endpoints:   map[string]string{SourceKindHTTP: "https://api.example.com/v1"},
		ToolSources: []SourceRule{{Kind: SourceKindHTTP, Endpoint: SourceKindHTTP, HTTPTools: tools}}}
}

// noPreview is Slack's unfurl_links flag, set to ask for no link preview.
func noPreview() BodyFlags {
	return BodyFlags{"unfurl_links": false}
}

// withTool is httpManifest with forecast changed by change.
func withTool(change func(tool *HTTPTool)) Manifest {
	tool := forecast()
	change(&tool)
	return httpManifest(tool)
}

// withSource is httpManifest with forecast and its source changed by change.
func withSource(change func(source *SourceRule)) Manifest {
	m := httpManifest(forecast())
	change(&m.ToolSources[0])
	return m
}

// tools are count copies of forecast, each under a name of its own.
func tools(count int) []HTTPTool {
	listed := make([]HTTPTool, count)
	for i := range listed {
		listed[i] = forecast()
		listed[i].Name = fmt.Sprintf("tool_%d", i)
	}
	return listed
}

// parameters are count string parameters, the first of them city.
func parameters(count int) map[string]HTTPParameter {
	listed := map[string]HTTPParameter{"city": {Type: "string", Required: true}}
	for i := 1; i < count; i++ {
		listed[fmt.Sprintf("p%d", i)] = HTTPParameter{Type: "string"}
	}
	return listed
}

func (s *HTTPSourceSuite) TestAValidHTTPSourceIsAccepted() {
	for name, m := range map[string]Manifest{
		"the tool as it is":                   httpManifest(forecast()),
		"no tool, as the stress-test ones":    httpManifest(),
		"HEAD read only":                      withTool(func(t *HTTPTool) { t.Method = "HEAD" }),
		"POST that is not read only":          withTool(func(t *HTTPTool) { t.Method, t.ReadOnly = "POST", false }),
		"PUT that is not read only":           withTool(func(t *HTTPTool) { t.Method, t.ReadOnly = "PUT", false }),
		"PATCH that is not read only":         withTool(func(t *HTTPTool) { t.Method, t.ReadOnly = "PATCH", false }),
		"DELETE that is not read only":        withTool(func(t *HTTPTool) { t.Method, t.ReadOnly = "DELETE", false }),
		"GET that is not read only":           withTool(func(t *HTTPTool) { t.ReadOnly = false }),
		"a number":                            withTool(func(t *HTTPTool) { t.Parameters["days"] = HTTPParameter{Type: "number"} }),
		"a boolean":                           withTool(func(t *HTTPTool) { t.Parameters["days"] = HTTPParameter{Type: "boolean"} }),
		"a name of 63 with capitals and -":    withTool(func(t *HTTPTool) { t.Name = "Get-" + strings.Repeat("x", 59) }),
		"a description of 1000 bytes":         withTool(func(t *HTTPTool) { t.Description = strings.Repeat("d", 1000) }),
		"a path of 2048 bytes":                withTool(func(t *HTTPTool) { t.Path = "/{city}/" + strings.Repeat("p", 2040) }),
		"the root path":                       withTool(func(t *HTTPTool) { t.Path, t.Parameters = "/", nil }),
		"a {name} inside a segment":           withTool(func(t *HTTPTool) { t.Path = "/files/{city}.json" }),
		"an escaped and a reserved character": withTool(func(t *HTTPTool) { t.Path = "/a%20b/c:d;e=f@g!$&'()*+,/{city}" }),
		"128 tools":                           httpManifest(tools(128)...),
		"64 parameters":                       withTool(func(t *HTTPTool) { t.Parameters = parameters(64) }),
		"a parameter of 64 with . _ and -":    withTool(func(t *HTTPTool) { t.Parameters["a.b_c-"+strings.Repeat("d", 58)] = HTTPParameter{Type: "string"} }),
		"a parameter merely holding method":   withTool(func(t *HTTPTool) { t.Parameters["http_method_name"] = HTTPParameter{Type: "string"} }),
		"a header that is no override":        withSource(func(r *SourceRule) { r.Headers = map[string]string{"X-Api-Version": "2"} }),
		"outbound true":                       withSource(func(r *SourceRule) { r.Outbound = new(true) }),
		"an accepted value":                   withTool(func(t *HTTPTool) { t.Accepted = map[string]string{"$.ok": "true"} }),
		"flags on a POST":                     withTool(func(t *HTTPTool) { t.Method, t.ReadOnly, t.Flags = "POST", false, noPreview() }),
		"flags on a PUT":                      withTool(func(t *HTTPTool) { t.Method, t.ReadOnly, t.Flags = "PUT", false, noPreview() }),
		"flags on a PATCH":                    withTool(func(t *HTTPTool) { t.Method, t.ReadOnly, t.Flags = "PATCH", false, noPreview() }),
		"a base_url of 2048 bytes": func() Manifest {
			m := httpManifest(forecast())
			m.Endpoints[SourceKindHTTP] = "https://api.example.com/" + strings.Repeat("a", 2024)
			return m
		}(),
		"an mcp source with an override header": {ID: "example", Revision: 1, Name: "Example", Schemes: []string{"bearer"},
			Endpoints:   map[string]string{SourceKindMCP: "https://api.example.com/mcp"},
			ToolSources: []SourceRule{{Kind: SourceKindMCP, Endpoint: SourceKindMCP, Headers: map[string]string{"X-HTTP-Method-Override": "POST"}}}},
	} {
		s.NoError(m.Validate(), name)
	}
}

func (s *HTTPSourceSuite) TestAnHTTPSourceBreakingARuleIsRefused() {
	noTool := func(change func(r *SourceRule)) Manifest { m := httpManifest(); change(&m.ToolSources[0]); return m }
	for name, test := range map[string]struct {
		manifest Manifest
		refusal  string
	}{
		"a lowercase method":   {withTool(func(t *HTTPTool) { t.Method = "get" }), `http_tools[0].method: must be one of`},
		"OPTIONS":              {withTool(func(t *HTTPTool) { t.Method, t.ReadOnly = "OPTIONS", false }), `http_tools[0].method: must be one of`},
		"TRACE":                {withTool(func(t *HTTPTool) { t.Method, t.ReadOnly = "TRACE", false }), `http_tools[0].method: must be one of`},
		"no method":            {withTool(func(t *HTTPTool) { t.Method, t.ReadOnly = "", false }), `http_tools[0].method: must be one of`},
		"POST read only":       {withTool(func(t *HTTPTool) { t.Method = "POST" }), `http_tools[0].read_only: must be false if method is "POST"`},
		"PUT read only":        {withTool(func(t *HTTPTool) { t.Method = "PUT" }), `http_tools[0].read_only: must be false if method is "PUT"`},
		"PATCH read only":      {withTool(func(t *HTTPTool) { t.Method = "PATCH" }), `http_tools[0].read_only: must be false if method is "PATCH"`},
		"DELETE read only":     {withTool(func(t *HTTPTool) { t.Method = "DELETE" }), `http_tools[0].read_only: must be false if method is "DELETE"`},
		"no path":              {withTool(func(t *HTTPTool) { t.Path = "" }), `http_tools[0].path: must start with /`},
		"a relative path":      {withTool(func(t *HTTPTool) { t.Path = "forecast/{city}" }), `must start with /`},
		"a query":              {withTool(func(t *HTTPTool) { t.Path = "/forecast/{city}?units=metric" }), `must not have a space, a ? or a #`},
		"a fragment":           {withTool(func(t *HTTPTool) { t.Path = "/forecast/{city}#today" }), `must not have a space, a ? or a #`},
		"a space":              {withTool(func(t *HTTPTool) { t.Path = "/fore cast/{city}" }), `must not have a space, a ? or a #`},
		"a line break":         {withTool(func(t *HTTPTool) { t.Path = "/forecast/{city}\r\nX-HTTP-Method-Override: POST" }), `must not have a space, a ? or a #`},
		"a non-ASCII byte":     {withTool(func(t *HTTPTool) { t.Path = "/prévision/{city}" }), `must not have a space, a ? or a #`},
		"a leading //":         {withTool(func(t *HTTPTool) { t.Path = "//other.example/{city}" }), `must not start with // or have a \`},
		"a backslash":          {withTool(func(t *HTTPTool) { t.Path = `/forecast\{city}` }), `must not start with // or have a \`},
		"a .. segment":         {withTool(func(t *HTTPTool) { t.Path = "/forecast/../admin/{city}" }), `must not have a . or .. segment`},
		"a . segment":          {withTool(func(t *HTTPTool) { t.Path = "/./{city}" }), `must not have a . or .. segment`},
		"a trailing ..":        {withTool(func(t *HTTPTool) { t.Path = "/{city}/.." }), `must not have a . or .. segment`},
		"an unclosed brace":    {withTool(func(t *HTTPTool) { t.Path = "/forecast/{city" }), `must not have a { or } outside a {name} placeholder`},
		"a stray close brace":  {withTool(func(t *HTTPTool) { t.Path = "/forecast}/{city}" }), `must not have a { or } outside a {name} placeholder`},
		"a nested brace":       {withTool(func(t *HTTPTool) { t.Path = "/{{city}}" }), `must not have a { or } outside a {name} placeholder`},
		"an empty {}":          {withTool(func(t *HTTPTool) { t.Path = "/{city}/{}" }), `http_tools[0].path: must not have the placeholder "{}"`},
		"a path over 2048":     {withTool(func(t *HTTPTool) { t.Path = "/{city}/" + strings.Repeat("p", 2041) }), `http_tools[0].path: must have 2048 bytes or fewer`},
		"an undeclared {name}": {withTool(func(t *HTTPTool) { t.Path = "/forecast/{town}" }), `http_tools[0].path: must not have the placeholder "{town}": add "town" to parameters as a required parameter`},
		"an optional {name}":   {withTool(func(t *HTTPTool) { t.Path = "/forecast/{city}/{days}" }), `http_tools[0].path: must not have the placeholder "{days}": set required to true on the parameter "days"`},
		"an array":             {withTool(func(t *HTTPTool) { t.Parameters["days"] = HTTPParameter{Type: "array"} }), `parameters.days.type: must be one of`},
		"an object":            {withTool(func(t *HTTPTool) { t.Parameters["days"] = HTTPParameter{Type: "object"} }), `parameters.days.type: must be one of`},
		"null":                 {withTool(func(t *HTTPTool) { t.Parameters["days"] = HTTPParameter{Type: "null"} }), `parameters.days.type: must be one of`},
		"no type":              {withTool(func(t *HTTPTool) { t.Parameters["days"] = HTTPParameter{} }), `parameters.days.type: must be one of`},
		"a capitalized type":   {withTool(func(t *HTTPTool) { t.Parameters["days"] = HTTPParameter{Type: "String"} }), `parameters.days.type: must be one of`},
		"_method":              {withTool(func(t *HTTPTool) { t.Parameters["_method"] = HTTPParameter{Type: "string"} }), `parameters: must not have the method override "_method"`},
		"_METHOD":              {withTool(func(t *HTTPTool) { t.Parameters["_METHOD"] = HTTPParameter{Type: "string"} }), `parameters: must not have the method override "_METHOD"`},
		"X-HTTP-Method-Override": {withTool(func(t *HTTPTool) { t.Parameters["X-HTTP-Method-Override"] = HTTPParameter{Type: "string"} }),
			`parameters: must not have the method override "X-HTTP-Method-Override"`},
		"x-http-method":     {withTool(func(t *HTTPTool) { t.Parameters["x-http-method"] = HTTPParameter{Type: "string"} }), `parameters: must not have the method override "x-http-method"`},
		"X-Method-Override": {withTool(func(t *HTTPTool) { t.Parameters["X-Method-Override"] = HTTPParameter{Type: "string"} }), `parameters: must not have the method override "X-Method-Override"`},
		"$httpMethod":       {withTool(func(t *HTTPTool) { t.Parameters["$httpMethod"] = HTTPParameter{Type: "string"} }), `parameters: must not have the name "$httpMethod"`},
		"a tilde": {withTool(func(t *HTTPTool) { t.Parameters["a~b"] = HTTPParameter{Type: "string"} }),
			`parameters: must not have the name "a~b": use 1 to 64 letters, digits, ".", "_" or "-"`},
		"a slash":       {withTool(func(t *HTTPTool) { t.Parameters["a/b"] = HTTPParameter{Type: "string"} }), `parameters: must not have the name "a/b"`},
		"a bracket":     {withTool(func(t *HTTPTool) { t.Parameters["page[size]"] = HTTPParameter{Type: "string"} }), `parameters: must not have the name "page[size]"`},
		"a brace":       {withTool(func(t *HTTPTool) { t.Parameters["a}b"] = HTTPParameter{Type: "string"} }), `parameters: must not have the name "a}b"`},
		"an empty name": {withTool(func(t *HTTPTool) { t.Parameters[""] = HTTPParameter{Type: "string"} }), `parameters: must not have the name ""`},
		"a name of 65":  {withTool(func(t *HTTPTool) { t.Parameters[strings.Repeat("p", 65)] = HTTPParameter{Type: "string"} }), `parameters: must not have the name "` + strings.Repeat("p", 65) + `"`},
		"a parameter description over 1000": {withTool(func(t *HTTPTool) {
			t.Parameters["days"] = HTTPParameter{Type: "integer", Description: strings.Repeat("d", 1001)}
		}), `http_tools[0].parameters.days.description: must have 1000 bytes or fewer`},
		"a base_url of 2049": {func() Manifest {
			m := httpManifest(forecast())
			m.Endpoints[SourceKindHTTP] = "https://api.example.com/" + strings.Repeat("a", 2025)
			return m
		}(), `endpoints.http: is over 2048 bytes`},
		"a base_url over 2048": {func() Manifest {
			m := httpManifest(forecast())
			m.Endpoints[SourceKindHTTP] = "https://api.example.com/" + strings.Repeat("a", 2048)
			return m
		}(), `endpoints.http: is over 2048 bytes`},
		"65 parameters": {withTool(func(t *HTTPTool) { t.Parameters = parameters(65) }), `http_tools[0].parameters: must have 64 items or fewer`},
		"an override header": {withSource(func(r *SourceRule) { r.Headers = map[string]string{"x-HTTP-method-OVERRIDE": "POST"} }),
			`tool_sources[0].headers.x-HTTP-method-OVERRIDE: must not be a method override header`},
		"read_only_tools":   {withSource(func(r *SourceRule) { r.ReadOnlyTools = []string{"get_forecast"} }), `tool_sources[0].read_only_tools: must be empty on an http source: set read_only on each tool`},
		"needs_scopes":      {withSource(func(r *SourceRule) { r.Tools = []ToolRule{{Name: "get_forecast", NeedsScopes: []string{"read"}}} }), `tool_sources[0].tools: must be empty on an http source`},
		"masked_captures":   {withSource(func(r *SourceRule) { r.MaskedCaptures = []string{"user_id"} }), `tool_sources[0].masked_captures: must be empty on an http source`},
		"outbound false":    {withSource(func(r *SourceRule) { r.Outbound = new(false) }), `tool_sources[0].outbound: must not be false on an http source`},
		"no tool name":      {withTool(func(t *HTTPTool) { t.Name = "" }), `http_tools[0].name: must have 1 to 63 characters, each a letter, a digit, _ or -`},
		"a dot":             {withTool(func(t *HTTPTool) { t.Name = "forecast.get" }), `http_tools[0].name: must have 1 to 63 characters`},
		"a space in a name": {withTool(func(t *HTTPTool) { t.Name = "get forecast" }), `http_tools[0].name: must have 1 to 63 characters`},
		"a name of 64":      {withTool(func(t *HTTPTool) { t.Name = strings.Repeat("x", 64) }), `must have 1 to 63 characters`},
		"a name twice":      {httpManifest(forecast(), forecast()), `http_tools[1].name: must be unique`},
		"a description of 1001 bytes in 501 characters": {withTool(func(t *HTTPTool) { t.Description = strings.Repeat("é", 500) + "d" }), `http_tools[0].description: must have 1000 bytes or fewer`},
		"outbound false on a source with no tool":       {noTool(func(r *SourceRule) { r.Outbound = new(false) }), `tool_sources[0].outbound: must not be false on an http source`},
		"needs_scopes on a source with no tool":         {noTool(func(r *SourceRule) { r.Tools = []ToolRule{{Name: "x", NeedsScopes: []string{"read"}}} }), `tool_sources[0].tools: must be empty on an http source`},
		"masked_captures on a source with no tool":      {noTool(func(r *SourceRule) { r.MaskedCaptures = []string{"user_id"} }), `tool_sources[0].masked_captures: must be empty on an http source`},
		"read_only_tools on a source with no tool":      {noTool(func(r *SourceRule) { r.ReadOnlyTools = []string{"x"} }), `tool_sources[0].read_only_tools: must be empty on an http source: set read_only on each tool`},
		"an override header on a source with no tool":   {noTool(func(r *SourceRule) { r.Headers = map[string]string{"X-HTTP-Method": "PUT"} }), `must not be a method override header`},
		"no description":          {withTool(func(t *HTTPTool) { t.Description = "" }), `http_tools[0].description: must not be empty`},
		"a description over 1000": {withTool(func(t *HTTPTool) { t.Description = strings.Repeat("d", 1001) }), `http_tools[0].description: must have 1000 bytes or fewer`},
		"129 tools":               {httpManifest(tools(129)...), `tool_sources[0].http_tools: must have 128 items or fewer`},
		"http_tools on an mcp source": {Manifest{ID: "example", Revision: 1, Name: "Example", Schemes: []string{"bearer"},
			Endpoints:   map[string]string{SourceKindMCP: "https://api.example.com/mcp"},
			ToolSources: []SourceRule{{Kind: SourceKindMCP, Endpoint: SourceKindMCP, HTTPTools: []HTTPTool{forecast()}}}},
			`tool_sources[0].http_tools: is set only on a source of kind http`},
		"a second http source": {func() Manifest {
			m := httpManifest(forecast())
			m.ToolSources = append(m.ToolSources, m.ToolSources[0])
			return m
		}(),
			`tool_sources[1].kind: is http a second time`},
		"http_tools on another kind": {withSource(func(r *SourceRule) { r.Kind = "rest" }), `tool_sources[0].http_tools: is set only on a source of kind http`},
		"an accepted path with [*]": {withTool(func(t *HTTPTool) { t.Accepted = map[string]string{"$.items[*].ok": "true"} }),
			`http_tools[0].accepted.$.items[*].ok: an answer is about one call, so it has no [*]`},
		"an accepted path that is no path": {withTool(func(t *HTTPTool) { t.Accepted = map[string]string{"ok": "true"} }),
			`http_tools[0].accepted.ok: "ok" is not a path of member names`},
		"an empty accepted value": {withTool(func(t *HTTPTool) { t.Accepted = map[string]string{"$.ok": ""} }),
			`http_tools[0].accepted.$.ok: is empty`},
		"flags on a GET": {withTool(func(t *HTTPTool) { t.Flags = noPreview() }),
			`http_tools[0].flags: must be empty if method is "GET", since only ["POST" "PUT" "PATCH"] send a JSON body`},
		"flags on a HEAD": {withTool(func(t *HTTPTool) { t.Method, t.Flags = "HEAD", noPreview() }),
			`http_tools[0].flags: must be empty if method is "HEAD"`},
		"flags on a DELETE": {withTool(func(t *HTTPTool) { t.Method, t.ReadOnly, t.Flags = "DELETE", false, noPreview() }),
			`http_tools[0].flags: must be empty if method is "DELETE"`},
	} {
		s.ErrorContains(test.manifest.Validate(), test.refusal, name)
	}
}

// Every rule is told apart by the field it names, so a manifest breaking several hears of each.
func (s *HTTPSourceSuite) TestEveryToolIsChecked() {
	second := forecast()
	second.Name, second.Method = "create_forecast", "POST"

	err := httpManifest(forecast(), second).Validate()

	s.ErrorContains(err, `http_tools[1].read_only: must be false if method is "POST"`)
	s.NotContains(err.Error(), "http_tools[0]")
}

func (s *HTTPSourceSuite) TestAnHTTPSourceParsesFromYAML() {
	parsed, err := ParseManifest(minimal("endpoints:\n  http: https://api.example.com/v1\ntool_sources:\n  - kind: http\n    endpoint: http\n" +
		"    http_tools:\n      - name: get_forecast\n        description: The forecast for a city.\n        method: GET\n        path: /forecast/{city}\n        read_only: true\n" +
		"        parameters:\n          city: {type: string, required: true}\n"))
	s.Require().NoError(err)

	s.Equal([]HTTPTool{{Name: "get_forecast", Description: "The forecast for a city.", Method: "GET", Path: "/forecast/{city}", ReadOnly: true,
		Parameters: map[string]HTTPParameter{"city": {Type: "string", Required: true}}}}, HTTPSource(parsed.ToolSources).HTTPTools)
}

// A read_only http tool is one its source does not send out, as a name in read_only_tools is
// for an mcp source; any other tool of it may.
func (s *HTTPSourceSuite) TestAReadOnlyHTTPToolSendsNothingOut() {
	writes := forecast()
	writes.Name, writes.Method, writes.ReadOnly = "create_forecast", "POST", false
	m := httpManifest(forecast(), writes)
	source := HTTPSource(m.ToolSources)

	s.False(source.SendsOutTool("get_forecast"))
	s.True(source.SendsOutTool("create_forecast"))
	s.True(source.SendsOutTool("unlisted"))
	s.False(m.SendsOutTool("get_forecast"))
	s.True(m.SendsOutTool("create_forecast"))
}

// read_only is read from the connector's latest revision, so a revision changing only it reads
// as the one before; a changed method or path is what the connection sends, and reads otherwise.
func (s *HTTPSourceSuite) TestARevisionChangingOnlyReadOnlyReadsAsTheOneBefore() {
	pinned := httpManifest(forecast())

	s.True(pinned.ReadsAsConnection(withTool(func(t *HTTPTool) { t.ReadOnly = false })))
	s.False(pinned.ReadsAsConnection(withTool(func(t *HTTPTool) { t.Method = "HEAD" })))
	s.False(pinned.ReadsAsConnection(withTool(func(t *HTTPTool) { t.Path = "/forecasts/{city}" })))
	s.True(HTTPSource(pinned.ToolSources).HTTPTools[0].ReadOnly, "the comparison leaves the manifest as it was")
}

// A body is done only when it has every accepted value, not just one of them.
func (s *HTTPSourceSuite) TestAnAnswerIsDoneOnlyWithEveryAcceptedValue() {
	tool := HTTPTool{Accepted: map[string]string{"$.a": "1", "$.b": "1"}}
	for body, want := range map[string]bool{
		`{"a":"1","b":"2"}`: false,
		`{"a":"2","b":"1"}`: false,
		`{"a":"1","b":"1"}`: true,
	} {
		done, err := tool.Accepts([]byte(body))

		s.Require().NoError(err, body)
		s.Equal(want, done, body)
	}
}

// Every accepted value is checked when the manifest is validated, not only the first one.
func (s *HTTPSourceSuite) TestEveryAcceptedPathAndValueIsChecked() {
	starred := withTool(func(t *HTTPTool) { t.Accepted = map[string]string{"$.a": "true", "$.items[*].ok": "true"} })
	s.ErrorContains(starred.Validate(), `http_tools[0].accepted.$.items[*].ok: an answer is about one call, so it has no [*]`)
	empty := withTool(func(t *HTTPTool) { t.Accepted = map[string]string{"$.a": "true", "$.z": ""} })
	s.ErrorContains(empty.Validate(), `http_tools[0].accepted.$.z: is empty`)
}

// A path that is no path is refused once: it is not also told it has no [*].
func (s *HTTPSourceSuite) TestAnAcceptedPathThatIsNoPathIsNotAlsoToldItHasAStar() {
	err := withTool(func(t *HTTPTool) { t.Accepted = map[string]string{"ok[*]": "true"} }).Validate()

	s.Require().Error(err)
	s.Contains(err.Error(), `http_tools[0].accepted.ok[*]: "ok[*]" is not a path of member names`)
	s.NotContains(err.Error(), "so it has no [*]")
}

// An accepted path that reaches an object cannot be read for its value, so the answer is an
// error (the call may have run), not a refusal.
func (s *HTTPSourceSuite) TestAnObjectAtAnAcceptedPathCannotBeRead() {
	tool := HTTPTool{Accepted: map[string]string{"$.ok": "true"}}

	done, err := tool.Accepts([]byte(`{"ok":{"a":1}}`))

	s.EqualError(err, "$.ok is an object or an array, not a value")
	s.False(done)
}
