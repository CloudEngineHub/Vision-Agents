package turbopuffer

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/suite"

	"github.com/GetStream/Vision-Agents/acceleration/internal/knowledge"
	"github.com/GetStream/Vision-Agents/acceleration/internal/quota"
)

// search stands in for turbopuffer's API so the wire contract can be tested without a key.
type search struct {
	server *httptest.Server

	method string
	path   string
	auth   string
	body   map[string]any
	status int
	// bodies is every request the stub was sent, so a test can tell one write from
	// several.
	bodies  []map[string]any
	respond string
	// handler overrides the static status/respond when a test needs multi-step responses.
	handler func(w http.ResponseWriter, body map[string]any)
}

func newSearch() *search {
	stub := &search{status: http.StatusOK, respond: `{"rows":[]}`}
	stub.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		stub.method = r.Method
		stub.path = r.URL.Path
		stub.auth = r.Header.Get("Authorization")

		raw, _ := io.ReadAll(r.Body)
		stub.body = map[string]any{}
		_ = json.Unmarshal(raw, &stub.body)
		stub.bodies = append(stub.bodies, stub.body)

		w.Header().Set("Content-Type", "application/json")
		if stub.handler != nil {
			stub.handler(w, stub.body)
			return
		}
		w.WriteHeader(stub.status)
		_, _ = w.Write([]byte(stub.respond))
	}))
	return stub
}

// stubEmbedder returns deterministic vectors or a configured error for testing hybrid search.
type stubEmbedder struct {
	embed func(ctx context.Context, texts []string) ([][]float32, error)
}

func (e stubEmbedder) Embed(ctx context.Context, texts []string) ([][]float32, error) {
	return e.embed(ctx, texts)
}

func fixedEmbedder(vec []float32) stubEmbedder {
	return stubEmbedder{embed: func(_ context.Context, texts []string) ([][]float32, error) {
		out := make([][]float32, len(texts))
		for i := range texts {
			out[i] = vec
		}
		return out, nil
	}}
}

type TurbopufferSuite struct {
	suite.Suite
	ctx    context.Context
	search *search
	store  *Store
}

func TestTurbopufferSuite(t *testing.T) {
	suite.Run(t, new(TurbopufferSuite))
}

func (s *TurbopufferSuite) SetupTest() {
	s.ctx = context.Background()
	s.search = newSearch()
	s.T().Cleanup(s.search.server.Close)

	store, err := New(Options{
		APIKey:  "test-key",
		BaseURL: s.search.server.URL,
		Logger:  slog.New(slog.DiscardHandler),
	})
	s.Require().NoError(err)
	s.store = store
}

func (s *TurbopufferSuite) TestAKeyIsRequired() {
	s.T().Setenv("TURBOPUFFER_API_KEY", "")

	_, err := New(Options{})

	s.ErrorContains(err, "TURBOPUFFER_API_KEY")
}

func (s *TurbopufferSuite) TestASearchRanksTheNamespaceItWasGiven() {
	_, err := s.store.Search(s.ctx, knowledge.Query{
		Namespace: "handbook", Text: "what does delivery cost", Limit: 3,
	})
	s.Require().NoError(err)

	s.Equal("Bearer test-key", s.search.auth)
	s.Equal("/v2/namespaces/handbook/query", s.search.path)
	s.Equal([]any{"text", "BM25", "what does delivery cost"}, s.search.body["rank_by"])
	s.Equal(float64(3), s.search.body["limit"])
}

func (s *TurbopufferSuite) TestSearchReturnsThePassagesAndWhereTheyCameFrom() {
	s.search.respond = `{"rows":[
		{"id":"shipping_0","$dist":4.2,"text":"Delivery is free over $50.","source":"shipping.md"},
		{"id":"shipping_1","$dist":1.1,"text":"Next-day costs $9.","source":"shipping.md"}
	]}`

	found, err := s.store.Search(s.ctx, knowledge.Query{Namespace: "handbook", Text: "delivery"})
	s.Require().NoError(err)

	s.Require().Len(found.Documents, 2)
	s.Equal(knowledge.Document{
		ID:     "shipping_0",
		Text:   "Delivery is free over $50.",
		Source: "shipping.md",
		Score:  4.2,
	}, found.Documents[0])
	s.Equal("Next-day costs $9.", found.Documents[1].Text)
}

func (s *TurbopufferSuite) TestANumericIdIsStillReadable() {
	// A namespace written from curl carries integer ids, and a document nobody can name
	// is no less an answer.
	s.search.respond = `{"rows":[{"id":7,"$dist":2.0,"text":"We open at nine."}]}`

	found, err := s.store.Search(s.ctx, knowledge.Query{Namespace: "handbook", Text: "hours"})
	s.Require().NoError(err)

	s.Require().Len(found.Documents, 1)
	s.Equal("7", found.Documents[0].ID)
	s.Empty(found.Documents[0].Source)
}

func (s *TurbopufferSuite) TestAnEmptyKnowledgeBaseIsNotAFailure() {
	// A namespace nobody has written to yet 404s. An agent configured against one that
	// is still being filled should say it does not know, not fail the turn.
	s.search.status = http.StatusNotFound
	s.search.respond = `{"status":"error","error":"namespace not found"}`

	found, err := s.store.Search(s.ctx, knowledge.Query{Namespace: "handbook", Text: "anything"})

	s.Require().NoError(err)
	s.Empty(found.Documents)
	s.Equal(knowledge.Billed{Requests: 1}, found.Billed, "the request was made, and turbopuffer billed nothing it said")
}

func (s *TurbopufferSuite) TestSearchingWithoutANamespaceIsRejectedBeforeTheNetwork() {
	_, err := s.store.Search(s.ctx, knowledge.Query{Text: "anything"})

	s.ErrorContains(err, "namespace")
	s.Empty(s.search.path, "an unscoped search would answer out of somebody else's handbook")
}

func (s *TurbopufferSuite) TestWrittenPassagesAreIndexedForFullTextSearch() {
	// Nothing embeds anything here, so a passage that was not indexed for BM25 could be
	// written and never found again.
	_, err := s.store.Upsert(s.ctx, "handbook", []knowledge.Document{
		{ID: "shipping_0", Text: "Delivery is free over $50.", Source: "shipping.md"},
	})
	s.Require().NoError(err)

	s.Equal("/v2/namespaces/handbook", s.search.path)
	rows := s.search.body["upsert_rows"].([]any)
	s.Require().Len(rows, 1)
	s.Equal(map[string]any{
		"id":     "shipping_0",
		"text":   "Delivery is free over $50.",
		"source": "shipping.md",
	}, rows[0])

	s.Equal(map[string]any{
		"text": map[string]any{
			"type": "string",
			// Without stemming a question about being refunded misses a passage about
			// refunds, and without stopword removal "the" matches every passage.
			"full_text_search": map[string]any{
				"language":         "english",
				"stemming":         true,
				"remove_stopwords": true,
			},
		},
		"source": map[string]any{"type": "string"},
	}, s.search.body["schema"])
	s.NotContains(s.search.body, "distance_metric", "a namespace with no vectors needs none")
}

func (s *TurbopufferSuite) TestALargeIngestIsWrittenInSeveralRequests() {
	documents := make([]knowledge.Document, upsertBatch+1)
	for i := range documents {
		documents[i] = knowledge.Document{ID: strconv.Itoa(i), Text: "a passage"}
	}

	billed, err := s.store.Upsert(s.ctx, "handbook", documents)
	s.Require().NoError(err)

	s.Len(s.search.bodies, 2, "one request for a whole body of documentation would be refused")
	s.EqualValues(2, billed.Requests, "each request is billed on its own")
}

func (s *TurbopufferSuite) TestAPassageWithNothingToReadIsRejectedBeforeTheNetwork() {
	_, err := s.store.Upsert(s.ctx, "handbook", []knowledge.Document{{ID: "empty", Text: "  "}})

	s.ErrorContains(err, "something to read")
	s.Empty(s.search.path, "a passage the model cannot read is not worth storing")
}

func (s *TurbopufferSuite) TestABadPassageLateInALargeIngestWritesNothing() {
	documents := make([]knowledge.Document, upsertBatch+1)
	for i := range documents {
		documents[i] = knowledge.Document{ID: strconv.Itoa(i), Text: "a passage"}
	}
	documents[upsertBatch].Text = ""

	_, err := s.store.Upsert(s.ctx, "handbook", documents)

	s.ErrorContains(err, "something to read")
	s.Empty(s.search.bodies, "a first batch written under a call that failed would be billed and never recorded")
}

func (s *TurbopufferSuite) TestWritingWithoutANamespaceIsRejected() {
	_, err := s.store.Upsert(s.ctx, "", []knowledge.Document{{ID: "1", Text: "a passage"}})

	s.ErrorContains(err, "namespace")
}

func (s *TurbopufferSuite) TestDroppingAKnowledgeBaseDeletesItsNamespace() {
	s.search.respond = `{"status":"OK"}`

	dropped, err := s.store.Drop(s.ctx, "app-1__docs")

	s.Require().NoError(err)
	s.True(dropped.Existed)
	s.EqualValues(1, dropped.Requests)
	s.Equal(http.MethodDelete, s.search.method)
	s.Equal("/v2/namespaces/app-1__docs", s.search.path)
}

func (s *TurbopufferSuite) TestDroppingAKnowledgeBaseTurbopufferDoesNotHaveIsNotAFailure() {
	s.search.status = http.StatusNotFound
	s.search.respond = `{"status":"error","error":"namespace not found"}`

	dropped, err := s.store.Drop(s.ctx, "app-1__docs")

	s.Require().NoError(err)
	s.False(dropped.Existed)
}

func (s *TurbopufferSuite) TestDroppingWithoutANamespaceIsRejectedBeforeTheNetwork() {
	_, err := s.store.Drop(s.ctx, "")

	s.ErrorContains(err, "namespace")
	s.Empty(s.search.bodies)
}

func (s *TurbopufferSuite) TestAFailureCarriesWhatTheServiceSaid() {
	s.search.status = http.StatusUnprocessableEntity
	s.search.respond = `{"error":"text is not indexed for full-text search"}`

	_, err := s.store.Search(s.ctx, knowledge.Query{Namespace: "handbook", Text: "anything"})

	s.ErrorContains(err, "422")
	s.ErrorContains(err, "full-text search")
}

func (s *TurbopufferSuite) hybridStore(embedder knowledge.Embedder) *Store {
	store, err := New(Options{
		APIKey:   "test-key",
		BaseURL:  s.search.server.URL,
		Embedder: embedder,
		Logger:   slog.New(slog.DiscardHandler),
	})
	s.Require().NoError(err)
	return store
}

func (s *TurbopufferSuite) TestHybridUpsertWritesVectorsDistanceMetricAndStemmedSchema() {
	store := s.hybridStore(fixedEmbedder([]float32{0.5, 0.25}))

	_, err := store.Upsert(s.ctx, "handbook", []knowledge.Document{
		{ID: "returns_0", Text: "Refunds reach the original payment method in 5 to 7 business days.", Source: "returns.md"},
	})
	s.Require().NoError(err)

	s.Equal("cosine_distance", s.search.body["distance_metric"])
	rows := s.search.body["upsert_rows"].([]any)
	s.Require().Len(rows, 1)
	s.Equal(map[string]any{
		"id":     "returns_0",
		"vector": []any{0.5, 0.25},
		"text":   "Refunds reach the original payment method in 5 to 7 business days.",
		"source": "returns.md",
	}, rows[0])
	s.Contains(s.search.body, "schema")
}

func (s *TurbopufferSuite) TestHybridSearchSendsANNAndBM25MultiQueryAndFusesWithRRF() {
	store := s.hybridStore(fixedEmbedder([]float32{1, 0}))
	s.search.respond = `{"results":[
		{"rows":[
			{"id":"semantic_only","$dist":0.10,"text":"Refunds reach the original payment method in 5 to 7 business days.","source":"returns.md"},
			{"id":"both_legs","$dist":0.25,"text":"Orders cancelled before shipping are refunded in full.","source":"orders.md"}
		]},
		{"rows":[
			{"id":"both_legs","$dist":4.2,"text":"Orders cancelled before shipping are refunded in full.","source":"orders.md"},
			{"id":"keyword_only","$dist":1.8,"text":"SKU-42-RT requires a return label.","source":"labels.md"}
		]}
	]}`

	found, err := store.Search(s.ctx, knowledge.Query{
		Namespace: "handbook", Text: "how long until my money comes back", Limit: 3,
	})
	s.Require().NoError(err)

	queries, ok := s.search.body["queries"].([]any)
	s.Require().True(ok, "hybrid search must use multi-query")
	s.Require().Len(queries, 2)
	ann := queries[0].(map[string]any)
	bm25 := queries[1].(map[string]any)
	s.Equal([]any{"vector", "ANN", []any{float64(1), float64(0)}}, ann["rank_by"])
	s.Equal([]any{"text", "BM25", "how long until my money comes back"}, bm25["rank_by"])
	s.Equal(float64(9), ann["limit"], "each leg fetches limit*3 candidates before fusion")
	s.Equal(float64(9), bm25["limit"])

	// both_legs appears in ANN rank 2 and BM25 rank 1 so its RRF score beats single-leg hits.
	s.Require().Len(found.Documents, 3)
	s.Equal("both_legs", found.Documents[0].ID)
	s.Equal("keyword_only", found.Documents[2].ID)
	s.Equal("semantic_only", found.Documents[1].ID)
	s.Greater(found.Documents[0].Score, found.Documents[1].Score)
	s.Greater(found.Documents[1].Score, found.Documents[2].Score)
}

func (s *TurbopufferSuite) TestHybridSearchFallsBackToBM25WhenEmbedderFails() {
	store := s.hybridStore(stubEmbedder{embed: func(context.Context, []string) ([][]float32, error) {
		return nil, errors.New("openai 503")
	}})
	s.search.respond = `{"rows":[{"id":"shipping_0","$dist":3.1,"text":"Delivery is free over $50.","source":"shipping.md"}]}`

	found, err := store.Search(s.ctx, knowledge.Query{Namespace: "handbook", Text: "delivery"})

	s.Require().NoError(err)
	s.Require().Len(found.Documents, 1)
	s.Equal("shipping_0", found.Documents[0].ID)
	s.Equal([]any{"text", "BM25", "delivery"}, s.search.body["rank_by"])
}

func (s *TurbopufferSuite) TestHybridSearchStopsWithoutFallbackWhenCallerCancelsDuringEmbed() {
	ctx, cancel := context.WithCancel(s.ctx)
	store := s.hybridStore(stubEmbedder{embed: func(context.Context, []string) ([][]float32, error) {
		cancel()
		return nil, context.Canceled
	}})

	_, err := store.Search(ctx, knowledge.Query{Namespace: "handbook", Text: "delivery"})

	s.ErrorIs(err, context.Canceled)
	s.Empty(s.search.bodies, "a cancelled lookup must not issue a fallback network call")
}

func (s *TurbopufferSuite) TestHybridSearchFallsBackToBM25OnExistingVectorlessNamespace() {
	store := s.hybridStore(fixedEmbedder([]float32{1, 0}))
	s.search.handler = func(w http.ResponseWriter, body map[string]any) {
		if _, isMulti := body["queries"]; isMulti {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"status":"error","error":"attribute vector does not exist"}`))
			return
		}
		_, _ = w.Write([]byte(`{"rows":[{"id":"legacy_0","$dist":2.4,"text":"Delivery is free over $50.","source":"shipping.md"}]}`))
	}

	found, err := store.Search(s.ctx, knowledge.Query{Namespace: "legacy", Text: "delivery"})

	s.Require().NoError(err)
	s.Require().Len(found.Documents, 1)
	s.Equal("legacy_0", found.Documents[0].ID)
	s.Len(s.search.bodies, 2, "first hybrid multi-query, then BM25 fallback")
}

func (s *TurbopufferSuite) TestHybridSearchDoesNotMaskRealErrorWhenFallbackAlsoFails() {
	store := s.hybridStore(fixedEmbedder([]float32{1, 0}))
	s.search.status = http.StatusUnprocessableEntity
	s.search.respond = `{"error":"text is not indexed for full-text search"}`

	_, err := store.Search(s.ctx, knowledge.Query{Namespace: "broken", Text: "anything"})

	s.ErrorContains(err, "422")
	s.ErrorContains(err, "full-text search")
}

func (s *TurbopufferSuite) TestHybridUpsertFallsBackToFullTextOnExistingVectorlessNamespace() {
	embedCalls := 0
	store := s.hybridStore(stubEmbedder{embed: func(_ context.Context, texts []string) ([][]float32, error) {
		embedCalls++
		out := make([][]float32, len(texts))
		for i := range texts {
			out[i] = []float32{0.1, 0.2}
		}
		return out, nil
	}})
	s.search.handler = func(w http.ResponseWriter, body map[string]any) {
		if _, hasMetric := body["distance_metric"]; hasMetric {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"status":"error","error":"cannot add distance_metric to existing namespace"}`))
			return
		}
		rows := body["upsert_rows"].([]any)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"rows_upserted": len(rows),
			"billing":       map[string]int64{"billable_logical_bytes_written": 100},
		})
	}

	documents := make([]knowledge.Document, upsertBatch+1)
	for i := range documents {
		documents[i] = knowledge.Document{ID: strconv.Itoa(i), Text: "a passage"}
	}

	billed, err := store.Upsert(s.ctx, "legacy", documents)

	s.Require().NoError(err)
	s.EqualValues(2, billed.Requests)
	s.Equal(1, embedCalls, "once a namespace rejects vectors, remaining batches skip embedding")
	s.Len(s.search.bodies, 3, "batch 1 with vectors (400), batch 1 fallback, batch 2 directly full-text")
	s.NotContains(s.search.bodies[1], "distance_metric")
	s.NotContains(s.search.bodies[2], "distance_metric")
	row0 := s.search.bodies[1]["upsert_rows"].([]any)[0].(map[string]any)
	s.NotContains(row0, "vector")
}

func (s *TurbopufferSuite) TestHybridUpsertDoesNotEmbedWhenAPassageIsInvalid() {
	embedCalls := 0
	store := s.hybridStore(stubEmbedder{embed: func(_ context.Context, texts []string) ([][]float32, error) {
		embedCalls++
		return make([][]float32, len(texts)), nil
	}})

	_, err := store.Upsert(s.ctx, "handbook", []knowledge.Document{
		{ID: "ok", Text: "valid"},
		{ID: "bad", Text: "   "},
	})

	s.ErrorContains(err, "something to read")
	s.Zero(embedCalls)
	s.Empty(s.search.bodies)
}

func (s *TurbopufferSuite) TestHybridUpsertFailsWhenEmbedderErrors() {
	store := s.hybridStore(stubEmbedder{embed: func(context.Context, []string) ([][]float32, error) {
		return nil, errors.New("quota exceeded")
	}})

	_, err := store.Upsert(s.ctx, "handbook", []knowledge.Document{
		{ID: "p0", Text: "Delivery is free over $50."},
	})

	s.ErrorContains(err, "quota exceeded")
	s.Empty(s.search.bodies, "a failed embedding must not silently write unembedded passages")
}

func (s *TurbopufferSuite) TestHybridSearchMatchesParaphrasedMeaningWithoutSharedWords() {
	// Deterministic semantic vectors: dim 0 = refunds/money-back, dim 1 = warranty/repairs,
	// dim 2 = shipping/delivery, dim 3 = product codes/SKUs.
	semantic := stubEmbedder{embed: func(_ context.Context, texts []string) ([][]float32, error) {
		out := make([][]float32, len(texts))
		for i, text := range texts {
			lower := strings.ToLower(text)
			switch {
			case strings.Contains(lower, "refund") || strings.Contains(lower, "money comes back"):
				out[i] = []float32{1, 0, 0, 0}
			case strings.Contains(lower, "warranty") || strings.Contains(lower, "zipper breaks"):
				out[i] = []float32{0, 1, 0, 0}
			case strings.Contains(lower, "delivery") || strings.Contains(lower, "shipping"):
				out[i] = []float32{0, 0, 1, 0}
			default:
				out[i] = []float32{0, 0, 0, 1}
			}
		}
		return out, nil
	}}

	// Exercise real cosine distance + BM25 multi-query against an in-process stub.
	vectors := map[string][]float32{}
	texts := map[string]string{}
	s.search.handler = func(w http.ResponseWriter, body map[string]any) {
		if rows, ok := body["upsert_rows"].([]any); ok {
			for _, raw := range rows {
				r := raw.(map[string]any)
				id := r["id"].(string)
				texts[id] = r["text"].(string)
				rawVec := r["vector"].([]any)
				vec := make([]float32, len(rawVec))
				for i, v := range rawVec {
					vec[i] = float32(v.(float64))
				}
				vectors[id] = vec
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"rows_upserted": len(rows)})
			return
		}
		queries := body["queries"].([]any)
		annVec := queries[0].(map[string]any)["rank_by"].([]any)[2].([]any)
		bm25Query := strings.ToLower(queries[1].(map[string]any)["rank_by"].([]any)[2].(string))

		var annRows, bm25Rows []map[string]any
		for id, txt := range texts {
			vec := vectors[id]
			var dot float64
			for i := range vec {
				dot += float64(vec[i]) * annVec[i].(float64)
			}
			if dot > 0.5 {
				annRows = append(annRows, map[string]any{"id": id, "$dist": 1 - dot, "text": txt, "source": id})
			}
			for _, word := range strings.Fields(bm25Query) {
				if strings.Contains(strings.ToLower(txt), word) {
					bm25Rows = append(bm25Rows, map[string]any{"id": id, "$dist": 2.0, "text": txt, "source": id})
					break
				}
			}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"results": []map[string]any{{"rows": annRows}, {"rows": bm25Rows}},
		})
	}

	store := s.hybridStore(semantic)
	_, err := store.Upsert(s.ctx, "handbook", []knowledge.Document{
		{ID: "returns.md#0", Text: "Refunds reach the original payment method in 5 to 7 business days.", Source: "returns.md"},
		{ID: "warranty.md#0", Text: "Every backpack carries a two-year warranty against manufacturing defects.", Source: "warranty.md"},
		{ID: "sku.md#0", Text: "Part SKU-9941-XZ replaces the sternum strap buckle.", Source: "sku.md"},
	})
	s.Require().NoError(err)

	// Paraphrased question with zero keyword overlap matches via ANN.
	refundFound, err := store.Search(s.ctx, knowledge.Query{Namespace: "handbook", Text: "how long until my money comes back"})
	s.Require().NoError(err)
	s.Require().NotEmpty(refundFound.Documents)
	s.Equal("returns.md#0", refundFound.Documents[0].ID)

	// Exact SKU matches via BM25 + ANN.
	skuFound, err := store.Search(s.ctx, knowledge.Query{Namespace: "handbook", Text: "SKU-9941-XZ"})
	s.Require().NoError(err)
	s.Require().NotEmpty(skuFound.Documents)
	s.Equal("sku.md#0", skuFound.Documents[0].ID)
}

func (s *TurbopufferSuite) TestVectorlessNamespaceCachesFallbackAcrossSearchesAndResetsAfterDrop() {
	var logs bytes.Buffer
	embedCalls := 0
	store, err := New(Options{
		APIKey:  "test-key",
		BaseURL: s.search.server.URL,
		Embedder: stubEmbedder{embed: func(_ context.Context, texts []string) ([][]float32, error) {
			embedCalls++
			out := make([][]float32, len(texts))
			for i := range texts {
				out[i] = []float32{1, 0}
			}
			return out, nil
		}},
		Logger: slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelWarn})),
	})
	s.Require().NoError(err)

	hasVectors := false
	multiQueries := 0
	s.search.handler = func(w http.ResponseWriter, body map[string]any) {
		switch s.search.method {
		case http.MethodDelete:
			hasVectors = false
			_, _ = w.Write([]byte(`{"status":"OK"}`))
		case http.MethodPost:
			if strings.HasSuffix(s.search.path, "/query") {
				if _, isMulti := body["queries"]; isMulti {
					multiQueries++
					if !hasVectors {
						w.WriteHeader(http.StatusBadRequest)
						_, _ = w.Write([]byte(`{"status":"error","error":"attribute vector does not exist"}`))
						return
					}
					_, _ = w.Write([]byte(`{"results":[{"rows":[{"id":"rebuilt_0","$dist":0.1,"text":"Refunds take 5 days.","source":"returns.md"}]},{"rows":[]}]}`))
					return
				}
				_, _ = w.Write([]byte(`{"rows":[{"id":"legacy_0","$dist":2.4,"text":"Delivery is free over $50.","source":"shipping.md"}]}`))
				return
			}
			if _, hasMetric := body["distance_metric"]; hasMetric {
				hasVectors = true
			}
			_, _ = w.Write([]byte(`{"rows_upserted":1,"billing":{"billable_logical_bytes_written":64}}`))
		}
	}

	// Three consecutive searches on the vectorless namespace embed only once, issue only one
	// rejected multi-query, and warn once.
	for range 3 {
		found, searchErr := store.Search(s.ctx, knowledge.Query{Namespace: "legacy", Text: "delivery"})
		s.Require().NoError(searchErr)
		s.Require().Len(found.Documents, 1)
		s.Equal("legacy_0", found.Documents[0].ID)
	}
	s.Equal(1, embedCalls, "cached vectorless namespace must skip embedding on subsequent lookups")
	s.Equal(1, multiQueries, "cached vectorless namespace must skip rejected multi-queries")
	s.Equal(1, strings.Count(logs.String(), "hybrid knowledge query rejected by namespace"))

	// Upserting into the already-known vectorless namespace also skips embedding.
	_, err = store.Upsert(s.ctx, "legacy", []knowledge.Document{{ID: "legacy_1", Text: "More text."}})
	s.Require().NoError(err)
	s.Equal(1, embedCalls, "upsert to cached vectorless namespace must skip embedding")
	s.NotContains(s.search.body, "distance_metric")

	// Dropping the namespace clears the cache so a recreated namespace indexes and searches
	// with vectors again.
	dropped, err := store.Drop(s.ctx, "legacy")
	s.Require().NoError(err)
	s.True(dropped.Existed)

	_, err = store.Upsert(s.ctx, "legacy", []knowledge.Document{{ID: "rebuilt_0", Text: "Refunds take 5 days.", Source: "returns.md"}})
	s.Require().NoError(err)
	s.Equal(2, embedCalls, "recreated namespace after Drop must embed on upsert")
	s.Equal("cosine_distance", s.search.body["distance_metric"])

	found, err := store.Search(s.ctx, knowledge.Query{Namespace: "legacy", Text: "money back"})
	s.Require().NoError(err)
	s.Equal(3, embedCalls, "recreated namespace after Drop must embed on search")
	s.Equal(2, multiQueries, "recreated namespace after Drop must resume hybrid multi-query")
	s.Require().Len(found.Documents, 1)
	s.Equal("rebuilt_0", found.Documents[0].ID)
}

func (s *TurbopufferSuite) TestVectorlessNamespaceCacheStaysBounded() {
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	cache := NewVectorlessCache()

	// Fill cache to capacity with staggered timestamps so ns-0 is oldest.
	for i := range maxVectorlessNamespaces {
		cache.Mark("ep\x00ns-"+strconv.Itoa(i), base.Add(time.Duration(i)*time.Millisecond))
	}
	s.Len(cache.entries, maxVectorlessNamespaces)

	// Adding one more live entry evicts the oldest entry (ns-0) and stays within bound.
	s.True(cache.Mark("ep\x00ns-extra", base.Add(time.Minute)))
	s.Len(cache.entries, maxVectorlessNamespaces)
	s.False(cache.Has("ep\x00ns-0", base.Add(time.Minute)), "oldest live entry must be evicted when full")
	s.True(cache.Has("ep\x00ns-extra", base.Add(time.Minute)))

	// When entries expire, inserting a new entry purges expired entries instead of evicting live ones.
	expiredCheck := base.Add(vectorlessTTL + 10*time.Millisecond)
	s.True(cache.Mark("ep\x00ns-fresh", expiredCheck))
	s.LessOrEqual(len(cache.entries), maxVectorlessNamespaces)
	s.True(cache.Has("ep\x00ns-extra", expiredCheck), "still-live entry must survive when expired entries exist")
	s.True(cache.Has("ep\x00ns-fresh", expiredCheck))
}

func (s *TurbopufferSuite) TestVectorlessCacheSharedAcrossStoresAndIsolatedByEndpoint() {
	sharedCache := NewVectorlessCache()
	sharedThrottle := &quota.Throttle{}
	var logs bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelWarn}))

	embedCalls := 0
	embedder := stubEmbedder{embed: func(_ context.Context, texts []string) ([][]float32, error) {
		embedCalls++
		out := make([][]float32, len(texts))
		for i := range texts {
			out[i] = []float32{1, 0}
		}
		return out, nil
	}}

	// Endpoint A has a pre-existing vectorless namespace.
	endpointAMultiQueries := 0
	s.search.handler = func(w http.ResponseWriter, body map[string]any) {
		if _, isMulti := body["queries"]; isMulti {
			endpointAMultiQueries++
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"status":"error","error":"attribute vector does not exist"}`))
			return
		}
		_, _ = w.Write([]byte(`{"rows":[{"id":"legacy_0","$dist":2.4,"text":"Delivery is free over $50.","source":"shipping.md"}]}`))
	}

	// Endpoint B has a vector-enabled namespace with the exact same name.
	endpointB := newSearch()
	s.T().Cleanup(endpointB.server.Close)
	endpointBMultiQueries := 0
	endpointB.handler = func(w http.ResponseWriter, body map[string]any) {
		if _, isMulti := body["queries"]; isMulti {
			endpointBMultiQueries++
			_, _ = w.Write([]byte(`{"results":[{"rows":[{"id":"vec_0","$dist":0.1,"text":"Refunds take 5 days.","source":"returns.md"}]},{"rows":[]}]}`))
			return
		}
		_, _ = w.Write([]byte(`{"rows":[]}`))
	}

	newPerCallStore := func(baseURL string) *Store {
		store, err := New(Options{
			APIKey:          "customer-key",
			BaseURL:         baseURL,
			Embedder:        embedder,
			VectorlessCache: sharedCache,
			WarnThrottle:    sharedThrottle,
			Logger:          logger,
		})
		s.Require().NoError(err)
		return store
	}

	// First per-call BYOK store on endpoint A discovers the namespace is vectorless.
	first, err := newPerCallStore(s.search.server.URL).Search(s.ctx, knowledge.Query{Namespace: "cust__docs", Text: "delivery"})
	s.Require().NoError(err)
	s.Require().Len(first.Documents, 1)
	s.Equal("legacy_0", first.Documents[0].ID)
	s.Equal(1, embedCalls)
	s.Equal(1, endpointAMultiQueries)

	// Second distinct per-call BYOK store on endpoint A reuses the shared cache: skips embedding
	// and goes straight to BM25.
	second, err := newPerCallStore(s.search.server.URL).Search(s.ctx, knowledge.Query{Namespace: "cust__docs", Text: "delivery"})
	s.Require().NoError(err)
	s.Require().Len(second.Documents, 1)
	s.Equal("legacy_0", second.Documents[0].ID)
	s.Equal(1, embedCalls, "second per-call BYOK store must reuse shared vectorless cache and skip embedding")
	s.Equal(1, endpointAMultiQueries, "second per-call BYOK store must skip rejected multi-query")

	// A store on endpoint B with the same namespace is isolated and still runs hybrid search.
	otherEndpoint, err := newPerCallStore(endpointB.server.URL).Search(s.ctx, knowledge.Query{Namespace: "cust__docs", Text: "money back"})
	s.Require().NoError(err)
	s.Require().Len(otherEndpoint.Documents, 1)
	s.Equal("vec_0", otherEndpoint.Documents[0].ID)
	s.Equal(2, embedCalls, "different endpoint must be isolated in VectorlessCache")
	s.Equal(1, endpointBMultiQueries)
}

func (s *TurbopufferSuite) TestVectorlessCacheExpiresAfterTTLAndReprobesRecreatedNamespace() {
	now := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	embedCalls := 0
	store, err := New(Options{
		APIKey:  "test-key",
		BaseURL: s.search.server.URL,
		Embedder: stubEmbedder{embed: func(_ context.Context, texts []string) ([][]float32, error) {
			embedCalls++
			out := make([][]float32, len(texts))
			for i := range texts {
				out[i] = []float32{1, 0}
			}
			return out, nil
		}},
		Logger: slog.New(slog.DiscardHandler),
	})
	s.Require().NoError(err)
	store.now = func() time.Time { return now }

	hasVectors := false
	multiQueries := 0
	s.search.handler = func(w http.ResponseWriter, body map[string]any) {
		if strings.HasSuffix(s.search.path, "/query") {
			if _, isMulti := body["queries"]; isMulti {
				multiQueries++
				if !hasVectors {
					w.WriteHeader(http.StatusBadRequest)
					_, _ = w.Write([]byte(`{"status":"error","error":"attribute vector does not exist"}`))
					return
				}
				_, _ = w.Write([]byte(`{"results":[{"rows":[{"id":"rebuilt_0","$dist":0.12,"text":"Refunds take 5 days.","source":"returns.md"}]},{"rows":[]}]}`))
				return
			}
			_, _ = w.Write([]byte(`{"rows":[{"id":"legacy_0","$dist":2.4,"text":"Delivery is free over $50.","source":"shipping.md"}]}`))
			return
		}
		_, _ = w.Write([]byte(`{"rows_upserted":1,"billing":{"billable_logical_bytes_written":64}}`))
	}

	// T=0: discovers vectorless namespace and caches it.
	found, err := store.Search(s.ctx, knowledge.Query{Namespace: "shared-base", Text: "delivery"})
	s.Require().NoError(err)
	s.Equal("legacy_0", found.Documents[0].ID)
	s.Equal(1, embedCalls)
	s.Equal(1, multiQueries)

	// Another pod drops and recreates the namespace with vectors, so this pod never sees Drop.
	hasVectors = true

	// Just before TTL expires, this pod still serves BM25 from cache without embedding.
	now = now.Add(vectorlessTTL - time.Second)
	found, err = store.Search(s.ctx, knowledge.Query{Namespace: "shared-base", Text: "delivery"})
	s.Require().NoError(err)
	s.Equal("legacy_0", found.Documents[0].ID)
	s.Equal(1, embedCalls, "entry must remain cached before TTL elapses")
	s.Equal(1, multiQueries)

	// Once the 5-minute TTL elapses, this pod re-probes and picks up the recreated vector base.
	now = now.Add(time.Second)
	found, err = store.Search(s.ctx, knowledge.Query{Namespace: "shared-base", Text: "money back"})
	s.Require().NoError(err)
	s.Require().Len(found.Documents, 1)
	s.Equal("rebuilt_0", found.Documents[0].ID)
	s.Equal(2, embedCalls, "expired vectorless entry must re-probe with embedding")
	s.Equal(2, multiQueries, "re-probe must run hybrid multi-query and switch back to hybrid search")

	// Subsequent upserts on this pod also write vectors instead of vectorless rows.
	_, err = store.Upsert(s.ctx, "shared-base", []knowledge.Document{{ID: "rebuilt_1", Text: "Warranty is two years."}})
	s.Require().NoError(err)
	s.Equal(3, embedCalls)
	s.Equal("cosine_distance", s.search.body["distance_metric"])
}

func (s *TurbopufferSuite) TestEmbedFailureWarningIsThrottledAcrossLookupsAndSharedStores() {
	var logs bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelWarn}))
	sharedThrottle := &quota.Throttle{}
	failingEmbedder := stubEmbedder{embed: func(context.Context, []string) ([][]float32, error) {
		return nil, errors.New("openai 429 rate limited")
	}}

	s.search.respond = `{"rows":[{"id":"shipping_0","$dist":3.1,"text":"Delivery is free over $50.","source":"shipping.md"}]}`

	newStore := func() *Store {
		store, err := New(Options{
			APIKey:       "test-key",
			BaseURL:      s.search.server.URL,
			Embedder:     failingEmbedder,
			WarnThrottle: sharedThrottle,
			Logger:       logger,
		})
		s.Require().NoError(err)
		return store
	}

	// Multiple lookups across the same store and a second per-call store sharing the throttle
	// (including different bases of the same customer) warn only once within the minute window.
	store1 := newStore()
	for range 3 {
		found, err := store1.Search(s.ctx, knowledge.Query{Namespace: "app-1__docs", Text: "delivery"})
		s.Require().NoError(err)
		s.Require().Len(found.Documents, 1)
	}
	found, err := newStore().Search(s.ctx, knowledge.Query{Namespace: "app-1__faq", Text: "delivery"})
	s.Require().NoError(err)
	s.Require().Len(found.Documents, 1)
	s.Equal(1, strings.Count(logs.String(), "could not embed knowledge query"),
		"repeated embed failures for the same customer must log at most once per throttle window")

	// A different customer gets its own throttle slot and logs once.
	found, err = newStore().Search(s.ctx, knowledge.Query{Namespace: "app-2__docs", Text: "delivery"})
	s.Require().NoError(err)
	s.Require().Len(found.Documents, 1)
	s.Equal(2, strings.Count(logs.String(), "could not embed knowledge query"))
}

func (s *TurbopufferSuite) TestHybridSearchDropsNullOrMissingDistanceANNRows() {
	store := s.hybridStore(fixedEmbedder([]float32{1, 0}))
	s.search.respond = `{"results":[
		{"rows":[
			{"id":"null_dist","$dist":null,"text":"Null distance row.","source":"a.md"},
			{"id":"missing_dist","text":"Missing distance row.","source":"b.md"},
			{"id":"exact_match","$dist":0,"text":"Exact match.","source":"c.md"}
		]},
		{"rows":[]}
	]}`

	found, err := store.Search(s.ctx, knowledge.Query{Namespace: "handbook", Text: "exact", Limit: 5})

	s.Require().NoError(err)
	s.Require().Len(found.Documents, 1)
	s.Equal("exact_match", found.Documents[0].ID)
}

func (s *TurbopufferSuite) TestHybridSearchDropsDistantANNRowsSoUnrelatedQueriesReturnEmpty() {
	store := s.hybridStore(fixedEmbedder([]float32{0, 0, 0, 1}))
	s.search.respond = `{"results":[
		{"rows":[
			{"id":"returns_0","$dist":0.92,"text":"Refunds take 5 to 7 business days.","source":"returns.md"},
			{"id":"shipping_0","$dist":1.0,"text":"Delivery is free over $50.","source":"shipping.md"}
		]},
		{"rows":[]}
	]}`

	found, err := store.Search(s.ctx, knowledge.Query{
		Namespace: "handbook", Text: "what is the weather in tokyo", Limit: 3,
	})

	s.Require().NoError(err)
	s.Empty(found.Documents, "distant ANN neighbors with no BM25 match must return empty so the agent can abstain")
	s.Zero(found.Billed.Results)
}

func (s *TurbopufferSuite) TestHybridSearchKeepsNearANNRowsAndBM25MatchesWhenANNIsDistant() {
	store := s.hybridStore(fixedEmbedder([]float32{1, 0}))
	s.search.respond = `{"results":[
		{"rows":[
			{"id":"near_ann","$dist":0.40,"text":"Refunds take 5 to 7 business days.","source":"returns.md"},
			{"id":"far_ann","$dist":0.90,"text":"Our store opens at 9am.","source":"hours.md"}
		]},
		{"rows":[
			{"id":"keyword_only","$dist":3.5,"text":"Part SKU-9941-XZ replaces the buckle.","source":"parts.md"}
		]}
	]}`

	found, err := store.Search(s.ctx, knowledge.Query{
		Namespace: "handbook", Text: "SKU-9941-XZ refund", Limit: 5,
	})

	s.Require().NoError(err)
	s.Require().Len(found.Documents, 2)
	ids := []string{found.Documents[0].ID, found.Documents[1].ID}
	s.ElementsMatch([]string{"near_ann", "keyword_only"}, ids)
}
