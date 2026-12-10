package api

import (
	"context"
	"encoding/base64"
	"errors"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/suite"

	"github.com/GetStream/Vision-Agents/acceleration/internal/auth"
	"github.com/GetStream/Vision-Agents/acceleration/internal/conversation"
	"github.com/GetStream/Vision-Agents/acceleration/internal/egress"
	"github.com/GetStream/Vision-Agents/acceleration/internal/llm"
	"github.com/GetStream/Vision-Agents/acceleration/internal/routing"
	"github.com/GetStream/Vision-Agents/acceleration/internal/session"
	"github.com/GetStream/Vision-Agents/acceleration/internal/stt"
	"github.com/GetStream/Vision-Agents/acceleration/internal/sttrouter"
)

// wavHeader starts every WAV: what a router sniffing the bytes takes for audio/wave.
const wavHeader = "RIFF\x00\x00\x00\x00WAVE"

// wavOf is a WAV whose data is said, which the integration suites' stub transcriber hears as
// said (recordedTranscriber).
func wavOf(said string) []byte { return []byte(wavHeader + said) }

// The starts of real recordings, which is all the router reads to tell one.
var (
	mp3Start  = []byte("ID3\x03\x00\x00\x00\x00\x00\x00")
	m4aStart  = append([]byte{0, 0, 0, 0x20}, []byte("ftypM4A \x00\x00\x02\x00M4A mp42isom\x00\x00\x00\x00")...)
	webmStart = []byte{0x1a, 0x45, 0xdf, 0xa3, 0x9f, 0x42, 0x86, 0x81, 0x01, 0x42, 0xf7, 0x81, 0x01, 0x42, 0xf2,
		0x81, 0x04, 0x42, 0xf3, 0x81, 0x08, 0x42, 0x82, 0x84, 'w', 'e', 'b', 'm'}
	oggStart  = []byte("OggS\x00\x02\x00\x00\x00\x00\x00\x00\x00\x00")
	pdfStart  = []byte("%PDF-1.7")
	jpegBytes = []byte{0xff, 0xd8, 0xff, 0xe0}
	// aacFrame is a raw AAC frame, which nothing in its bytes names.
	aacFrame = []byte{0xff, 0xf1, 0x50, 0x80, 0x00, 0x1f, 0xfc}
)

// VoiceNoteAudioSuite covers what the router takes for a voice note: audio, by its bytes, at
// most the inline limit, by URL or data URI.
type VoiceNoteAudioSuite struct {
	suite.Suite
	served  map[string]cdnFile
	cdn     *httptest.Server
	fetches atomic.Int32
	// named is the User-Agent of the CDN's last request.
	named atomic.Pointer[string]
}

type cdnFile struct {
	kind string
	body []byte
}

func TestVoiceNoteAudioSuite(t *testing.T) {
	suite.Run(t, new(VoiceNoteAudioSuite))
}

func (s *VoiceNoteAudioSuite) SetupTest() {
	s.served = map[string]cdnFile{}
	s.fetches.Store(0)
	s.named.Store(nil)
	s.cdn = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.fetches.Add(1)
		named := r.UserAgent()
		s.named.Store(&named)
		file, ok := s.served[r.URL.Path]
		if !ok {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", file.kind)
		_, _ = w.Write(file.body)
	}))
	s.T().Cleanup(s.cdn.Close)
}

func (s *VoiceNoteAudioSuite) TestAudioIsKnownByItsBytes() {
	for start, kind := range map[string]string{
		string(wavOf("hello")): "audio/wave",
		string(mp3Start):       "audio/mpeg",
		string(oggStart):       "audio/ogg",
		string(m4aStart):       "audio/mp4",
		string(webmStart):      "audio/webm",
	} {
		note, err := s.fetched([]byte(start), "application/octet-stream")
		s.Require().NoError(err, kind)
		s.Equal(kind, note.MIME, "the container a phone or a browser records in is taken as its audio")
		s.Equal([]byte(start), note.Audio)
	}
}

func (s *VoiceNoteAudioSuite) TestBytesNothingNamesAreTakenAsTheAudioTheyAreLabelled() {
	note, err := s.fetched(aacFrame, "audio/aac; charset=binary")

	s.Require().NoError(err)
	s.Equal("audio/aac", note.MIME)
}

func (s *VoiceNoteAudioSuite) TestBytesNothingNamesAreRefusedUnlessLabelledAudio() {
	for _, label := range []string{"application/octet-stream", "", "video/mp4", "audio", ";;"} {
		_, err := s.fetched(aacFrame, label)

		s.EqualError(err, "it is not audio", "labelled %q", label)
	}
}

func (s *VoiceNoteAudioSuite) TestBytesThatAreSomethingElseAreRefusedWhateverTheLabelSays() {
	for _, body := range [][]byte{[]byte("<html><body>Not found</body></html>"), jpegBytes, pdfStart, {}} {
		_, err := s.fetched(body, "audio/mpeg")

		s.ErrorContains(err, `", which is not an audio type`)
	}
}

func (s *VoiceNoteAudioSuite) TestANoteByURLIsHeldToTheInlineLimit() {
	at := wavOf(string(make([]byte, maxInlineAudio-len(wavOf("")))))

	note, err := s.fetched(at, "audio/wav")
	s.Require().NoError(err, "exactly the limit is heard")
	s.Len(note.Audio, maxInlineAudio)

	_, err = s.fetched(append(at, 0), "audio/wav")
	s.EqualError(err, "it is larger than 8 MB")
}

func (s *VoiceNoteAudioSuite) TestANoteTheURLDoesNotServeIsRefused() {
	_, err := voiceNoteAt(context.Background(), s.cdn.Client(), s.cdn.URL+"/gone.m4a")

	s.EqualError(err, "the host answered with the status 404")
}

func (s *VoiceNoteAudioSuite) TestANoteSentAsADataURIIsReadFromIt() {
	note, err := voiceNoteAt(context.Background(), nil, "data:audio/aac;base64,"+base64.StdEncoding.EncodeToString(aacFrame))

	s.Require().NoError(err, "a data URI is never fetched")
	s.Equal(conversation.VoiceNote{MIME: "audio/aac", Audio: aacFrame}, note)
}

func (s *VoiceNoteAudioSuite) TestADataURIIsHeldToTheInlineLimit() {
	at := wavOf(string(make([]byte, maxInlineAudio-len(wavOf("")))))

	_, err := voiceNoteAt(context.Background(), nil, "data:audio/wav;base64,"+base64.StdEncoding.EncodeToString(at))
	s.Require().NoError(err, "exactly the limit is heard")

	_, err = voiceNoteAt(context.Background(), nil, "data:audio/wav;base64,"+base64.StdEncoding.EncodeToString(append(at, 0)))
	s.EqualError(err, "it is larger than 8 MB")
}

func (s *VoiceNoteAudioSuite) TestADataURIThatDoesNotReadIsRefused() {
	for _, uri := range []string{
		"data:audio/wav,plain-text",
		"data:;base64," + base64.StdEncoding.EncodeToString(wavOf("hi")),
		"data:audio/wav;base64,!!!",
		"data:audio/wav;base64,",
	} {
		_, err := voiceNoteAt(context.Background(), nil, uri)

		s.EqualError(err, "it is not a base64 data URI with a media type", uri)
	}
}

func (s *VoiceNoteAudioSuite) TestADeploymentThatTranscribesNothingRefusesAVoiceNote() {
	_, err := (&Server{}).hearVoiceNote(context.Background(), session.Spec{Origin: session.OriginBackend, CustomerID: "acme"}, "data:audio/wav;base64,AAAA", "")

	s.Equal(errNoVoiceNotes, err)
}

// A batch target that resolves to nothing is not a region the deployment lacks: it is still
// what transcribing answers, a model failure.
func (s *VoiceNoteAudioSuite) TestAVoiceNoteWhoseBatchTargetResolvesToNothingIsAModelFailure() {
	config, err := routing.DefaultConfig()
	s.Require().NoError(err)
	transcribing := config[routing.STT]
	transcribing.Aliases = maps.Clone(transcribing.Aliases)
	delete(transcribing.Aliases, "en-recorded")
	recordings, err := sttrouter.NewRecordings(sttrouter.Options{Config: transcribing, Transcribers: sttrouter.NewTranscriberRegistry()})
	s.Require().NoError(err)
	s.T().Cleanup(recordings.Close)
	server := &Server{streams: &Streams{Transcriptions: recordings}}

	_, err = server.hearVoiceNote(context.Background(), session.Spec{Origin: session.OriginBackend, CustomerID: "acme"},
		"data:audio/wav;base64,"+base64.StdEncoding.EncodeToString(wavOf("hello")), "")

	var refused APIError
	s.Require().ErrorAs(err, &refused)
	s.Equal(codeModelFailed, refused.Code)
}

// The batch model a note goes to is chosen by the session's languages, and so is whether its
// region has one: the eu here hears English alone.
func (s *VoiceNoteAudioSuite) TestAVoiceNoteInALanguageItsRegionDoesNotHearIsNotConfigured() {
	heard := &heardTranscriber{}
	server := &Server{streams: &Streams{Transcriptions: s.regionalRecordings(heard)}}
	note := "data:audio/wav;base64," + base64.StdEncoding.EncodeToString(wavOf("hola"))

	_, err := server.hearVoiceNote(context.Background(), session.Spec{Origin: session.OriginBackend, CustomerID: "acme", Region: "eu", LanguageHints: []string{"es"}}, note, "")
	s.Equal(errNoVoiceNotesInRegion, err)
	s.Nil(heard.recording.Audio, "the note was never sent to a transcriber")

	english, err := server.hearVoiceNote(context.Background(), session.Spec{Origin: session.OriginBackend, CustomerID: "acme", Region: "eu", LanguageHints: []string{"en"}}, note, "")
	s.Require().NoError(err)
	s.Equal("se oye", english.Heard)
}

// Each instance declares its own languages, and a note's region is checked against the ones
// that speak the session's, as transcribing it will: the eu here hears German but not Spanish,
// though both are multilingual.
func (s *VoiceNoteAudioSuite) TestAVoiceNoteIsCheckedAgainstTheLanguagesOfEachInstanceInItsRegion() {
	heard := &heardTranscriber{}
	transcribers := sttrouter.NewTranscriberRegistry()
	transcribers.Register("deepgram", func(routing.Spec) (stt.Transcriber, error) { return heard, nil }, routing.OverrideRegion)
	recordings, err := sttrouter.NewRecordings(sttrouter.Options{Transcribers: transcribers, Config: routing.ModalityConfig{
		Providers: []routing.ProviderConfig{
			{Provider: "deepgram", Model: "nova-3", Languages: []string{"en", "de"}, Region: "eu"},
			{Provider: "deepgram", Model: "nova-3", Languages: []string{"en", "de", "es"}},
		},
		Aliases: map[string]routing.Alias{
			"en-recorded":           {Languages: []string{"en"}, RequireRecorded: true},
			"multilingual-recorded": {Multilingual: true, RequireRecorded: true},
		},
	}})
	s.Require().NoError(err)
	s.T().Cleanup(recordings.Close)
	server := &Server{streams: &Streams{Transcriptions: recordings}}
	note := "data:audio/wav;base64," + base64.StdEncoding.EncodeToString(wavOf("hola"))

	_, err = server.hearVoiceNote(context.Background(), session.Spec{Origin: session.OriginBackend, CustomerID: "acme", Region: "eu", LanguageHints: []string{"es"}}, note, "")
	s.Equal(errNoVoiceNotesInRegion, err, "the eu instance does not speak Spanish: not a model failure to retry")
	s.Nil(heard.recording.Audio, "the note was never sent to a transcriber")

	german, err := server.hearVoiceNote(context.Background(), session.Spec{Origin: session.OriginBackend, CustomerID: "acme", Region: "eu", LanguageHints: []string{"de"}}, note, "")
	s.Require().NoError(err)
	s.Equal("se oye", german.Heard)
}

// A note sent by URL to an agent whose region cannot hear it is refused before the CDN is asked.
func (s *VoiceNoteAudioSuite) TestAVoiceNoteByURLToARegionThatCannotHearItIsRefusedBeforeItIsFetched() {
	heard := &heardTranscriber{}
	server := &Server{streams: &Streams{Transcriptions: s.regionalRecordings(heard)}, imageHTTP: s.cdn.Client()}
	s.served["/note"] = cdnFile{kind: "audio/wav", body: wavOf("hola")}

	_, err := server.hearVoiceNote(context.Background(), session.Spec{Origin: session.OriginBackend, CustomerID: "acme", Region: "eu", LanguageHints: []string{"es"}}, s.cdn.URL+"/note", "")

	s.Equal(errNoVoiceNotesInRegion, err)
	s.Zero(s.fetches.Load(), "the note is refused before it is fetched")
}

func (s *VoiceNoteAudioSuite) TestAVoiceNoteIsHeardInTheSessionsLanguages() {
	heard := &heardTranscriber{}
	server := &Server{streams: &Streams{Transcriptions: s.recordings(heard)}}

	note, err := server.hearVoiceNote(context.Background(), session.Spec{Origin: session.OriginBackend, CustomerID: "acme", LanguageHints: []string{"es"}},
		"data:audio/wav;base64,"+base64.StdEncoding.EncodeToString(wavOf("hola")), "")

	s.Require().NoError(err)
	s.Equal("se oye", note.Heard)
	s.Equal([]string{"es"}, heard.recording.Languages)
	s.Equal(wavOf("hola"), heard.recording.Audio)
}

func (s *VoiceNoteAudioSuite) TestAVoiceNoteIsHeardWithinTheInlineDeadline() {
	heard := &heardTranscriber{}
	server := &Server{streams: &Streams{Transcriptions: s.recordings(heard)}}
	started := time.Now()

	_, err := server.hearVoiceNote(context.Background(), session.Spec{Origin: session.OriginBackend, CustomerID: "acme"},
		"data:audio/wav;base64,"+base64.StdEncoding.EncodeToString(wavOf("hola")), "")

	s.Require().NoError(err)
	s.Require().False(heard.deadline.IsZero(), "a person waits on the note, so hearing it has a deadline")
	s.WithinDuration(started.Add(inlineDeadline), heard.deadline, 5*time.Second)
}

func (s *VoiceNoteAudioSuite) TestARouterFetchesAVoiceNoteOnlyFromAPublicAddress() {
	server, err := NewServer(Options{
		Permissions: testPermissions,
		Routers:     map[routing.Modality]routing.Inspector{routing.LLM: idleInspector{}},
		Auth: auth.Func(func(context.Context, *http.Request) (auth.Principal, error) {
			return auth.Principal{}, nil
		}),
		AuthMode: auth.Custom,
	})
	s.Require().NoError(err)
	heard := &heardTranscriber{}
	server.streams = &Streams{Transcriptions: s.recordings(heard)}
	s.served["/note"] = cdnFile{kind: "audio/wav", body: wavOf("hola")}

	_, err = server.hearVoiceNote(context.Background(), session.Spec{Origin: session.OriginBackend, CustomerID: "acme"}, s.cdn.URL+"/note", "")

	s.EqualError(err, "the router cannot read the voice note because it is not reachable", "the suite's CDN is on loopback")
	s.Zero(s.fetches.Load(), "the note is refused before it is fetched")
	s.Nil(heard.recording.Audio, "nothing is heard")
}

func (s *VoiceNoteAudioSuite) TestAVoiceNoteOnAHostThatDoesNotResolveIsRefusedNamingNeitherHostNorResolver() {
	server, err := NewServer(Options{
		Permissions: testPermissions,
		Routers:     map[routing.Modality]routing.Inspector{routing.LLM: idleInspector{}},
		Auth: auth.Func(func(context.Context, *http.Request) (auth.Principal, error) {
			return auth.Principal{}, nil
		}),
		AuthMode: auth.Custom,
	})
	s.Require().NoError(err)
	heard := &heardTranscriber{}
	server.streams = &Streams{Transcriptions: s.recordings(heard)}

	_, err = server.hearVoiceNote(context.Background(), session.Spec{Origin: session.OriginBackend, CustomerID: "acme"}, "https://notes.invalid/note.wav", "")

	refusal, refused := errors.AsType[APIError](err)
	s.Require().True(refused, "a note nobody can fetch is the caller's to change: %v", err)
	s.Equal(ErrorTypeInvalidRequest, refusal.Type)
	s.NotContains(refusal.Message, "notes.invalid")
	s.NotContains(refusal.Message, "lookup")
	s.Nil(heard.recording.Audio, "nothing is heard")
}

// unfetchable is URLs the router cannot fetch from, each for a reason of its own: a name that
// does not resolve, a name of this machine and addresses that are not public.
func (s *VoiceNoteAudioSuite) unfetchable() []string {
	_, port, err := net.SplitHostPort(s.cdn.Listener.Addr().String())
	s.Require().NoError(err)
	return []string{"http://files.invalid/file", "https://files.invalid/file", "http://localhost:" + port + "/file", "https://localhost/file",
		s.cdn.URL + "/file", "http://10.0.0.1/file", "http://169.254.169.254/file", "http://[::1]:" + port + "/file"}
}

// publicServer is a server that fetches as the router does when no test set how.
func (s *VoiceNoteAudioSuite) publicServer() *Server {
	server, err := NewServer(Options{
		Permissions: testPermissions,
		Routers:     map[routing.Modality]routing.Inspector{routing.LLM: idleInspector{}},
		Auth: auth.Func(func(context.Context, *http.Request) (auth.Principal, error) {
			return auth.Principal{}, nil
		}),
		AuthMode: auth.Custom,
	})
	s.Require().NoError(err)
	server.streams = &Streams{Transcriptions: s.recordings(&heardTranscriber{})}
	return server
}

func (s *VoiceNoteAudioSuite) TestAVoiceNoteThatCannotBeFetchedIsRefusedInTheSameWords() {
	server := s.publicServer()
	for _, source := range s.unfetchable() {
		_, err := server.hearVoiceNote(s.T().Context(), session.Spec{Origin: session.OriginBackend, CustomerID: "acme"}, source, "")
		s.Equal(APIError{Type: ErrorTypeInvalidRequest, Code: "invalid_request",
			Message: "the router cannot read the voice note because it is not reachable"}, err, source)
	}
	s.Zero(s.fetches.Load())
}

func (s *VoiceNoteAudioSuite) TestADocumentThatCannotBeFetchedIsRefusedInTheSameWords() {
	server := s.publicServer()
	for _, source := range s.unfetchable() {
		_, _, err := server.fetchDocument(s.T().Context(), FileSource{Url: source})
		s.Equal(APIError{Type: ErrorTypeInvalidRequest, Code: "invalid_request",
			Message: "the router could not get the file: it is not reachable"}, err, source)
	}
	s.Zero(s.fetches.Load())
}

func (s *VoiceNoteAudioSuite) TestAnImageThatCannotBeFetchedIsRefusedInTheSameWords() {
	server := s.publicServer()
	for _, source := range s.unfetchable() {
		err := fetchImages(s.T().Context(), server.imageHTTP, []llm.ImagePart{{URL: source}})
		s.Equal(APIError{Type: ErrorTypeInvalidRequest, Code: "image_unavailable",
			Message: "the router cannot use image 0 because it is not reachable"}, err, source)
	}
	s.Zero(s.fetches.Load())
}

// fails is the error of fetching path from a host that answers as handler does.
func (s *VoiceNoteAudioSuite) fails(ctx context.Context, handler http.HandlerFunc) error {
	host := httptest.NewServer(handler)
	defer host.Close()
	_, _, err := fetchAtMost(ctx, host.Client(), host.URL+"/file", 1<<20)
	return err
}

func (s *VoiceNoteAudioSuite) TestAConnectionRefusedIsAFileThatCouldNotBeFetched() {
	closed := httptest.NewServer(http.NotFoundHandler())
	closed.Close()

	_, _, err := fetchAtMost(s.T().Context(), http.DefaultClient, closed.URL+"/file", 1<<20)

	s.EqualError(err, "it is not reachable")
}

func (s *VoiceNoteAudioSuite) TestACertificateNobodyTrustsIsAFileThatCouldNotBeFetched() {
	host := httptest.NewTLSServer(http.NotFoundHandler())
	defer host.Close()

	_, _, err := fetchAtMost(s.T().Context(), http.DefaultClient, host.URL+"/file", 1<<20)

	s.EqualError(err, "it is not reachable")
}

func (s *VoiceNoteAudioSuite) TestAPlainHostAskedForTLSIsAFileThatCouldNotBeFetched() {
	_, _, err := fetchAtMost(s.T().Context(), http.DefaultClient, "https"+strings.TrimPrefix(s.cdn.URL, "http")+"/file", 1<<20)

	s.EqualError(err, "it is not reachable")
}

func (s *VoiceNoteAudioSuite) TestAHostThatNeverAnswersIsAFileThatCouldNotBeFetched() {
	ctx, cancel := context.WithTimeout(s.T().Context(), 50*time.Millisecond)
	defer cancel()

	err := s.fails(ctx, func(_ http.ResponseWriter, r *http.Request) { <-r.Context().Done() })

	s.EqualError(err, "it is not reachable")
	s.ErrorIs(withoutURL(err), context.DeadlineExceeded, "the log says why")
}

func (s *VoiceNoteAudioSuite) TestARedirectTheRouterDoesNotFollowIsAFileThatCouldNotBeFetched() {
	for _, location := range []string{"/file", "ftp://example.com/file", "http://", "http://%zz/"} {
		err := s.fails(s.T().Context(), func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Location", location)
			w.WriteHeader(http.StatusFound)
		})
		s.EqualError(err, "it is not reachable", location)
	}
}

func (s *VoiceNoteAudioSuite) TestABodyCutShortIsAFileThatCouldNotBeFetchedAndTheLogSaysWhy() {
	err := s.fails(s.T().Context(), func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Length", "100")
		_, _ = w.Write([]byte("some"))
	})

	s.EqualError(err, "it is not reachable")
	s.EqualError(withoutURL(err), "unexpected EOF", "the log says why")
}

func (s *VoiceNoteAudioSuite) TestAURLTheCallerCanCorrectSaysWhatIsWrongWithIt() {
	for source, reason := range map[string]string{
		s.cdn.URL + "/gone":       "the host answered with the status 404",
		"ftp://example.com/file":  "it is not an absolute HTTP or HTTPS URL",
		"file:///etc/hosts":       "it is not an absolute HTTP or HTTPS URL",
		"example.com/file":        "it is not an absolute HTTP or HTTPS URL",
		"https:///file":           "it is not an absolute HTTP or HTTPS URL",
		"https://:443/file":       "it is not an absolute HTTP or HTTPS URL",
		"https://a b.example.com": `invalid character " " in host name`,
		"https://example.com/%zz": `invalid URL escape "%zz"`,
		"https://a.example/\x7f":  "invalid control character in URL",
	} {
		_, _, err := fetchAtMost(s.T().Context(), s.cdn.Client(), source, 1<<20)
		s.EqualError(err, reason, source)
	}
}

func (s *VoiceNoteAudioSuite) TestAnyFormOfAnHTTPURLIsFetched() {
	s.served["/file"] = cdnFile{kind: "text/plain", body: []byte("hello")}
	for _, source := range []string{"HTTP" + strings.TrimPrefix(s.cdn.URL, "http") + "/file", s.cdn.URL + "/file?signature=a%2Fb#page=2",
		"http://user:pass@" + strings.TrimPrefix(s.cdn.URL, "http://") + "/file"} {
		data, _, err := fetchAtMost(s.T().Context(), s.cdn.Client(), source, 1<<20)
		s.Require().NoError(err, source)
		s.Equal("hello", string(data))
	}
}

func (s *VoiceNoteAudioSuite) TestAnImageARunFetchesIsHeldToTheImageLimit() {
	png := []byte("\x89PNG\r\n\x1a\n")
	at := append(png, make([]byte, maxRunImageBytes-len(png))...)
	s.served["/photo"] = cdnFile{kind: "image/png", body: at}
	_, kind, err := fetchImage(context.Background(), s.cdn.Client(), s.cdn.URL+"/photo")
	s.Require().NoError(err, "exactly the limit is fetched")
	s.Equal("image/png", kind)

	s.served["/photo"] = cdnFile{kind: "image/png", body: append(at, 0)}
	_, _, err = fetchImage(context.Background(), s.cdn.Client(), s.cdn.URL+"/photo")
	s.EqualError(err, "it is larger than 5 MB", "an image is held to what a vision provider takes, not to a voice note's limit")
}

func (s *VoiceNoteAudioSuite) TestAVoiceNoteIsFetchedUnderTheRoutersName() {
	_, err := s.fetched(wavOf("hola"), "audio/wav")

	s.Require().NoError(err)
	s.Require().NotNil(s.named.Load(), "the note was never fetched")
	s.Equal(egress.UserAgent, *s.named.Load(), "a host that refuses Go's own User-Agent still serves the note")
}

func (s *VoiceNoteAudioSuite) TestAPhotoIsFetchedUnderTheRoutersName() {
	s.served["/photo"] = cdnFile{kind: "image/png", body: []byte("\x89PNG\r\n\x1a\n")}
	images := []llm.ImagePart{{URL: s.cdn.URL + "/photo"}}

	s.Require().NoError(fetchImages(context.Background(), s.cdn.Client(), images))

	s.Require().NotNil(s.named.Load(), "the photo was never fetched")
	s.Equal(egress.UserAgent, *s.named.Load(), "a host that refuses Go's own User-Agent still serves the photo")
}

func (s *VoiceNoteAudioSuite) TestWhatWasSaidFollowsWhatWasTyped() {
	s.Equal("what was said", withVoiceNote("", "what was said"))
	s.Equal("typed\n\nwhat was said", withVoiceNote("typed", "what was said"))
}

// fetched is the voice note the suite's CDN serves as body, labelled kind.
func (s *VoiceNoteAudioSuite) fetched(body []byte, kind string) (conversation.VoiceNote, error) {
	s.served["/note"] = cdnFile{kind: kind, body: body}
	return voiceNoteAt(context.Background(), s.cdn.Client(), s.cdn.URL+"/note")
}

// recordings transcribes every recording with heard.
func (s *VoiceNoteAudioSuite) recordings(heard *heardTranscriber) *sttrouter.Recordings {
	config, err := routing.DefaultConfig()
	s.Require().NoError(err)
	transcribers := sttrouter.NewTranscriberRegistry()
	transcribers.Register("deepgram", func(routing.Spec) (stt.Transcriber, error) { return heard, nil }, routing.OverrideAPIKey, routing.OverrideBaseURL)
	recordings, err := sttrouter.NewRecordings(sttrouter.Options{Config: config[routing.STT], Transcribers: transcribers})
	s.Require().NoError(err)
	s.T().Cleanup(recordings.Close)
	return recordings
}

// regionalRecordings transcribe with heard: English in the eu, and Spanish in the us alone.
func (s *VoiceNoteAudioSuite) regionalRecordings(heard *heardTranscriber) *sttrouter.Recordings {
	transcribers := sttrouter.NewTranscriberRegistry()
	transcribers.Register("deepgram", func(routing.Spec) (stt.Transcriber, error) { return heard, nil }, routing.OverrideRegion)
	recordings, err := sttrouter.NewRecordings(sttrouter.Options{Transcribers: transcribers, Config: routing.ModalityConfig{
		Providers: []routing.ProviderConfig{
			{Provider: "deepgram", Model: "nova-3", Languages: []string{"en"}, Region: "eu"},
			{Provider: "deepgram", Model: "nova-3-es", Languages: []string{"es"}},
		},
		Aliases: map[string]routing.Alias{
			"en-recorded":           {Languages: []string{"en"}, RequireRecorded: true},
			"multilingual-recorded": {Languages: []string{"es"}, RequireRecorded: true},
		},
	}})
	s.Require().NoError(err)
	s.T().Cleanup(recordings.Close)
	return recordings
}

// heardTranscriber keeps the recording it was handed and the deadline it was handed it under,
// and hears the same words in any.
type heardTranscriber struct {
	recording stt.Recording
	deadline  time.Time
}

func (t *heardTranscriber) Transcribe(ctx context.Context, recording stt.Recording) (stt.Transcription, error) {
	t.recording = recording
	t.deadline, _ = ctx.Deadline()
	return stt.Transcription{Text: " se oye "}, nil
}

func (t *heardTranscriber) Start(context.Context) error { return nil }
func (t *heardTranscriber) Close() error                { return nil }
func (t *heardTranscriber) Provider() string            { return "deepgram" }
func (t *heardTranscriber) Model() string               { return "nova-3" }
