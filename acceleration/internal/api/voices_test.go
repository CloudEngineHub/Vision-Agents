//go:build integration

package api

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/GetStream/Vision-Agents/acceleration/internal/errcode"
	"github.com/GetStream/Vision-Agents/acceleration/internal/live"
	"github.com/GetStream/Vision-Agents/acceleration/internal/options"
	"github.com/GetStream/Vision-Agents/acceleration/internal/routing"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
	"github.com/GetStream/Vision-Agents/acceleration/internal/tts/voices"
)

type VoicesSuite struct {
	RouterSuite
}

func TestVoicesSuite(t *testing.T) {
	suite := new(VoicesSuite)
	// The cloner's own model, reached by name only, so what it claims decides who may hold a voice.
	suite.ttsConfig = routableConfig()
	suite.ttsConfig.Providers = append(suite.ttsConfig.Providers, routing.ProviderConfig{
		Provider: "elevenlabs", Model: "eleven_flash_v2_5", Languages: []string{"la"},
		DataPolicy: options.DataHandling{TrainsOnData: options.ClaimYes, Retention: options.RetentionNone},
	})
	runSuite(t, suite)
}

// SetupTest gives every test an app of its own, because the voices listed are everything
// one customer brought with them.
func (s *VoicesSuite) SetupTest() {
	s.useApp(s.data.createApp())
}

func (s *VoicesSuite) TestAVoiceIsRecordedPreparedAndReadBack() {
	created := s.createVoice(map[string]any{
		"name": "founder", "description": "the one from the ad",
	})
	s.Require().NotEmpty(created.Id)
	s.Equal("founder", created.Name)
	s.Empty(value(created.Samples), "a voice starts with nothing recorded")

	recorded := s.record(created.Id, map[string]any{
		"audio":      base64.StdEncoding.EncodeToString([]byte("pretend this is speech")),
		"filename":   "clip.wav",
		"transcript": "hello", "content_type": "audio/wav",
	})
	s.Require().Len(value(recorded.Samples), 1)
	s.EqualValues(22, value(value(recorded.Samples)[0].Bytes))

	prepared := s.prepare(created.Id)
	s.Require().Len(value(prepared.Bindings), 1)
	s.Equal(VoiceBindingStateReady, value(prepared.Bindings)[0].State)
	s.Equal("el-cloned", value(value(prepared.Bindings)[0].ExternalId),
		"a session names the voice, and the provider is asked for its own id")
}

func (s *VoicesSuite) TestVoiceProvidersAreTheOnesThisDeploymentCanCloneWith() {
	var listed VoiceProviders
	s.Require().Equal(http.StatusOK,
		s.serverClient.do(http.MethodGet, "/v1/agents/voices/providers", nil, &listed))

	s.Equal([]string{"elevenlabs"}, listed.Providers)
}

func (s *VoicesSuite) TestAPreparedVoiceCanBeHeardThroughItsProvider() {
	created := s.createVoice(map[string]any{"name": "founder"})
	s.record(created.Id, map[string]any{
		"audio":    base64.StdEncoding.EncodeToString([]byte("pretend this is speech")),
		"filename": "clip.wav",
	})
	s.prepare(created.Id)

	var preview VoicePreview
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPost,
		"/v1/agents/voices/"+created.Id+"/preview",
		map[string]any{"provider": "elevenlabs"}, &preview))

	s.Equal("elevenlabs", preview.Provider)
	s.Equal("audio/mpeg", preview.ContentType)
	s.Equal([]byte("spoken"), preview.Audio)
}

func (s *VoicesSuite) TestAVoiceCannotBeHeardThroughAProviderThatDoesNotHaveIt() {
	created := s.createVoice(map[string]any{"name": "founder"})

	status, failure := s.serverClient.failure(http.MethodPost,
		"/v1/agents/voices/"+created.Id+"/preview", map[string]any{"provider": "elevenlabs"})

	s.Equal(http.StatusBadRequest, status)
	s.Equal(fmt.Sprintf(`the voice with ID %q is not ready with the provider "elevenlabs"`, created.Id), failure)
}

func (s *VoicesSuite) TestAnUnknownVoiceErrorContainsTheVoiceID() {
	status, body := s.serverClient.call(http.MethodGet, "/v1/agents/voices/v_missing", nil)

	s.Equal(http.StatusNotFound, status)
	s.Contains(string(body), `"code":"not_found"`)
	s.Contains(string(body), `"message":"the voice with ID \"v_missing\" does not exist"`)
}

func (s *VoicesSuite) TestAVoiceOfAnotherCustomerIsReportedAsMissing() {
	created := s.createVoice(map[string]any{"name": "founder"})
	s.useApp(s.data.createApp())

	status, failure := s.serverClient.failure(http.MethodGet, "/v1/agents/voices/"+created.Id, nil)

	s.Equal(http.StatusNotFound, status)
	s.Equal(fmt.Sprintf("the voice with ID %q does not exist", created.Id), failure)
}

func (s *VoicesSuite) TestAVeryLongVoiceIDIsCut() {
	status, failure := s.serverClient.failure(http.MethodGet, "/v1/agents/voices/"+strings.Repeat("a", 300), nil)

	s.Equal(http.StatusNotFound, status)
	s.Equal(`the voice with ID "`+strings.Repeat("a", 200)+`" does not exist`, failure)
}

func (s *VoicesSuite) TestALibraryPreviewOfAProviderWithNoLibraryReturnsAnErrorWithTheProvider() {
	status, body := s.serverClient.call(http.MethodGet, "/v1/agents/voices/library/breeze/x/preview", nil)

	s.Equal(http.StatusNotFound, status)
	s.Contains(string(body), `"code":"not_found"`)
	s.Contains(string(body), `"message":"the provider \"breeze\" has no voice library"`)
}

func (s *VoicesSuite) TestAskingForFishsLibrarySaysHowToSpeakInAFishVoice() {
	status, failure := s.serverClient.failure(http.MethodGet, "/v1/agents/voices/library?provider=fish", nil)

	s.Equal(http.StatusBadRequest, status)
	s.Equal(`the router cannot list the voices of the provider "fish": set voice to the model ID of a voice from the fish.audio Voice Library`, failure)
}

func (s *VoicesSuite) TestAProviderWithNoLibraryIsStillRefusedAsBefore() {
	status, failure := s.serverClient.failure(http.MethodGet, "/v1/agents/voices/library?provider=breeze", nil)

	// As the base answered it (1b4404556).
	s.Equal(http.StatusBadRequest, status)
	s.Equal(`the provider "breeze" has no voice library`, failure)
}

// The deployment's provider account lists every customer's clones as its own.
func (s *VoicesSuite) TestAnotherCustomersCloneIsNeitherListedNorHeard() {
	s.library.Register("elevenlabs", accountVoices{
		{Provider: "elevenlabs", ID: "el-cloned", Name: "founder", Own: true},
		{Provider: "elevenlabs", ID: "EXAVITQu4vr4xnSDxMaL", Name: "Sarah"},
	})
	created := s.createVoice(map[string]any{"name": "founder"})
	s.record(created.Id, map[string]any{
		"audio":    base64.StdEncoding.EncodeToString([]byte("pretend this is speech")),
		"filename": "clip.wav",
	})
	s.prepare(created.Id)
	s.Equal([]string{"el-cloned", "EXAVITQu4vr4xnSDxMaL"}, s.libraryIDs(), "its owner lists it")

	s.useApp(s.data.createApp())

	s.Equal([]string{"EXAVITQu4vr4xnSDxMaL"}, s.libraryIDs())
	status, failure := s.serverClient.failure(http.MethodGet,
		"/v1/agents/voices/library/elevenlabs/el-cloned/preview", nil)
	s.Equal(http.StatusNotFound, status)
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodGet,
		"/v1/agents/voices/library/elevenlabs/EXAVITQu4vr4xnSDxMaL/preview", nil, nil))

	status, missing := s.serverClient.failure(http.MethodGet,
		"/v1/agents/voices/library/elevenlabs/el-absent/preview", nil)
	s.Equal(http.StatusNotFound, status)
	s.Equal(strings.ReplaceAll(missing, "el-absent", "el-cloned"), failure,
		"the response for another customer's clone is the same as for a voice that the provider does not have")
}

// A voice id the vendor would not read as one of its own is refused before the ownership
// check, so the id that check compares is the one the vendor is sent.
func (s *VoicesSuite) TestALibraryVoiceIdThatIsNotTheVendorsIsRefusedNamingTheField() {
	s.library.Register("elevenlabs", accountVoices{{Provider: "elevenlabs", ID: "EXAVITQu4vr4xnSDxMaL", Name: "Sarah"}})
	s.library.Register("cartesia", accountVoices{{Provider: "cartesia", ID: cartesiaVoice, Name: "Barbershop Man"}})
	for _, path := range []string{
		"elevenlabs/el-cloned%2F..%2F..%2Fuser",
		"elevenlabs/%2E%2E",
		"elevenlabs/el-cloned%3Fx%3D1",
		"elevenlabs/el-cloned%23x",
		"elevenlabs/el-cloned%2525",
		"elevenlabs/el%20cloned",
		"elevenlabs/el.cloned",
		"cartesia/" + strings.ReplaceAll(cartesiaVoice, "-", ""),
		"cartesia/" + cartesiaVoice + "%2F..",
	} {
		status, body := s.serverClient.call(http.MethodGet, "/v1/agents/voices/library/"+path+"/preview", nil)

		s.Equal(http.StatusBadRequest, status, path)
		s.Contains(string(body), `"code":"invalid_request"`, path)
		s.Contains(string(body), `the voice ID \"`, "%s: the message contains the field name", path)
	}
	for _, path := range []string{"elevenlabs/EXAVITQu4vr4xnSDxMaL", "cartesia/" + cartesiaVoice} {
		s.Equal(http.StatusOK, s.serverClient.do(http.MethodGet,
			"/v1/agents/voices/library/"+path+"/preview", nil, nil), path)
	}
}

// A Cartesia id is a UUID, the same voice in any case: an upper case copy of another
// customer's id is as much theirs as the id, and the owner may still preview with either.
// Defect: the router returned a binding that the provider refused with only its error. A client
// then had only the text to identify the failure.
func (s *VoicesSuite) TestAFailedBindingIsReadBackWithItsErrorCode() {
	created := s.createVoice(map[string]any{"name": "founder"})
	s.Require().NoError(s.store.VoiceBindings.Upsert(context.Background(), &store.VoiceBinding{
		VoiceID: created.Id, Provider: "elevenlabs", State: store.VoiceFailed,
		Error: "the provider could not make a voice from these recordings", ErrorCode: errcode.ModelFailed,
	}))

	var read Voice
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodGet, "/v1/agents/voices/"+created.Id, nil, &read))

	s.Require().Len(value(read.Bindings), 1)
	s.Equal(errcode.ModelFailed, value(value(read.Bindings)[0].ErrorCode))
}

func (s *VoicesSuite) TestAnUpperCaseCopyOfAnotherCustomersCartesiaIdIsNotTheirsToHear() {
	// An id of its own: the bindings outlive the test, and another test previews cartesiaVoice.
	bound := s.utils.uuid()
	s.library.Register("cartesia", accountVoices{{Provider: "cartesia", ID: bound, Name: "Barbershop Man"}})
	created := s.createVoice(map[string]any{"name": "founder"})
	s.Require().NoError(s.store.VoiceBindings.Upsert(context.Background(), &store.VoiceBinding{
		VoiceID: created.Id, Provider: "cartesia", ExternalID: bound, State: store.VoiceReady,
	}))
	for _, spelled := range []string{bound, strings.ToUpper(bound)} {
		s.Equal(http.StatusOK, s.serverClient.do(http.MethodGet,
			"/v1/agents/voices/library/cartesia/"+spelled+"/preview", nil, nil), "its owner, "+spelled)
	}

	s.useApp(s.data.createApp())

	for _, spelled := range []string{bound, strings.ToUpper(bound)} {
		status, _ := s.serverClient.failure(http.MethodGet,
			"/v1/agents/voices/library/cartesia/"+spelled+"/preview", nil)
		s.Equal(http.StatusNotFound, status, "another customer, "+spelled)
	}
}

// cartesiaVoice is a Cartesia voice id as Cartesia hands them out.
const cartesiaVoice = "a0e99841-438c-4a64-b679-ae501e7d6091"

func (s *VoicesSuite) libraryIDs() []string {
	var listed LibraryVoices
	s.Require().Equal(http.StatusOK,
		s.serverClient.do(http.MethodGet, "/v1/agents/voices/library?provider=elevenlabs", nil, &listed))
	ids := make([]string, 0, len(listed.Voices))
	for _, voice := range listed.Voices {
		ids = append(ids, voice.Id)
	}
	return ids
}

// accountVoices is a provider account's library: what it lists, and a preview of any of it.
type accountVoices []voices.Library

func (a accountVoices) List(context.Context) ([]voices.Library, error) { return a, nil }

func (a accountVoices) Preview(_ context.Context, id string) (voices.Speech, error) {
	if !slices.ContainsFunc(a, func(voice voices.Library) bool { return voice.ID == id }) {
		return voices.Speech{}, voices.ErrUnknownVoice
	}
	return voices.Speech{Audio: []byte("sample"), ContentType: "audio/mpeg"}, nil
}

func (s *VoicesSuite) TestAVoiceWithNothingRecordedCannotBePrepared() {
	created := s.createVoice(map[string]any{"name": "founder"})

	status, failure := s.serverClient.failure(http.MethodPost,
		"/v1/agents/voices/"+created.Id+"/prepare", map[string]any{})

	s.Equal(http.StatusBadRequest, status)
	s.Equal(fmt.Sprintf("the voice with ID %q has no recordings: add a recording first", created.Id), failure)
}

func (s *VoicesSuite) TestAVoiceThePolicyAllowsNoModelForIsTheCallersToChange() {
	created := s.createVoice(map[string]any{"name": "founder"})
	s.record(created.Id, map[string]any{
		"audio":    base64.StdEncoding.EncodeToString([]byte("pretend this is speech")),
		"filename": "clip.wav",
	})
	s.prepare(created.Id)
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPut, "/v1/policies/app",
		map[string]any{"allowed_models": []string{}}, nil))

	for path, body := range map[string]any{
		"/prepare": map[string]any{},
		"/preview": map[string]any{"provider": "elevenlabs"},
	} {
		status, failure := s.serverClient.failure(http.MethodPost, "/v1/agents/voices/"+created.Id+path, body)
		s.Equal(http.StatusBadRequest, status, path)
		s.Contains(failure, "the policies of the organization or the app do not allow the model", path)
	}
}

func (s *VoicesSuite) TestAVoiceNoProviderMayHoldIsTheCallersToChange() {
	created := s.createVoice(map[string]any{"name": "founder"})
	s.record(created.Id, map[string]any{
		"audio":    base64.StdEncoding.EncodeToString([]byte("pretend this is speech")),
		"filename": "clip.wav",
	})
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPut, "/v1/policies/app",
		map[string]any{"data_policy": map[string]any{"retention": "none"}}, nil))
	s.prepare(created.Id)
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPut, "/v1/policies/app",
		map[string]any{"data_policy": map[string]any{"allow_training": false}}, nil))

	status, failure := s.serverClient.failure(http.MethodPost, "/v1/agents/voices/"+created.Id+"/prepare", map[string]any{})

	s.Equal(http.StatusBadRequest, status)
	s.Contains(failure, "no model for the request meets the data policy")
}

func (s *VoicesSuite) TestAVoiceNeedsAName() {
	status, failure := s.serverClient.failure(http.MethodPost, "/v1/agents/voices",
		map[string]any{"name": "  "})

	s.Equal(http.StatusBadRequest, status)
	s.Contains(failure, "must not be empty (body.name")
}

func (s *VoicesSuite) TestADeletedVoiceStopsBeingListed() {
	created := s.createVoice(map[string]any{"name": "founder"})

	s.Require().Equal(http.StatusNoContent,
		s.serverClient.do(http.MethodDelete, "/v1/agents/voices/"+created.Id, nil, nil))

	var listed []Voice
	s.Require().Equal(http.StatusOK,
		s.serverClient.do(http.MethodGet, "/v1/agents/voices", nil, &listed))
	s.Empty(listed)
}

func (s *VoicesSuite) TestAVoiceBelongingToAnotherAppIsNotThere() {
	created := s.createVoice(map[string]any{"name": "founder"})

	s.assertHiddenFromOtherApps(func(as *testClient) int {
		return as.do(http.MethodGet, "/v1/agents/voices/"+created.Id, nil, nil)
	})
}

func (s *VoicesSuite) TestOnlyTheAppsOwnBackendMayBringAVoice() {
	s.assertPosture(serverOnly, func(as *testClient) int {
		return as.do(http.MethodPost, "/v1/agents/voices",
			map[string]any{"name": "voice-" + s.utils.uuid()}, nil)
	})
}

func (s *VoicesSuite) TestVoiceProvidersAreRankedSeparatelyFromTranscribers() {
	// A speech-to-text failure must not make the text-to-speech provider look unhealthy.
	s.Require().NoError(s.live.RecordRequest(context.Background(), live.Usage{
		Modality: "stt", CustomerID: s.customerID(),
		Provider: "stub", Model: "stub-model",
		LatencyMs: 150, Success: false,
	}))

	var providers []Provider
	s.Require().Equal(http.StatusOK,
		s.serverClient.do(http.MethodGet, "/v1/tts/providers", nil, &providers))
	s.Require().NotEmpty(providers)

	for _, provider := range providers {
		if provider.Model == "stub-model" {
			s.Zero(provider.Health.Errors, "health is keyed by modality")
		}
	}
}

func (s *VoicesSuite) TestATwentyMegabyteRecordingIsKept() {
	created := s.createVoice(map[string]any{"name": "founder"})

	// Sent base64 as it is: about 27 MB of body.
	recorded := s.record(created.Id, map[string]any{
		"audio":    base64.StdEncoding.EncodeToString(make([]byte, 20<<20)),
		"filename": "clip.wav", "content_type": "audio/wav",
	})
	s.Require().Len(value(recorded.Samples), 1)
	s.EqualValues(20<<20, value(value(recorded.Samples)[0].Bytes))
}

func (s *VoicesSuite) TestAVoiceTheDatabaseCannotDeleteIsAnsweredAsInternalWithNothingOfTheDatabase() {
	created := s.createVoice(map[string]any{"name": "founder"})
	s.failQueries(`UPDATE "voices"`)

	status, body := s.serverClient.call(http.MethodDelete, "/v1/agents/voices/"+created.Id, nil)

	s.Equal(http.StatusInternalServerError, status)
	s.Contains(string(body), `"code":"internal_error"`)
	s.NotContains(string(body), "voices")
	s.NotContains(string(body), "deadline")
}

func (s *VoicesSuite) TestARecordingTheDatabaseCannotKeepIsAnsweredAsInternalWithNothingOfTheDatabase() {
	created := s.createVoice(map[string]any{"name": "founder"})
	s.failQueries(`INSERT INTO "voice_samples"`)

	status, body := s.serverClient.call(http.MethodPost, "/v1/agents/voices/"+created.Id+"/samples",
		map[string]any{"audio": base64.StdEncoding.EncodeToString([]byte("pretend this is speech")), "filename": "clip.wav"})

	s.Equal(http.StatusInternalServerError, status)
	s.Contains(string(body), `"code":"internal_error"`)
	s.NotContains(string(body), "voice_samples")
	s.NotContains(string(body), "deadline")
}

func (s *VoicesSuite) TestARecordingWithNoAudioIsRefusedSayingSo() {
	created := s.createVoice(map[string]any{"name": "founder"})

	status, failure := s.serverClient.failure(http.MethodPost, "/v1/agents/voices/"+created.Id+"/samples",
		map[string]any{"audio": "", "filename": "clip.wav"})

	s.Equal(http.StatusBadRequest, status)
	s.Contains(failure, "must not be empty (body.audio")
}

func (s *VoicesSuite) TestAVoiceWhoseRecordingsTheDatabaseCannotReadIsAnsweredAsInternalWhenPrepared() {
	created := s.createVoice(map[string]any{"name": "founder"})
	s.record(created.Id, map[string]any{
		"audio":    base64.StdEncoding.EncodeToString([]byte("pretend this is speech")),
		"filename": "clip.wav",
	})
	s.failQueries(`FROM "voice_samples"`)

	status, body := s.serverClient.call(http.MethodPost, "/v1/agents/voices/"+created.Id+"/prepare", map[string]any{})

	s.Equal(http.StatusInternalServerError, status)
	s.Contains(string(body), `"code":"internal_error"`)
	s.NotContains(string(body), "voice_samples")
	s.NotContains(string(body), "deadline")
}

func (s *VoicesSuite) TestAVoiceCannotBePreparedWithAProviderThatDoesNotClone() {
	created := s.createVoice(map[string]any{"name": "founder"})

	status, failure := s.serverClient.failure(http.MethodPost,
		"/v1/agents/voices/"+created.Id+"/prepare", map[string]any{"providers": []string{"breeze"}})

	s.Equal(http.StatusBadRequest, status)
	s.Equal(`the provider "breeze" cannot prepare your own voices`, failure)
}

func (s *VoicesSuite) TestALibraryNoProviderCouldReadIsUnavailableInNoneOfTheVendorsWords() {
	s.library.Register("murky", unreadableVoices{})

	status, body := s.serverClient.call(http.MethodGet, "/v1/agents/voices/library?provider=murky", nil)

	s.Equal(http.StatusServiceUnavailable, status)
	s.NotContains(string(body), "murky.invalid")
	s.NotContains(string(body), "overloaded")
}

func (s *VoicesSuite) TestALibraryVoiceTheProviderFailedToSpeakIsAnsweredAsInternalInNoneOfItsWords() {
	s.library.Register("murky", unreadableVoices{})

	status, body := s.serverClient.call(http.MethodGet, "/v1/agents/voices/library/murky/v1/preview", nil)

	s.Equal(http.StatusInternalServerError, status)
	s.Contains(string(body), `"code":"internal_error"`)
	s.NotContains(string(body), "murky.invalid")
	s.NotContains(string(body), "overloaded")
}

func (s *VoicesSuite) TestALibraryVoiceItsProviderDoesNotHaveIsNotFoundInNoneOfTheVendorsWords() {
	s.registerLostLibrary()

	status, body := s.serverClient.call(http.MethodGet, "/v1/agents/voices/library/lost/gone/preview", nil)

	s.Equal(http.StatusNotFound, status, string(body))
	s.Contains(string(body), `"code":"not_found"`)
	s.NotContains(string(body), "ws-81c")
	s.NotContains(string(body), "127.0.0.1")

	status, body = s.serverClient.call(http.MethodGet, "/v1/agents/voices/library/lost/busy/preview", nil)

	s.Equal(http.StatusInternalServerError, status, "a vendor that failed is not a voice that is missing")
	s.NotContains(string(body), "ws-81c")
}

// ElevenLabs has answered a missing voice with a 400 as well as a 404, and a 400 is also what a
// bad key gets: only the code in its body tells them apart.
func (s *VoicesSuite) TestALibraryVoiceElevenLabsSaysIsNotFoundWithA400IsNotFound() {
	s.registerLostLibrary()

	status, body := s.serverClient.call(http.MethodGet, "/v1/agents/voices/library/lost/moved/preview", nil)

	s.Equal(http.StatusNotFound, status, string(body))
	s.Contains(string(body), `"code":"not_found"`)
	s.NotContains(string(body), "ws-81c")

	status, body = s.serverClient.call(http.MethodGet, "/v1/agents/voices/library/lost/keyless/preview", nil)

	s.Equal(http.StatusInternalServerError, status, "a 400 for a bad key is the router's, not a missing voice")
	s.NotContains(string(body), "ws-81c")
}

func (s *VoicesSuite) TestALibraryVoiceWithNoPublishedSampleIsNotFoundSayingSo() {
	s.registerLostLibrary()

	status, failure := s.serverClient.failure(http.MethodGet, "/v1/agents/voices/library/lost/silent/preview", nil)

	s.Equal(http.StatusNotFound, status)
	s.Equal(`the voice with ID "silent" of the provider "lost" has no sample`, failure)
}

// registerLostLibrary registers, as provider lost, an ElevenLabs account on a local server
// whose voices are: gone (404), moved (400 voice_not_found), keyless (400 for a bad key),
// silent (no sample published), and any other id answered with a 500.
func (s *VoicesSuite) registerLostLibrary() {
	vendor := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/voices/gone":
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"detail":{"status":"voice_not_found","message":"no voice in workspace ws-81c"}}`))
		case "/v1/voices/moved":
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"detail":{"status":"voice_not_found","code":"voice_not_found",` +
				`"message":"no voice in workspace ws-81c"}}`))
		case "/v1/voices/keyless":
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"detail":{"status":"invalid_api_key","code":"invalid_api_key",` +
				`"message":"voice not found: invalid key for workspace ws-81c"}}`))
		case "/v1/voices/silent":
			_, _ = w.Write([]byte(`{"voice_id":"silent","preview_url":""}`))
		default:
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(`{"detail":"overloaded in workspace ws-81c"}`))
		}
	}))
	s.T().Cleanup(vendor.Close)
	lister, err := voices.NewElevenLabs(voices.ElevenLabsOptions{APIKey: "key", BaseURL: vendor.URL})
	s.Require().NoError(err)
	s.library.Register("lost", lister)
}

// unreadableVoices is a provider account whose vendor answers 500 to everything.
type unreadableVoices struct{}

func (unreadableVoices) List(context.Context) ([]voices.Library, error) {
	return nil, errors.New(`murky: GET https://murky.invalid/v1/voices: 500: {"error":"overloaded"}`)
}

func (unreadableVoices) Preview(context.Context, string) (voices.Speech, error) {
	return voices.Speech{}, errors.New(`murky: GET https://murky.invalid/v1/voices/v1: 500: {"error":"overloaded"}`)
}

// createVoice brings a voice of the customer's own.
func (s *VoicesSuite) createVoice(body map[string]any) Voice {
	var created Voice
	s.Require().Equal(http.StatusCreated,
		s.serverClient.do(http.MethodPost, "/v1/agents/voices", body, &created))
	return created
}

// record adds a sample to a voice.
func (s *VoicesSuite) record(id string, sample map[string]any) Voice {
	var recorded Voice
	s.Require().Equal(http.StatusCreated,
		s.serverClient.do(http.MethodPost, "/v1/agents/voices/"+id+"/samples", sample, &recorded))
	return recorded
}

// prepare clones a voice at every provider that can hold one.
func (s *VoicesSuite) prepare(id string) Voice {
	var prepared Voice
	s.Require().Equal(http.StatusOK,
		s.serverClient.do(http.MethodPost, "/v1/agents/voices/"+id+"/prepare", map[string]any{}, &prepared))
	return prepared
}
