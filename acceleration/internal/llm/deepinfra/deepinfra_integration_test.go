//go:build integration

package deepinfra

import (
	"testing"

	"github.com/stretchr/testify/suite"

	"github.com/GetStream/Vision-Agents/acceleration/internal/llm/llmsuite"
	"github.com/GetStream/Vision-Agents/acceleration/internal/llm/openweights/hosttest"
)

type DeepInfraIntegrationSuite struct {
	llmsuite.Suite
}

func TestDeepInfraIntegrationSuite(t *testing.T) {
	suite.Run(t, &DeepInfraIntegrationSuite{hosttest.Live(t, Host, New, "zai-org/GLM-5.3-Flash")})
}

// DeepInfraHyIntegrationSuite runs Tencent's Hy4.1 Flash, the model the router sends here,
// which also answers the image tests the text-only GLM above skips.
type DeepInfraHyIntegrationSuite struct {
	llmsuite.Suite
}

func TestDeepInfraHyIntegrationSuite(t *testing.T) {
	suite.Run(t, &DeepInfraHyIntegrationSuite{hosttest.Live(t, Host, New, "tencent/Hy4.1-flash")})
}
