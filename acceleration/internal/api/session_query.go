package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/danielgtaylor/huma/v2"

	apirouting "github.com/GetStream/Vision-Agents/acceleration/internal/api/routing"
	"github.com/GetStream/Vision-Agents/acceleration/internal/quote"
	"github.com/GetStream/Vision-Agents/acceleration/internal/session"
	"github.com/GetStream/Vision-Agents/acceleration/internal/stack"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
)

// SessionQuery is which of the caller's sessions to list, and in what order. It is written
// the way Stream's query endpoints are: a filter of fields joined by $and and $or, and a
// sort of {field, direction}.
type SessionQuery struct {
	Filter *SessionFilter `json:"filter,omitempty"`
	Sort   []SessionSort  `json:"sort,omitempty" maxItems:"2" doc:"The order of the sessions. Available sorts: \"last_message_at\", \"pinned\", \"review_score\", \"relevance\". \"pinned\" puts the pinned sessions first, then sorts by last_message_at. Only a server-side caller can use \"review_score\". \"relevance\" is only for a text search. By default, the sort is last_message_at descending, or relevance for a text search."`
	Limit  int            `json:"limit,omitempty" minimum:"1" maximum:"200" doc:"The maximum number of sessions in a page. Defaults to 25."`
	Cursor string         `json:"cursor,omitempty" doc:"The next_cursor of the previous page. The filter and sort must be the same as in the previous request. By default, the response is the first page."`

	// query is the request read and checked by Resolve, for the operation to run.
	query sessionQuery
}

func (*SessionQuery) TransformSchema(_ huma.Registry, schema *huma.Schema) *huma.Schema {
	schema.AdditionalProperties = false
	return schema
}

// Resolve reads the filter, the sort and the cursor, which no tag can say, and refuses what
// is not offered with a message that names the field, before anything is queried. A key the
// query does not take is refused by its schema (additionalProperties), and the limit by its
// bounds. The manager narrows an end user to their own sessions again, around the whole
// filter; two checks is the right number for something that decides whose conversations a
// stranger can read.
func (q *SessionQuery) Resolve(ctx huma.Context, prefix *huma.PathBuffer) []error {
	query, err := buildSessionQuery(ctx.Context(), *q)
	if err != nil {
		field := ""
		if refused, ok := errors.AsType[queryFieldError](err); ok {
			field = refused.field
		}
		return []error{invalid(prefix, field, err.Error(), nil)}
	}
	q.query = query
	return nil
}

// queryFieldError is a refusal of one field of a session query.
type queryFieldError struct {
	field string
	err   error
}

func (e queryFieldError) Error() string { return e.err.Error() }
func (e queryFieldError) Unwrap() error { return e.err }

// What a session filter may hold, checked before any query runs.
const (
	// maxFilterDepth is how deep $and and $or may nest.
	maxFilterDepth = 3
	// maxFilterItems is how many filters one $and or $or takes.
	maxFilterItems = 10
	// maxFilterValues is how many values one $in takes.
	maxFilterValues = 50
	// maxFilterConditions is how many field conditions a whole filter holds.
	maxFilterConditions = 30
)

// sessionFilterFields is said in every refusal of a key, so a caller reads what it could
// have sent instead.
const sessionFilterFields = "project_id, review_score, text, agent, " +
	"user_id, config_id, state, created_at and custom, with $and and $or"

// SessionFilter narrows a session query. It is kept as it was sent: a filter nests, so it is
// read by parseSessionFilter, which says what it refuses in its own words.
type SessionFilter struct {
	raw json.RawMessage
}

// UnmarshalJSON keeps the filter as sent. parseSessionFilter reads it.
func (f *SessionFilter) UnmarshalJSON(raw []byte) error {
	f.raw = slices.Clone(raw)
	return nil
}

// MarshalJSON writes the filter back as it was sent.
func (f SessionFilter) MarshalJSON() ([]byte, error) {
	if len(f.raw) == 0 {
		return []byte("{}"), nil
	}
	return f.raw, nil
}

// Schema describes the filter by hand: it nests, and its fields take a value or an operator
// object, neither of which a struct's tags can say.
func (SessionFilter) Schema(registry huma.Registry) *huma.Schema {
	// Each condition is a schema of its own, so a client generator names it once rather
	// than once per field that takes it.
	named := func(name string, schema *huma.Schema) *huma.Schema {
		schema.PrecomputeMessages()
		registry.Map()[name] = schema
		return &huma.Schema{Ref: "#/components/schemas/" + name}
	}
	described := func(ref *huma.Schema, description string) *huma.Schema {
		return &huma.Schema{Ref: ref.Ref, Description: description}
	}
	text := func() *huma.Schema { return &huma.Schema{Type: huma.TypeString, MinLength: new(1)} }
	score := func() *huma.Schema {
		return &huma.Schema{Type: huma.TypeInteger, Minimum: new(1.0), Maximum: new(5.0)}
	}
	nested := func(description string) *huma.Schema {
		return &huma.Schema{
			Type: huma.TypeArray, Description: description,
			Items:    &huma.Schema{Ref: "#/components/schemas/SessionFilter"},
			MinItems: new(1), MaxItems: new(maxFilterItems),
		}
	}

	equals := named("Equals", &huma.Schema{
		Description: `Matches one value exactly. "value" is short for {"$eq": "value"}.`,
		OneOf: []*huma.Schema{
			text(),
			{
				Type:                 huma.TypeObject,
				Properties:           map[string]*huma.Schema{"$eq": text()},
				Required:             []string{"$eq"},
				AdditionalProperties: false,
			},
		},
	})
	equalsOrIn := named("EqualsOrIn", &huma.Schema{
		Description: `Matches one value exactly, as "value" or {"$eq": "value"}, or one of 50 values or fewer, ` +
			`as {"$in": ["a", "b"]}. You cannot set both $eq and $in.`,
		OneOf: []*huma.Schema{
			text(),
			{
				Type: huma.TypeObject,
				Properties: map[string]*huma.Schema{
					"$eq": text(),
					"$in": {Type: huma.TypeArray, Items: text(), MinItems: new(1), MaxItems: new(maxFilterValues)},
				},
				AdditionalProperties: false, MinProperties: new(1), MaxProperties: new(1),
			},
		},
	})
	scoreMatch := named("ReviewScoreMatch", &huma.Schema{
		Description: "Matches a review score from 1 to 5: a number for $eq, or an object of $eq, $gt, $gte, " +
			"$lt and $lte. All conditions of the object must match.",
		OneOf: []*huma.Schema{
			score(),
			{
				Type: huma.TypeObject, AdditionalProperties: false, MinProperties: new(1),
				Properties: map[string]*huma.Schema{
					"$eq": score(), "$gt": score(), "$gte": score(), "$lt": score(), "$lte": score(),
				},
			},
		},
	})
	textMatch := named("TextMatch", &huma.Schema{
		Type:        huma.TypeObject,
		Description: "A full-text match, as with $q in Stream.",
		Properties: map[string]*huma.Schema{"$q": {
			Type: huma.TypeString, MinLength: new(1),
			Description: "The words to find. You can use quoted phrases, words and punctuation.",
		}},
		Required:             []string{"$q"},
		AdditionalProperties: false,
	})
	state := SessionState("").Schema(registry)
	stateIs := named("SessionStateEquals", &huma.Schema{
		Description: `Matches "live" or "ended". "live" is short for {"$eq": "live"}.`,
		OneOf: []*huma.Schema{
			state,
			{
				Type:                 huma.TypeObject,
				Properties:           map[string]*huma.Schema{"$eq": state},
				Required:             []string{"$eq"},
				AdditionalProperties: false,
			},
		},
	})
	instant := func() *huma.Schema { return &huma.Schema{Type: huma.TypeString, Format: "date-time"} }
	window := named("TimeWindow", &huma.Schema{
		Type: huma.TypeObject,
		Description: "A time window. $gte is its start, included, and $lt is its end, excluded. You can set " +
			"one or both. $gte must be before $lt.",
		Properties:           map[string]*huma.Schema{"$gte": instant(), "$lt": instant()},
		AdditionalProperties: false, MinProperties: new(1),
	})

	return named("SessionFilter", &huma.Schema{
		Type: huma.TypeObject,
		Description: "The sessions to list. All keys of one object must match. $and and $or each have " +
			"1 to 10 filters and must nest 3 levels or fewer. A filter must have 30 field conditions or fewer. " +
			"With an empty filter, the list has all sessions that the caller can see.",
		AdditionalProperties: false,
		Properties: map[string]*huma.Schema{
			"$and": nested("All of these filters must match."),
			"$or": nested("One or more of these filters must match. A session that the caller cannot see " +
				"is never in the result. It must not contain text or user_id."),
			"project_id": described(equalsOrIn, "The project of the session."),
			"agent": described(equals, "The name of the agent config when the session started. It does not "+
				"change when the config gets a new name."),
			"user_id": described(equals, "The user whose sessions to list. Only a server-side caller can use it. "+
				"It must be at the top level of the filter or in a top-level $and."),
			"review_score": described(scoreMatch, "The review score of the conversation. A session with "+
				"no review matches no condition. Only a server-side caller can use it."),
			"text": described(textMatch, "A full-text search in the title, description, project and agent name, "+
				"sorted by relevance. It must be in the filter one time, at the top level or in a top-level $and."),
			"config_id": described(equals, "The ID of the agent config of the session. It does not change "+
				"when the config gets a new name."),
			"state":      described(stateIs, "The state of the session."),
			"created_at": described(window, "The time when the session started."),
			"custom": {
				Type: huma.TypeObject,
				Description: "Labels in the custom object of the session. All of them must match. " +
					`{"origin": "test"} matches a session whose custom has origin set to the string "test".`,
				AdditionalProperties: &huma.Schema{Type: huma.TypeString},
				MinProperties:        new(1),
			},
		},
	})
}

// parsedFilter is a session filter read and checked: the expression the store takes, the
// words of its text search, and which of the fields only a backend may use it named.
type parsedFilter struct {
	where *store.SessionExpr
	// text is the words searched for, and searched whether there is a text condition.
	text     string
	searched bool
	// reviewed and named are whether review_score and user_id appear anywhere in it.
	reviewed bool
	named    bool

	conditions int
}

// filterPlace is where in a filter an object sits, which decides whether text and user_id
// may be in it.
type filterPlace int

const (
	// placeTop is the filter itself.
	placeTop filterPlace = iota
	// placeTopAnd is an item of the filter's own $and.
	placeTopAnd
	// placeNested is anywhere deeper that no $or is above.
	placeNested
	// placeOr is anywhere an $or is above.
	placeOr
)

// parseSessionFilter reads a filter, refusing a key or an operator it does not take and a
// filter past the limits. Nothing is queried before it has answered.
func parseSessionFilter(sent *SessionFilter) (parsedFilter, error) {
	var parsed parsedFilter
	if sent == nil || len(sent.raw) == 0 || string(sent.raw) == "null" {
		return parsed, nil
	}
	expr, err := parsed.object(sent.raw, 0, placeTop)
	if err != nil {
		return parsedFilter{}, err
	}
	if len(expr.Children) > 0 {
		parsed.where = &expr
	}
	return parsed, nil
}

// object reads one filter object: its field conditions and its $and and $or, ANDed.
func (p *parsedFilter) object(raw json.RawMessage, depth int, place filterPlace) (store.SessionExpr, error) {
	var keys map[string]json.RawMessage
	if err := json.Unmarshal(raw, &keys); err != nil || keys == nil {
		return store.SessionExpr{}, stack.Wrap(errors.New("a filter must be an object of fields, $and and $or"))
	}

	var all []store.SessionExpr
	// In the order of the keys' names, so the same filter is always refused for the same thing.
	for _, key := range slices.Sorted(maps.Keys(keys)) {
		value := keys[key]
		switch key {
		case "$and", "$or":
			group, err := p.group(key, value, depth, place)
			if err != nil {
				return store.SessionExpr{}, err
			}
			all = append(all, group)
			continue
		case "project_id", "agent", "user_id", "review_score", "text", "config_id", "state", "created_at", "custom":
		default:
			return store.SessionExpr{}, stack.Wrap(fmt.Errorf("the field %q is not a filter field: use %s", quote.Value(key), sessionFilterFields))
		}

		if p.conditions++; p.conditions > maxFilterConditions {
			return store.SessionExpr{}, stack.Wrap(fmt.Errorf("a filter must have %d field conditions or fewer", maxFilterConditions))
		}
		switch key {
		case "text":
			words, err := p.words(value, place)
			if err != nil {
				return store.SessionExpr{}, err
			}
			p.text, p.searched = words, true
		case "review_score":
			conditions, err := scoreConditions(value)
			if err != nil {
				return store.SessionExpr{}, err
			}
			p.reviewed = true
			all = append(all, conditions...)
		case "created_at":
			conditions, err := createdAtConditions(value)
			if err != nil {
				return store.SessionExpr{}, err
			}
			all = append(all, conditions...)
		case "custom":
			var labels map[string]string
			if json.Unmarshal(value, &labels) != nil || len(labels) == 0 {
				return store.SessionExpr{}, stack.Wrap(errors.New("custom must be an object of one or more string labels"))
			}
			all = append(all, store.CustomHolds(labels))
		case "state":
			condition, err := textCondition(key, value)
			if err != nil {
				return store.SessionExpr{}, err
			}
			// The API says live and ended; a row keeps running and closed.
			switch SessionState(condition.Strings[0]) {
			case Live:
				condition.Strings = []string{store.SessionRunning}
			case Ended:
				condition.Strings = []string{store.SessionClosed}
			default:
				return store.SessionExpr{}, stack.Wrap(errors.New(`state must be "live" or "ended"`))
			}
			all = append(all, condition)
		default:
			if key == "user_id" {
				if place != placeTop && place != placeTopAnd {
					return store.SessionExpr{}, stack.Wrap(errors.New(
						"user_id must be at the top level of the filter or in a top-level $and"))
				}
				p.named = true
			}
			condition, err := textCondition(key, value)
			if err != nil {
				return store.SessionExpr{}, err
			}
			all = append(all, condition)
		}
	}
	return store.AllOf(all...), nil
}

// group reads the filters of one $and or $or.
func (p *parsedFilter) group(operator string, raw json.RawMessage, depth int, place filterPlace) (store.SessionExpr, error) {
	if depth >= maxFilterDepth {
		return store.SessionExpr{}, stack.Wrap(fmt.Errorf("$and and $or must nest %d levels or fewer", maxFilterDepth))
	}
	var items []json.RawMessage
	if err := json.Unmarshal(raw, &items); err != nil || len(items) == 0 {
		return store.SessionExpr{}, stack.Wrap(fmt.Errorf("%s must be a list of 1 to %d filters", operator, maxFilterItems))
	}
	if len(items) > maxFilterItems {
		return store.SessionExpr{}, stack.Wrap(fmt.Errorf("%s must have %d filters or fewer", operator, maxFilterItems))
	}

	within := placeNested
	switch {
	case operator == "$or" || place == placeOr:
		within = placeOr
	case place == placeTop:
		within = placeTopAnd
	}
	children := make([]store.SessionExpr, 0, len(items))
	for _, item := range items {
		child, err := p.object(item, depth+1, within)
		if err != nil {
			return store.SessionExpr{}, err
		}
		children = append(children, child)
	}
	if operator == "$or" {
		return store.AnyOf(children...), nil
	}
	return store.AllOf(children...), nil
}

// words reads a text condition, which a filter holds once and never under an $or: a search
// ranks the whole list, so it cannot be one of several alternatives.
func (p *parsedFilter) words(raw json.RawMessage, place filterPlace) (string, error) {
	switch {
	case place == placeOr:
		return "", stack.Wrap(errors.New("text must not be in $or: put it at the top level of the filter or in a top-level $and"))
	case place == placeNested:
		return "", stack.Wrap(errors.New("text must be at the top level of the filter or in a top-level $and"))
	case p.searched:
		return "", stack.Wrap(errors.New("text must be in the filter only one time"))
	}
	shape := stack.Wrap(errors.New(`text must be {"$q": "words"} with one or more characters`))
	if !strings.HasPrefix(strings.TrimSpace(string(raw)), "{") {
		return "", shape
	}
	operators, err := parseOperators("text", raw, "$q")
	if err != nil {
		return "", err
	}
	var words string
	if json.Unmarshal(operators["$q"], &words) != nil || words == "" {
		return "", shape
	}
	return words, nil
}

// parseOperators reads a condition written as an object of operators, refusing one the field
// does not take.
func parseOperators(field string, raw json.RawMessage, allowed ...string) (map[string]json.RawMessage, error) {
	var operators map[string]json.RawMessage
	if err := json.Unmarshal(raw, &operators); err != nil || len(operators) == 0 {
		return nil, stack.Wrap(fmt.Errorf("%s must be a value or an object of %s", field, strings.Join(allowed, ", ")))
	}
	for _, operator := range slices.Sorted(maps.Keys(operators)) {
		if !slices.Contains(allowed, operator) {
			return nil, stack.Wrap(fmt.Errorf("%s must not have the operator %q: use %s", field, quote.Value(operator), strings.Join(allowed, ", ")))
		}
	}
	return operators, nil
}

// textCondition reads a condition on project_id, agent or user_id: a bare string, $eq, or
// for project_id $in.
func textCondition(key string, raw json.RawMessage) (store.SessionExpr, error) {
	field := store.SessionField(key)
	var bare string
	if json.Unmarshal(raw, &bare) == nil {
		if bare == "" {
			return store.SessionExpr{}, stack.Wrap(fmt.Errorf("%s must not be empty", key))
		}
		return store.SessionIs(field, bare), nil
	}

	allowed := []string{"$eq"}
	if field == store.SessionFieldProject {
		allowed = append(allowed, "$in")
	}
	operators, err := parseOperators(key, raw, allowed...)
	if err != nil {
		return store.SessionExpr{}, err
	}
	if len(operators) != 1 {
		return store.SessionExpr{}, stack.Wrap(fmt.Errorf("%s must not have both $eq and $in", key))
	}
	if sent, ok := operators["$eq"]; ok {
		var value string
		if json.Unmarshal(sent, &value) != nil || value == "" {
			return store.SessionExpr{}, stack.Wrap(fmt.Errorf("%s $eq must be a string that is not empty", key))
		}
		return store.SessionIs(field, value), nil
	}
	var values []string
	if json.Unmarshal(operators["$in"], &values) != nil || len(values) == 0 || len(values) > maxFilterValues ||
		slices.Contains(values, "") {
		return store.SessionExpr{}, stack.Wrap(fmt.Errorf("%s $in must be a list of 1 to %d strings that are not empty", key, maxFilterValues))
	}
	return store.SessionIsOneOf(field, values...), nil
}

// scoreConditions reads a condition on review_score: a bare number, or an object of $eq,
// $gt, $gte, $lt and $lte, every one of which has to hold.
func scoreConditions(raw json.RawMessage) ([]store.SessionExpr, error) {
	if score, ok := parseScore(raw); ok {
		return []store.SessionExpr{store.ReviewScoreIs(store.SessionEq, score)}, nil
	}
	if trimmed := strings.TrimSpace(string(raw)); !strings.HasPrefix(trimmed, "{") {
		return nil, stack.Wrap(errors.New("review_score must be a whole number from 1 to 5, or an object of $eq, $gt, $gte, $lt, $lte"))
	}
	operators, err := parseOperators("review_score", raw, "$eq", "$gt", "$gte", "$lt", "$lte")
	if err != nil {
		return nil, err
	}
	conditions := make([]store.SessionExpr, 0, len(operators))
	for _, operator := range slices.Sorted(maps.Keys(operators)) {
		score, ok := parseScore(operators[operator])
		if !ok {
			return nil, stack.Wrap(fmt.Errorf("review_score %s must be a whole number from 1 to 5", operator))
		}
		conditions = append(conditions, store.ReviewScoreIs(store.SessionOperator(operator), score))
	}
	return conditions, nil
}

// createdAtConditions reads a window on when a session began: an object of $gte and $lt,
// each an RFC 3339 time.
func createdAtConditions(raw json.RawMessage) ([]store.SessionExpr, error) {
	var sent map[string]json.RawMessage
	if json.Unmarshal(raw, &sent) != nil || len(sent) == 0 {
		return nil, stack.Wrap(errors.New("created_at must be an object of $gte, $lt"))
	}
	operators, err := parseOperators("created_at", raw, "$gte", "$lt")
	if err != nil {
		return nil, err
	}
	// $gte sorts before $lt, so a window with both is its start then its end.
	conditions := make([]store.SessionExpr, 0, len(operators))
	for _, operator := range slices.Sorted(maps.Keys(operators)) {
		var written string
		at, err := time.Time{}, json.Unmarshal(operators[operator], &written)
		if err == nil {
			at, err = time.Parse(time.RFC3339Nano, written)
		}
		if err != nil {
			return nil, stack.Wrap(fmt.Errorf("created_at %s must be an RFC 3339 time", operator))
		}
		conditions = append(conditions, store.CreatedAtIs(store.SessionOperator(operator), at.UTC()))
	}
	if len(conditions) == 2 && !conditions[0].Time.Before(conditions[1].Time) {
		return nil, stack.Wrap(errors.New("created_at $gte must be before $lt"))
	}
	return conditions, nil
}

// parseScore reads a review score: a whole number from 1 to 5.
func parseScore(raw json.RawMessage) (int, bool) {
	score, err := strconv.Atoi(strings.TrimSpace(string(raw)))
	return score, err == nil && score >= 1 && score <= 5
}

// SessionSort is one key a session query is ordered by.
type SessionSort struct {
	Field     SessionSortField `json:"field"`
	Direction int              `json:"direction,omitempty" enum:"-1,1" default:"-1" doc:"The direction of the sort: -1 for descending and 1 for ascending. For pinned and relevance, it must be -1."`
}

func (*SessionSort) TransformSchema(_ huma.Registry, schema *huma.Schema) *huma.Schema {
	schema.AdditionalProperties = false
	return schema
}

// SessionSortField is a key a session query sorts on.
type SessionSortField string

const (
	SessionSortLastMessageAt SessionSortField = "last_message_at"
	SessionSortPinned        SessionSortField = "pinned"
	SessionSortReviewScore   SessionSortField = "review_score"
	SessionSortRelevance     SessionSortField = "relevance"
)

func (SessionSortField) Schema(registry huma.Registry) *huma.Schema {
	return namedEnum(registry, "SessionSortField",
		"The sort field. With last_message_at, the sessions sort by the time of the last answer of the agent, "+
			"or by the start of the session if the agent has not answered. "+
			"With pinned, the pinned sessions come first, then the sessions sort by last_message_at. "+
			"The pinned sort must be descending and must be the first sort. "+
			"With review_score, the sessions sort by the review score, and the sessions with no review come last. "+
			"Only a server-side caller can use review_score. "+
			"With relevance, the best match comes first. It is the only sort of a text search.",
		string(SessionSortLastMessageAt), string(SessionSortPinned), string(SessionSortReviewScore),
		string(SessionSortRelevance))
}

// sessionSorts lists the available sorts in every refusal of a sort, except the refusal for a text search.
const sessionSorts = `use [{"field":"last_message_at"}], ` +
	`[{"field":"pinned"},{"field":"last_message_at"}], [{"field":"review_score"}] for a server-side ` +
	`caller, or [{"field":"relevance"}] for a text search, with direction 1 only on last_message_at or review_score`

// parseSessionOrder reads a sort as the order the store takes, refusing any that is not one of
// the orders the list can be paged in.
func parseSessionOrder(sort []SessionSort, searched, server bool) (store.SessionOrder, error) {
	refused := func(why string) (store.SessionOrder, error) {
		return store.SessionOrder{}, stack.Wrap(errors.New(why + ": " + sessionSorts))
	}
	ascending := make([]bool, len(sort))
	for i, key := range sort {
		switch key.Direction {
		case 0, -1:
		case 1:
			ascending[i] = true
		default:
			return refused("the sort direction must be 1 or -1")
		}
		switch key.Field {
		case SessionSortLastMessageAt, SessionSortPinned, SessionSortReviewScore, SessionSortRelevance:
		case "updated_at":
			return refused("updated_at is not a sort field")
		default:
			return refused(fmt.Sprintf("%q is not a sort field", quote.Value(string(key.Field))))
		}
	}

	if searched {
		if len(sort) == 0 || (len(sort) == 1 && sort[0].Field == SessionSortRelevance && !ascending[0]) {
			return store.SessionOrder{By: store.SessionSortRelevance}, nil
		}
		return store.SessionOrder{}, stack.Wrap(errors.New(
			`a text search must sort by relevance, descending: remove sort or use [{"field":"relevance"}]`))
	}
	switch {
	case len(sort) == 0:
		return store.SessionOrder{}, nil
	case sort[0].Field == SessionSortRelevance:
		return refused("only a text search can sort by relevance")
	case len(sort) == 1 && sort[0].Field == SessionSortLastMessageAt:
		return store.SessionOrder{Ascending: ascending[0]}, nil
	case len(sort) == 1 && sort[0].Field == SessionSortReviewScore:
		if !server {
			return refused("only a server-side caller can sort by review_score")
		}
		return store.SessionOrder{By: store.SessionSortReviewScore, Ascending: ascending[0]}, nil
	case sort[0].Field == SessionSortPinned && ascending[0]:
		return refused("pinned must sort descending")
	case len(sort) == 1 && sort[0].Field == SessionSortPinned:
		return store.SessionOrder{PinnedFirst: true}, nil
	case len(sort) == 2 && sort[0].Field == SessionSortPinned && sort[1].Field == SessionSortLastMessageAt:
		return store.SessionOrder{PinnedFirst: true, Ascending: ascending[1]}, nil
	}
	return refused("this combination of sort fields is not available")
}

// sortName is an order as a cursor carries it, so a cursor made for one order is told from
// one made for another.
func sortName(order store.SessionOrder) string {
	name := string(SessionSortLastMessageAt)
	switch order.By {
	case store.SessionSortRelevance:
		name = string(SessionSortRelevance)
	case store.SessionSortReviewScore:
		name = string(SessionSortReviewScore)
	}
	if order.PinnedFirst {
		name = string(SessionSortPinned) + "," + name
	}
	if order.Ascending {
		return name + ":1"
	}
	return name + ":-1"
}

type querySessionsRequest struct {
	Body *SessionQuery
}

type querySessionsResponse struct {
	Body SessionPage
}

func (s *Server) registerSessionQuery(route *apirouting.Router) {
	route.Post("/agents/sessions/query", apirouting.LegacyHumaController(huma.Operation{
		OperationID: "querySessions",
		Summary:     "Query the sessions",
		Description: "Lists the running and ended sessions of the caller, with a filter and a sort.\n\n" +
			"A filter is an object of fields. All keys of one object must match. `$and` and `$or` " +
			"each have a list of filters, so you can combine and nest conditions:\n\n" +
			"- `project_id`: a value, `{\"$eq\": value}` or `{\"$in\": [values]}`\n" +
			"- `agent`: a value or `{\"$eq\": value}`, the name of the agent config when the session started\n" +
			"- `text`: `{\"$q\": \"words\"}`, a full-text search in the title, description, project and agent name\n" +
			"- `review_score`: a number from 1 to 5, or `$eq`, `$gt`, `$gte`, `$lt` and `$lte`. Only a server-side caller can use it.\n" +
			"- `user_id`: a value or `{\"$eq\": value}`. Only a server-side caller can use it.\n" +
			"- `config_id`: a value or `{\"$eq\": value}`, the ID of the agent config of the session\n" +
			"- `state`: `live` or `ended`, as a value or `{\"$eq\": value}`\n" +
			"- `created_at`: `{\"$gte\": time, \"$lt\": time}`, with one or both bounds, as RFC 3339 times\n" +
			"- `custom`: an object of string labels that the `custom` of the session must have\n\n" +
			"If a filter has another key or operator, the response is a 400. `$and` and `$or` must have 1 to 10 filters and must nest 3 levels or fewer. " +
			"`$in` must have 50 values or fewer. A filter must have 30 field conditions or fewer. `text` and `user_id` " +
			"must be at the top level or in a top-level `$and`. `text` must be in the filter only one time.\n\n" +
			"All sessions, pinned first:\n\n" +
			"```json\n{\"sort\": [{\"field\": \"pinned\", \"direction\": -1}, {\"field\": \"last_message_at\", \"direction\": -1}]}\n```\n\n" +
			"The sessions of one agent in one of two projects:\n\n" +
			"```json\n{\"filter\": {\"agent\": \"support\", \"$or\": [{\"project_id\": \"health\"}, {\"project_id\": \"billing\"}]}}\n```\n\n" +
			"A search in one project:\n\n" +
			"```json\n{\"filter\": {\"text\": {\"$q\": \"refund\"}, \"project_id\": \"billing\"}}\n```\n\n" +
			"For a server-side caller, the sessions with a low review score and all sessions of two projects, lowest score first:\n\n" +
			"```json\n{\"filter\": {\"$or\": [{\"review_score\": {\"$lte\": 2}}, {\"project_id\": {\"$in\": [\"vip\", \"pilot\"]}}]}, " +
			"\"sort\": [{\"field\": \"review_score\", \"direction\": 1}]}\n```\n\n" +
			"`sort` is `last_message_at`, `pinned` then `last_message_at`, `review_score` or `relevance`. " +
			"The default is `last_message_at`, descending: the time of the last answer of the agent, or the start of the session. " +
			"Only a server-side caller can use `review_score`. With `review_score`, the sessions with no review are last. " +
			"`relevance` is the only sort of a `text` search. " +
			"To pin or unpin a session, update it.\n\n" +
			"A server-side caller gets all sessions of its customer. An end user gets only their own sessions. " +
			"With an `$or`, a session that the caller cannot see is never in the result. An anonymous caller with no user gets no sessions.\n\n" +
			"The search does not look in the messages of the conversation. " +
			"To get the next page, set `next_cursor` as `cursor` with the same filter and sort. " +
			"The response has no total count. A client device can call it.",
		Responses: map[string]*huma.Response{
			"200": {Description: "A page of sessions"},
		},
		Errors:     []int{http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden},
		Extensions: map[string]any{clientAccessibleExtension: true},
	}, s.querySessions))
}

// querySessions lists or searches the caller's sessions.
func (s *Server) querySessions(ctx context.Context, request *querySessionsRequest) (*querySessionsResponse, error) {
	if _, ok := CustomerFrom(ctx); !ok {
		return nil, errMissingCustomer
	}

	// A query with no body lists every session. A body was read and checked by Resolve before
	// this, whether or not this deployment keeps sessions.
	var query sessionQuery
	if request.Body != nil {
		query = request.Body.query
	} else {
		var err error
		if query, err = buildSessionQuery(ctx, SessionQuery{}); err != nil {
			return nil, err
		}
	}
	if s.sessions == nil {
		return &querySessionsResponse{Body: SessionPage{Items: []Session{}}}, nil
	}
	var found []session.Found
	var err error
	if query.searched {
		found, err = s.sessions.Search(ctx, OwnerFrom(ctx), query.text, query.filter)
	} else {
		found, err = s.sessions.Query(ctx, OwnerFrom(ctx), query.filter)
	}
	if err != nil {
		return nil, err
	}
	calls, err := s.latestCalls(ctx, found)
	if err != nil {
		return nil, err
	}
	return &querySessionsResponse{Body: toSessionPage(ctx, found, calls, query.filter.Limit, query.filter.Order)}, nil
}

// sessionQuery is a SessionQuery checked and turned into what the manager takes.
type sessionQuery struct {
	text     string
	searched bool
	filter   store.SessionFilter
}

// sessionCursor is a page position and the sort it belongs to, so a cursor from one order
// is refused by another rather than paging it from the wrong place.
type sessionCursor struct {
	store.SessionPosition
	Sort string `json:"s"`
}

// buildSessionQuery reads a query, refusing a filter, a sort or a limit that is not offered,
// and review scores and a user id from anybody but a backend.
//
// The manager narrows an end user to their own sessions again, around the whole filter; two
// checks is the right number for something that decides whose conversations a stranger can
// read.
func buildSessionQuery(ctx context.Context, sent SessionQuery) (sessionQuery, error) {
	parsed, err := parseSessionFilter(sent.Filter)
	if err != nil {
		return sessionQuery{}, queryFieldError{"filter", err}
	}
	server := KindFrom(ctx).IsServer()
	switch {
	case parsed.named && !server:
		return sessionQuery{}, queryFieldError{"filter", stack.Wrap(errors.New("only a server-side caller can filter on user_id"))}
	case parsed.reviewed && !server:
		return sessionQuery{}, queryFieldError{"filter", stack.Wrap(errors.New("only a server-side caller can filter on review_score"))}
	}
	order, err := parseSessionOrder(sent.Sort, parsed.searched, server)
	if err != nil {
		return sessionQuery{}, queryFieldError{"sort", err}
	}

	query := sessionQuery{
		text: parsed.text, searched: parsed.searched,
		filter: store.SessionFilter{Where: parsed.where, Order: order, Limit: sent.Limit},
	}
	cursor, err := decodeCursor[sessionCursor](&sent.Cursor)
	if err != nil {
		return sessionQuery{}, queryFieldError{"cursor", err}
	}
	if cursor != nil {
		if cursor.Sort != sortName(order) {
			return sessionQuery{}, queryFieldError{"cursor", stack.Wrap(errBadCursor)}
		}
		query.filter.Cursor = &cursor.SessionPosition
	}
	return query, nil
}

// toSessionPage renders a query's results as a page, with the cursor to the next one.
func toSessionPage(ctx context.Context, found []session.Found, calls map[string]store.Call, limit int, order store.SessionOrder) SessionPage {
	kept, more := page(found, store.SessionLimit(limit))
	rendered := SessionPage{Items: renderSessions(ctx, kept, calls), HasMore: more}
	if more {
		rendered.NextCursor = encodeCursor(sessionCursor{kept[len(kept)-1].Position(), sortName(order)})
	}
	return rendered
}

// SessionPage is the SessionPage schema.
type SessionPage struct {
	HasMore    bool      `json:"has_more"`
	Items      []Session `json:"items" nullable:"false"`
	NextCursor *string   "json:\"next_cursor,omitempty\" doc:\"The cursor of the next page. Set it as `cursor`. It is absent on the last page.\""
}
