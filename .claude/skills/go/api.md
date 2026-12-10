# Input validation

All input validation inside router API must follow this patterns and rules

- Request input should a struct and validation should be done as much as possible with field tags annotations
- Error checking should be done automatically and not require hand-written checks inside controllers
- Avoid manual input validation as much as possible, rely on struct fields annotations instead
- A rule on one value that Huma has no tag for is a `validate:"..."` tag: `validate:"notblank"` refuses a text of only spaces ("HTTP API" in `AGENTS.md`)
- For a rule across fields, or a value that must be parsed, give the request type a `Validate(ctx context.Context) error` method
- `Validate` returns `field.Errors` for a 400 `validation_failed`, or an `apierr.APIError` when the refusal needs its own status or code
- Input fields must be pointer types for optional fields and value type for required fields (eg. body)
- Support server-side only field via struct-tag and return an error when they are provided by on a client-side request
- Do not use `UnmarshalJSON` to perform input validation


```golang
// Operation envelope: required path param and required Body are value types
// (never *CreateWidgetRequest with required:"true").
type createWidgetRequest struct {
	ProjectID string `path:"project_id" pattern:"^[a-z0-9_-]{1,64}$"`
	DryRun    *bool  `query:"dry_run"`
	Body      CreateWidgetRequest
}

type WidgetTarget struct {
	URL     string `json:"url" format:"uri" maxLength:"2048"`
	Timeout *int   `json:"timeout_ms,omitempty" minimum:"100" maximum:"30000"`
}

type CreateWidgetRequest struct {
	// --- Scalar field validation ---
	// Required fields are value types; optional fields are pointers.
	Name        string   `json:"name" minLength:"1" maxLength:"80" pattern:"^[a-zA-Z0-9_-]+$" patternDescription:"letters, digits, _ and -"`
	Title       string   `json:"title" maxLength:"200" validate:"notblank"`
	Mode        string   `json:"mode" enum:"fast,balanced,accurate"`
	Temperature *float64 `json:"temperature,omitempty" minimum:"0" maximum:"2"`
	StartAt     *string  `json:"start_at,omitempty" format:"date-time"`
	EndAt       *string  `json:"end_at,omitempty" format:"date-time"`

	// --- Slice & map validation ---
	// minItems / maxItems / uniqueItems constrain the slice itself;
	// minLength / maxLength / pattern on []string apply to each element.
	Scopes  []string          `json:"scopes" minItems:"1" maxItems:"16" uniqueItems:"true" minLength:"1" maxLength:"64"`
	Targets *[]WidgetTarget   `json:"targets,omitempty" maxItems:"8"`
	Labels  *map[string]string `json:"labels,omitempty" minProperties:"1" maxProperties:"32" maxLength:"128"`

	// --- Server-side only fields ---
	// Must be a pointer, slice, map, or interface so nil unambiguously means "not sent".
	// The router refuses client-side requests that send any of these with 403 server_side_only:
	//   "field model can only be sent using server-side authentication"
	Model     *string            `json:"model,omitempty" serverside:"true"`
	CostTags  *map[string]string `json:"cost_tags,omitempty" maxProperties:"16" serverside:"true"`
	Overrides *WidgetOverrides   `json:"overrides,omitempty"`
}

type WidgetOverrides struct {
	// Nested serverside fields are also detected automatically; if sent by a device,
	// the refusal names the full path:
	//   "field overrides.max_tokens can only be sent using server-side authentication"
	MaxTokens *int `json:"max_tokens,omitempty" minimum:"1" maximum:"128000" serverside:"true"`
}

// --- Custom validation with Validate ---
// Runs after Huma checks struct tags, before the handler. Keep it free of DB/store
// lookups; return field.Errors for a 400 validation_failed, or an apierr.APIError when
// a custom status/code is needed.
func (r *CreateWidgetRequest) Validate(_ context.Context) error {
	var windowErr, labelErr *field.Error

	// 1. Cross-field validation (e.g. end_at must be after start_at)
	if r.StartAt != nil && r.EndAt != nil {
		start, err1 := time.Parse(time.RFC3339, *r.StartAt)
		end, err2 := time.Parse(time.RFC3339, *r.EndAt)
		if err1 == nil && err2 == nil && !end.After(start) {
			windowErr = field.Invalid("end_at", "must be after start_at", *r.EndAt)
		}
	}

	// 2. Map key / element validation that tags cannot express
	if r.Labels != nil {
		for k := range *r.Labels {
			if strings.HasPrefix(k, "internal_") {
				labelErr = field.Invalid("labels."+k, "reserved prefix internal_", nil)
				break
			}
		}
	}

	return field.List(windowErr, labelErr).Err()
}

// New operations are controllers registered on *routing.Router.
// See .claude/skills/go/routes.md and acceleration/internal/api/AGENTS.md.
func Register(route *routing.Router, d deps.Container) {
	route.Post("/v1/projects/{project_id}/widgets", controller.CreateWidget{Deps: d})
}
```

## Descriptions

The `doc:` tag of a field, the description of a type (`TransformSchema`), the values of an enum (`namedEnum`) and the summary and description of an operation go into `openapi.yaml`, into each SDK and into the API reference.

### The main rule

A developer reads the description once, often in an IDE tooltip. Write what common API docs (Stripe, Google, GitHub) write for the same idea, when that wording is also correct ASD-STE100. Read each sentence as a developer who sees the field for the first time. If the sentence needs decoding, write it again with the pattern for its kind of relation (the table below). Signs of a sentence that needs decoding:

- a condition and a prohibition in one sentence (`If you set phone, you must not set call.`)
- a double negative (`a field that you do not set does not change`)
- a thing as the actor (`An empty list allows no tool.`)
- a comma tail with its own verb (`The bindings, as you set them.`)
- two cases joined with "and" (`Defaults to 8, and 0 also means 8.`)
- a relative clause about the router where a noun phrase is enough (`The models that the router uses, in order, when llm fails.`)

### Patterns by kind of relation

| Relation | Pattern |
| --- | --- |
| What the field is | A noun phrase with the domain word of the field name: `Fallback models, tried in order if the llm model fails.` A boolean: `If true, ...`, and nothing about false. |
| Fixed default | `Defaults to 25.` |
| Behavior when the field is not set | `The call has no limit by default.` |
| Meaning of an enum value | One sentence for each value, in one form for all enums: `With cascade, the session uses a transcriber, an LLM and a voice.` |
| A field that replaces a value of another object | `It replaces the llm of the agent config.`, with the default: `By default, the session uses the llm of the agent config.` |
| An extra rule about a value or a list | A separate sentence, not a comma tail and not joined with "and": `Defaults to 30000. The value 0 means 30000.`, `They must be data URIs. The list must have 8 items or fewer.` |
| A refusal with a status, in an operation description | `If the session does not run, the response is a 404.` |
| Allowed values | A separate sentence, each value in quotes: `Available regions: "us", "eu".` |
| A rule that the router checks | A "must" sentence that names what the router compares: `The tool names must be unique.` |
| A limit on a value / on a count | `must be 1 or higher` / `must have 64 items or fewer` |
| Two fields that exclude each other | `You cannot set both phone and call.`, in both fields |
| One field needs another value | `If you set call, start_voice must be true.` |
| Who can set or get it | `Only a server-side caller can set it.` / `Only a server-side caller gets it.` |
| `PUT` update that stores the old value | `If you do not set it in an update, the stored value does not change.` |
| Object that an update changes field by field | `An update changes only the fields of this object that you set.` |
| `PATCH` type | Once, on the type: `If you do not set a field, its stored value does not change.` |
| Absence that has a meaning | `It is absent if the agent uses the default of the provider.` |

When a relation has no pattern here, find how common API docs say it, check that the wording is STE, and add a row.

### What to tell

- Write one or two sentences. Try to use 200 characters or less. More sentences are correct only when each one is a rule that a caller needs.
- For a field: what the value is, its unit or format, and what occurs if the caller does not set it. For a required ID, the first part is enough: `The ID of the voice.`
- For what the caller gives in a request, use the verb "set". Do not use "send", "provide" or "pass".
- `PUT` updates: a field that the update resets to its default needs no update sentence. The handler of the update operation tells which fields store the old value. The description of a `PUT` operation with such fields has, before the sentence about a client device: `A field that you do not set gets its default value, unless its description says otherwise.`
- Keep each rule that the router checks and that a tag cannot express. Before you remove or rewrite such a text, find the check in the code.
- Every claim must be true in the code: a default, a limit, a status, who can set the field, when something occurs, what an update does. Find the code that does what the text says. Do not copy a claim from an old text without this check: old texts are often wrong. A claim that is true only in some cases names the case: `For a conversation in Stream Chat, ...`.
- Do not repeat what the schema already tells: required or optional, `default`, `minimum`, `maximum`, `enum`, `pattern`, `readOnly`. Do not tell that an optional response field can be absent, unless the absence has a meaning.
- Write the names of other fields as they are in the JSON.
- Do not tell what the router does not do yet. Do not give history or reasons. If the router does not read a field, give it the `deprecated` tag and one sentence: `Deprecated: use connectors.`
- Do not give internal details: no Go package, table, Redis key, or how the router calculates the value.
- A type: one sentence about what the object is. An enum: what it selects, then one sentence for each value (see the table).
- An operation: the summary is a verb and an object (`Create a voice`). The description tells, in one to three sentences, what the operation does, whether a client device can call it, and what it changes.
- One exception: the description of the `code` field of `APIError` keeps its list of codes until a docs page holds that list. Until then, it is the only list that a client has. When you add a code, add it to this list.
