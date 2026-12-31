package vertex

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/suite"
	"golang.org/x/oauth2"
)

type VertexSuite struct {
	suite.Suite
}

func TestVertexSuite(t *testing.T) {
	suite.Run(t, new(VertexSuite))
}

func (s *VertexSuite) SetupTest() {
	s.T().Setenv("VERTEX_PROJECT_ID", "acme-project")
	s.T().Setenv("GOOGLE_CLOUD_PROJECT", "")
}

func (s *VertexSuite) endpoint(rawURL string) *Endpoint {
	endpoint, err := New(rawURL)
	s.Require().NoError(err)
	endpoint.TokenSource = oauth2.StaticTokenSource(&oauth2.Token{AccessToken: "a-token"})
	return endpoint
}

func (s *VertexSuite) TestAMultiRegionHostNamesItsLocation() {
	for _, location := range []string{"us", "eu"} {
		found, ok := Location("https://aiplatform." + location + ".rep.googleapis.com")
		s.True(ok)
		s.Equal(location, found)
	}
}

func (s *VertexSuite) TestARegionalHostNamesItsLocation() {
	location, ok := Location("https://europe-west4-aiplatform.googleapis.com")

	s.True(ok)
	s.Equal("europe-west4", location)
}

func (s *VertexSuite) TestAnyOtherHostIsNotGoogleCloud() {
	for _, other := range []string{
		"",
		"https://generativelanguage.googleapis.com/v1beta/openai/",
		"http://127.0.0.1:8080/v1",
		"https://aiplatform.eu.rep.googleapis.com.example.com",
		"https://aiplatform..rep.googleapis.com",
		"https://evil.us-central1-aiplatform.googleapis.com",
	} {
		_, ok := Location(other)
		s.False(ok, other)
		_, err := New(other)
		s.Error(err, other)
	}
}

func (s *VertexSuite) TestEveryURLStaysInTheLocation() {
	endpoint := s.endpoint("https://aiplatform.eu.rep.googleapis.com")

	s.Equal("https://aiplatform.eu.rep.googleapis.com/v1/projects/acme-project/locations/eu/endpoints/openapi/", endpoint.ChatURL())
	s.Equal("https://aiplatform.eu.rep.googleapis.com/v1/projects/acme-project/locations/eu/publishers/google/models/m:generateContent",
		endpoint.ModelURL("m", "generateContent"))
	s.Equal("wss://aiplatform.eu.rep.googleapis.com/ws/google.cloud.aiplatform.v1.LlmBidiService/BidiGenerateContent", endpoint.LiveURL())
}

func (s *VertexSuite) TestAProjectIsRequired() {
	s.T().Setenv("VERTEX_PROJECT_ID", "")

	_, err := New("https://aiplatform.us.rep.googleapis.com")

	s.ErrorContains(err, "VERTEX_PROJECT_ID is required")
}

func (s *VertexSuite) TestEveryRequestCarriesAnAccessToken() {
	var sent string
	server := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { sent = r.Header.Get("Authorization") }))
	defer server.Close()

	response, err := s.endpoint("https://aiplatform.us.rep.googleapis.com").Client(nil).Get(server.URL)

	s.Require().NoError(err)
	s.Require().NoError(response.Body.Close())
	s.Equal("Bearer a-token", sent)
}

// A pod can start before its credentials do, and a readiness probe must not wait for them.
func (s *VertexSuite) TestMissingCredentialsFailTheRequestAndNotTheBuild() {
	s.T().Setenv("GOOGLE_APPLICATION_CREDENTIALS", "/nonexistent/adc-file.json")

	endpoint, err := New("https://aiplatform.us.rep.googleapis.com")
	s.Require().NoError(err)
	endpoint.TokenSource = &lazySource{}

	_, err = endpoint.Header()
	s.ErrorContains(err, "vertex: credentials:")
}
