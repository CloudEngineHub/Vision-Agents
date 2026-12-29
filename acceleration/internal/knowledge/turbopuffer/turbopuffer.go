// Package turbopuffer looks knowledge up in turbopuffer's hosted search.
//
// turbopuffer publishes no Go SDK, so this speaks its v2 REST API directly. When an
// Embedder is configured, passages are indexed with both dense vectors and stemmed BM25
// full-text search, and lookups run a multi-query combining vector ANN and BM25 through
// Reciprocal Rank Fusion so paraphrased questions and exact keywords both match. Without an
// Embedder, or on namespaces created before vectors were indexed, it falls back to BM25.
package turbopuffer

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/GetStream/Vision-Agents/acceleration/internal/keypool"
	"github.com/GetStream/Vision-Agents/acceleration/internal/knowledge"
	"github.com/GetStream/Vision-Agents/acceleration/internal/pricing"
	"github.com/GetStream/Vision-Agents/acceleration/internal/quota"
	"github.com/GetStream/Vision-Agents/acceleration/internal/stack"
)

const (
	apiKeyEnvVar = "TURBOPUFFER_API_KEY"
	regionEnvVar = "TURBOPUFFER_REGION"
)

const (
	defaultRegion = "gcp-us-central1"
	defaultLimit  = 5
	// upsertBatch caps how many passages go in one write, and ids in one fetch.
	upsertBatch = knowledge.WriteBatch
	// defaultTimeout is short because a lookup happens while somebody is waiting on the
	// phone. A search that has not answered by now is worth less than the pause it costs.
	defaultTimeout = 5 * time.Second
	// defaultEmbedTimeout bounds embedding a lookup query so a slow embedding call falls
	// back to keyword search while time remains for turbopuffer to answer.
	defaultEmbedTimeout = 3 * time.Second
	// rrfK is the Reciprocal Rank Fusion smoothing constant (Cormack et al., 2009), matching
	// the Python turbopuffer plugin.
	rrfK = 60
	// hybridCandidateMultiplier fetches extra candidates from each leg before RRF trims to
	// the requested limit, matching the Python turbopuffer plugin.
	hybridCandidateMultiplier = 3
	// maxCandidateLimit caps per-leg candidates so a large limit does not pull back an
	// unbounded payload.
	maxCandidateLimit = 100
	// maxANNCosineDistance drops ANN rows that are semantically unrelated to the query.
	// Cosine distance is 1 - cosine_similarity (0 identical, 1 orthogonal, 2 opposite), so
	// dropping rows past 0.65 (cosine similarity < 0.35) lets unrelated questions return no
	// passages and reach the agent's abstain path instead of always filling limit.
	maxANNCosineDistance = 0.65
	// maxVectorlessNamespaces bounds the cache of pre-existing namespaces known to reject
	// vector queries and writes so memory stays capped on long-lived processes.
	maxVectorlessNamespaces = 4096
	// vectorlessTTL bounds how long a namespace stays cached as vectorless before a pod
	// re-probes it, so a base dropped and re-indexed with vectors on another pod resumes
	// hybrid search and vector writes without waiting for a restart.
	vectorlessTTL = 5 * time.Minute
	// warnThrottleEvery caps repeated degraded-mode warning logs per key.
	warnThrottleEvery = time.Minute
)

// errorBodyLimit caps how much of a failed response is read into an error message.
const errorBodyLimit = 2048

// The attributes a namespace is expected to carry. They match what the Python
// turbopuffer plugin writes, so a knowledge base indexed there is readable from here.
const (
	textAttribute   = "text"
	sourceAttribute = "source"
	vectorAttribute = "vector"
	cosineDistance  = "cosine_distance"
	distanceField   = "$dist"
	idField         = "id"
)

// kilobyte is the unit turbopuffer's batch discount is reckoned in. It bills decimal units
// throughout: a GB is 10^9 bytes.
const kilobyte = 1000

// MinimumQueried is the fewest bytes turbopuffer bills a query for: 1.28 GB.
const MinimumQueried = 1_280_000_000

// listPage is how many namespaces one listing asks for, turbopuffer's most.
const listPage = 1000

// Cost is what turbopuffer charges per unit, by meter: bytes_queried and bytes_returned for a
// query, bytes_written for a write (its minimum is per request), byte_hours for storage. It is
// the deployment's config, so a change in turbopuffer's prices is not a change of code. A
// meter it leaves out costs nothing.
type Cost map[pricing.Meter]pricing.Rate

// query is what a query cost under turbopuffer's formula: bytes queried, MinimumQueried
// and large-namespace discounts already in the figure it reports, and bytes returned.
func (c Cost) query(billing queryBilling) int64 {
	return c[pricing.BytesQueried].Nanos(billing.BytesQueried) + c[pricing.BytesReturned].Nanos(billing.BytesReturned)
}

// write is what one write request cost: at least the rate's minimum, less turbopuffer's batch
// discount, min(0.5, max(0, 0.2 × (log10(KB) − 1))), worked out once on the whole request.
func (c Cost) write(bytes int64) int64 {
	rate, ok := c[pricing.BytesWritten]
	if !ok {
		return 0
	}
	billable := max(bytes, rate.Minimum)
	if billable <= 0 {
		return 0
	}
	discount := min(0.5, max(0, 0.2*(math.Log10(float64(billable)/kilobyte)-1)))
	rate.Minimum = 0
	return rate.Nanos(int64(math.Round(float64(billable) * (1 - discount))))
}

// stored is what an hour of a namespace's logical bytes cost.
func (c Cost) stored(bytes int64) int64 { return c[pricing.ByteHours].Nanos(bytes) }

// Options configures a Store. The key falls back to the environment, the way every other
// provider in this service is configured.
type Options struct {
	// APIKey defaults to TURBOPUFFER_API_KEY.
	APIKey string
	// Cost is what turbopuffer charges, which each call's cost to the operator is worked out
	// from. Nil works out nothing.
	Cost Cost
	// Region defaults to TURBOPUFFER_REGION, then to gcp-us-central1.
	Region string
	// BaseURL replaces the region-derived host, which is what a test or a proxy needs.
	BaseURL string
	// Timeout bounds one lookup. It happens mid-conversation, so it cannot hang a call.
	Timeout time.Duration
	// HTTPClient replaces the one built from Timeout.
	HTTPClient *http.Client
	// Embedder turns passages and questions into vectors for semantic search alongside BM25.
	// Nil keeps BM25 full-text search alone.
	Embedder knowledge.Embedder
	// VectorlessCache shares the bounded TTL cache of namespaces known to reject vectors across
	// stores (for example, per-call customer BYOK stores). Nil creates a per-store cache.
	VectorlessCache *VectorlessCache
	// WarnThrottle shares degraded-mode warning throttling across stores so per-call customer
	// stores do not bypass the per-minute log cap. Nil creates a per-store throttle.
	WarnThrottle *quota.Throttle
	Logger       *slog.Logger
}

// VectorlessCache is a concurrency-safe, bounded TTL cache of endpoint+namespace keys known
// to reject vector queries and writes. Sharing one instance across stores lets per-call
// customer-account stores remember vectorless namespaces across lookups while expiring
// entries after vectorlessTTL so a base re-indexed on another pod resumes hybrid search.
type VectorlessCache struct {
	mu      sync.Mutex
	entries map[string]time.Time
}

// NewVectorlessCache returns an empty VectorlessCache.
func NewVectorlessCache() *VectorlessCache {
	return &VectorlessCache{entries: map[string]time.Time{}}
}

// Has reports whether key is cached as vectorless at now. Expired entries are removed so
// the caller re-probes the namespace.
func (c *VectorlessCache) Has(key string, now time.Time) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	markedAt, ok := c.entries[key]
	if !ok {
		return false
	}
	if now.Sub(markedAt) >= vectorlessTTL {
		delete(c.entries, key)
		return false
	}
	return true
}

// Mark records key as vectorless at now and reports whether it was newly marked (either
// absent or previously expired). When full, expired entries are evicted before dropping the
// oldest live entry.
func (c *VectorlessCache) Mark(key string, now time.Time) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.entries == nil {
		c.entries = map[string]time.Time{}
	}
	if markedAt, exists := c.entries[key]; exists && now.Sub(markedAt) < vectorlessTTL {
		return false
	}
	if _, exists := c.entries[key]; !exists && len(c.entries) >= maxVectorlessNamespaces {
		for k, markedAt := range c.entries {
			if now.Sub(markedAt) >= vectorlessTTL {
				delete(c.entries, k)
			}
		}
		if len(c.entries) >= maxVectorlessNamespaces {
			var oldestKey string
			var oldestTime time.Time
			first := true
			for k, markedAt := range c.entries {
				if first || markedAt.Before(oldestTime) {
					oldestKey = k
					oldestTime = markedAt
					first = false
				}
			}
			if !first {
				delete(c.entries, oldestKey)
			}
		}
	}
	c.entries[key] = now
	return true
}

// Clear removes key from the cache so subsequent operations probe vectors immediately.
func (c *VectorlessCache) Clear(key string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.entries, key)
}

// Store is a turbopuffer knowledge base. It satisfies knowledge.Backend: every call says what
// turbopuffer billed it, read from the response's billing object.
type Store struct {
	apiKey     string
	baseURL    string
	cost       Cost
	timeout    time.Duration
	client     *http.Client
	embedder   knowledge.Embedder
	logger     *slog.Logger
	vectorless *VectorlessCache
	warnLogs   *quota.Throttle
	now        func() time.Time
}

// Region is the turbopuffer region a Store given region reaches: region, else
// TURBOPUFFER_REGION, else gcp-us-central1.
func Region(region string) string { return cmp.Or(region, os.Getenv(regionEnvVar), defaultRegion) }

// New validates the options and returns a Store.
func New(options Options) (*Store, error) {
	keys := keypool.FromEnv(options.APIKey, apiKeyEnvVar)
	if keys.Len() == 0 {
		return nil, errors.New("turbopuffer: " + apiKeyEnvVar + " is required")
	}
	options.APIKey = keys.Peek()
	if options.BaseURL == "" {
		options.BaseURL = "https://" + Region(options.Region) + ".turbopuffer.com"
	}
	if options.Timeout <= 0 {
		options.Timeout = defaultTimeout
	}
	if options.HTTPClient == nil {
		options.HTTPClient = &http.Client{Timeout: options.Timeout}
	}
	if options.Logger == nil {
		options.Logger = slog.Default()
	}
	vectorless := options.VectorlessCache
	if vectorless == nil {
		vectorless = NewVectorlessCache()
	}
	warnLogs := options.WarnThrottle
	if warnLogs == nil {
		warnLogs = &quota.Throttle{}
	}

	return &Store{
		apiKey:     options.APIKey,
		baseURL:    strings.TrimSuffix(options.BaseURL, "/"),
		cost:       options.Cost,
		timeout:    options.Timeout,
		client:     keys.WrapClient(options.HTTPClient, keypool.Bearer),
		embedder:   options.Embedder,
		logger:     options.Logger,
		vectorless: vectorless,
		warnLogs:   warnLogs,
		now:        time.Now,
	}, nil
}

func (s *Store) currentTime() time.Time {
	if s.now != nil {
		return s.now()
	}
	return time.Now()
}

func (s *Store) vectorlessKey(namespace string) string {
	return s.baseURL + "\x00" + namespace
}

func (s *Store) isVectorless(namespace string) bool {
	return s.vectorless.Has(s.vectorlessKey(namespace), s.currentTime())
}

// markVectorless records a namespace that rejected vectors and reports whether it was newly
// marked, so callers log the degradation once per TTL window and subsequent lookups skip embedding.
func (s *Store) markVectorless(namespace string) bool {
	return s.vectorless.Mark(s.vectorlessKey(namespace), s.currentTime())
}

func (s *Store) clearVectorless(namespace string) {
	s.vectorless.Clear(s.vectorlessKey(namespace))
}

// warnDue reports whether a degraded-mode warning of kind for namespace may be logged now.
// Customer-scoped namespaces ("<customerID>__<base>") are keyed by customer so the throttle
// map does not grow with caller-chosen base names.
func (s *Store) warnDue(kind, namespace string) bool {
	return s.warnLogs.Due(throttleKey(kind, namespace), warnThrottleEvery)
}

func throttleKey(kind, namespace string) string {
	if customer, _, scoped := strings.Cut(namespace, "__"); scoped && customer != "" {
		return kind + "\x00" + customer
	}
	return kind + "\x00" + namespace
}

// Search returns the passages that bear on the question, most relevant first, and what
// turbopuffer billed the query.
//
// When an Embedder is configured, Search combines vector ANN and BM25 full-text search in
// one multi-query and merges both ranked lists with Reciprocal Rank Fusion. If embedding
// fails transiently or the namespace predates vector indexing, it falls back to BM25 so
// lookups keep answering.
//
// A namespace nobody has written to yet is not an error: an agent configured against a
// knowledge base that is still empty should say it does not know, not fail the turn.
func (s *Store) Search(ctx context.Context, query knowledge.Query) (knowledge.Found, error) {
	if err := query.Validate(); err != nil {
		return knowledge.Found{}, err
	}

	limit := query.Limit
	if limit <= 0 {
		limit = defaultLimit
	}

	if s.embedder != nil && !s.isVectorless(query.Namespace) {
		vector, ok, err := s.embedQuery(ctx, query.Namespace, query.Text)
		if err != nil {
			return knowledge.Found{}, err
		}
		if ok {
			found, rejectedStatus, err := s.searchHybrid(ctx, query.Namespace, query.Text, vector, limit)
			if err != nil {
				return knowledge.Found{}, err
			}
			if rejectedStatus == 0 {
				return found, nil
			}
			found, err = s.searchBM25(ctx, query.Namespace, query.Text, limit)
			if err != nil {
				return knowledge.Found{}, err
			}
			if s.markVectorless(query.Namespace) && s.warnDue("vectorless_search", query.Namespace) {
				s.logger.Warn("hybrid knowledge query rejected by namespace, falling back to keyword search",
					"namespace", query.Namespace, "status", rejectedStatus)
			}
			return found, nil
		}
	}

	return s.searchBM25(ctx, query.Namespace, query.Text, limit)
}

// embedQuery embeds a search question within a short budget so a stalled embedding provider
// degrades to BM25 while time remains for turbopuffer. Caller cancellation stops immediately.
func (s *Store) embedQuery(ctx context.Context, namespace, text string) ([]float32, bool, error) {
	embedCtx, cancel := context.WithTimeout(ctx, min(s.timeout, defaultEmbedTimeout))
	defer cancel()

	vectors, err := s.embedder.Embed(embedCtx, []string{text})
	if err != nil {
		if ctx.Err() != nil {
			return nil, false, ctx.Err()
		}
		// Degrade to BM25 when the embedding provider has a transient error or times out
		// because keyword lookup can still answer a live turn.
		if s.warnDue("embed_query", namespace) {
			s.logger.Warn("could not embed knowledge query, falling back to keyword search",
				"namespace", namespace, "error", err)
		}
		return nil, false, nil
	}
	if len(vectors) != 1 || len(vectors[0]) == 0 {
		if s.warnDue("embed_query_empty", namespace) {
			s.logger.Warn("embedding provider returned no vector for query, falling back to keyword search",
				"namespace", namespace)
		}
		return nil, false, nil
	}
	return vectors[0], true, nil
}

// searchHybrid runs vector ANN and BM25 together in one multi-query and merges them with RRF.
// It returns a non-zero rejectedStatus when turbopuffer rejects the vector query (for example
// on a pre-existing namespace created without vectors), so Search retries with BM25 alone.
func (s *Store) searchHybrid(
	ctx context.Context, namespace, text string, vector []float32, limit int,
) (knowledge.Found, int, error) {
	candidates := candidateLimit(limit)
	attrs := []string{textAttribute, sourceAttribute}
	body := multiQueryRequest{
		Queries: []queryRequest{
			{
				RankBy:            []any{vectorAttribute, "ANN", vector},
				Limit:             candidates,
				IncludeAttributes: attrs,
			},
			{
				RankBy:            []any{textAttribute, "BM25", text},
				Limit:             candidates,
				IncludeAttributes: attrs,
			},
		},
	}

	path := "/v2/namespaces/" + url.PathEscape(namespace) + "/query"
	var response multiQueryResponse
	found, err := s.call(ctx, http.MethodPost, path, body, &response)
	if err != nil {
		// Pre-existing vectorless namespaces reject ANN queries with HTTP 400 or 422, so
		// fall back to BM25 rather than failing lookups during rollout.
		if statusErr, ok := errors.AsType[*statusError](err); ok &&
			(statusErr.statusCode == http.StatusBadRequest || statusErr.statusCode == http.StatusUnprocessableEntity) {
			return knowledge.Found{}, statusErr.statusCode, nil
		}
		return knowledge.Found{}, 0, err
	}
	if !found {
		s.logger.Debug("nothing has been written to this knowledge base yet",
			"namespace", namespace)
		return knowledge.Found{Billed: knowledge.Billed{Requests: 1}}, 0, nil
	}

	var annRows, bm25Rows []map[string]json.RawMessage
	if len(response.Results) > 0 {
		annRows = filterByMaxDistance(response.Results[0].Rows, maxANNCosineDistance)
	}
	if len(response.Results) > 1 {
		bm25Rows = response.Results[1].Rows
	}
	documents := fuseRRF([][]map[string]json.RawMessage{annRows, bm25Rows}, limit)
	billed := knowledge.Billed{
		Requests:      1,
		BytesQueried:  response.Billing.BytesQueried,
		BytesReturned: response.Billing.BytesReturned,
		Results:       int64(len(documents)),
		CostNanos:     s.cost.query(response.Billing),
	}
	return knowledge.Found{Documents: documents, Billed: billed}, 0, nil
}

// searchBM25 runs a single BM25 full-text query against namespace.
func (s *Store) searchBM25(ctx context.Context, namespace, text string, limit int) (knowledge.Found, error) {
	body := queryRequest{
		RankBy:            []any{textAttribute, "BM25", text},
		Limit:             limit,
		IncludeAttributes: []string{textAttribute, sourceAttribute},
	}

	path := "/v2/namespaces/" + url.PathEscape(namespace) + "/query"
	var response queryResponse
	found, err := s.call(ctx, http.MethodPost, path, body, &response)
	if err != nil {
		return knowledge.Found{}, err
	}
	if !found {
		s.logger.Debug("nothing has been written to this knowledge base yet",
			"namespace", namespace)
		return knowledge.Found{Billed: knowledge.Billed{Requests: 1}}, nil
	}

	documents := make([]knowledge.Document, 0, len(response.Rows))
	for _, row := range response.Rows {
		passage := attribute(row, textAttribute)
		if passage == "" {
			continue
		}
		documents = append(documents, knowledge.Document{
			ID:     attribute(row, idField),
			Text:   passage,
			Source: attribute(row, sourceAttribute),
			Score:  score(row),
		})
	}
	return knowledge.Found{Documents: documents, Billed: s.queried(response)}, nil
}

// candidateLimit is how many rows each leg of a hybrid query fetches before RRF trims to limit.
func candidateLimit(limit int) int {
	candidates := limit * hybridCandidateMultiplier
	if candidates > maxCandidateLimit {
		candidates = max(limit, maxCandidateLimit)
	}
	return candidates
}

// filterByMaxDistance keeps only ANN rows whose cosine distance is within maxDistance, so
// unrelated queries do not fill the result list with distant nearest neighbors.
func filterByMaxDistance(rows []map[string]json.RawMessage, maxDistance float64) []map[string]json.RawMessage {
	if len(rows) == 0 {
		return nil
	}
	kept := make([]map[string]json.RawMessage, 0, len(rows))
	for _, row := range rows {
		dist, ok := rowDistance(row)
		if !ok || math.IsNaN(dist) || dist > maxDistance {
			continue
		}
		kept = append(kept, row)
	}
	return kept
}

// fuseRRF combines ranked passage lists from each subquery with Reciprocal Rank Fusion
// (score = sum(1 / (rrfK + rank))) and returns at most limit passages, highest score first.
func fuseRRF(legs [][]map[string]json.RawMessage, limit int) []knowledge.Document {
	type fused struct {
		doc      knowledge.Document
		bestRank int
	}
	byID := make(map[string]*fused)
	for _, rows := range legs {
		seen := make(map[string]struct{}, len(rows))
		rank := 0
		for _, row := range rows {
			text := attribute(row, textAttribute)
			if text == "" {
				continue
			}
			id := attribute(row, idField)
			if _, duplicate := seen[id]; duplicate {
				continue
			}
			seen[id] = struct{}{}
			rank++
			contribution := 1.0 / float64(rrfK+rank)
			entry, exists := byID[id]
			if !exists {
				byID[id] = &fused{
					doc: knowledge.Document{
						ID:     id,
						Text:   text,
						Source: attribute(row, sourceAttribute),
						Score:  contribution,
					},
					bestRank: rank,
				}
				continue
			}
			entry.doc.Score += contribution
			if rank < entry.bestRank {
				entry.bestRank = rank
			}
		}
	}

	merged := make([]*fused, 0, len(byID))
	for _, entry := range byID {
		merged = append(merged, entry)
	}
	slices.SortFunc(merged, func(a, b *fused) int {
		if c := cmp.Compare(b.doc.Score, a.doc.Score); c != 0 {
			return c
		}
		if c := cmp.Compare(a.bestRank, b.bestRank); c != 0 {
			return c
		}
		return cmp.Compare(a.doc.ID, b.doc.ID)
	})
	if len(merged) > limit {
		merged = merged[:limit]
	}

	documents := make([]knowledge.Document, len(merged))
	for i, entry := range merged {
		documents[i] = entry.doc
	}
	return documents
}

// Upsert writes passages into a namespace, replacing any that already have those ids, and
// says what turbopuffer billed every request it took.
//
// It is what fills a knowledge base rather than what an agent does with one, which is why
// it is here rather than on knowledge.Store: reading is the same everywhere and writing is
// the provider's own. The schema is declared on every write because turbopuffer creates a
// namespace on first use, and a passage nobody indexed for BM25 could not be found again.
// When an Embedder is configured, each passage also carries its embedding vector and
// cosine_distance so hybrid lookups can match by meaning.
func (s *Store) Upsert(ctx context.Context, namespace string, documents []knowledge.Document) (knowledge.Billed, error) {
	if strings.TrimSpace(namespace) == "" {
		return knowledge.Billed{}, stack.Wrap(errors.New("turbopuffer: a namespace is required"))
	}
	// Checked before anything is written, so a bad passage late in the list does not leave the
	// batches before it written and billed under a call that failed.
	for _, document := range documents {
		if document.ID == "" || strings.TrimSpace(document.Text) == "" {
			return knowledge.Billed{}, stack.Wrap(errors.New("turbopuffer: every passage needs an id and something to read"))
		}
	}

	path := "/v2/namespaces/" + url.PathEscape(namespace)
	var billed knowledge.Billed
	vectorless := s.isVectorless(namespace)
	for batch := range slices.Chunk(documents, upsertBatch) {
		var vectors [][]float32
		if s.embedder != nil && !vectorless {
			texts := make([]string, len(batch))
			for i, document := range batch {
				texts[i] = document.Text
			}
			var err error
			vectors, err = s.embedder.Embed(ctx, texts)
			if err != nil {
				return billed, stack.Wrap(fmt.Errorf("turbopuffer: embed passages: %w", err))
			}
			if len(vectors) != len(batch) {
				return billed, stack.Wrap(fmt.Errorf("turbopuffer: embedder returned %d vectors for %d passages", len(vectors), len(batch)))
			}
			for i, vector := range vectors {
				if len(vector) == 0 {
					return billed, stack.Wrap(fmt.Errorf("turbopuffer: embedder returned an empty vector for passage %d", i))
				}
			}
		}

		response, err := s.writeBatch(ctx, path, namespace, batch, vectors)
		if err != nil && len(vectors) > 0 {
			// Turbopuffer does not allow adding a distance_metric to a namespace created
			// without vectors, returning HTTP 400 or 422. Fall back to writing full-text rows
			// so existing namespaces stay writable until re-indexed.
			if statusErr, ok := errors.AsType[*statusError](err); ok &&
				(statusErr.statusCode == http.StatusBadRequest || statusErr.statusCode == http.StatusUnprocessableEntity) {
				fallbackResponse, fallbackErr := s.writeBatch(ctx, path, namespace, batch, nil)
				if fallbackErr == nil {
					vectorless = true
					if s.markVectorless(namespace) && s.warnDue("vectorless_upsert", namespace) {
						s.logger.Warn("existing knowledge namespace rejected vectors, writing full-text only",
							"namespace", namespace, "status", statusErr.statusCode)
					}
					response, err = fallbackResponse, nil
				} else {
					err = fallbackErr
				}
			}
		}
		if err != nil {
			return billed, stack.Wrap(err)
		}
		billed = billed.Plus(s.written(response))
		s.logger.Debug("wrote passages", "namespace", namespace, "rows", response.RowsUpserted)
	}
	return billed, nil
}

func (s *Store) writeBatch(
	ctx context.Context, path, namespace string, batch []knowledge.Document, vectors [][]float32,
) (writeResponse, error) {
	rows := make([]upsertRow, 0, len(batch))
	for i, document := range batch {
		row := upsertRow{
			ID:     document.ID,
			Text:   document.Text,
			Source: document.Source,
		}
		if len(vectors) > 0 {
			row.Vector = vectors[i]
		}
		rows = append(rows, row)
	}

	body := writeRequest{
		UpsertRows: rows,
		Schema: &writeSchema{
			Text:   attributeSchema{Type: "string", FullTextSearch: &passageSearch},
			Source: attributeSchema{Type: "string"},
		},
	}
	if len(vectors) > 0 {
		body.DistanceMetric = cosineDistance
	}
	var response writeResponse
	found, err := s.call(ctx, http.MethodPost, path, body, &response)
	if err != nil {
		return writeResponse{}, err
	}
	if !found {
		return writeResponse{}, fmt.Errorf("turbopuffer: %s does not exist and was not created", namespace)
	}
	return response, nil
}

// Delete removes passages by id, and says what turbopuffer billed every request it took.
//
// It is what lets a document be taken out of a knowledge base rather than only replaced:
// re-writing a source that got shorter leaves the passages past its new end behind, and an
// agent answering out of half a page nobody subscribes to any more is worse than one that
// says it does not know.
func (s *Store) Delete(ctx context.Context, namespace string, ids []string) (knowledge.Billed, error) {
	if strings.TrimSpace(namespace) == "" {
		return knowledge.Billed{}, stack.Wrap(errors.New("turbopuffer: a namespace is required"))
	}

	path := "/v2/namespaces/" + url.PathEscape(namespace)
	var billed knowledge.Billed
	for batch := range slices.Chunk(ids, upsertBatch) {
		var response writeResponse
		found, err := s.call(ctx, http.MethodPost, path, writeRequest{Deletes: batch}, &response)
		if err != nil {
			return billed, stack.Wrap(err)
		}
		// A namespace nobody has written to holds none of these passages, which is the
		// state the caller asked for.
		if !found {
			return billed.Plus(knowledge.Billed{Requests: 1}), nil
		}
		billed = billed.Plus(s.written(response))
		s.logger.Debug("removed passages", "namespace", namespace, "rows", response.RowsDeleted)
	}
	return billed, nil
}

// Drop deletes a namespace and everything in it, which turbopuffer cannot bring back. Its
// answer carries no billing, so it is one request.
func (s *Store) Drop(ctx context.Context, namespace string) (knowledge.Dropped, error) {
	if strings.TrimSpace(namespace) == "" {
		return knowledge.Dropped{}, stack.Wrap(errors.New("turbopuffer: a namespace is required"))
	}

	var response map[string]any
	found, err := s.call(ctx, http.MethodDelete, "/v2/namespaces/"+url.PathEscape(namespace), nil, &response)
	if err != nil {
		return knowledge.Dropped{}, stack.Wrap(err)
	}
	s.clearVectorless(namespace)
	return knowledge.Dropped{Existed: found, Billed: knowledge.Billed{Requests: 1}}, nil
}

// Fetch reads passages back by id, which is how somebody sees what a document became, and
// says what turbopuffer billed every query it took.
func (s *Store) Fetch(ctx context.Context, namespace string, ids []string) (knowledge.Found, error) {
	if strings.TrimSpace(namespace) == "" {
		return knowledge.Found{}, stack.Wrap(errors.New("turbopuffer: a namespace is required"))
	}

	path := "/v2/namespaces/" + url.PathEscape(namespace) + "/query"
	byID := make(map[string]knowledge.Document, len(ids))
	var billed knowledge.Billed
	for batch := range slices.Chunk(ids, upsertBatch) {
		body := fetchRequest{
			Filters:           []any{idField, "In", batch},
			RankBy:            []any{idField, "asc"},
			Limit:             len(batch),
			IncludeAttributes: []string{textAttribute, sourceAttribute},
		}
		var response queryResponse
		found, err := s.call(ctx, http.MethodPost, path, body, &response)
		if err != nil {
			return knowledge.Found{Billed: billed}, stack.Wrap(err)
		}
		if !found {
			return knowledge.Found{Billed: billed.Plus(knowledge.Billed{Requests: 1})}, nil
		}
		billed = billed.Plus(s.queried(response))
		for _, row := range response.Rows {
			id := attribute(row, idField)
			byID[id] = knowledge.Document{
				ID:     id,
				Text:   attribute(row, textAttribute),
				Source: attribute(row, sourceAttribute),
			}
		}
	}

	documents := make([]knowledge.Document, 0, len(byID))
	for _, id := range ids {
		if document, ok := byID[id]; ok {
			documents = append(documents, document)
		}
	}
	return knowledge.Found{Documents: documents, Billed: billed}, nil
}

// Namespaces lists every namespace whose name starts with prefix, a page at a time.
// turbopuffer bills no listing.
func (s *Store) Namespaces(ctx context.Context, prefix string) ([]string, error) {
	var names []string
	cursor := ""
	for {
		query := url.Values{"page_size": {strconv.Itoa(listPage)}}
		if prefix != "" {
			query.Set("prefix", prefix)
		}
		if cursor != "" {
			query.Set("cursor", cursor)
		}
		var page namespacesResponse
		if _, err := s.call(ctx, http.MethodGet, "/v1/namespaces?"+query.Encode(), nil, &page); err != nil {
			return nil, stack.Wrap(err)
		}
		for _, namespace := range page.Namespaces {
			names = append(names, namespace.ID)
		}
		if page.NextCursor == "" || page.NextCursor == cursor {
			return names, nil
		}
		cursor = page.NextCursor
	}
}

// Stored reads a namespace's size from its metadata, as an hour of it. turbopuffer does not
// update the figure while a write is still being indexed, so a sample can lag a large write by
// an hour.
func (s *Store) Stored(ctx context.Context, namespace string) (knowledge.Billed, error) {
	var metadata metadataResponse
	found, err := s.call(ctx, http.MethodGet, "/v1/namespaces/"+url.PathEscape(namespace)+"/metadata", nil, &metadata)
	if err != nil {
		return knowledge.Billed{}, stack.Wrap(err)
	}
	if !found {
		return knowledge.Billed{}, stack.Wrap(fmt.Errorf("%w: %s", knowledge.ErrNoNamespace, namespace))
	}
	return knowledge.Billed{
		Requests:  1,
		ByteHours: metadata.ApproxLogicalBytes,
		CostNanos: s.cost.stored(metadata.ApproxLogicalBytes),
	}, nil
}

// MinimumQueried is the fewest bytes a query is billed for.
func (s *Store) MinimumQueried() int64 { return MinimumQueried }

// Provider is the name this store is recorded under.
func (s *Store) Provider() string { return "turbopuffer" }

// Client exposes the HTTP client, so a caller can reach parts of turbopuffer's API this
// does not wrap without building a second client.
func (s *Store) Client() *http.Client { return s.client }

// Close releases nothing: the store holds no connection of its own.
func (s *Store) Close() error { return nil }

// queried is what one query was billed.
func (s *Store) queried(response queryResponse) knowledge.Billed {
	return knowledge.Billed{
		Requests:      1,
		BytesQueried:  response.Billing.BytesQueried,
		BytesReturned: response.Billing.BytesReturned,
		Results:       int64(len(response.Rows)),
		CostNanos:     s.cost.query(response.Billing),
	}
}

// written is what one write request was billed.
func (s *Store) written(response writeResponse) knowledge.Billed {
	return knowledge.Billed{
		Requests:     1,
		BytesWritten: response.Billing.BytesWritten,
		CostNanos:    s.cost.write(response.Billing.BytesWritten),
	}
}

// call asks turbopuffer, reporting whether what it names exists at all. A nil body sends none.
func (s *Store) call(ctx context.Context, method, path string, body, into any) (bool, error) {
	var sent io.Reader
	if body != nil {
		encoded, err := json.Marshal(body)
		if err != nil {
			return false, fmt.Errorf("turbopuffer: encode %s: %w", path, err)
		}
		sent = bytes.NewReader(encoded)
	}

	request, err := http.NewRequestWithContext(ctx, method, s.baseURL+path, sent)
	if err != nil {
		return false, fmt.Errorf("turbopuffer: %s: %w", path, err)
	}
	request.Header.Set("Authorization", "Bearer "+s.apiKey)
	if body != nil {
		request.Header.Set("Content-Type", "application/json")
	}
	request.Header.Set("Accept", "application/json")

	response, err := s.client.Do(request)
	if err != nil {
		return false, fmt.Errorf("turbopuffer: %s: %w", path, err)
	}
	defer response.Body.Close()

	if response.StatusCode == http.StatusNotFound {
		return false, nil
	}
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		detail, _ := io.ReadAll(io.LimitReader(response.Body, errorBodyLimit))
		return false, &statusError{
			path:       path,
			statusCode: response.StatusCode,
			status:     response.Status,
			detail:     strings.TrimSpace(string(detail)),
		}
	}

	if err := json.NewDecoder(response.Body).Decode(into); err != nil {
		return false, fmt.Errorf("turbopuffer: decode %s: %w", path, err)
	}
	return true, nil
}

// attribute reads one field off a row as text. Rows are decoded loosely because a caller
// chooses what a document carries, and an id may be a number or a string depending on how
// the namespace was written.
func attribute(row map[string]json.RawMessage, name string) string {
	raw, ok := row[name]
	if !ok {
		return ""
	}
	var text string
	if err := json.Unmarshal(raw, &text); err == nil {
		return text
	}
	return strings.Trim(string(raw), `"`)
}

// rowDistance reads the row's numeric $dist value (cosine distance for ANN, relevance for BM25).
func rowDistance(row map[string]json.RawMessage) (float64, bool) {
	raw, ok := row[distanceField]
	if !ok {
		return 0, false
	}
	var dist *float64
	if err := json.Unmarshal(raw, &dist); err != nil || dist == nil {
		return 0, false
	}
	return *dist, true
}

// score is the row's BM25 relevance, where turbopuffer reported one.
func score(row map[string]json.RawMessage) float64 {
	dist, _ := rowDistance(row)
	return dist
}

// statusError is a non-2xx, non-404 response from turbopuffer, keeping its HTTP status
// so callers can distinguish schema/vector rejections from transport failures without
// matching error text.
type statusError struct {
	path       string
	statusCode int
	status     string
	detail     string
}

func (e *statusError) Error() string {
	return fmt.Sprintf("turbopuffer: %s: %s: %s", e.path, e.status, e.detail)
}

type queryRequest struct {
	// RankBy is turbopuffer's positional ranking expression: attribute, function, query.
	RankBy            []any    `json:"rank_by"`
	Limit             int      `json:"limit"`
	IncludeAttributes []string `json:"include_attributes"`
}

// multiQueryRequest runs several ranking queries against one consistent namespace snapshot.
type multiQueryRequest struct {
	Queries []queryRequest `json:"queries"`
}

// fetchRequest reads rows by id rather than ranking them against a question.
type fetchRequest struct {
	Filters           []any    `json:"filters"`
	RankBy            []any    `json:"rank_by"`
	Limit             int      `json:"limit"`
	IncludeAttributes []string `json:"include_attributes"`
}

type queryResponse struct {
	Rows    []map[string]json.RawMessage `json:"rows"`
	Billing queryBilling                 `json:"billing"`
}

type queryResult struct {
	Rows []map[string]json.RawMessage `json:"rows"`
}

type multiQueryResponse struct {
	Results []queryResult `json:"results"`
	Billing queryBilling  `json:"billing"`
}

// queryBilling is what turbopuffer billed a query: the bytes it counts as searched, after
// its 1.28 GB minimum and its discounts on large namespaces, and the bytes it returned.
type queryBilling struct {
	BytesQueried  int64 `json:"billable_logical_bytes_queried"`
	BytesReturned int64 `json:"billable_logical_bytes_returned"`
}

// writeRequest is one write, which turbopuffer takes as any combination of writing and
// removing. The fields are omitted when empty because a delete carries no schema, and a
// schema declaring nothing is refused rather than ignored.
type writeRequest struct {
	UpsertRows     []upsertRow  `json:"upsert_rows,omitempty"`
	Deletes        []string     `json:"deletes,omitempty"`
	DistanceMetric string       `json:"distance_metric,omitempty"`
	Schema         *writeSchema `json:"schema,omitempty"`
}

// upsertRow is one passage. Vector is omitted when no embedder is configured or when writing
// to an existing vectorless namespace.
type upsertRow struct {
	ID     string    `json:"id"`
	Vector []float32 `json:"vector,omitempty"`
	Text   string    `json:"text"`
	Source string    `json:"source"`
}

// writeSchema is what a knowledge namespace holds: the passage, indexed for full-text
// search, and where it was read from.
type writeSchema struct {
	Text   attributeSchema `json:"text"`
	Source attributeSchema `json:"source"`
}

type attributeSchema struct {
	Type           string          `json:"type"`
	FullTextSearch *fullTextSearch `json:"full_text_search,omitempty"`
}

// fullTextSearch is how turbopuffer tokenizes an attribute for BM25. A setting left out is
// turbopuffer's default.
type fullTextSearch struct {
	Language        string `json:"language"`
	Stemming        bool   `json:"stemming"`
	RemoveStopwords bool   `json:"remove_stopwords"`
}

// passageSearch indexes a passage so that "refunded" finds "Refunds" and "the" finds
// nothing: turbopuffer's defaults neither stem nor drop stopwords. A namespace written before
// takes it on its next write, which turbopuffer re-indexes in the background while queries
// keep the settings they had. It is English because nothing says what language a knowledge
// base is in.
var passageSearch = fullTextSearch{Language: "english", Stemming: true, RemoveStopwords: true}

type writeResponse struct {
	RowsUpserted int          `json:"rows_upserted"`
	RowsDeleted  int          `json:"rows_deleted"`
	Billing      writeBilling `json:"billing"`
}

// writeBilling is what turbopuffer billed a write: the logical bytes written, after its
// discount on attributes nothing filters on and before its discount on large batches, which
// Cost works out.
type writeBilling struct {
	BytesWritten int64 `json:"billable_logical_bytes_written"`
}

type namespacesResponse struct {
	Namespaces []struct {
		ID string `json:"id"`
	} `json:"namespaces"`
	NextCursor string `json:"next_cursor"`
}

// metadataResponse is the part of a namespace's metadata storage is billed by.
type metadataResponse struct {
	ApproxLogicalBytes int64 `json:"approx_logical_bytes"`
}
