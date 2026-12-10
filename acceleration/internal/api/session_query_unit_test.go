package api

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/GetStream/Vision-Agents/acceleration/internal/api/reqctx"
	"github.com/GetStream/Vision-Agents/acceleration/internal/auth"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
)

// sessionFilter is a filter written in Go, for a test that has no JSON to send.
func sessionFilter(fields map[string]any) *SessionFilter {
	// A map of strings, numbers, lists and maps always marshals.
	raw, _ := json.Marshal(fields)
	return &SessionFilter{raw: raw}
}

// queryAsking is a session query as the endpoint reads it off the wire.
func queryAsking(t *testing.T, body string) SessionQuery {
	t.Helper()
	var query SessionQuery
	require.NoError(t, json.Unmarshal([]byte(body), &query))
	return query
}

// aBackend and aDevice are the two kinds of caller a query is checked for.
func aBackend() context.Context {
	return reqctx.WithKind(context.Background(), auth.KindServer)
}

func aDevice() context.Context {
	return reqctx.WithKind(context.Background(), auth.KindAuthenticated)
}

func TestAFilterIsReadAsTheExpressionTheStoreTakes(t *testing.T) {
	project, agent, user := store.SessionFieldProject, store.SessionFieldAgent, store.SessionFieldUser

	query, err := buildSessionQuery(aBackend(), queryAsking(t, `{}`))
	require.NoError(t, err)
	require.Nil(t, query.filter.Where, "no filter admits every session")
	require.False(t, query.searched)
	query, err = buildSessionQuery(aBackend(), queryAsking(t, `{"filter": {}}`))
	require.NoError(t, err)
	require.Nil(t, query.filter.Where)

	query, err = buildSessionQuery(aBackend(), queryAsking(t, `{"filter": {"project_id": "health"}}`))
	require.NoError(t, err)
	require.Equal(t, store.AllOf(store.SessionIs(project, "health")), *query.filter.Where)

	query, err = buildSessionQuery(aBackend(), queryAsking(t, `{"filter": {
		"agent": {"$eq": "support"},
		"project_id": {"$in": ["a", "b"]},
		"review_score": {"$gte": 2, "$lt": 5},
		"user_id": "jlahey",
		"$or": [{"project_id": "c"}, {"$and": [{"agent": "sales"}, {"review_score": 5}]}]
	}}`))
	require.NoError(t, err)
	require.Equal(t, store.AllOf(
		store.AnyOf(
			store.AllOf(store.SessionIs(project, "c")),
			store.AllOf(store.AllOf(
				store.AllOf(store.SessionIs(agent, "sales")),
				store.AllOf(store.ReviewScoreIs(store.SessionEq, 5)),
			)),
		),
		store.SessionIs(agent, "support"),
		store.SessionIsOneOf(project, "a", "b"),
		store.ReviewScoreIs(store.SessionGte, 2),
		store.ReviewScoreIs(store.SessionLt, 5),
		store.SessionIs(user, "jlahey"),
	), *query.filter.Where)

	// Text is the search's words and not part of the expression, at the top level or in a
	// top-level $and, and now alongside a project.
	query, err = buildSessionQuery(aDevice(), queryAsking(t, `{"filter": {"text": {"$q": "refund"}, "project_id": "billing"}}`))
	require.NoError(t, err)
	require.True(t, query.searched)
	require.Equal(t, "refund", query.text)
	require.Equal(t, store.AllOf(store.SessionIs(project, "billing")), *query.filter.Where)
	require.Equal(t, store.SessionOrder{By: store.SessionSortRelevance}, query.filter.Order)

	query, err = buildSessionQuery(aDevice(), queryAsking(t, `{"filter": {"$and": [{"text": {"$q": "refund"}}, {"agent": "support"}]}}`))
	require.NoError(t, err)
	require.Equal(t, "refund", query.text)
}

func TestAFilterIsRefusedForWhatItMayNotHold(t *testing.T) {
	nested := func(depth int) string {
		filter := `{"project_id": "a"}`
		for range depth {
			filter = `{"$and": [` + filter + `]}`
		}
		return filter
	}
	many := func(n int, item string) string {
		return "[" + strings.TrimSuffix(strings.Repeat(item+",", n), ",") + "]"
	}
	conditions := func(n int) string {
		// Ten $or branches of three conditions each, then some.
		branches := make([]string, 0, n/3)
		for range n / 3 {
			branches = append(branches, `{"project_id": "a", "agent": "b", "review_score": 3}`)
		}
		return `{"$or": [` + strings.Join(branches, ",") + `], "project_id": "x"}`
	}

	refusals := []struct {
		filter string
		says   string
	}{
		{`{"agent_id": "a"}`, `the field "agent_id" is not a filter field`},
		{`{"modality": "text"}`, `the field "modality" is not a filter field`},
		{`{"team": "finance"}`, `the field "team" is not a filter field`},
		{`{"call_id": "abc"}`, `the field "call_id" is not a filter field`},
		{`{"$nor": [{"project_id": "a"}]}`, `the field "$nor" is not a filter field`},
		{`{"$or": [{"project_id": "a"}, {"$not": {"agent": "b"}}]}`, `the field "$not" is not a filter field`},
		{`{"project_id": {"$gt": "a"}}`, `project_id must not have the operator "$gt": use $eq, $in`},
		{`{"project_id": {"$eq": "a", "$in": ["b"]}}`, `project_id must not have both $eq and $in`},
		{`{"project_id": {"$in": []}}`, `project_id $in must be a list of 1 to 50 strings`},
		{`{"project_id": {"$in": ` + many(51, `"p"`) + `}}`, `project_id $in must be a list of 1 to 50 strings`},
		{`{"project_id": {"$in": "a"}}`, `project_id $in must be a list of 1 to 50 strings`},
		{`{"project_id": 7}`, `project_id must be a value or an object of $eq, $in`},
		{`{"project_id": ""}`, `project_id must not be empty`},
		{`{"agent": {"$in": ["a"]}}`, `agent must not have the operator "$in": use $eq`},
		{`{"user_id": {"$in": ["a"]}}`, `user_id must not have the operator "$in"`},
		{`{"review_score": {"$ne": 3}}`, `review_score must not have the operator "$ne"`},
		{`{"review_score": {"$in": [1, 2]}}`, `review_score must not have the operator "$in"`},
		{`{"review_score": 0}`, `review_score must be a whole number from 1 to 5`},
		{`{"review_score": 6}`, `review_score must be a whole number from 1 to 5`},
		{`{"review_score": 2.5}`, `review_score must be a whole number from 1 to 5`},
		{`{"review_score": "3"}`, `review_score must be a whole number from 1 to 5`},
		{`{"review_score": {"$gte": 9}}`, `review_score $gte must be a whole number from 1 to 5`},
		{`{"review_score": {}}`, `review_score must be a value or an object of`},
		{`{"text": "refund"}`, `text must be {"$q": "words"}`},
		{`{"text": {"$q": ""}}`, `text must be {"$q": "words"}`},
		{`{"text": {"$eq": "refund"}}`, `text must not have the operator "$eq"`},
		{`{"$or": [{"text": {"$q": "refund"}}, {"project_id": "a"}]}`, `text must not be in $or`},
		{`{"$and": [{"$or": [{"$and": [{"text": {"$q": "refund"}}]}]}]}`, `text must not be in $or`},
		{`{"$and": [{"$and": [{"text": {"$q": "refund"}}]}]}`, `text must be at the top level of the filter or in a top-level $and`},
		{`{"text": {"$q": "a"}, "$and": [{"text": {"$q": "b"}}]}`, `text must be in the filter only one time`},
		{`{"$or": [{"user_id": "a"}, {"user_id": "b"}]}`, `user_id must be at the top level`},
		{`{"$and": [{"$and": [{"user_id": "a"}]}]}`, `user_id must be at the top level`},
		{nested(4), `$and and $or must nest 3 levels or fewer`},
		{`{"$or": []}`, `$or must be a list of 1 to 10 filters`},
		{`{"$and": {"project_id": "a"}}`, `$and must be a list of 1 to 10 filters`},
		{`{"$or": ` + many(11, `{"project_id": "a"}`) + `}`, `$or must have 10 filters or fewer`},
		{`{"$or": ["a"]}`, `a filter must be an object`},
		{conditions(30), `a filter must have 30 field conditions or fewer`},
		{`"project_id"`, `a filter must be an object`},
		{`[]`, `a filter must be an object`},
	}
	for _, refusal := range refusals {
		_, err := buildSessionQuery(aBackend(), queryAsking(t, `{"filter": `+refusal.filter+`}`))
		require.ErrorContains(t, err, refusal.says, refusal.filter)
		if strings.Contains(refusal.says, "is not a filter field") {
			require.ErrorContains(t, err, "use project_id, review_score, text, agent, "+
				"user_id, config_id, state, created_at and custom")
		}
	}

	// What is just inside the limits is taken.
	for _, taken := range []string{
		nested(3),
		`{"$or": ` + many(10, `{"project_id": "a"}`) + `}`,
		`{"project_id": {"$in": ` + many(50, `"p"`) + `}}`,
		conditions(27),
		`{"review_score": {"$gt": 1, "$gte": 1, "$lt": 5, "$lte": 5, "$eq": 3}}`,
	} {
		_, err := buildSessionQuery(aBackend(), queryAsking(t, `{"filter": `+taken+`}`))
		require.NoError(t, err, taken)
	}
}

func TestAConfigStateStartAndLabelsAreReadAsTheExpressionTheStoreTakes(t *testing.T) {
	config, state := store.SessionFieldConfig, store.SessionFieldState
	from := time.Date(2026, 10, 5, 0, 0, 0, 0, time.UTC)

	// The filter the dashboard sends for one agent's running tests in a window.
	query, err := buildSessionQuery(aDevice(), queryAsking(t, `{"filter": {
		"config_id": "cfg-1",
		"created_at": {"$gte": "2026-10-05T00:00:00Z", "$lt": "2026-10-06T02:00:00+02:00"},
		"custom": {"origin": "test"},
		"state": "live"
	}}`))
	require.NoError(t, err)
	require.Equal(t, store.AllOf(
		store.SessionIs(config, "cfg-1"),
		store.CreatedAtIs(store.SessionGte, from),
		store.CreatedAtIs(store.SessionLt, from.Add(24*time.Hour)),
		store.CustomHolds(map[string]string{"origin": "test"}),
		store.SessionIs(state, store.SessionRunning),
	), *query.filter.Where)

	query, err = buildSessionQuery(aDevice(), queryAsking(t, `{"filter": {"state": {"$eq": "ended"}}}`))
	require.NoError(t, err)
	require.Equal(t, store.AllOf(store.SessionIs(state, store.SessionClosed)), *query.filter.Where,
		"the API's ended is the store's closed")

	// Each one is a condition like any other, so an $or chooses between them.
	query, err = buildSessionQuery(aDevice(), queryAsking(t, `{"filter": {"$or": [
		{"custom": {"origin": "test"}}, {"config_id": {"$eq": "cfg-2"}}
	]}}`))
	require.NoError(t, err)
	require.Equal(t, store.AllOf(store.AnyOf(
		store.AllOf(store.CustomHolds(map[string]string{"origin": "test"})),
		store.AllOf(store.SessionIs(config, "cfg-2")),
	)), *query.filter.Where)
}

func TestAConfigStateStartOrLabelInAShapeItDoesNotTakeIsRefused(t *testing.T) {
	refused := func(filter string) error {
		_, err := buildSessionQuery(aBackend(), queryAsking(t, `{"filter": `+filter+`}`))
		return err
	}

	require.ErrorContains(t, refused(`{"config_id": {"$in": ["a", "b"]}}`), `config_id must not have the operator "$in"`)
	require.ErrorContains(t, refused(`{"config_id": ""}`), `config_id must not be empty`)

	require.ErrorContains(t, refused(`{"state": "running"}`), `state must be "live" or "ended"`)
	require.ErrorContains(t, refused(`{"state": {"$eq": "closed"}}`), `state must be "live" or "ended"`)
	require.ErrorContains(t, refused(`{"state": {"$in": ["live"]}}`), `state must not have the operator "$in"`)

	require.ErrorContains(t, refused(`{"created_at": "2026-10-05T00:00:00Z"}`), `created_at must be an object of $gte, $lt`)
	require.ErrorContains(t, refused(`{"created_at": {}}`), `created_at must be an object of $gte, $lt`)
	require.ErrorContains(t, refused(`{"created_at": {"$gt": "2026-10-05T00:00:00Z"}}`), `created_at must not have the operator "$gt"`)
	require.ErrorContains(t, refused(`{"created_at": {"$gte": "yesterday"}}`), `created_at $gte must be an RFC 3339 time`)
	require.ErrorContains(t, refused(`{"created_at": {"$gte": "2026-10-05T00:00:00Z", "$lt": "2026-10-05T00:00:00Z"}}`),
		`created_at $gte must be before $lt`)

	require.ErrorContains(t, refused(`{"custom": {}}`), `custom must be an object of one or more string labels`)
	require.ErrorContains(t, refused(`{"custom": "test"}`), `custom must be an object of one or more string labels`)
	require.ErrorContains(t, refused(`{"custom": {"attempt": 2}}`), `custom must be an object of one or more string labels`)
}

func TestOnlyABackendFiltersOrSortsOnWhatOnlyABackendReads(t *testing.T) {
	for _, body := range []string{
		`{"filter": {"review_score": 3}}`,
		`{"filter": {"review_score": {"$gte": 1}}}`,
		`{"filter": {"$or": [{"project_id": "a"}, {"review_score": 5}]}}`,
	} {
		_, err := buildSessionQuery(aDevice(), queryAsking(t, body))
		require.ErrorContains(t, err, "only a server-side caller can filter on review_score", body)
		_, err = buildSessionQuery(aBackend(), queryAsking(t, body))
		require.NoError(t, err, body)
	}
	for _, body := range []string{
		`{"filter": {"user_id": "randy"}}`,
		`{"filter": {"user_id": {"$eq": "randy"}}}`,
		`{"filter": {"$and": [{"user_id": "randy"}, {"project_id": "a"}]}}`,
	} {
		_, err := buildSessionQuery(aDevice(), queryAsking(t, body))
		require.ErrorContains(t, err, "only a server-side caller can filter on user_id", body)
		_, err = buildSessionQuery(aBackend(), queryAsking(t, body))
		require.NoError(t, err, body)
	}
	// Inside an $or a user id is refused for a device as a user id, not for where it is.
	_, err := buildSessionQuery(aDevice(), queryAsking(t, `{"filter": {"$or": [{"project_id": "a"}, {"user_id": "randy"}]}}`))
	require.Error(t, err)

	_, err = buildSessionQuery(aDevice(), queryAsking(t, `{"sort": [{"field": "review_score"}]}`))
	require.ErrorContains(t, err, "only a server-side caller can sort by review_score")
}

func TestASortIsOneOfTheOrdersTheListPagesIn(t *testing.T) {
	orders := []struct {
		body string
		want store.SessionOrder
	}{
		{`{}`, store.SessionOrder{}},
		{`{"sort": []}`, store.SessionOrder{}},
		{`{"sort": [{"field": "last_message_at"}]}`, store.SessionOrder{}},
		{`{"sort": [{"field": "last_message_at", "direction": -1}]}`, store.SessionOrder{}},
		{`{"sort": [{"field": "last_message_at", "direction": 1}]}`, store.SessionOrder{Ascending: true}},
		{`{"sort": [{"field": "pinned"}]}`, store.SessionOrder{PinnedFirst: true}},
		{`{"sort": [{"field": "pinned", "direction": -1}, {"field": "last_message_at", "direction": -1}]}`,
			store.SessionOrder{PinnedFirst: true}},
		{`{"sort": [{"field": "pinned", "direction": -1}, {"field": "last_message_at", "direction": 1}]}`,
			store.SessionOrder{PinnedFirst: true, Ascending: true}},
		{`{"sort": [{"field": "review_score", "direction": 1}]}`,
			store.SessionOrder{By: store.SessionSortReviewScore, Ascending: true}},
		{`{"sort": [{"field": "review_score", "direction": -1}]}`, store.SessionOrder{By: store.SessionSortReviewScore}},
		{`{"filter": {"text": {"$q": "refund"}}}`, store.SessionOrder{By: store.SessionSortRelevance}},
		{`{"filter": {"text": {"$q": "refund"}}, "sort": [{"field": "relevance", "direction": -1}]}`,
			store.SessionOrder{By: store.SessionSortRelevance}},
	}
	for _, one := range orders {
		query, err := buildSessionQuery(aBackend(), queryAsking(t, one.body))
		require.NoError(t, err, one.body)
		require.Equal(t, one.want, query.filter.Order, one.body)
	}

	// A text search sorts only by relevance, so its refusal does not list the other sorts.
	searchSort := `a text search must sort by relevance, descending: remove sort or use [{"field":"relevance"}]`
	refusals := []struct {
		body string
		says string
	}{
		{`{"sort": [{"field": "updated_at"}]}`, "updated_at is not a sort field"},
		{`{"sort": [{"field": "updated_at", "direction": 1}]}`, "updated_at is not a sort field"},
		{`{"sort": [{"field": "created_at"}]}`, `"created_at" is not a sort field`},
		{`{"sort": [{"field": "relevance"}]}`, "only a text search can sort by relevance"},
		{`{"sort": [{"field": "pinned", "direction": 1}]}`, "pinned must sort descending"},
		{`{"sort": [{"field": "pinned", "direction": 1}, {"field": "last_message_at"}]}`, "pinned must sort descending"},
		{`{"sort": [{"field": "last_message_at"}, {"field": "pinned"}]}`, "this combination of sort fields is not available"},
		{`{"sort": [{"field": "pinned"}, {"field": "review_score"}]}`, "this combination of sort fields is not available"},
		{`{"sort": [{"field": "pinned"}, {"field": "pinned"}]}`, "this combination of sort fields is not available"},
		{`{"sort": [{"field": "review_score"}, {"field": "last_message_at"}]}`, "this combination of sort fields is not available"},
		{`{"sort": [{"field": "pinned"}, {"field": "last_message_at"}, {"field": "review_score"}]}`,
			"this combination of sort fields is not available"},
		{`{"sort": [{"field": "last_message_at", "direction": 2}]}`, "the sort direction must be 1 or -1"},
		{`{"filter": {"text": {"$q": "refund"}}, "sort": [{"field": "last_message_at"}]}`, searchSort},
		{`{"filter": {"text": {"$q": "refund"}}, "sort": [{"field": "pinned"}]}`, searchSort},
		{`{"filter": {"text": {"$q": "refund"}}, "sort": [{"field": "relevance", "direction": 1}]}`, searchSort},
	}
	for _, refusal := range refusals {
		_, err := buildSessionQuery(aBackend(), queryAsking(t, refusal.body))
		require.ErrorContains(t, err, refusal.says, refusal.body)
		if refusal.says != searchSort {
			require.ErrorContains(t, err, `use [{"field":"last_message_at"}]`, "a refusal says what is allowed")
			require.ErrorContains(t, err, "with direction 1 only on last_message_at or review_score", refusal.body)
		}
	}
}

func TestACursorCarriesItsSortAndIsRefusedByAnother(t *testing.T) {
	sorts := []string{
		`[]`,
		`[{"field": "last_message_at", "direction": 1}]`,
		`[{"field": "pinned"}]`,
		`[{"field": "pinned"}, {"field": "last_message_at", "direction": 1}]`,
		`[{"field": "review_score"}]`,
		`[{"field": "review_score", "direction": 1}]`,
	}
	position := store.SessionPosition{ID: "abc", Pinned: true, ReviewScore: new(4)}
	for i, made := range sorts {
		query, err := buildSessionQuery(aBackend(), queryAsking(t, `{"sort": `+made+`}`))
		require.NoError(t, err)
		cursor := *encodeCursor(sessionCursor{position, sortName(query.filter.Order)})

		for j, used := range sorts {
			paged, err := buildSessionQuery(aBackend(), queryAsking(t, fmt.Sprintf(`{"sort": %s, "cursor": %q}`, used, cursor)))
			if i == j {
				require.NoError(t, err)
				require.Equal(t, position, *paged.filter.Cursor, "every key of the last row comes back")
				continue
			}
			require.ErrorIs(t, err, errBadCursor, "%s used with %s", made, used)
		}
		_, err = buildSessionQuery(aBackend(), queryAsking(t, fmt.Sprintf(`{"filter": {"text": {"$q": "refund"}}, "cursor": %q}`, cursor)))
		require.ErrorIs(t, err, errBadCursor)
	}

	// The same order written the long way is the same cursor.
	query, err := buildSessionQuery(aBackend(), queryAsking(t, `{"sort": [{"field": "pinned"}]}`))
	require.NoError(t, err)
	cursor := *encodeCursor(sessionCursor{position, sortName(query.filter.Order)})
	_, err = buildSessionQuery(aBackend(), queryAsking(t, fmt.Sprintf(
		`{"sort": [{"field": "pinned", "direction": -1}, {"field": "last_message_at", "direction": -1}], "cursor": %q}`, cursor)))
	require.NoError(t, err)
}
