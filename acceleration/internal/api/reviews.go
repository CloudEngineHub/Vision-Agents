package api

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/danielgtaylor/huma/v2"

	apirouting "github.com/GetStream/Vision-Agents/acceleration/internal/api/routing"
	"github.com/GetStream/Vision-Agents/acceleration/internal/llm"
	"github.com/GetStream/Vision-Agents/acceleration/internal/llmrouter"
	"github.com/GetStream/Vision-Agents/acceleration/internal/options"
	"github.com/GetStream/Vision-Agents/acceleration/internal/pricing"
	"github.com/GetStream/Vision-Agents/acceleration/internal/routing"
	"github.com/GetStream/Vision-Agents/acceleration/internal/stack"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
)

const (
	// notGoodScore is the highest review score a call that went badly can have: a 3 is a
	// caller who was passed on or told to call back, neither helped nor harmed.
	notGoodScore = 3
	// analysedCalls is how many of those calls one analysis reads, newest first. A
	// hundred reviews are a few thousand words, which one model call reads whole.
	analysedCalls = 100
	// analysisTarget is a quality tier rather than a fast one, as the review itself is:
	// somebody is waiting, but for a judgement, not for a turn.
	analysisTarget   = "llm-smart"
	analysisTokens   = 3000
	analysisDeadline = 2 * time.Minute
	// maxCauses keeps the answer to what a person would act on. The instructions ask for
	// as many.
	maxCauses = 6
)

// analysisInstructions is what the analyst is told to be.
const analysisInstructions = `You are reading the reviews of calls an automated voice agent handled badly. Each
review was written right after its call, from the transcript: a summary of what happened,
a score from 1 (wrong or unhelpful) to 3 (neither helped nor harmed), and notes on what to act on.

Find what caused them. Group the calls by cause, at most 6 causes, the one behind the most
calls first. A cause is something the agent's builder can change: a gap in what the agent
knows, a tool that failed or was missing, instructions it misread, a handover that came too
late, speech it misheard. A call can have more than one cause. Leave out a cause only one
call shows unless it is serious.

For each cause write a short title, an explanation of what went wrong in those calls, the fix
the builder should make, and the ids of the calls it explains, exactly as given. Then sum up
the whole in two sentences.

Answer with JSON only:
{"summary": "...", "causes": [{"title": "...", "explanation": "...", "fix": "...", "call_ids": ["..."]}]}`

// analyzeReviews reads the latest badly reviewed calls and asks a model what caused them.
//
// It is answered inline and nothing is kept: it costs a model call, so it runs when somebody
// asks rather than on every read, and an answer kept would be stale as soon as the next call
// is reviewed.
func (s *Server) analyzeReviews(ctx context.Context, request *analyzeReviewsRequest) (*analyzeReviewsResponse, error) {
	customerID, ok := CustomerFrom(ctx)
	if !ok {
		return nil, errMissingCustomer
	}
	if s.store == nil {
		return nil, errNoCalls
	}
	if s.streams == nil || s.streams.LLM == nil {
		return nil, notConfigured("reviews", "this deployment has no language model to analyze reviews")
	}
	if !request.Body.To.After(request.Body.From) {
		return nil, invalidRequest("to must be after from")
	}

	calls, err := s.store.Calls.Select(ctx, customerID, store.CallFilter{
		From:           request.Body.From,
		To:             request.Body.To,
		MaxReviewScore: notGoodScore,
		Limit:          analysedCalls,
	})
	if err != nil {
		return nil, err
	}
	analysis := ReviewAnalysis{CallsRead: len(calls), Causes: []ReviewCause{}}
	if len(calls) == 0 {
		return &analyzeReviewsResponse{Body: analysis}, nil
	}

	ctx, cancel := context.WithTimeout(ctx, analysisDeadline)
	defer cancel()
	target := value(request.Body.Target)
	if target == "" {
		target = analysisTarget
	}
	llmRequest, err := s.reviewAnalysisRequest(ctx, customerID, calls, target)
	if err != nil {
		return nil, err
	}
	session, err := s.streams.LLM.Start(ctx, llmRequest)
	if err != nil {
		return nil, analysisFailed(ctx, err)
	}
	defer session.Close()

	stream, err := session.Create(ctx, llm.ResponseParams{
		ID:              "review-analysis",
		Instructions:    analysisInstructions,
		Input:           []llm.Message{{Role: llm.User, Content: reviewsRead(calls)}},
		MaxOutputTokens: analysisTokens + llm.ThinkingRoom,
		Text:            llm.TextParams{Format: llm.FormatJSONObject},
	})
	if err != nil {
		return nil, analysisFailed(ctx, err)
	}
	response, err := llm.Collect(stream)
	if err != nil {
		return nil, analysisFailed(ctx, err)
	}

	var answer struct {
		Summary string `json:"summary"`
		Causes  []struct {
			Title       string   `json:"title"`
			Explanation string   `json:"explanation"`
			Fix         string   `json:"fix"`
			CallIDs     []string `json:"call_ids"`
		} `json:"causes"`
	}
	if err := json.Unmarshal([]byte(llm.Unfence(response.OutputText)), &answer); err != nil {
		return nil, unavailable("the model of the analysis did not answer with JSON: try again")
	}

	read := make(map[string]bool, len(calls))
	for _, call := range calls {
		read[call.ID] = true
	}
	analysis.Summary = strings.TrimSpace(answer.Summary)
	for _, cause := range answer.Causes {
		// An id the model made up explains nothing, and a cause left explaining nothing
		// is one it made up.
		var ids []string
		for _, id := range cause.CallIDs {
			if read[id] && !slices.Contains(ids, id) {
				ids = append(ids, id)
			}
		}
		if len(ids) == 0 || strings.TrimSpace(cause.Title) == "" {
			continue
		}
		analysis.Causes = append(analysis.Causes, ReviewCause{
			Title:       strings.TrimSpace(cause.Title),
			Explanation: strings.TrimSpace(cause.Explanation),
			Fix:         strings.TrimSpace(cause.Fix),
			CallIds:     ids,
		})
	}
	slices.SortStableFunc(analysis.Causes, func(a, b ReviewCause) int {
		return cmp.Compare(len(b.CallIds), len(a.CallIds))
	})
	if len(analysis.Causes) > maxCauses {
		analysis.Causes = analysis.Causes[:maxCauses]
	}
	return &analyzeReviewsResponse{Body: analysis}, nil
}

// reviewAnalysisRequest resolves the region and strictest data policy of the agent configs
// behind calls, so an aggregate analysis never sends review text outside its agents' region or
// to a vendor one of those agents forbids.
func (s *Server) reviewAnalysisRequest(ctx context.Context, customerID string, calls []store.Call, target string) (llmrouter.Request, error) {
	sessionIDs := uniqueSessionIDs(calls)
	sessionConfigs, err := s.store.Sessions.ConfigIDs(ctx, customerID, sessionIDs)
	if err != nil {
		return llmrouter.Request{}, err
	}
	configIDs := uniqueMapValues(sessionConfigs)
	configs, err := s.store.AgentConfigs.GetMany(ctx, customerID, configIDs)
	if err != nil {
		return llmrouter.Request{}, err
	}
	return buildReviewAnalysisRequest(customerID, calls, sessionConfigs, configs, target)
}

func buildReviewAnalysisRequest(
	customerID string,
	calls []store.Call,
	sessionConfigs map[string]string,
	configs map[string]store.AgentConfig,
	target string,
) (llmrouter.Request, error) {
	var (
		region string
		policy options.DataPolicy
	)
	for _, call := range calls {
		callRegion := pricing.DefaultRegion
		if configID := sessionConfigs[call.SessionID]; configID != "" {
			config, ok := configs[configID]
			if !ok {
				return llmrouter.Request{}, invalidRequest("an agent config behind these calls could not be found")
			}
			callRegion = cmp.Or(config.Region, pricing.DefaultRegion)
			policy = policy.Stricter(config.LanguagePolicy())
		}
		if region == "" {
			region = callRegion
		} else if region != callRegion {
			return llmrouter.Request{}, invalidRequest("calls in this range span more than one region")
		}
	}
	return llmrouter.ForAgent(customerID, region, policy, target), nil
}

func uniqueSessionIDs(calls []store.Call) []string {
	seen := make(map[string]struct{}, len(calls))
	ids := make([]string, 0, len(calls))
	for _, call := range calls {
		if call.SessionID == "" {
			continue
		}
		if _, ok := seen[call.SessionID]; ok {
			continue
		}
		seen[call.SessionID] = struct{}{}
		ids = append(ids, call.SessionID)
	}
	return ids
}

func uniqueMapValues(entries map[string]string) []string {
	seen := make(map[string]struct{}, len(entries))
	values := make([]string, 0, len(entries))
	for _, value := range entries {
		if value == "" {
			continue
		}
		if _, ok := seen[value]; ok {
			continue
		}
		seen[value] = struct{}{}
		values = append(values, value)
	}
	return values
}

// analysisFailed is the answer to a model that did not analyse the reviews. A refusal of the
// caller's target or money says why; any other failure names the vendor's URL and body, so it
// is told without them and left for the request log.
func analysisFailed(ctx context.Context, err error) error {
	if answer, ok := moneyError(err); ok {
		return answer
	}
	if errors.Is(err, routing.ErrRequest) {
		return invalidRequest(err.Error())
	}
	recordFailure(ctx, err, stack.Trace(err))
	return unavailable("the model of the analysis failed or did not answer: try again")
}

// reviewsRead is the reviews as the analyst reads them, one block a call.
func reviewsRead(calls []store.Call) string {
	var written strings.Builder
	written.WriteString(strconv.Itoa(len(calls)) + " reviews, newest first:\n")
	for _, call := range calls {
		fmt.Fprintf(&written, "\nCall %s", call.ID)
		if call.AgentID != "" {
			fmt.Fprintf(&written, " (agent %s)", call.AgentID)
		}
		if call.ReviewScore != nil {
			fmt.Fprintf(&written, ", score %d", *call.ReviewScore)
		}
		fmt.Fprintf(&written, "\nSummary: %s\nNotes: %s\n", call.Summary, call.ReviewNotes)
	}
	return written.String()
}

// registerReviews declares the operations served in reviews.go.
func (s *Server) registerReviews(route *apirouting.Router) {
	route.Post("/agents/calls/reviews/analysis", apirouting.LegacyHumaController(huma.Operation{
		OperationID: "analyzeReviews",
		Summary:     "Analyze the calls with bad reviews",
		Description: "Reads the newest " + strconv.Itoa(analysedCalls) + " calls in the range between from and to with a review " +
			"score of " + strconv.Itoa(notGoodScore) + " or lower. A model groups the calls by cause and gives a " +
			"fix for each cause. The analysis costs one language model call. The router does not store the result. " +
			"A client device cannot call it.",
		Responses: map[string]*huma.Response{
			"200": {Description: "The causes, sorted by the number of calls, highest first"},
		},
		Errors: []int{http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden, http.StatusServiceUnavailable},
	}, s.analyzeReviews))
}

type analyzeReviewsRequest struct {
	Body AnalyzeReviewsRequest
}

type analyzeReviewsResponse struct {
	Body ReviewAnalysis
}

// AnalyzeReviewsRequest is the window the reviews are read from.
type AnalyzeReviewsRequest struct {
	From   time.Time `json:"from" doc:"The start of the period. The analysis includes the calls that started at this time or later."`
	To     time.Time `json:"to" doc:"The end of the period. The analysis includes only the calls that started before this time. It must be after from."`
	Target *string   `json:"target,omitempty" doc:"The model of the analysis, as a provider/model or a shortcut. Defaults to llm-smart."`
}

// ReviewAnalysis is what caused the calls the agents handled badly.
type ReviewAnalysis struct {
	CallsRead int           `json:"calls_read" doc:"The number of calls that the analysis read. If it is 0, no call had a bad review, and the router did not call a model."`
	Summary   string        `json:"summary" doc:"A short summary of the causes."`
	Causes    []ReviewCause `json:"causes" nullable:"false"`
}

// ReviewCause is one thing that went wrong across several calls.
type ReviewCause struct {
	Title       string   `json:"title"`
	Explanation string   `json:"explanation" doc:"What went wrong in the calls."`
	Fix         string   `json:"fix" doc:"What to change in the agent."`
	CallIds     []string `json:"call_ids" nullable:"false" doc:"The IDs of the calls that the cause explains. The list has only calls that the analysis read."`
}
