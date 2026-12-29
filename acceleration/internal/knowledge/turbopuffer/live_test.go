//go:build integration

package turbopuffer

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/GetStream/Vision-Agents/acceleration/internal/knowledge"
	"github.com/GetStream/Vision-Agents/acceleration/internal/knowledge/embed"
	_ "github.com/GetStream/Vision-Agents/acceleration/internal/testenv"
)

// TestEveryCallReportsWhatItBilled makes each call against turbopuffer itself, in a scratch
// namespace deleted after, and checks each read back what turbopuffer billed it. Its name has
// no customer in it, so no storage run bills it.
func TestEveryCallReportsWhatItBilled(t *testing.T) {
	if os.Getenv(apiKeyEnvVar) == "" {
		t.Skip(apiKeyEnvVar + " not set")
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	store, err := New(Options{Cost: listCost, Timeout: 30 * time.Second, Logger: slog.New(slog.DiscardHandler)})
	require.NoError(t, err)
	namespace := fmt.Sprintf("acceleration-test-billing-%d", time.Now().UnixNano())
	t.Cleanup(func() {
		dropped, err := store.Drop(context.Background(), namespace)
		require.NoError(t, err)
		require.True(t, dropped.Existed)
	})

	written, err := store.Upsert(ctx, namespace, []knowledge.Document{
		{ID: "shipping.md#0", Text: "Delivery is free over $50.", Source: "shipping.md"},
		{ID: "shipping.md#1", Text: "Next-day delivery costs $9.", Source: "shipping.md"},
	})
	require.NoError(t, err)
	require.EqualValues(t, 1, written.Requests)
	require.Positive(t, written.BytesWritten)
	require.Positive(t, written.CostNanos)

	found, err := store.Search(ctx, knowledge.Query{Namespace: namespace, Text: "delivery"})
	require.NoError(t, err)
	require.NotEmpty(t, found.Documents)
	require.GreaterOrEqual(t, found.BytesQueried, int64(1_280_000_000), "a small namespace is billed the minimum")
	require.Positive(t, found.BytesReturned)
	require.EqualValues(t, len(found.Documents), found.Results)

	fetched, err := store.Fetch(ctx, namespace, []string{"shipping.md#0"})
	require.NoError(t, err)
	require.Len(t, fetched.Documents, 1)
	require.Positive(t, fetched.BytesQueried)

	stored, err := store.Stored(ctx, namespace)
	require.NoError(t, err)
	require.EqualValues(t, 1, stored.Requests)

	names, err := store.Namespaces(ctx, namespace)
	require.NoError(t, err)
	require.Equal(t, []string{namespace}, names)

	deleted, err := store.Delete(ctx, namespace, []string{"shipping.md#0", "shipping.md#1"})
	require.NoError(t, err)
	require.EqualValues(t, 1, deleted.Requests)
	require.Positive(t, deleted.CostNanos, "a delete is billed at least the write minimum")
}

// TestHybridSearchFindsParaphrasedPassagesAndReportsBilling verifies OpenAI embeddings plus
// turbopuffer multi-query hybrid search against the live services in a scratch namespace.
func TestHybridSearchFindsParaphrasedPassagesAndReportsBilling(t *testing.T) {
	if os.Getenv(apiKeyEnvVar) == "" {
		t.Skip(apiKeyEnvVar + " not set")
	}
	embedder, err := embed.NewOpenAI(embed.OpenAIOptions{Timeout: 30 * time.Second})
	if err != nil {
		t.Skip("OPENAI_API_KEY not set")
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	store, err := New(Options{Cost: listCost, Timeout: 30 * time.Second, Embedder: embedder, Logger: slog.New(slog.DiscardHandler)})
	require.NoError(t, err)
	namespace := fmt.Sprintf("acceleration-test-hybrid-%d", time.Now().UnixNano())
	t.Cleanup(func() {
		dropped, err := store.Drop(context.Background(), namespace)
		require.NoError(t, err)
		require.True(t, dropped.Existed)
	})

	written, err := store.Upsert(ctx, namespace, []knowledge.Document{
		{ID: "returns.md#0", Text: "Refunds reach the original payment method in 5 to 7 business days.", Source: "returns.md"},
		{ID: "warranty.md#0", Text: "Every backpack carries a two-year warranty against manufacturing defects.", Source: "warranty.md"},
		{ID: "shipping.md#0", Text: "Delivery is free on orders over $50 and takes two days.", Source: "shipping.md"},
	})
	require.NoError(t, err)
	require.Positive(t, written.BytesWritten)

	paraphrased, err := store.Search(ctx, knowledge.Query{Namespace: namespace, Text: "how long until my money comes back", Limit: 2})
	require.NoError(t, err)
	require.NotEmpty(t, paraphrased.Documents)
	require.Equal(t, "returns.md#0", paraphrased.Documents[0].ID)
	require.GreaterOrEqual(t, paraphrased.BytesQueried, int64(MinimumQueried))

	zipper, err := store.Search(ctx, knowledge.Query{Namespace: namespace, Text: "what if the zipper breaks after a year", Limit: 2})
	require.NoError(t, err)
	require.NotEmpty(t, zipper.Documents)
	require.Equal(t, "warranty.md#0", zipper.Documents[0].ID)
}
