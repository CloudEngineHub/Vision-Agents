package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"

	apirouting "github.com/GetStream/Vision-Agents/acceleration/internal/api/routing"
	"github.com/GetStream/Vision-Agents/acceleration/internal/decisionmodel"
	"github.com/GetStream/Vision-Agents/acceleration/internal/decisionrouter"
	"github.com/GetStream/Vision-Agents/acceleration/internal/options"
	"github.com/GetStream/Vision-Agents/acceleration/internal/quote"
	"github.com/GetStream/Vision-Agents/acceleration/internal/stack"
	"github.com/danielgtaylor/huma/v2"
)

// classify puts a caller's questions about a piece of text to a routed classifier.
//
// It is search's shape for the same reason: one request and one set of answers, with
// nothing arriving in pieces, so there is no socket. Every question goes in one request,
// because they are answered independently and share the state's tokens between them.
func (s *Server) classify(ctx context.Context, request *classifyRequest) (*classifyResponse, error) {
	customerID, ok := CustomerFrom(ctx)
	if !ok {
		return nil, errMissingCustomer
	}
	if s.streams == nil || s.streams.DecisionModel == nil {
		return nil, notConfigured("classification", "this deployment cannot classify text")
	}

	asked, err := buildDecisionRequest(request.Body)
	if err != nil {
		return nil, err
	}
	tags := tagsSent(request.Body.Tags)

	held := options.Classifier{Target: value(request.Body.Target)}
	if _, err := s.streams.DecisionModel.Resolve(ctx, held.Route(), nil); err != nil {
		return nil, notFound(err.Error())
	}

	session, err := s.streams.DecisionModel.Start(ctx, decisionrouter.Request{
		CustomerID: customerID,
		Tags:       tags,
		Options:    held,
		Purpose:    decisionrouter.PurposeClassify,
	})
	if err != nil {
		return nil, classifyFailed(ctx, err)
	}
	defer session.Close()

	result, err := session.Classify(ctx, asked)
	if err != nil {
		return nil, classifyFailed(ctx, err)
	}

	answers := make(map[string]ClassifyAnswer, len(result.Answers))
	for id, answer := range result.Answers {
		answers[id] = toClassifyAnswer(asked.Questions[id].Type, answer)
	}
	model := session.Model()
	if result.Model != "" {
		model = result.Model
	}
	return &classifyResponse{Body: ClassifyResult{Provider: session.Provider(),
		Model:   model,
		Answers: answers,
		Usage: ClassifyUsage{
			InputTokens:  result.Usage.InputTokens,
			OutputTokens: result.Usage.OutputTokens,
			CostMicros:   spentMicros(ctx),
		}}}, nil
}

// classifyFailed tells a caller whether waiting is worth it. A rate limit and an overloaded
// or unreachable provider come back on their own, so they are not reported as the
// request's fault; anything else is. What the provider said is left for the request log.
func classifyFailed(ctx context.Context, err error) error {
	switch {
	case errors.Is(err, decisionmodel.ErrRateLimited):
		recordFailure(ctx, err, stack.Trace(err))
		return rateLimited("the provider of the classifier gets too many requests now: try again later")
	case errors.Is(err, decisionmodel.ErrUnavailable):
		recordFailure(ctx, err, stack.Trace(err))
		return unavailable("the provider of the classifier is not available now: try again later")
	}
	return refusedRequest(err)
}

// Resolve refuses what a classification request may not hold, before the classifier is asked.
func (r *ClassifyRequest) Resolve(_ huma.Context, prefix *huma.PathBuffer) []error {
	var state *huma.ErrorDetail
	if text, ok := r.State.(string); r.State == nil || ok && strings.TrimSpace(text) == "" {
		state = invalid(prefix, "state", "must not be empty", nil)
	}
	asked, err := buildDecisionRequest(*r)
	if err == nil {
		err = asked.Validate()
	}
	return problems(state, errorDetailFrom(prefix, "questions", err), tagsProblem(prefix, r.Tags))
}

// buildDecisionRequest builds the questions through decisionmodel's constructors, which are what keep each
// type paired with the criteria it means. A choice with nothing to choose from or a score
// with nowhere to land is refused here, since a classifier would answer it with nonsense.
func buildDecisionRequest(body ClassifyRequest) (decisionmodel.Request, error) {
	questions := make(map[string]decisionmodel.Question, len(body.Questions))
	for id, question := range body.Questions {
		switch question.Type {
		case Noul:
			questions[id] = decisionmodel.Noul(question.Instructions, value(question.Yes), value(question.No))
		case Choice:
			options := value(question.Options)
			if len(options) < 2 {
				return decisionmodel.Request{}, stack.Wrap(fmt.Errorf("the choice question %q must have 2 options or more", quote.Value(id)))
			}
			questions[id] = decisionmodel.Choice(question.Instructions, options)
		case Score:
			levels := value(question.Levels)
			if len(levels) < 2 {
				return decisionmodel.Request{}, stack.Wrap(fmt.Errorf("the score question %q must have 2 levels or more", quote.Value(id)))
			}
			questions[id] = decisionmodel.Score(question.Instructions, levels)
		default:
			return decisionmodel.Request{}, stack.Wrap(fmt.Errorf(`the type of the question %q must be "noul", "choice" or "score"`, quote.Value(id)))
		}
	}
	return decisionmodel.Request{State: body.State, Questions: questions}, nil
}

// toClassifyAnswer fills only the fields the question's type carries, so a noul does not
// come back with a confidence of zero that means nothing.
func toClassifyAnswer(asked decisionmodel.QuestionType, answer decisionmodel.Answer) ClassifyAnswer {
	switch asked {
	case decisionmodel.TypeNoul:
		return ClassifyAnswer{Type: Noul, Yes: &answer.Yes}
	case decisionmodel.TypeChoice:
		return ClassifyAnswer{
			Type:          Choice,
			Chosen:        &answer.Chosen,
			Probabilities: &answer.Probabilities,
			Confidence:    &answer.Confidence,
		}
	default:
		return ClassifyAnswer{
			Type:          Score,
			Level:         &answer.Level,
			Legend:        &answer.Legend,
			Probabilities: &answer.Probabilities,
			Confidence:    &answer.Confidence,
		}
	}
}

// registerClassify declares the operations served in classify.go.
func (s *Server) registerClassify(route *apirouting.Router) {
	route.Post("/classify", apirouting.LegacyHumaController(huma.Operation{
		OperationID: "classify",
		Summary:     "Classify text",
		Description: "Sends questions about state to a classifier model and returns a typed answer for each question, with its probabilities. " +
			"The model gets all questions in one request, and the questions use the tokens of state together. " +
			"If target is not a known model or shortcut, the response is a 404. " +
			"If the provider gets too many requests, the response is a 429. If the provider is overloaded or cannot be reached, the response is a 503. " +
			"After a 429 or a 503, try again later. A client device cannot call it.",
		Responses: map[string]*huma.Response{
			"200": {Description: "The answers, keyed by the IDs of the questions"},
			"429": errorResponse("The provider of the classifier gets too many requests. Try again later."),
			"503": errorResponse("The provider of the classifier is overloaded or cannot be reached. Try again later."),
		},
		Errors: []int{http.StatusBadRequest, http.StatusUnauthorized, http.StatusNotFound},
	}, s.classify))
}

type classifyRequest struct {
	Body ClassifyRequest
}

type classifyResponse struct {
	Body ClassifyResult
}

// ClassifyAnswer is an answer to one question. Its fields depend on the type of the question.
type ClassifyAnswer struct {
	Chosen        *string              `json:"chosen,omitempty" doc:"The most probable option of a choice question."`
	Confidence    *float64             `json:"confidence,omitempty" doc:"How strongly the probabilities point to one answer."`
	Legend        *map[string]string   `json:"legend,omitempty" doc:"The levels of a score question, keyed by their index as a decimal string."`
	Level         *float64             `json:"level,omitempty" doc:"The position of the answer on the levels of a score question. It can be between two levels."`
	Probabilities *map[string]float64  `json:"probabilities,omitempty" doc:"The probabilities of the possible answers. For a choice question, the keys are the options. For a score question, the keys are the level indexes. The sum is 1."`
	Type          ClassifyQuestionType `json:"type"`
	Yes           *float64             `json:"yes,omitempty" doc:"The probability, from 0 to 1, that the answer is yes. Only an answer of type noul (a yes or no question) has it."`
}

func (*ClassifyAnswer) TransformSchema(_ huma.Registry, schema *huma.Schema) *huma.Schema {
	schema.Description = "An answer to one question. A noul answer has yes. A choice answer has chosen, probabilities and confidence. A score answer has level, legend, probabilities and confidence."
	return schema
}

// ClassifyRequest is the ClassifyRequest schema.
type ClassifyRequest struct {
	Questions map[string]ClassifyQuestion `json:"questions" doc:"The questions, keyed by IDs that you set. The answers have the same keys. The model does not get the IDs, so put the full meaning of each question in its instructions." nullable:"false"`
	State     interface{}                 "json:\"state\" doc:\"The subject of the questions: a string of plain text, or a JSON object. A question can refer to a part of the object, such as `message`.\" example:\"\\\"I was charged twice this month and nobody has answered my email.\\\"\""
	Tags      *map[string]string          `json:"tags,omitempty"`
	Target    *string                     `json:"target,omitempty" doc:"A provider/model name or a shortcut. Defaults to classify-fast." example:"classify-fast"`
}

// ClassifyResult is the ClassifyResult schema.
type ClassifyResult struct {
	Answers  map[string]ClassifyAnswer `json:"answers" nullable:"false"`
	Model    string                    `json:"model" doc:"The version of the model that answered."`
	Provider string                    `json:"provider"`
	Usage    ClassifyUsage             `json:"usage"`
}

// ClassifyUsage is the token usage and the cost of a classification.
type ClassifyUsage struct {
	InputTokens  int64  `json:"input_tokens"`
	OutputTokens int64  `json:"output_tokens"`
	CostMicros   *int64 `json:"cost_micros,omitempty" doc:"The cost of the request, in millionths of a US dollar. It has the same value as the X-Stream-Cost-Micros header. It is absent if the router recorded no cost. Only a server-side caller gets it."`
}

func (*ClassifyUsage) TransformSchema(_ huma.Registry, schema *huma.Schema) *huma.Schema {
	schema.Description = "The token usage and the cost of a classification. The tokens of state count once for all questions."
	return schema
}
