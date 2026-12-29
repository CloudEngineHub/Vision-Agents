package api

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/gorilla/websocket"

	"github.com/GetStream/Vision-Agents/acceleration/internal/api/validation"
	"github.com/GetStream/Vision-Agents/acceleration/internal/audio"
	"github.com/GetStream/Vision-Agents/acceleration/internal/decisionrouter"
	"github.com/GetStream/Vision-Agents/acceleration/internal/detectionrouter"
	"github.com/GetStream/Vision-Agents/acceleration/internal/imagerouter"
	"github.com/GetStream/Vision-Agents/acceleration/internal/llm"
	"github.com/GetStream/Vision-Agents/acceleration/internal/llmrouter"
	"github.com/GetStream/Vision-Agents/acceleration/internal/ocrrouter"
	"github.com/GetStream/Vision-Agents/acceleration/internal/options"
	"github.com/GetStream/Vision-Agents/acceleration/internal/policy"
	"github.com/GetStream/Vision-Agents/acceleration/internal/quota"
	"github.com/GetStream/Vision-Agents/acceleration/internal/quote"
	"github.com/GetStream/Vision-Agents/acceleration/internal/routing"
	"github.com/GetStream/Vision-Agents/acceleration/internal/searchrouter"
	"github.com/GetStream/Vision-Agents/acceleration/internal/session"
	"github.com/GetStream/Vision-Agents/acceleration/internal/stack"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
	"github.com/GetStream/Vision-Agents/acceleration/internal/sts"
	"github.com/GetStream/Vision-Agents/acceleration/internal/stsrouter"
	"github.com/GetStream/Vision-Agents/acceleration/internal/stt"
	"github.com/GetStream/Vision-Agents/acceleration/internal/sttrouter"
	"github.com/GetStream/Vision-Agents/acceleration/internal/tts"
	"github.com/GetStream/Vision-Agents/acceleration/internal/ttsrouter"
)

// errNoStreams is what the modality socket says on a deployment that inspects routing without
// serving it.
var errNoStreams = notConfigured("streams", "this deployment cannot route models over a socket")

// startWait bounds how long a socket waits to be told what it is for. A caller that
// upgraded and then said nothing is holding a connection and a goroutine for no reason.
const startWait = 30 * time.Second

// closeWait bounds how long a socket that has sent its close frame reads on, waiting for the
// caller's. A second is what gorilla's own echo client waits for the same answer
// (https://github.com/gorilla/websocket/blob/main/examples/echo/client.go).
const closeWait = time.Second

// maxCloseReason is the most a close frame can say: a control frame carries 125 bytes, two
// of them the code (RFC 6455 section 5.5, https://www.rfc-editor.org/rfc/rfc6455#section-5.5).
const maxCloseReason = 123

// Streams is the routing a caller running its own pipeline reaches directly, rather than
// by holding a conversation.
//
// It is the same routers a session uses. What differs is only who holds the conversation:
// here the caller does, and the router is one piece of their pipeline rather than the
// whole of it. Four of them are sockets, and search, image generation and the two
// recording jobs are plain requests, because nothing about them arrives in pieces.
type Streams struct {
	STT *sttrouter.Router
	TTS *ttsrouter.Router
	LLM *llmrouter.Router
	// STS holds a whole conversation with one native audio model, for a caller that owns
	// the media and wants the model routed.
	STS *stsrouter.Router
	// Search answers a question at /v1/search.
	Search *searchrouter.Router
	// DecisionModel answers typed questions about a piece of text at /v1/classify.
	DecisionModel *decisionrouter.Router
	// Transcriptions and Speech run the non-realtime jobs, against the batch half of each
	// vendor rather than the streaming one.
	Transcriptions *sttrouter.Recordings
	Speech         *ttsrouter.Recordings
	// Image draws pictures at /v1/image/generations.
	Image *imagerouter.Router
	// Detection finds objects in an image at /v1/detection.
	Detection *detectionrouter.Router
	// OCR reads the text of a page at /v1/ocr.
	OCR *ocrrouter.Router
}

// start is the first frame on every modality socket. It says what to route to and what to
// bill it against, which cannot be defaulted per frame without every frame carrying it.
//
// The options may be named here or kept in a router config and named by id, in which case
// anything sent as well overrides that one field of it. A caller with one set of options
// and many sockets stores them once; a caller with one socket sends them.
type start struct {
	Type string `json:"type"`
	// ConfigID names a stored router config to take the options from, by id or by name.
	ConfigID string `json:"config_id"`
	// Target is a "provider/model" name or a capability shortcut.
	Target string `json:"target"`
	// Voice selects the speaker, for text-to-speech.
	Voice string `json:"voice"`
	// Languages narrow the candidates.
	Languages []string `json:"languages"`
	// AgentID and CallID attribute the work to a conversation, when there is one.
	AgentID string `json:"agent_id"`
	CallID  string `json:"call_id"`
	// Tags are the caller's own cost labels.
	Tags map[string]string `json:"tags"`
	// SampleRate is the rate of the PCM that follows, for speech-to-text. Zero means
	// 16 kHz, which is what every provider here wants.
	SampleRate int `json:"sample_rate"`
	// Keyterms are the business-specific words the transcriber would otherwise get wrong.
	Keyterms []string `json:"keyterms"`
	// Tools are what a speech-to-speech model may call, given here because some models
	// take them only as the session opens.
	Tools []llm.Tool `json:"tools"`
	// STT, TTS, LLM and STS are the modality's own option block. Only the one belonging
	// to the socket's modality is read.
	STT options.STT `json:"stt"`
	TTS options.TTS `json:"tts"`
	LLM options.LLM `json:"llm"`
	STS options.STS `json:"sts"`
}

// Validate refuses a start frame whose tags or request identifiers cannot be recorded.
func (s start) Validate() error {
	if err := tagsSent(&s.Tags).Validate(); err != nil {
		return err
	}
	for _, id := range [][2]string{{"agent_id", s.AgentID}, {"call_id", s.CallID}} {
		if err := validation.RequestID(id[0], id[1]); err != nil {
			return stack.Wrap(fmt.Errorf("%s %s", err.Field, err.Message))
		}
	}
	return nil
}

// options merges what the start frame said over what its config holds, filling in the
// three fields the frame has always carried at the top level so a caller written before
// the blocks existed keeps working.
func (s start) options(config store.RouterConfig) (options.STT, options.TTS, options.LLM, options.STS) {
	speech := config.STT.Merge(s.STT)
	voice := config.TTS.Merge(s.TTS)
	model := config.LLM.Merge(s.LLM)
	conversation := config.STS.Merge(s.STS)

	if s.Target != "" {
		speech.Target, voice.Target, model.Target, conversation.Target = s.Target, s.Target, s.Target, s.Target
	}
	if len(s.Languages) > 0 {
		speech.Languages, voice.Languages, conversation.Languages = s.Languages, s.Languages, s.Languages
	}
	if s.Voice != "" {
		voice.Voice, conversation.Voice = s.Voice, s.Voice
	}
	if len(s.Keyterms) > 0 {
		speech.Keyterms = s.Keyterms
	}
	if s.SampleRate > 0 {
		rate := s.SampleRate
		speech.SampleRate = &rate
	}
	// A frame that hands the model tools has asked for a model that calls them, whether
	// or not it said so in the block.
	if len(s.Tools) > 0 {
		calls := true
		conversation.Tools = &calls
	}
	return speech, voice, model, conversation
}

// streamModality routes one modality for a caller holding its own pipeline.
func (s *Server) streamModality(w http.ResponseWriter, r *http.Request) {
	customerID, ok := CustomerFrom(r.Context())
	if !ok {
		writeError(w, errMissingCustomer)
		return
	}
	modality := routing.Modality(r.PathValue("modality"))
	if !Modality(modality).Valid() {
		writeError(w, APIError{Type: ErrorTypeInvalidRequest, Code: codeValidationFailed,
			Message: fmt.Sprintf("the modality %q does not exist", quote.Value(string(modality)))})
		return
	}
	if s.streams == nil {
		writeError(w, errNoStreams)
		return
	}
	if !s.serves(modality) {
		writeError(w, unknownModality(Modality(modality)))
		return
	}

	connection, err := s.upgrader.Upgrade(w, r, nil)
	if err != nil {
		s.logger.Debug("could not upgrade the stream socket", "error", err)
		return
	}
	defer connection.Close()
	connection.SetReadLimit(maxSocketMessage)
	out := &socket{connection: connection, started: make(chan struct{})}
	// The frames say little of a failure that is not the caller's, so the access line says it
	// all, with the stack it entered on.
	record := func(err error) {
		trace := ""
		if session.DependencyFailed(err) {
			trace = stack.Trace(err)
		}
		recordFailure(r.Context(), err, trace)
	}

	opening, err := readStart(out, modality)
	if err != nil {
		record(err)
		out.failed(err)
		recordClose(r.Context(), out.end(err))
		return
	}
	if err := opening.Validate(); err != nil {
		record(err)
		out.failed(startRefused{err})
		recordClose(r.Context(), out.end(startRefused{err}))
		return
	}

	// The socket's own lifetime bounds the provider session: a caller that hangs up has
	// stopped paying attention, and a session outliving it would go on being billed.
	ctx, cancel := context.WithCancel(context.WithoutCancel(r.Context()))
	defer cancel()

	config, err := s.routerOptions(ctx, customerID, opening.ConfigID)
	if err != nil {
		record(err)
		// Anything but a refusal is the database's.
		if _, refused := errors.AsType[APIError](err); !refused {
			err = internalError()
		}
		out.failed(err)
		recordClose(r.Context(), out.end(err))
		return
	}
	speech, voice, model, conversation := opening.options(config)

	request := routing.Request{
		CustomerID: customerID,
		Caller:     CallerFrom(r.Context()),
		AgentID:    opening.AgentID,
		CallID:     opening.CallID,
		Tags:       tagsSent(&opening.Tags),
	}

	turns := s.newStreamTurnLogger(r, customerID, opening)
	stopWatching := s.watchBalance(ctx, out, customerID, OrganizationFrom(r.Context()))
	switch modality {
	case routing.STT:
		err = s.streamSTT(ctx, out, request, targeted(speech))
	case routing.TTS:
		if voice.Target == "" {
			voice.Target = ttsDefaultTarget
		}
		err = s.streamTTS(ctx, out, request, voice)
	case routing.LLM:
		if model.Target == "" {
			model.Target = llmDefaultTarget
		}
		err = s.streamLLM(ctx, out, request, model, turns)
	case routing.STS:
		if conversation.Target == "" {
			conversation.Target = stsDefaultTarget
		}
		err = s.streamSTS(ctx, out, request, conversation, opening.Tools, opening.SampleRate, turns)
	default:
		err = unknownModality(Modality(modality))
	}
	stopWatching()
	if err != nil {
		record(err)
		out.failed(err)
	}
	out.frame(frame{"type": "closed"})
	recordClose(r.Context(), out.end(err))
}

// serves reports whether this deployment routes a modality over a socket.
func (s *Server) serves(modality routing.Modality) bool {
	switch modality {
	case routing.STT:
		return s.streams.STT != nil
	case routing.TTS:
		return s.streams.TTS != nil
	case routing.LLM:
		return s.streams.LLM != nil
	case routing.STS:
		return s.streams.STS != nil
	default:
		return false
	}
}

// streamSTT transcribes binary PCM frames until the caller stops sending them.
func (s *Server) streamSTT(
	ctx context.Context,
	out *socket,
	request routing.Request,
	held options.STT,
) error {
	// A start frame is options the same way a stored config is, so it is held to the same
	// standard: a mode nothing recognises is refused rather than ignored.
	if err := held.Validate(); err != nil {
		return startRefused{err}
	}
	// The cap a session is held to, counted the same way. Deepgram takes whatever it is
	// sent, and the providers that do refuse a long list each word it differently.
	if keyterms := stt.CleanKeyterms(held.Keyterms); len(keyterms) > stt.MaxKeyterms {
		return startRefused{stack.Wrap(fmt.Errorf("keyterms must have %d items or fewer", stt.MaxKeyterms))}
	}

	session, err := s.streams.STT.Start(ctx, sttrouter.Request{
		CustomerID:    request.CustomerID,
		AgentID:       request.AgentID,
		CallID:        request.CallID,
		Tags:          request.Tags,
		Target:        held.Target,
		LanguageHints: held.Languages,
		Keyterms:      held.Keyterms,
		Options:       held,
	})
	if err != nil {
		return err
	}
	defer session.Close()

	out.frame(frame{
		"type":     "started",
		"provider": session.Provider(),
		"model":    session.Model(),
	})

	sampleRate := count(held.SampleRate)
	if sampleRate <= 0 {
		sampleRate = defaultSampleRate
	}

	// The two directions run at once: audio keeps arriving while transcripts come back,
	// and a reader that waited for each would transcribe at the speed of the answers.
	cost := unitCostFrom(ctx)
	var writing sync.WaitGroup
	writing.Add(1)
	go func() {
		defer writing.Done()
		for event := range session.Events() {
			if failover, ok := event.(stt.Failover); ok {
				// The caller hears only of the next model; the vendor's reason is said here.
				s.logger.Info("the transcriber refused the session, the next model took it over",
					"app_id", request.CustomerID, "call", request.CallID, "from", failover.From,
					"provider", failover.Provider, "model", failover.Model, "error", failover.Err)
			}
			if encoded, ok := sttFrame(event); ok {
				// A settled transcript ends a turn, which is the unit a transcriber bills.
				if transcript, settled := event.(stt.Transcript); settled && transcript.Final() {
					cost.stamp(encoded)
				}
				// After a failed write the loop keeps reading and drops the events. The session stops at the
				// first event nobody takes, and what it would have billed after that is lost. The connection
				// fails every later write at once, so the dropped events cost no I/O.
				_ = out.frame(encoded)
			}
		}
	}()

	var unpaid error
	speaker := stt.Participant{ID: "caller"}
	for {
		kind, payload, err := out.connection.ReadMessage()
		if err != nil {
			out.stopped = err
			break
		}
		if kind != websocket.BinaryMessage {
			// The only text frame that means anything mid-stream is a request to stop,
			// which is what closing the socket already says. Anything else is ignored
			// rather than treated as audio.
			continue
		}
		pcm := audio.FromBytes(payload, sampleRate, 1)
		if err := session.ProcessAudio(pcm, speaker); err != nil {
			if _, refused := moneyError(err); refused {
				// The session has ended. The caller is told why after its last transcript.
				unpaid = err
				break
			}
			out.failed(err)
		}
	}

	session.Close()
	writing.Wait()
	return unpaid
}

// maxUtteranceIDLength is the longest id, in bytes, that a speak frame may carry. The session
// remembers the last 256 ids it settled, so an id of megabytes would stay in memory for as long as
// the socket is open. It is the length a request_id may have on the HTTP API (maxEchoedID).
const maxUtteranceIDLength = maxEchoedID

// errUtteranceIDTooLong answers a speak frame whose id is over maxUtteranceIDLength.
var errUtteranceIDTooLong = invalidRequest(fmt.Sprintf(
	"the id of the speak frame must have %d bytes or fewer", maxUtteranceIDLength))

// streamTTS speaks what the caller sends and returns the audio as binary frames.
func (s *Server) streamTTS(
	ctx context.Context,
	out *socket,
	request routing.Request,
	held options.TTS,
) error {
	// A start frame is options the same way a stored config is, so a retention nothing
	// could be measured against is refused rather than ignored.
	if err := held.Validate(); err != nil {
		return startRefused{err}
	}

	session, err := s.streams.TTS.Start(ctx, ttsrouter.Request{
		CustomerID:    request.CustomerID,
		AgentID:       request.AgentID,
		CallID:        request.CallID,
		Tags:          request.Tags,
		Target:        held.Target,
		LanguageHints: held.Languages,
		Voice:         held.Voice,
		Options:       held,
	})
	if err != nil {
		return err
	}
	defer session.Close()

	started := frame{
		"type":      "started",
		"provider":  session.Provider(),
		"model":     session.Model(),
		"streaming": session.Streaming(),
	}
	// The voice speaking, its default included, so a caller can see one it did not ask for.
	if voice := session.Voice(); voice != "" {
		started["voice"] = voice
	}
	out.frame(started)

	cost := unitCostFrom(ctx)
	var writing sync.WaitGroup
	writing.Add(1)
	go func() {
		defer writing.Done()
		for event := range session.Events() {
			// After a failed write the loop keeps reading and drops the events. The session stops at the
			// first event nobody takes, and what it would have billed after that is lost. The connection
			// fails every later write at once, so the dropped events cost no I/O.
			_ = writeTTS(out, event, cost)
		}
	}()

	for {
		var command struct {
			Type string `json:"type"`
			ID   string `json:"id"`
			Text string `json:"text"`
			// Final closes the utterance. A caller streaming a sentence a word at a time
			// sends false until the last piece.
			Final    *bool  `json:"final"`
			Voice    string `json:"voice"`
			Language string `json:"language"`
		}
		if err := out.readJSON(&command); err != nil {
			break
		}

		switch command.Type {
		case "speak":
			if len(command.ID) > maxUtteranceIDLength {
				out.failed(errUtteranceIDTooLong)
				continue
			}
			final := true
			if command.Final != nil {
				final = *command.Final
			}
			if err := session.Synthesize(tts.Request{
				ID:       command.ID,
				Text:     command.Text,
				Voice:    command.Voice,
				Language: command.Language,
				Final:    final,
			}); err != nil {
				out.failed(err)
			}
		case "interrupt":
			if err := session.Interrupt(); err != nil {
				out.failed(err)
			}
		}
	}

	session.Close()
	writing.Wait()
	return nil
}

// streamLLM answers completions for a caller holding its own conversation.
func (s *Server) streamLLM(
	ctx context.Context,
	out *socket,
	request routing.Request,
	held options.LLM,
	turns *streamTurnLogger,
) error {
	if err := held.Validate(); err != nil {
		return startRefused{err}
	}
	session, err := s.streams.LLM.Start(ctx, llmrouter.Request{
		CustomerID:    request.CustomerID,
		Caller:        request.Caller,
		AgentID:       request.AgentID,
		CallID:        request.CallID,
		Tags:          request.Tags,
		Region:        held.DataPolicy.Region,
		Target:        held.Target,
		Providers:     held.Providers,
		LanguageHints: nil,
		DataPolicy:    held.DataPolicy,
	})
	if err != nil {
		return err
	}
	defer session.Close()

	out.frame(frame{
		"type":         "started",
		"provider":     session.Provider(),
		"model":        session.Model(),
		"tool_history": true,
	})

	// Each response is drained by a goroutine of its own, since a caller may have several
	// in flight and each one arrives on its own stream. The socket serialises the frames.
	type activeLLM struct {
		stream      *llm.Stream
		interrupted atomic.Bool
	}
	var writing sync.WaitGroup
	var mu sync.Mutex
	inFlight := map[string]*activeLLM{}

	for {
		var command respond
		if err := out.readJSON(&command); err != nil {
			break
		}

		switch command.Type {
		case "respond":
			params, err := command.params(held)
			if err != nil {
				out.failed(invalidRequest(err.Error()))
				continue
			}
			if llm.HasImage(params.Input) && !session.Capabilities().Accepts(llm.ModalityImage) {
				out.failed(invalidRequest(fmt.Sprintf("the model %q does not accept %s input",
					session.Model(), llm.ModalityImage)))
				continue
			}
			startedAt := time.Now()
			ordinal := turns.nextOrdinal()
			var timingMu sync.Mutex
			var timing *llm.CallTiming
			if turns != nil {
				params.OnTiming = func(call llm.CallTiming) {
					timingMu.Lock()
					copied := call
					timing = &copied
					timingMu.Unlock()
				}
			}
			// Responses overlap, so a backend's each add up what they cost apart.
			asked := ctx
			var spent *routing.Spent
			if unitCostFrom(ctx) != nil {
				asked, spent = routing.WithSpent(ctx)
			}
			stream, err := session.Create(asked, params)
			if err != nil {
				timingMu.Lock()
				recorded := timing
				timingMu.Unlock()
				turns.logLLMCreateFailure(command.ID, ordinal, startedAt, params, session.Provider(), session.Model(), recorded, err)
				out.failed(err)
				continue
			}

			active := &activeLLM{stream: stream}
			mu.Lock()
			inFlight[command.ID] = active
			mu.Unlock()

			writing.Add(1)
			go func(id string, ordinal int, startedAt time.Time, params llm.ResponseParams, active *activeLLM, spent *routing.Spent, timingMu *sync.Mutex, timing **llm.CallTiming) {
				defer writing.Done()
				defer active.stream.Close()

				var completed *llm.Response
				var failureErr error
				writeFailed := false
				for active.stream.Next() {
					event := active.stream.Current()
					if failed, ok := event.(llm.ResponseFailed); ok {
						failureErr = failed.Err
					}
					if done, ok := event.(llm.ResponseCompleted); ok {
						copied := done.Response
						completed = &copied
					}
					if writeFailed {
						continue
					}
					encoded, ok := llmFrame(event)
					if !ok {
						continue
					}
					if _, done := event.(llm.ResponseCompleted); done {
						stampSpent(encoded, spent)
					}
					if err := out.frame(encoded); err != nil {
						writeFailed = true
						_ = active.stream.Close()
					}
				}

				timingMu.Lock()
				recorded := *timing
				timingMu.Unlock()
				turns.logLLMResponse(id, ordinal, startedAt, params, session.Provider(), session.Model(), completed, recorded, failureErr, active.interrupted.Load())

				mu.Lock()
				delete(inFlight, id)
				mu.Unlock()
			}(command.ID, ordinal, startedAt, params, active, spent, &timingMu, &timing)

		case "interrupt":
			mu.Lock()
			for _, id := range command.ResponseIDs {
				if active, running := inFlight[id]; running {
					active.interrupted.Store(true)
					active.stream.Close()
				}
			}
			mu.Unlock()
		}
	}

	// Closing the session abandons whatever is still being generated, which is what lets
	// each drainer reach the end of its stream and write its last frame.
	session.Close()
	writing.Wait()
	return nil
}

// streamSTS holds a conversation between the caller's audio and one native audio model.
//
// Both directions carry binary and JSON at once: the caller's PCM goes up alongside typed
// turns and tool results, and the model's voice comes down alongside what it heard, what
// it said and what it wants run. Neither of the other sockets' read loops fits, since one
// drops text and the other cannot read binary, so this one reads every frame and looks at
// its kind.
func (s *Server) streamSTS(
	ctx context.Context,
	out *socket,
	request routing.Request,
	held options.STS,
	tools []llm.Tool,
	sampleRate int,
	turns *streamTurnLogger,
) error {
	// A start frame is options the same way a stored config is, so a turn detector
	// nothing recognises is refused rather than ignored.
	if err := held.Validate(); err != nil {
		return startRefused{err}
	}

	spent := routing.SpentFrom(ctx)
	if turns != nil && spent == nil {
		ctx, spent = routing.WithSpent(ctx)
	}

	session, err := s.streams.STS.Start(ctx, stsrouter.Request{
		CustomerID:    request.CustomerID,
		Caller:        request.Caller,
		AgentID:       request.AgentID,
		CallID:        request.CallID,
		Tags:          request.Tags,
		Target:        held.Target,
		LanguageHints: held.Languages,
		Tools:         tools,
		Options:       held,
	})
	if err != nil {
		return err
	}
	defer session.Close()

	// Sent only now, once the model has taken its configuration: a caller told the
	// session is ready is not told early.
	out.frame(frame{
		"type":        "started",
		"provider":    session.Provider(),
		"model":       session.Model(),
		"sample_rate": session.SampleRate(),
	})

	if sampleRate <= 0 {
		sampleRate = defaultSampleRate
	}
	updates := newCallUpdates(session, held.Instructions, s.logger)
	cost := unitCostFrom(ctx)
	stsTurns := newSTSTurnTracker(turns, spent, session.Provider(), session.Model())

	var writing sync.WaitGroup
	writing.Add(1)
	go func() {
		defer writing.Done()
		for event := range session.Events() {
			updates.heard(event)
			stsTurns.observe(event)
			if failed, ok := event.(sts.Error); ok && stsRefusedUnpaid(failed.Err) {
				// streamSTS returns or writes the refusal from the failed send directly;
				// skipping the mirrored Events() error avoids sending a duplicate error frame.
				continue
			}
			// After a failed write the loop keeps reading and drops the events. The session stops at the
			// first event nobody takes, and what it would have billed after that is lost. The connection
			// fails every later write at once, so the dropped events cost no I/O.
			_ = writeSTS(out, event, cost)
		}
	}()

	// A vendor session is billed for every minute it is held open, silent or not, so a
	// caller that vanished without closing the socket is found out by a missed pong
	// rather than by the vendor's own timeout. The other sockets hold cheaper things.
	stop := make(chan struct{})
	defer close(stop)
	out.connection.SetReadDeadline(time.Now().Add(pongWait))
	out.connection.SetPongHandler(func(string) error {
		return out.connection.SetReadDeadline(time.Now().Add(pongWait))
	})
	go func() {
		ticker := time.NewTicker(pongWait / 2)
		defer ticker.Stop()
		for {
			select {
			case <-ticker.C:
				if err := out.ping(); err != nil {
					return
				}
			case <-stop:
				return
			}
		}
	}()

	var unpaid error
	speaker := stt.Participant{ID: "caller"}
	for {
		kind, payload, err := out.connection.ReadMessage()
		if err != nil {
			out.stopped = err
			break
		}
		out.connection.SetReadDeadline(time.Now().Add(pongWait))

		if kind == websocket.BinaryMessage {
			pcm := audio.FromBytes(payload, sampleRate, 1)
			if err := session.ProcessAudio(pcm, speaker); err != nil {
				if _, refused := moneyError(err); refused {
					unpaid = err
					break
				}
				out.failed(err)
			}
			continue
		}

		var command converse
		if err := json.Unmarshal(payload, &command); err != nil {
			out.failed(errUnreadableFrame)
			continue
		}
		if err := command.apply(session, updates, out, speaker); err != nil {
			if _, refused := moneyError(err); refused {
				unpaid = err
				break
			}
			out.failed(err)
		} else {
			switch command.Type {
			case "text":
				stsTurns.typed(command.Text)
			case "frame":
				stsTurns.framed()
			}
		}
	}

	session.Close()
	writing.Wait()
	stsTurns.close()
	return unpaid
}

// stsRefusedUnpaid reports a non-transient money or daily-quota refusal that stsrouter.Session
// emits on Events() when unpaid closes the session.
func stsRefusedUnpaid(err error) bool {
	return (policy.Code(err) != "" && !policy.Transient(err)) || errors.Is(err, quota.ErrExhausted)
}

// converse is a JSON frame on the speech-to-speech socket. Type says which fields matter.
type converse struct {
	Type string `json:"type"`
	// Text is a typed turn.
	Text string `json:"text"`
	// Instructions and Tools change the session, where the model allows it.
	Instructions string     `json:"instructions"`
	Tools        []llm.Tool `json:"tools"`
	// ImageURL is a frame for a model that sees, as a data URI.
	ImageURL string `json:"image_url"`
	// ToolCallID, Output and Error answer a tool call, in the words the session socket
	// uses for the same thing. ToolCallID also names the call a tool_update (Text, with
	// Verbatim to say it as written) or a tool_hold is about.
	ToolCallID string          `json:"tool_call_id"`
	Output     json.RawMessage `json:"output"`
	Error      string          `json:"error"`
	Verbatim   bool            `json:"verbatim"`
	// PlayedMs is how much of the reply the listener heard before interrupting. Zero
	// leaves it to the provider's own count.
	PlayedMs int `json:"played_ms"`
}

// apply carries out one frame against the session. What the model cannot do comes back as
// an error, which the caller is told about rather than left to wonder.
func (c converse) apply(session *stsrouter.Session, updates *callUpdates, out *socket, speaker stt.Participant) error {
	switch c.Type {
	case "text":
		return session.SendText(c.Text, speaker)
	case "instructions":
		if err := session.SetInstructions(c.Instructions); err != nil {
			return err
		}
		updates.setInstructions(c.Instructions)
		return nil
	case "tools":
		return session.SetTools(c.Tools)
	case "frame":
		image, err := imageFromURL(c.ImageURL, "")
		if err != nil {
			return invalidContent(err)
		}
		return session.SendFrame(image)
	case "tool_result":
		parts, err := parseToolOutput(c.Output)
		if err != nil {
			return invalidContent(err)
		}
		var text string
		for _, part := range parts {
			if part.Image != nil {
				return invalidRequest("the output of a tool_result for a speech-to-speech model must be text: remove the image")
			}
			text += part.Text
		}
		var failure error
		if c.Error != "" {
			failure = errors.New(c.Error)
		}
		updates.answered(c.ToolCallID)
		return session.Answer(c.ToolCallID, text, failure)
	case "tool_update":
		updates.update(c.ToolCallID, strings.TrimSpace(c.Text), c.Verbatim)
		return nil
	case "tool_hold":
		// A call the model is still waiting on is held. One it cancelled or was answered
		// for is refused as a cancel, so the function asking is not left waiting.
		if updates.holds(c.ToolCallID) {
			return out.frame(frame{"type": "tool_held", "id": c.ToolCallID})
		}
		return out.frame(frame{"type": "tool_cancel", "ids": []string{c.ToolCallID}})
	case "interrupt":
		return session.Interrupt(c.PlayedMs)
	default:
		return invalidRequest(fmt.Sprintf("the frame type %q does not exist", quote.Value(c.Type)))
	}
}

// stsAudioHeader is the size of the header on every speech-to-speech audio frame: the
// sample rate as a little-endian uint32, the channel count as a uint16, the header version
// as a uint16, then the reply's generation and the chunk's index as uint32s.
const stsAudioHeader = 16

// stsAudioVersion is the header's version, so a client can tell this envelope from one a
// later change makes.
const stsAudioVersion = 1

// stsAudioMessage frames one chunk of the model's speech so that it describes itself.
//
// The voice socket's header carries only the format. This one also says which reply the
// chunk belongs to, because a model learns of a barge-in one round trip after the caller
// and the chunks in that gap arrive after the reply has been reported cut off. A client
// that knows the generation drops them; one that only knew the format would play them as
// a tail on the words the caller talked over.
func stsAudioMessage(chunk sts.AudioChunk) []byte {
	payload := chunk.Audio.Bytes()
	message := make([]byte, stsAudioHeader+len(payload))
	binary.LittleEndian.PutUint32(message[0:4], uint32(chunk.Audio.SampleRate))
	binary.LittleEndian.PutUint16(message[4:6], uint16(chunk.Audio.Channels))
	binary.LittleEndian.PutUint16(message[6:8], stsAudioVersion)
	binary.LittleEndian.PutUint32(message[8:12], uint32(chunk.Generation))
	binary.LittleEndian.PutUint32(message[12:16], uint32(chunk.Index))
	copy(message[stsAudioHeader:], payload)
	return message
}

// writeSTS sends one conversation event: binary for the model's voice, JSON for everything
// it heard, said and asked for.
func writeSTS(out *socket, event sts.Event, cost *unitCost) error {
	switch typed := event.(type) {
	case sts.AudioChunk:
		return out.binary(stsAudioMessage(typed))
	case sts.SpeechStarted:
		encoded := frame{"type": "speech_started", "participant": typed.Participant.ID}
		if typed.ItemID != "" {
			encoded["segment_id"] = typed.ItemID
		}
		if typed.AudioStartMs != nil {
			encoded["audio_start_ms"] = *typed.AudioStartMs
		}
		return out.frame(encoded)
	case sts.SpeechStopped:
		encoded := frame{"type": "speech_stopped", "participant": typed.Participant.ID}
		if typed.ItemID != "" {
			encoded["segment_id"] = typed.ItemID
		}
		if typed.AudioEndMs != nil {
			encoded["audio_end_ms"] = *typed.AudioEndMs
		}
		if typed.Answered {
			encoded["answered"] = true
		}
		return out.frame(encoded)
	case sts.InputTranscript:
		encoded := frame{
			"type":        "input_transcript",
			"participant": typed.Participant.ID,
			"mode":        string(typed.Mode),
			"text":        typed.Text,
			"language":    typed.Language,
		}
		stampTranscriptMeta(encoded, typed.SegmentID, typed.EventID, typed.Revision, typed.Snapshot, typed.ProviderFinality, typed.GroupClosed, typed.CaptureStatus, typed.StartMs, typed.EndMs)
		return out.frame(encoded)
	case sts.OutputTranscript:
		encoded := frame{
			"type": "output_transcript",
			"id":   typed.ResponseID,
			"mode": string(typed.Mode),
			"text": typed.Text,
		}
		if typed.Generation > 0 {
			encoded["generation"] = typed.Generation
		}
		stampTranscriptMeta(encoded, typed.SegmentID, typed.EventID, typed.Revision, typed.Snapshot, typed.ProviderFinality, typed.GroupClosed, typed.CaptureStatus, typed.StartMs, typed.EndMs)
		return out.frame(encoded)
	case sts.ResponseStarted:
		return out.frame(frame{"type": "response_started", "id": typed.ResponseID, "generation": typed.Generation})
	case sts.ResponseComplete:
		encoded := frame{
			"type":                  "response_complete",
			"id":                    typed.ResponseID,
			"generation":            typed.Generation,
			"provider":              typed.Provider,
			"model":                 typed.Model,
			"interrupted":           typed.Interrupted,
			"audio_duration_ms":     typed.AudioDurationMs,
			"time_to_first_byte_ms": typed.TimeToFirstByteMs,
			"response_time_ms":      typed.ResponseTimeMs,
			"input_tokens":          typed.Usage.InputTokens,
			"cached_input_tokens":   typed.Usage.CachedInputTokens,
			"output_tokens":         typed.Usage.OutputTokens,
			"input_audio_tokens":    typed.Usage.InputAudioTokens,
			"output_audio_tokens":   typed.Usage.OutputAudioTokens,
		}
		if typed.Text != "" {
			encoded["text"] = typed.Text
		}
		if typed.Usage.InputTextTokens > 0 {
			encoded["input_text_tokens"] = typed.Usage.InputTextTokens
		}
		if typed.Usage.OutputTextTokens > 0 {
			encoded["output_text_tokens"] = typed.Usage.OutputTextTokens
		}
		if typed.Usage.ReasoningTokens > 0 {
			encoded["reasoning_tokens"] = typed.Usage.ReasoningTokens
		}
		cost.stamp(encoded)
		return out.frame(encoded)
	case sts.ToolCall:
		return out.frame(frame{
			"type":      "tool_call",
			"id":        typed.CallID,
			"response":  typed.ResponseID,
			"name":      typed.Name,
			"arguments": typed.Arguments,
		})
	case sts.ToolCancel:
		return out.frame(frame{"type": "tool_cancel", "ids": typed.CallIDs})
	case sts.SessionExpiring:
		return out.frame(frame{"type": "session_expiring", "time_left_ms": typed.TimeLeft.Milliseconds()})
	case sts.Error:
		return out.frame(errorFrame(socketFailure(typed.Err), frame{
			"id":      typed.ResponseID,
			"context": typed.Context,
			"fatal":   typed.Fatal,
		}))
	default:
		return nil
	}
}

func stampTranscriptMeta(
	encoded frame,
	segmentID, eventID string,
	revision int,
	snapshot string,
	finality sts.Finality,
	groupClosed bool,
	status sts.CaptureStatus,
	startMs, endMs *int64,
) {
	if segmentID != "" {
		encoded["segment_id"] = segmentID
	}
	if eventID != "" {
		encoded["event_id"] = eventID
	}
	if revision > 0 {
		encoded["revision"] = revision
		encoded["snapshot"] = snapshot
	}
	if finality != "" {
		encoded["provider_finality"] = string(finality)
	}
	encoded["group_closed"] = groupClosed
	if status != "" {
		encoded["capture_status"] = string(status)
	}
	if startMs != nil {
		encoded["start_ms"] = *startMs
	}
	if endMs != nil {
		encoded["end_ms"] = *endMs
	}
}

type wireToolCall struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Arguments string `json:"arguments"`
	Signature string `json:"signature,omitempty"`
}

// wireReasoning is one block of an assistant turn's thinking, as a reasoning or complete
// frame reports it and a respond frame replays it. A provider that takes thinking back
// (Anthropic) sends the signed blocks again unchanged; one without a signature or redacted
// is not sent.
type wireReasoning struct {
	Text      string `json:"text,omitempty"`
	Signature string `json:"signature,omitempty"`
	Redacted  string `json:"redacted,omitempty"`
	// AfterToolCalls is how many of the turn's tool_calls came before the block.
	AfterToolCalls int `json:"after_tool_calls,omitempty"`
	// AfterText is how many bytes of the turn's text (UTF-8) came before a block that no
	// tool call preceded. A block after a call follows all of the text, and has none.
	AfterText int `json:"after_text,omitempty"`
}

func (w wireReasoning) block() llm.ReasoningBlock {
	return llm.ReasoningBlock{Text: w.Text, Signature: w.Signature, Redacted: w.Redacted, AfterToolCalls: w.AfterToolCalls, AfterText: w.AfterText}
}

func wireBlock(b llm.ReasoningBlock) wireReasoning {
	return wireReasoning{Text: b.Text, Signature: b.Signature, Redacted: b.Redacted, AfterToolCalls: b.AfterToolCalls, AfterText: b.AfterText}
}

// replayable checks that a turn's reasoning names places the turn has, in order: a replay
// puts each block exactly there, and a block moved is one Claude refuses.
func replayable(reasoning []wireReasoning, text string, calls int) error {
	calledBefore, textBefore := 0, 0
	for _, block := range reasoning {
		switch {
		case block.AfterToolCalls < 0 || block.AfterToolCalls > calls:
			return fmt.Errorf("reasoning.after_tool_calls must be from 0 to %d", calls)
		case block.AfterText < 0 || block.AfterText > len(text) || block.AfterText < len(text) && !utf8.RuneStart(text[block.AfterText]):
			return fmt.Errorf("reasoning.after_text must be from 0 to %d and at the start of a UTF-8 character", len(text))
		case block.AfterToolCalls > 0 && block.AfterText != 0:
			return errors.New("reasoning.after_text must be 0 if reasoning.after_tool_calls is more than 0")
		case block.AfterToolCalls < calledBefore || block.AfterToolCalls == calledBefore && block.AfterText < textBefore:
			return errors.New("the reasoning blocks must be in the order that the model wrote them")
		}
		calledBefore, textBefore = block.AfterToolCalls, block.AfterText
	}
	return nil
}

// respond is a frame on the language-model socket: either one response to generate or a
// list of responses to abandon.
//
// It carries the whole of what a response can be asked for rather than a corner of it,
// because a routed completion should be able to call a tool or cache a prompt prefix the
// way a session's can. Anything it leaves out falls back to the socket's options, which
// fall back to its config.
type respond struct {
	Type string `json:"type"`
	ID   string `json:"id"`
	// ResponseIDs are the responses an interrupt frame abandons.
	ResponseIDs []string `json:"response_ids"`

	Instructions string `json:"instructions"`
	Messages     []struct {
		Role       string          `json:"role"`
		Content    json.RawMessage `json:"content"`
		ToolCalls  []wireToolCall  `json:"tool_calls,omitempty"`
		Reasoning  []wireReasoning `json:"reasoning,omitempty"`
		ToolCallID string          `json:"tool_call_id,omitempty"`
	} `json:"messages"`
	Tools      []llm.Tool `json:"tools"`
	ToolChoice string     `json:"tool_choice"`
	// MaxTokens is the older name for the same cap, kept so a caller written before
	// max_output_tokens keeps working.
	MaxTokens          int               `json:"max_tokens"`
	MaxOutputTokens    int               `json:"max_output_tokens"`
	Temperature        *float64          `json:"temperature"`
	ReasoningEffort    string            `json:"reasoning_effort"`
	Format             string            `json:"format"`
	Verbosity          string            `json:"verbosity"`
	Store              *bool             `json:"store"`
	PreviousResponseID string            `json:"previous_response_id"`
	Conversation       string            `json:"conversation"`
	PromptCacheKey     string            `json:"prompt_cache_key"`
	Metadata           map[string]string `json:"metadata"`
	// AnthropicBeta, Thinking and ContextManagement reach a Claude model as the caller sent
	// them, and no other model.
	AnthropicBeta     []string       `json:"anthropic_beta"`
	Thinking          map[string]any `json:"thinking"`
	ContextManagement map[string]any `json:"context_management"`
}

// params turns the frame into a response to generate, with the socket's options behind
// anything it did not name.
func (r respond) params(held options.LLM) (llm.ResponseParams, error) {
	messages := make([]llm.Message, 0, len(r.Messages))
	// A caller asking for per-turn control wrote its system turns as turns; any other
	// caller's are told on the user's side, as they always were.
	relayed := slices.Contains(r.AnthropicBeta, llm.PerTurnControlBeta)
	for _, message := range r.Messages {
		text, parts, err := parseContent(message.Content)
		if err != nil {
			return llm.ResponseParams{}, err
		}
		item := llm.Message{Role: llm.Role(message.Role), ToolCallID: message.ToolCallID}
		item.Relayed = relayed && item.Role == llm.System
		if len(message.ToolCalls) > 0 && item.Role != llm.Assistant {
			return llm.ResponseParams{}, errors.New("only a message with the role assistant can have tool_calls")
		}
		if len(message.Reasoning) > 0 && item.Role != llm.Assistant {
			return llm.ResponseParams{}, errors.New("only a message with the role assistant can have reasoning")
		}
		said := text
		if len(parts) > 0 {
			said = llm.TextOf(parts)
		}
		if err := replayable(message.Reasoning, said, len(message.ToolCalls)); err != nil {
			return llm.ResponseParams{}, err
		}
		for _, block := range message.Reasoning {
			item.ReasoningBlocks = append(item.ReasoningBlocks, block.block())
		}
		if item.ToolCallID != "" && item.Role != llm.ToolResult {
			return llm.ResponseParams{}, errors.New("only a message with the role tool can have tool_call_id")
		}
		if item.Role == llm.ToolResult && item.ToolCallID == "" {
			return llm.ResponseParams{}, errors.New("a message with the role tool must have tool_call_id")
		}
		for _, call := range message.ToolCalls {
			if call.ID == "" || call.Name == "" || !json.Valid([]byte(call.Arguments)) {
				return llm.ResponseParams{}, errors.New("each tool call must have id, name and arguments that are valid JSON")
			}
			item.ToolCalls = append(item.ToolCalls, llm.ToolCall{ID: call.ID, Name: call.Name, Arguments: call.Arguments, Signature: call.Signature})
		}
		if len(parts) > 0 {
			item.Parts = parts
		} else {
			item.Content = text
		}
		messages = append(messages, item)
	}

	params := llm.ResponseParams{
		ID:                 r.ID,
		Instructions:       fallback(r.Instructions, held.Instructions),
		Input:              messages,
		Tools:              r.Tools,
		ToolChoice:         fallback(r.ToolChoice, held.ToolChoice),
		MaxOutputTokens:    firstSet(r.MaxOutputTokens, r.MaxTokens, count(held.MaxOutputTokens)),
		Temperature:        pick(r.Temperature, held.Temperature),
		Reasoning:          thinking(r.Thinking, fallback(r.ReasoningEffort, held.ReasoningEffort)),
		Store:              truthy(pick(r.Store, held.Store)),
		PreviousResponseID: r.PreviousResponseID,
		Conversation:       r.Conversation,
		PromptCacheKey:     fallback(r.PromptCacheKey, held.PromptCacheKey),
		Metadata:           r.Metadata,
		Anthropic: llm.AnthropicParams{
			Betas: r.AnthropicBeta, Thinking: r.Thinking, ContextManagement: r.ContextManagement,
		},
	}
	params.Text = llm.TextParams{
		Format:    socketFormat(fallback(r.Format, held.Format)),
		Verbosity: fallback(r.Verbosity, held.Verbosity),
	}
	if len(params.Metadata) == 0 {
		params.Metadata = held.Metadata
	}
	return params, nil
}

// thinking is how hard to think, capped by the budget_tokens of Anthropic's thinking field
// when the caller sent one.
func thinking(field map[string]any, effort string) llm.ReasoningParams {
	params := llm.ReasoningParams{Effort: effort}
	// A JSON number decoded into any is a float64.
	if budget, ok := field["budget_tokens"].(float64); ok && budget > 0 && field["type"] == "enabled" {
		params.MaxTokens = int(budget)
	}
	return params
}

// socketFormat is the format a socket caller named. json_schema needs a schema a socket
// cannot carry, so it is prose, as it was before the format existed.
func socketFormat(name string) llm.TextFormat {
	if format := llm.TextFormat(name); format != llm.FormatJSONSchema {
		return format
	}
	return llm.FormatText
}

// fallback, firstSet and pick are what "the frame wins, then the socket's options, then
// the provider's own default" looks like for the three kinds of field a response has.
func fallback(named, held string) string {
	if named != "" {
		return named
	}
	return held
}

func firstSet(values ...int) int {
	for _, value := range values {
		if value > 0 {
			return value
		}
	}
	return 0
}

func pick[T any](named, held *T) *T {
	if named != nil {
		return named
	}
	return held
}

// defaultSampleRate is what every provider here transcribes at.
const defaultSampleRate = 16000

// readStart waits for the frame that says what the socket is for.
//
// A frame naming a config need not name a target, because the config it names may hold
// one. A frame naming neither is refused: nothing about it says what to route to.
func readStart(out *socket, modality routing.Modality) (start, error) {
	out.connection.SetReadDeadline(time.Now().Add(startWait))
	defer out.connection.SetReadDeadline(time.Time{})

	var opening start
	if err := out.readJSON(&opening); err != nil {
		return start{}, errors.New("the socket opens with a start frame naming the target")
	}
	if opening.Type != "" && opening.Type != "start" {
		return start{}, startRefused{errors.New("the first frame must be a start frame")}
	}
	if !opening.names(modality) && opening.ConfigID == "" {
		return start{}, startRefused{fmt.Errorf("the start frame must set target, %s.target or config_id", modality)}
	}
	return opening, nil
}

// names reports whether the frame names what to route to: at its top, or in the option
// block of the socket's own modality, which is where the SDKs send it. A target in another
// modality's block says nothing about this socket.
func (s start) names(modality routing.Modality) bool {
	if s.Target != "" {
		return true
	}
	switch modality {
	case routing.STT:
		return s.STT.Target != ""
	case routing.TTS:
		return s.TTS.Target != ""
	case routing.LLM:
		return s.LLM.Target != ""
	case routing.STS:
		return s.STS.Target != ""
	default:
		return false
	}
}

// sttFrame renders a transcription event.
func sttFrame(event stt.Event) (frame, bool) {
	switch typed := event.(type) {
	case stt.Transcript:
		encoded := frame{
			"type":       "transcript",
			"text":       typed.Text,
			"final":      typed.Final(),
			"confidence": typed.Confidence,
			"language":   typed.Language,
			// The voice the provider heard, for the models that tell one voice on a track
			// from another. Empty from the rest, which is what a caller asking who spoke
			// has to be able to tell from a label.
			"speaker":            typed.Speaker,
			"provider":           typed.Provider,
			"model":              typed.Model,
			"processing_time_ms": typed.ProcessingTimeMs,
			"audio_duration_ms":  typed.AudioDurationMs,
		}
		if len(typed.Words) > 0 {
			encoded["words"] = sttWordFrames(typed.Words)
		}
		return encoded, true
	case stt.Error:
		return errorFrame(socketFailure(typed.Err), frame{
			"context": typed.Context,
			"fatal":   typed.Fatal,
		}), true
	case stt.Failover:
		// The next model took the socket over: the caller is told which one transcribes
		// now the way it was told the first, and the refusal itself is not passed on.
		return frame{
			"type":     "started",
			"provider": typed.Provider,
			"model":    typed.Model,
		}, true
	default:
		return nil, false
	}
}

// sttWordFrames encodes streaming word-level metadata (including per-word language on
// Deepgram Flux 1.5 multilingual) without adding empty fields that have no meaning on the
// streaming path.
func sttWordFrames(words []stt.Word) []frame {
	out := make([]frame, len(words))
	for i, w := range words {
		item := frame{
			"text":       w.Text,
			"confidence": w.Confidence,
		}
		if w.Language != "" {
			item["language"] = w.Language
		}
		if w.StartMs > 0 || w.EndMs > 0 {
			item["start_ms"] = w.StartMs
			item["end_ms"] = w.EndMs
		}
		if w.Speaker != "" {
			item["speaker"] = w.Speaker
		}
		out[i] = item
	}
	return out
}

// audioHeader is the size of the header on every audio frame: a sample rate as a
// little-endian uint32, a channel count as a uint16, and two bytes held back so the
// samples that follow stay aligned.
const audioHeader = 8

// audioMessage frames one chunk of speech so that it describes itself.
//
// The rate is whatever the provider that spoke chose, and providers disagree, so a client
// told the rate once at the start would mis-play the first session that fell over to
// another voice. Eight bytes ahead of a chunk of audio is cheaper than the base64 it would
// take to say the same thing in JSON.
func audioMessage(pcm audio.PcmData) []byte {
	payload := pcm.Bytes()
	message := make([]byte, audioHeader+len(payload))
	binary.LittleEndian.PutUint32(message[0:4], uint32(pcm.SampleRate))
	binary.LittleEndian.PutUint16(message[4:6], uint16(pcm.Channels))
	copy(message[audioHeader:], payload)
	return message
}

// writeTTS sends one synthesis event, which is binary for audio and JSON for everything
// else. Audio goes out as raw little-endian PCM16 behind a small header rather than base64
// in a JSON field, because a voice is the one thing here worth not doubling in size.
func writeTTS(out *socket, event tts.Event, cost *unitCost) error {
	switch typed := event.(type) {
	case tts.AudioChunk:
		return out.binary(audioMessage(typed.Audio))
	case tts.SynthesisComplete:
		complete := frame{
			"type":                  "synthesis_complete",
			"id":                    typed.SynthesisID,
			"provider":              typed.Provider,
			"model":                 typed.Model,
			"characters":            typed.Characters,
			"audio_duration_ms":     typed.AudioDurationMs,
			"time_to_first_byte_ms": typed.TimeToFirstByteMs,
			"synthesis_time_ms":     typed.SynthesisTimeMs,
			"interrupted":           typed.Interrupted,
		}
		// One utterance is the unit a voice bills.
		cost.stamp(complete)
		return out.frame(complete)
	case tts.Error:
		return out.frame(errorFrame(socketFailure(typed.Err), frame{
			"id":      typed.SynthesisID,
			"context": typed.Context,
			"fatal":   typed.Fatal,
		}))
	default:
		return nil
	}
}

// llmFrame renders a response event.
func llmFrame(event llm.Event) (frame, bool) {
	switch typed := event.(type) {
	case llm.OutputTextDelta:
		return frame{"type": "delta", "id": typed.ResponseID, "text": typed.Delta}, true
	case llm.ReasoningTextDelta:
		return frame{"type": "reasoning_delta", "id": typed.ResponseID, "text": typed.Delta}, true
	case llm.ReasoningBlockDone:
		return frame{"type": "reasoning", "id": typed.ResponseID, "block": wireBlock(typed.Block)}, true
	case llm.ResponseCompleted:
		response := typed.Response
		calls := make([]frame, 0, len(response.ToolCalls))
		for _, call := range response.ToolCalls {
			calls = append(calls, frame{
				"id":        call.ID,
				"name":      call.Name,
				"arguments": call.Arguments,
				"signature": call.Signature,
			})
		}
		complete := frame{
			"type":                   "complete",
			"id":                     response.ID,
			"provider":               response.Provider,
			"model":                  response.Model,
			"status":                 string(response.Status),
			"incomplete_reason":      response.IncompleteReason,
			"text":                   response.OutputText,
			"tool_calls":             calls,
			"input_tokens":           response.Usage.InputTokens,
			"cached_input_tokens":    response.Usage.InputTokensDetails.CachedTokens,
			"cache_write_tokens":     response.Usage.InputTokensDetails.CacheWriteTokens,
			"output_tokens":          response.Usage.OutputTokens,
			"reasoning_tokens":       response.Usage.OutputTokensDetails.ReasoningTokens,
			"time_to_first_token_ms": response.TimeToFirstTokenMs,
		}
		if len(response.ReasoningBlocks) > 0 {
			reasoning := make([]wireReasoning, 0, len(response.ReasoningBlocks))
			for _, block := range response.ReasoningBlocks {
				reasoning = append(reasoning, wireBlock(block))
			}
			complete["reasoning"] = reasoning
		}
		return complete, true
	case llm.ResponseFailed:
		return errorFrame(socketFailure(typed.Err), frame{
			"id":      typed.ResponseID,
			"context": typed.Context,
			"fatal":   typed.Fatal,
		}), true
	default:
		return nil, false
	}
}

// socket serialises writes to one connection.
//
// Both directions of a modality stream produce output: the provider's events are written
// by one goroutine while the frame reader writes failures of its own. Gorilla allows one
// writer at a time, and two would interleave halves of two frames into one unreadable
// message.
type socket struct {
	connection *websocket.Conn
	mu         sync.Mutex
	// started closes once the started frame has gone out, for what must not be said before
	// it. Nil when nothing waits on it.
	started   chan struct{}
	startOnce sync.Once
	// stopped is why the caller's reads stopped: the read's error, or errUnreadableFrame for a
	// frame that is not JSON of the shape read. Only the goroutine reading the socket sets it.
	stopped error
}

// startRefused marks a failure as the caller's start frame refused, for the close_reason of a
// stream socket. It reads as the failure itself, so the caller is sent the same frames. None
// of the failures it marks is a routing.ErrRequest or a refusal about money, so the close code
// is the same too.
type startRefused struct{ error }

// readJSON reads the caller's next frame into v as ReadJSON does, keeping why the caller's
// reads stopped when the read fails or the frame is not JSON of v's shape.
func (s *socket) readJSON(v any) error {
	_, payload, err := s.connection.ReadMessage()
	if err != nil {
		s.stopped = err
		return err
	}
	if err := json.NewDecoder(bytes.NewReader(payload)).Decode(v); err != nil {
		s.stopped = errUnreadableFrame
		return err
	}
	return nil
}

// frame sends one JSON message under the write deadline.
func (s *socket) frame(encoded frame) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.connection.SetWriteDeadline(time.Now().Add(writeWait))
	err := s.connection.WriteJSON(encoded)
	if s.started != nil && encoded["type"] == "started" {
		s.startOnce.Do(func() { close(s.started) })
	}
	return err
}

// binary sends one binary message under the write deadline.
func (s *socket) binary(payload []byte) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.connection.SetWriteDeadline(time.Now().Add(writeWait))
	return s.connection.WriteMessage(websocket.BinaryMessage, payload)
}

// ping asks the caller whether it is still there, under the write deadline.
func (s *socket) ping() error {
	s.mu.Lock()
	defer s.mu.Unlock()

	return s.connection.WriteControl(websocket.PingMessage, nil, time.Now().Add(writeWait))
}

// failed sends a failure to the caller. This is all that the router can do about a failure
// here. The frame has the code and type that an HTTP request is refused with, so a caller can,
// for example, send its user to top up.
func (s *socket) failed(err error) {
	s.frame(errorFrame(socketFailure(err), nil))
}

// end sends the close frame after the last frame. The close code is 1000, or a failure code
// with the code of the failure as the reason. The error frame before it contains the message.
// A request the router
// refused (routing.ErrRequest), or refused for money, is the caller's to change, so it ends
// with 1008, policy violation; any other failure, as often a provider's as a caller's, with
// 1011, an unexpected condition (RFC 6455 section 7.4.1,
// https://www.rfc-editor.org/rfc/rfc6455#section-7.4.1). It returns why the socket closed
// (closedWith).
func (s *socket) end(failure error) socketEnd {
	code, reason := websocket.CloseNormalClosure, ""
	if failure != nil {
		code, reason = websocket.CloseInternalServerErr, socketFailure(failure).Code
		if errors.Is(failure, routing.ErrRequest) {
			code = websocket.ClosePolicyViolation
		}
		if _, refused := moneyError(failure); refused {
			code = websocket.ClosePolicyViolation
		}
	}
	closeSocket(s.connection, code, reason)
	return s.closedWith(failure, code)
}

// closedWith is why the socket closed with code, on failure or once the caller's reads stopped.
// A frame the router could not read, a start frame it would not take (startRefused, or an
// APIError such as a config the caller does not have) and a refusal sent as 1008 are refused.
// Any other failure, a provider's or the router's own (an internal APIError, such as a config
// the database could not read), is server_error.
func (s *socket) closedWith(failure error, code int) socketEnd {
	_, refused := errors.AsType[startRefused](failure)
	answer, answered := errors.AsType[APIError](failure)
	switch {
	case errors.Is(s.stopped, errUnreadableFrame):
		return socketEnd{cause: refusedByRouter, code: code}
	case s.stopped != nil:
		return readEnd(s.stopped)
	case code == websocket.ClosePolicyViolation, refused, answered && answer.Type != ErrorTypeInternal:
		return socketEnd{cause: refusedByRouter, code: code}
	}
	return socketEnd{cause: serverFailed, code: code}
}

// closeSocket sends the close frame after the last frame and reads until the caller answers
// it. It reads the connection, so nothing else may be reading it (gorilla allows one reader).
//
// A connection dropped without a close frame reaches the caller as 1006, and one closed on
// audio the router never read is reset, which can throw away the frames the caller had not
// read yet: the refusal it was waiting for. So the caller is told how the socket ended, and
// what it sends meanwhile is read and dropped. A caller that closed first has had its close
// answered already.
func closeSocket(connection *websocket.Conn, code int, reason string) {
	closeBeforeReader(connection, code, reason, noReader)
}

// noReader stands for a socket's reader that has already stopped.
var noReader = func() <-chan struct{} {
	stopped := make(chan struct{})
	close(stopped)
	return stopped
}()

// closeBeforeReader is closeSocket for a writer whose socket's reader may still be reading.
// That reader takes the caller's answer, which ends its read, so the writer waits for it to
// stop, as long as closeSocket waits for the answer. A reader that stopped first, on a
// command or a frame it could not read, leaves the answer for the writer to read.
func closeBeforeReader[T any](connection *websocket.Conn, code int, reason string, stopped <-chan T) {
	deadline := time.Now().Add(closeWait)
	if err := connection.WriteControl(websocket.CloseMessage, websocket.FormatCloseMessage(code, closeReason(reason)), deadline); err != nil {
		return
	}
	select {
	case <-stopped:
	case <-time.After(closeWait):
		return
	}
	connection.SetReadDeadline(deadline)
	for {
		if _, _, err := connection.NextReader(); err != nil {
			return
		}
	}
}

// closeReason fits a failure into a close frame, cut between characters since the reason
// must be UTF-8 (RFC 6455 section 5.5.1), which a failure's text from a provider may not be.
func closeReason(message string) string {
	message = strings.ToValidUTF8(message, "\uFFFD")
	if len(message) <= maxCloseReason {
		return message
	}
	return quote.CutAtRune(message, maxCloseReason)
}
