package tracing

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/suite"
)

type TracingSuite struct {
	suite.Suite
}

func TestTracingSuite(t *testing.T) {
	suite.Run(t, new(TracingSuite))
}

func (s *TracingSuite) TestARouterNamingACollectorStarts() {
	s.T().Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", "http://127.0.0.1:4318")
	s.T().Setenv("ROUTER_SHADOW_OTLP_ENDPOINT", "")

	shutdown, err := Setup(context.Background(), "acceleration-router", "v1.2.3")
	s.Require().NoError(err)
	s.NoError(shutdown(context.Background()))
}

func (s *TracingSuite) TestSpansReachBothPrimaryAndShadowCollectors() {
	var primaryHits, shadowHits atomic.Int32
	primary := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		if r.URL.Path == "/v1/traces" {
			primaryHits.Add(1)
		}
		w.WriteHeader(http.StatusOK)
	}))
	s.T().Cleanup(primary.Close)

	shadow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		if r.URL.Path == "/v1/traces" {
			shadowHits.Add(1)
		}
		w.WriteHeader(http.StatusOK)
	}))
	s.T().Cleanup(shadow.Close)

	s.T().Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", primary.URL)
	s.T().Setenv("ROUTER_SHADOW_OTLP_ENDPOINT", shadow.URL)

	shutdown, err := Setup(s.T().Context(), "acceleration-router", "v1.2.3")
	s.Require().NoError(err)

	_, span := Tracer("test").Start(s.T().Context(), "test.shadow")
	span.End()

	s.Require().NoError(shutdown(s.T().Context()))
	s.GreaterOrEqual(primaryHits.Load(), int32(1))
	s.GreaterOrEqual(shadowHits.Load(), int32(1))
}

func (s *TracingSuite) TestADeadShadowCollectorDoesNotDropPrimarySpans() {
	var primaryHits atomic.Int32
	primary := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		if r.URL.Path == "/v1/traces" {
			primaryHits.Add(1)
		}
		w.WriteHeader(http.StatusOK)
	}))
	s.T().Cleanup(primary.Close)

	dead := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {}))
	deadURL := dead.URL
	dead.Close()

	s.T().Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", primary.URL)
	s.T().Setenv("ROUTER_SHADOW_OTLP_ENDPOINT", deadURL)

	shutdown, err := Setup(s.T().Context(), "acceleration-router", "v1.2.3")
	s.Require().NoError(err)

	_, span := Tracer("test").Start(s.T().Context(), "test.primary-survives")
	span.End()

	ctx, cancel := context.WithTimeout(s.T().Context(), 5*time.Second)
	defer cancel()
	_ = shutdown(ctx)
	s.GreaterOrEqual(primaryHits.Load(), int32(1))
}
