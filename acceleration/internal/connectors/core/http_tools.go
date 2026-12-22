package core

import (
	"errors"
	"fmt"
	"maps"
	"net/http"
	"regexp"
	"slices"
	"strings"

	"github.com/GetStream/Vision-Agents/acceleration/internal/quote"
	"github.com/GetStream/Vision-Agents/acceleration/internal/stack"
)

// SourceKindHTTP is the tool_sources[].kind of the http source: the tools are the ones the manifest
// lists (SourceRule.HTTPTools), each one HTTP request to the source's endpoint.
const SourceKindHTTP = "http"

// emptyOnHTTP is what Validate says about a field that only an mcp source reads.
const emptyOnHTTP = "must be empty on an http source"

// HTTPTool is one tool of an http source: one request, whose method and path the manifest
// fixes and whose parameters are the values a model gives.
type HTTPTool struct {
	Name        string `yaml:"name" json:"name"`
	Description string `yaml:"description,omitempty" json:"description,omitempty"`
	Method      string `yaml:"method" json:"method"`
	// Path is under the source's endpoint and starts with /. Each {name} in it is the value of
	// the parameter of that name.
	Path       string                   `yaml:"path" json:"path"`
	Parameters map[string]HTTPParameter `yaml:"parameters,omitempty" json:"parameters,omitempty"`
	// ReadOnly says the tool only reads, so it sends no data out of the conversation
	// (SourceRule.SendsOutTool), as a name in an mcp source's read_only_tools does. Only a GET
	// or HEAD tool may say it.
	ReadOnly bool `yaml:"read_only,omitempty" json:"read_only,omitempty"`
	// Accepted lists values that the JSON body of a 2xx answer must have, as channel.reply.accepted
	// does. Some APIs, such as Slack's, answer a refusal with a 2xx and {"ok": false}. If Accepted
	// is empty, every 2xx counts as done.
	Accepted map[string]string `yaml:"accepted,omitempty" json:"accepted,omitempty"`
	// Flags are booleans the request sets at the top of its JSON body, as channel.reply.flags
	// does, replacing any parameter of the same name, so the model cannot change them. Only a
	// tool whose method sends a body (HTTPBodyMethods) may have them.
	Flags BodyFlags `yaml:"flags,omitempty" json:"flags,omitempty"`
}

// Accepts is whether a 2xx answer's body says the call was done: it has every Accepted value.
// An error means a body Accepted reads is not a JSON object.
func (tool HTTPTool) Accepts(body []byte) (bool, error) {
	return accepts(tool.Accepted, body)
}

// HTTPParameter is one value a model gives an http tool.
type HTTPParameter struct {
	// Type is a JSON Schema scalar type: string, number, integer or boolean.
	Type        string `yaml:"type" json:"type"`
	Description string `yaml:"description,omitempty" json:"description,omitempty"`
	// Required parameters must be given. A parameter in the path is always required.
	Required bool `yaml:"required,omitempty" json:"required,omitempty"`
}

// HTTPSource is the first http source of sources, or nil, as MCPSource is for mcp.
func HTTPSource(sources []SourceRule) *SourceRule {
	index := slices.IndexFunc(sources, func(rule SourceRule) bool { return rule.Kind == SourceKindHTTP })
	if index < 0 {
		return nil
	}
	return &sources[index]
}

// The caps of an http source. Each is a choice, with the limit it is taken from:
const (
	// maxHTTPTools is the most tools a binding grants and a session offers from one binding
	// (maxItems on AgentConnectorBinding.tools, internal/api/configs.go), which is the most
	// OpenAI documents taking in one request.
	maxHTTPTools = 128
	// maxHTTPToolDescription is the cap a custom connector's own description has
	// (CustomDescriptionMaxLength), on a tool's description and on each of its parameters'.
	maxHTTPToolDescription = CustomDescriptionMaxLength
	// maxHTTPPath is the cap a custom connector's MCP endpoint URL has
	// (CustomEndpointMaxLength), on a tool's path and on the http source's endpoint, its base URL.
	maxHTTPPath = CustomEndpointMaxLength
	// maxHTTPParameters is the cap an agent config has on its connector bindings and its
	// visible_tools (internal/api/configs.go).
	maxHTTPParameters = 64
)

var (
	// httpMethods are the methods an http tool may send: the five a connection's direct call
	// forwards (proxyMethods, internal/api/connection_proxy.go) and HEAD.
	httpMethods = []string{http.MethodGet, http.MethodHead, http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete}
	// HTTPBodyMethods are the methods of httpMethods whose parameters go in a JSON body (AI-3669,
	// «Decided»); those of GET, HEAD and DELETE go in the query.
	HTTPBodyMethods = []string{http.MethodPost, http.MethodPut, http.MethodPatch}
	// httpReadMethods are the methods of httpMethods that RFC 9110 section 9.2.1 calls safe,
	// the only ones a read_only tool may send.
	httpReadMethods = []string{http.MethodGet, http.MethodHead}
	// httpParameterTypes are JSON Schema's scalar types (JSON Schema Validation 2020-12
	// section 6.1.1), which a value in a path, a query or a JSON body can be.
	httpParameterTypes = []string{"string", "number", "integer", "boolean"}
	// httpMethodOverrides are names, lowercase, in which a client names the method a host should
	// run in place of the request's: the three headers the sandbox's egress proxy refuses
	// (methodOverrides, internal/sandbox/egress/proxy.go; Google runs a GET with
	// X-HTTP-Method-Override: POST as the POST, AI-2120) and the _method field Rails and Laravel
	// read from a form. A parameter or header named so could make a read_only GET write.
	httpMethodOverrides = []string{"x-http-method-override", "x-http-method", "x-method-override", "_method"}
	// httpToolName is a name of at most 63 characters: the model is offered it as
	// <alias>__<name> (internal/session), an alias is at most 63 characters
	// (AgentConnectorBinding.name, internal/api/configs.go), and 63+2+63 is the 128 Anthropic
	// caps a tool name at (^[a-zA-Z0-9_-]{1,128}$,
	// https://platform.claude.com/docs/en/agents-and-tools/tool-use/define-tools). OpenAI caps
	// a function name at 64 (https://developers.openai.com/api/reference/resources/chat,
	// tools[].function.name), so a longest alias and name do not fit it: the same holds for an
	// MCP tool today.
	httpToolName = regexp.MustCompile(`^[A-Za-z0-9_-]{1,63}$`)
	// httpPath is visible ASCII (RFC 9110 section 5.5's vchar), so a path holds no space or
	// line break, and no ? or #, so it has no query or fragment of its own.
	httpPath = regexp.MustCompile(`^/[!"$->@-~]*$`)
	// httpParameterName is what Anthropic takes as a key of a tool's input_schema properties,
	// 1 to 64 letters, digits, _, . or -: its 400 answers a key outside it with «Property keys
	// should match pattern '^[a-zA-Z0-9_.-]{1,64}$'» (quoted in anthropics/claude-code issues
	// 24272, 34771 and 92648; not probed live, AI-3674: the keys in .env were refused). Each of
	// these characters is RFC 3986 unreserved, so a name also goes into a query as it is.
	httpParameterName = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,64}$`)
)

// CheckHTTPSource is every rule of Manifest.Validate an http source breaks, or nil: the same
// rules (checkHTTPSource), for the http tool source to hold a manifest it opens to again, so a
// stored one that skipped validation cannot offer a tool that names a method override or writes
// while saying it reads (AI-3675).
func CheckHTTPSource(source SourceRule) error {
	var errs []error
	checkHTTPSource(func(field, format string, args ...any) {
		errs = append(errs, fmt.Errorf("%s: %s", field, fmt.Sprintf(format, args...)))
	}, "tool_sources[http]", source)
	if len(errs) > 0 {
		return stack.Wrap(errors.Join(errs...))
	}
	return nil
}

// checkHTTPSource refuses an http source whose tools a session could not offer or that could
// write while saying they read. field names the source.
func checkHTTPSource(fail func(field, format string, args ...any), field string, source SourceRule) {
	if len(source.ReadOnlyTools) > 0 {
		fail(field+".read_only_tools", emptyOnHTTP+": set read_only on each tool")
	}
	if len(source.Tools) > 0 {
		fail(field+".tools", emptyOnHTTP)
	}
	if len(source.MaskedCaptures) > 0 {
		fail(field+".masked_captures", emptyOnHTTP)
	}
	if !source.SendsOut() {
		fail(field+".outbound", "must not be false on an http source: set read_only on each tool")
	}
	for _, name := range slices.Sorted(maps.Keys(source.Headers)) {
		if slices.Contains(httpMethodOverrides, strings.ToLower(name)) {
			fail(field+".headers."+name, "must not be a method override header")
		}
	}
	if len(source.HTTPTools) > maxHTTPTools {
		fail(field+".http_tools", "must have %d items or fewer", maxHTTPTools)
	}
	named := map[string]bool{}
	for i, tool := range source.HTTPTools {
		field := fmt.Sprintf("%s.http_tools[%d]", field, i)
		if !httpToolName.MatchString(tool.Name) {
			fail(field+".name", "must have 1 to 63 characters, each a letter, a digit, _ or -")
		}
		if named[tool.Name] {
			fail(field+".name", "must be unique")
		}
		named[tool.Name] = true
		// Why: a session refuses a tool with no description (harness.Tools.Validate), since the
		// model would never know when to use it; refused here, the sync says so, not a session.
		if tool.Description == "" {
			fail(field+".description", "must not be empty")
		}
		if len(tool.Description) > maxHTTPToolDescription {
			fail(field+".description", "must have %d bytes or fewer", maxHTTPToolDescription)
		}
		if !slices.Contains(httpMethods, tool.Method) {
			fail(field+".method", "must be one of %q", httpMethods)
		}
		if tool.ReadOnly && !slices.Contains(httpReadMethods, tool.Method) {
			fail(field+".read_only", "must be false if method is %q", tool.Method)
		}
		if len(tool.Flags) > 0 && !slices.Contains(HTTPBodyMethods, tool.Method) {
			fail(field+".flags", "must be empty if method is %q, since only %q send a JSON body", tool.Method, HTTPBodyMethods)
		}
		checkHTTPPath(fail, field, tool)
		checkAccepted(fail, field+".accepted", tool.Accepted, "an answer is about one call")
		if len(tool.Parameters) > maxHTTPParameters {
			fail(field+".parameters", "must have %d items or fewer", maxHTTPParameters)
		}
		for _, name := range slices.Sorted(maps.Keys(tool.Parameters)) {
			switch {
			case !httpParameterName.MatchString(name):
				fail(field+".parameters", `must not have the name %q: use 1 to 64 letters, digits, ".", "_" or "-"`, quote.Value(name))
			case slices.Contains(httpMethodOverrides, strings.ToLower(name)):
				fail(field+".parameters", "must not have the method override %q", name)
			}
			field := field + ".parameters." + name
			if !slices.Contains(httpParameterTypes, tool.Parameters[name].Type) {
				fail(field+".type", "must be one of %q", httpParameterTypes)
			}
			if len(tool.Parameters[name].Description) > maxHTTPToolDescription {
				fail(field+".description", "must have %d bytes or fewer", maxHTTPToolDescription)
			}
		}
	}
}

// checkHTTPPath refuses a tool's path that has a query, a fragment, a leading // or a \, a dot segment, a stray brace
// or a {name} that is not a required parameter of the tool.
func checkHTTPPath(fail func(field, format string, args ...any), field string, tool HTTPTool) {
	field += ".path"
	switch {
	case len(tool.Path) > maxHTTPPath:
		fail(field, "must have %d bytes or fewer", maxHTTPPath)
	case !httpPath.MatchString(tool.Path):
		fail(field, "must start with / and must not have a space, a ? or a #")
	case strings.HasPrefix(tool.Path, "//") || strings.Contains(tool.Path, `\`):
		fail(field, "must not start with // or have a \\")
	case slices.ContainsFunc(strings.Split(tool.Path, "/"), isDotSegment):
		fail(field, "must not have a . or .. segment")
	case strings.ContainsAny(placeholder.ReplaceAllString(tool.Path, ""), "{}"):
		fail(field, "must not have a { or } outside a {name} placeholder")
	}
	for _, match := range placeholder.FindAllStringSubmatch(tool.Path, -1) {
		parameter, declared := tool.Parameters[match[1]]
		name := quote.Value(match[1])
		switch {
		case !declared:
			fail(field, "must not have the placeholder %q: add %q to parameters as a required parameter", "{"+name+"}", name)
		case !parameter.Required:
			fail(field, "must not have the placeholder %q: set required to true on the parameter %q", "{"+name+"}", name)
		}
	}
}
