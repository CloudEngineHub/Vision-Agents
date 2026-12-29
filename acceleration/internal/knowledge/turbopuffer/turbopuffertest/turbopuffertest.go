// Package turbopuffertest serves turbopuffer's API over HTTP for the suites that need a
// turbopuffer to talk to and have no key. Every answer is shaped as turbopuffer's API
// reference documents it (read 2026-10-23; see ../testdata/README.md), billing object
// included, and none was recorded from a real call. It keeps what is written to it, so a
// passage upserted can be fetched back.
package turbopuffertest

import (
	"cmp"
	"encoding/json"
	"maps"
	"math"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/GetStream/Vision-Agents/acceleration/internal/knowledge/turbopuffer"
)

// Server is a turbopuffer in process.
type Server struct {
	*httptest.Server

	mu sync.Mutex
	// namespaces are the passages each namespace holds, by id.
	namespaces map[string]map[string]row
	// hasVectors records whether a namespace was created with vectors and a distance metric.
	hasVectors map[string]bool
	// sizes overrides what a namespace's metadata reports it holds.
	sizes map[string]int64
	// unreadable namespaces answer their metadata with a 500.
	unreadable map[string]bool
	// writesLeft is how many more writes are taken before every write answers a 500; below
	// zero takes them all.
	writesLeft int
}

type row struct {
	ID     string    `json:"id"`
	Vector []float32 `json:"vector,omitempty"`
	Text   string    `json:"text"`
	Source string    `json:"source"`
}

// bytes is the row's logical size as turbopuffer bills it: the bytes of each value.
func (r row) bytes() int64 { return int64(len(r.ID) + len(r.Text) + len(r.Source) + len(r.Vector)*4) }

// Start serves a turbopuffer until the test ends.
func Start(t testing.TB) *Server {
	t.Helper()
	server := &Server{
		namespaces: map[string]map[string]row{},
		hasVectors: map[string]bool{},
		sizes:      map[string]int64{},
		unreadable: map[string]bool{},
		writesLeft: -1,
	}
	server.Server = httptest.NewServer(http.HandlerFunc(server.serve))
	t.Cleanup(server.Close)
	return server
}

// Holds says a namespace exists and holds bytes, whatever was written to it: its metadata
// reports them, and a query on it is billed as searching them.
func (s *Server) Holds(namespace string, bytes int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.namespaces[namespace] == nil {
		s.namespaces[namespace] = map[string]row{}
	}
	s.sizes[namespace] = bytes
}

// Unreadable makes a namespace's metadata answer a 500, as turbopuffer having a bad moment
// does.
func (s *Server) Unreadable(namespace string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.unreadable[namespace] = true
}

// RefuseWritesAfter takes n more writes and answers every one after them with a 500, as a
// write that fails partway through a large ingest does.
func (s *Server) RefuseWritesAfter(n int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.writesLeft = n
}

func (s *Server) serve(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	path := r.URL.Path
	switch {
	case r.Method == http.MethodGet && path == "/v1/namespaces":
		s.list(w, r)
	case r.Method == http.MethodGet && strings.HasPrefix(path, "/v1/namespaces/") && strings.HasSuffix(path, "/metadata"):
		s.metadata(w, strings.TrimSuffix(strings.TrimPrefix(path, "/v1/namespaces/"), "/metadata"))
	case r.Method == http.MethodPost && strings.HasPrefix(path, "/v2/namespaces/") && strings.HasSuffix(path, "/query"):
		s.query(w, r, strings.TrimSuffix(strings.TrimPrefix(path, "/v2/namespaces/"), "/query"))
	case r.Method == http.MethodPost && strings.HasPrefix(path, "/v2/namespaces/"):
		s.write(w, r, strings.TrimPrefix(path, "/v2/namespaces/"))
	case r.Method == http.MethodDelete && strings.HasPrefix(path, "/v2/namespaces/"):
		s.drop(w, strings.TrimPrefix(path, "/v2/namespaces/"))
	default:
		http.NotFound(w, r)
	}
}

func (s *Server) list(w http.ResponseWriter, r *http.Request) {
	prefix, cursor := r.URL.Query().Get("prefix"), r.URL.Query().Get("cursor")
	size, err := strconv.Atoi(r.URL.Query().Get("page_size"))
	if err != nil || size <= 0 {
		size = 100
	}
	var names []string
	for name := range s.namespaces {
		if strings.HasPrefix(name, prefix) && name > cursor {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	type namespace struct {
		ID string `json:"id"`
	}
	page := struct {
		Namespaces []namespace `json:"namespaces"`
		NextCursor string      `json:"next_cursor,omitempty"`
	}{Namespaces: []namespace{}}
	for _, name := range names[:min(size, len(names))] {
		page.Namespaces = append(page.Namespaces, namespace{ID: name})
	}
	if len(names) > size {
		page.NextCursor = names[size-1]
	}
	answer(w, page)
}

func (s *Server) metadata(w http.ResponseWriter, namespace string) {
	rows, ok := s.namespaces[namespace]
	if !ok {
		http.Error(w, `{"status":"error","error":"namespace not found"}`, http.StatusNotFound)
		return
	}
	if s.unreadable[namespace] {
		http.Error(w, `{"status":"error","error":"internal error"}`, http.StatusInternalServerError)
		return
	}
	size, sized := s.sizes[namespace]
	if !sized {
		for _, stored := range rows {
			size += stored.bytes()
		}
	}
	answer(w, map[string]any{
		"approx_logical_bytes": size,
		"approx_row_count":     len(rows),
		"created_at":           "2026-10-01T09:30:45Z",
		"updated_at":           "2026-10-22T17:12:14Z",
		"encryption":           map[string]string{"mode": "default"},
		"index":                map[string]string{"status": "up-to-date"},
	})
}

type singleQuery struct {
	RankBy  []any `json:"rank_by"`
	Filters []any `json:"filters"`
	Limit   int   `json:"limit"`
}

// query answers a BM25 query, a vector ANN query, a multi-query, or an id fetch, billed
// the namespace's size or the minimum, whichever is greater, and the bytes returned.
func (s *Server) query(w http.ResponseWriter, r *http.Request, namespace string) {
	rows, ok := s.namespaces[namespace]
	if !ok {
		http.Error(w, `{"status":"error","error":"namespace not found"}`, http.StatusNotFound)
		return
	}
	var asked struct {
		singleQuery
		Queries []singleQuery `json:"queries"`
	}
	if err := json.NewDecoder(r.Body).Decode(&asked); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}

	var size int64
	for _, stored := range rows {
		size += stored.bytes()
	}
	if held, sized := s.sizes[namespace]; sized {
		size = held
	}

	if len(asked.Queries) > 0 {
		results := make([]map[string]any, 0, len(asked.Queries))
		var returned int64
		for _, sub := range asked.Queries {
			answered, bytes, err := s.runQuery(namespace, rows, sub)
			if err != "" {
				http.Error(w, err, http.StatusBadRequest)
				return
			}
			returned += bytes
			results = append(results, map[string]any{"rows": answered})
		}
		answer(w, map[string]any{
			"results": results,
			"billing": map[string]int64{
				"billable_logical_bytes_queried":  max(size, turbopuffer.MinimumQueried),
				"billable_logical_bytes_returned": returned,
			},
			"performance": map[string]any{"cache_temperature": "hot", "server_total_ms": 3, "approx_namespace_size": len(rows)},
		})
		return
	}

	answered, returned, errMsg := s.runQuery(namespace, rows, asked.singleQuery)
	if errMsg != "" {
		http.Error(w, errMsg, http.StatusBadRequest)
		return
	}
	answer(w, map[string]any{
		"rows": answered,
		"billing": map[string]int64{
			"billable_logical_bytes_queried":  max(size, turbopuffer.MinimumQueried),
			"billable_logical_bytes_returned": returned,
		},
		"performance": map[string]any{"cache_temperature": "hot", "server_total_ms": 3, "approx_namespace_size": len(rows)},
	})
}

type scoredRow struct {
	row   row
	score float64
}

func (s *Server) runQuery(namespace string, rows map[string]row, asked singleQuery) ([]map[string]any, int64, string) {
	if len(asked.RankBy) == 3 && asked.RankBy[1] == "ANN" {
		if !s.hasVectors[namespace] {
			return nil, 0, `{"status":"error","error":"namespace has no vector index"}`
		}
		queryVec, ok := toFloat32Slice(asked.RankBy[2])
		if !ok {
			return nil, 0, `{"status":"error","error":"invalid ANN vector"}`
		}
		var ranked []scoredRow
		for _, id := range slices.Sorted(maps.Keys(rows)) {
			stored := rows[id]
			if len(stored.Vector) == 0 {
				continue
			}
			ranked = append(ranked, scoredRow{row: stored, score: cosineDist(stored.Vector, queryVec)})
		}
		slices.SortFunc(ranked, func(a, b scoredRow) int {
			if c := cmp.Compare(a.score, b.score); c != 0 {
				return c
			}
			return cmp.Compare(a.row.ID, b.row.ID)
		})
		return formatRows(ranked, asked.Limit), bytesOf(ranked, asked.Limit), ""
	}

	var matched []scoredRow
	for _, id := range slices.Sorted(maps.Keys(rows)) {
		stored := rows[id]
		if ok, score := matchBM25OrFilter(stored, asked.RankBy, asked.Filters); ok {
			matched = append(matched, scoredRow{row: stored, score: score})
		}
	}
	if len(asked.RankBy) == 3 && asked.RankBy[1] == "BM25" {
		slices.SortFunc(matched, func(a, b scoredRow) int {
			if c := cmp.Compare(b.score, a.score); c != 0 {
				return c
			}
			return cmp.Compare(a.row.ID, b.row.ID)
		})
	}
	return formatRows(matched, asked.Limit), bytesOf(matched, asked.Limit), ""
}

func formatRows(matched []scoredRow, limit int) []map[string]any {
	if limit > 0 && len(matched) > limit {
		matched = matched[:limit]
	}
	answered := make([]map[string]any, 0, len(matched))
	for _, found := range matched {
		answered = append(answered, map[string]any{
			"$dist":  found.score,
			"id":     found.row.ID,
			"text":   found.row.Text,
			"source": found.row.Source,
		})
	}
	return answered
}

func bytesOf(matched []scoredRow, limit int) int64 {
	if limit > 0 && len(matched) > limit {
		matched = matched[:limit]
	}
	var returned int64
	for _, found := range matched {
		returned += found.row.bytes()
	}
	return returned
}

func toFloat32Slice(raw any) ([]float32, bool) {
	items, ok := raw.([]any)
	if !ok || len(items) == 0 {
		return nil, false
	}
	out := make([]float32, len(items))
	for i, item := range items {
		value, ok := item.(float64)
		if !ok {
			return nil, false
		}
		out[i] = float32(value)
	}
	return out, true
}

func cosineDist(a, b []float32) float64 {
	if len(a) != len(b) || len(a) == 0 {
		return 1.0
	}
	var dot, normA, normB float64
	for i := range a {
		fa, fb := float64(a[i]), float64(b[i])
		dot += fa * fb
		normA += fa * fa
		normB += fb * fb
	}
	if normA == 0 || normB == 0 {
		return 1.0
	}
	return 1.0 - dot/(math.Sqrt(normA)*math.Sqrt(normB))
}

// stopwords approximates turbopuffer's English stopword removal (remove_stopwords: true)
// so BM25 queries in tests do not match unrelated passages on words like "a" or "the".
var stopwords = map[string]struct{}{
	"a": {}, "an": {}, "and": {}, "are": {}, "as": {}, "at": {}, "be": {}, "by": {},
	"for": {}, "from": {}, "how": {}, "if": {}, "in": {}, "is": {}, "it": {}, "my": {},
	"of": {}, "on": {}, "or": {}, "that": {}, "the": {}, "this": {}, "to": {}, "what": {},
	"when": {}, "will": {}, "with": {},
}

func tokenize(text string) map[string]struct{} {
	tokens := map[string]struct{}{}
	for _, word := range strings.FieldsFunc(strings.ToLower(text), func(r rune) bool {
		return !(('a' <= r && r <= 'z') || ('0' <= r && r <= '9'))
	}) {
		if _, stop := stopwords[word]; stop {
			continue
		}
		tokens[word] = struct{}{}
	}
	return tokens
}

// matchBM25OrFilter reports whether a passage answers the query: whole non-stopword tokens
// matched for a BM25 rank, or its id among those an In filter names.
func matchBM25OrFilter(stored row, rankBy, filters []any) (bool, float64) {
	if len(filters) == 3 && filters[1] == "In" {
		ids, _ := filters[2].([]any)
		return slices.Contains(ids, any(stored.ID)), 1.0
	}
	if len(rankBy) == 3 && rankBy[1] == "BM25" {
		text, _ := rankBy[2].(string)
		docTokens := tokenize(stored.Text)
		hits := 0
		for token := range tokenize(text) {
			if _, ok := docTokens[token]; ok {
				hits++
			}
		}
		return hits > 0, float64(hits)
	}
	return true, 1.0
}

// write upserts and deletes, billed the logical bytes of what was upserted and the ids of
// what was deleted.
func (s *Server) write(w http.ResponseWriter, r *http.Request, namespace string) {
	if s.writesLeft == 0 {
		http.Error(w, `{"status":"error","error":"internal error"}`, http.StatusInternalServerError)
		return
	}
	if s.writesLeft > 0 {
		s.writesLeft--
	}
	var asked struct {
		UpsertRows     []row    `json:"upsert_rows"`
		Deletes        []string `json:"deletes"`
		DistanceMetric string   `json:"distance_metric"`
	}
	if err := json.NewDecoder(r.Body).Decode(&asked); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	rows, ok := s.namespaces[namespace]
	if !ok {
		if len(asked.UpsertRows) == 0 {
			http.Error(w, `{"status":"error","error":"namespace not found"}`, http.StatusNotFound)
			return
		}
		rows = map[string]row{}
		s.namespaces[namespace] = rows
		if asked.DistanceMetric != "" {
			s.hasVectors[namespace] = true
		}
	} else if asked.DistanceMetric != "" && !s.hasVectors[namespace] {
		http.Error(w, `{"status":"error","error":"cannot add distance_metric to existing vectorless namespace"}`, http.StatusBadRequest)
		return
	}
	var written int64
	for _, upserted := range asked.UpsertRows {
		rows[upserted.ID] = upserted
		written += upserted.bytes()
	}
	deleted := 0
	for _, id := range asked.Deletes {
		written += int64(len(id))
		if _, held := rows[id]; held {
			delete(rows, id)
			deleted++
		}
	}
	response := map[string]any{
		"rows_affected": len(asked.UpsertRows) + deleted,
		"billing":       map[string]int64{"billable_logical_bytes_written": written},
		"performance":   map[string]int{"server_total_ms": 5},
	}
	if len(asked.UpsertRows) > 0 {
		response["rows_upserted"] = len(asked.UpsertRows)
	}
	if len(asked.Deletes) > 0 {
		response["rows_deleted"] = deleted
	}
	answer(w, response)
}

func (s *Server) drop(w http.ResponseWriter, namespace string) {
	if _, ok := s.namespaces[namespace]; !ok {
		http.Error(w, `{"status":"error","error":"namespace not found"}`, http.StatusNotFound)
		return
	}
	delete(s.namespaces, namespace)
	delete(s.hasVectors, namespace)
	delete(s.sizes, namespace)
	delete(s.unreadable, namespace)
	answer(w, map[string]string{"status": "OK"})
}

func answer(w http.ResponseWriter, body any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(body)
}
