package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"

	"github.com/GetStream/Vision-Agents/acceleration/internal/harness"
	"github.com/GetStream/Vision-Agents/acceleration/internal/knowledge"
	"github.com/GetStream/Vision-Agents/acceleration/internal/llm"
)

// lookupArguments is what the model fills in to look something up.
type lookupArguments struct {
	Query string `json:"query"`
}

// knowledgeReader answers the model's lookups out of what the business wrote down.
//
// It is on the live path rather than behind a queue, unlike the memory writer: the caller
// is waiting on the answer, which is the whole reason the model asked. What bounds it is
// the store's own timeout. The store is the agent's owner's, so every lookup is recorded
// under the same customer and labels as the models the conversation used.
type knowledgeReader struct {
	store     knowledge.Store
	namespace string
	limit     int
	// screen judges each passage found before the model reads it. Nil screens nothing.
	screen func(ctx context.Context, passage string) error
}

func newKnowledgeReader(store knowledge.Store, namespace string, limit int, screen func(context.Context, string) error) *knowledgeReader {
	return &knowledgeReader{store: store, namespace: namespace, limit: limit, screen: screen}
}

// Search answers one question out of the knowledge base. It leaves out every passage the
// screen refused, and says how many it left out.
func (r *knowledgeReader) Search(ctx context.Context, question string) ([]knowledge.Document, int, error) {
	found, err := r.store.Search(ctx, knowledge.Query{
		Namespace: r.namespace,
		Text:      question,
		Limit:     r.limit,
	})
	if err != nil || r.screen == nil {
		return found, 0, err
	}
	verdicts := make([]error, len(found))
	var wg sync.WaitGroup
	for i, passage := range found {
		// The source is screened with the text, since the model reads it too.
		wg.Go(func() { verdicts[i] = r.screen(ctx, passage.Source+"\n\n"+passage.Text) })
	}
	wg.Wait()
	kept := make([]knowledge.Document, 0, len(found))
	for i, passage := range found {
		if verdicts[i] == nil {
			kept = append(kept, passage)
		}
	}
	return kept, len(found) - len(kept), nil
}

// lookup answers a question out of the knowledge base and hands the passages to the model.
//
// A question nothing covers is answered in words rather than an error: the model is told
// the handbook says nothing, which is what stops it inventing an answer, and the caller
// hears "I don't have that" instead of an apology for a broken tool.
func (a *Agent) lookup(ctx context.Context, call llm.ToolCall) (string, bool, error) {
	var arguments lookupArguments
	if err := json.Unmarshal([]byte(call.Arguments), &arguments); err != nil {
		return "", false, harness.Correctable(fmt.Errorf("agent: could not read the lookup arguments: %w", err))
	}
	said, err := a.knowledgeAnswer(ctx, call.ID, arguments.Query)
	return said, false, err
}

// subagentLookup is how delegated work reads the knowledge base, nil when there is none.
func (a *Agent) subagentLookup() func(ctx context.Context, turnID, query string) (string, error) {
	if a.knowledge == nil {
		return nil
	}
	return a.knowledgeAnswer
}

func (a *Agent) knowledgeAnswer(ctx context.Context, turnID, query string) (string, error) {
	question := strings.TrimSpace(query)
	if question == "" {
		return "", harness.Correctable(errors.New("agent: a lookup needs something to look for"))
	}
	found, withheld, err := a.knowledge.Search(ctx, question)
	if err != nil {
		return "", fmt.Errorf("agent: look up %q: %w", question, err)
	}
	a.emitter.Send(LookedUp{TurnID: turnID, Query: question, Documents: len(found)})
	var note string
	switch {
	case withheld == 1:
		note = "The prompt injection screen withheld one passage that matched."
	case withheld > 1:
		note = fmt.Sprintf("The prompt injection screen withheld %d passages that matched.", withheld)
	}
	switch {
	case note == "":
		return knowledge.Prompt(found), nil
	case len(found) == 0:
		// The answer for finding nothing has the model search again with other words, which
		// is wrong when the words did match and only the screen refused what they found.
		return note + " Say you could not find this in the knowledge base rather than guessing.", nil
	}
	return knowledge.Prompt(found) + "\n\n" + note, nil
}
