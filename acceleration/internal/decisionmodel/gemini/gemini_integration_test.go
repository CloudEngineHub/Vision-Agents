//go:build integration

package gemini

import (
	"bytes"
	"context"
	"encoding/binary"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/stretchr/testify/suite"

	"github.com/GetStream/Vision-Agents/acceleration/internal/decisionmodel"
	"github.com/GetStream/Vision-Agents/acceleration/internal/decisionmodel/decisionmodelsuite"
)

// GeminiIntegrationSuite asks Gemini Decision 2 on the Gemini API.
type GeminiIntegrationSuite struct {
	decisionmodelsuite.Suite
}

func TestGeminiIntegrationSuite(t *testing.T) {
	suite.Run(t, &GeminiIntegrationSuite{Suite: decisionmodelsuite.Suite{
		New: func() decisionmodel.Provider {
			provider, err := New(Options{})
			require.NoError(t, err)
			return provider
		},
		Requires: []string{apiKeyEnvVar},
	}})
}

func (s *GeminiIntegrationSuite) TestRawAudioInputIsClassifiedByGeminiDecision2() {
	ctx, cancel := context.WithTimeout(s.T().Context(), 30*time.Second)
	defer cancel()

	answered, err := s.Provider.Classify(ctx, decisionmodel.Request{
		Audio: []decisionmodel.Audio{{
			Data:     silentWAV(16000, 16000),
			MIMEType: "audio/wav",
		}},
		Questions: map[string]decisionmodel.Question{
			"speech": decisionmodel.Noul("Is a person speaking in this audio?", "", ""),
		},
	})
	s.Require().NoError(err)

	s.Less(answered.Answers["speech"].Yes, 0.5, "one second of silence has no speech")
	s.Positive(answered.Usage.InputTokens)
}

func silentWAV(sampleRate, numSamples int) []byte {
	dataSize := uint32(numSamples * 2)
	var buf bytes.Buffer
	buf.WriteString("RIFF")
	_ = binary.Write(&buf, binary.LittleEndian, uint32(36+dataSize))
	buf.WriteString("WAVEfmt ")
	_ = binary.Write(&buf, binary.LittleEndian, uint32(16))
	_ = binary.Write(&buf, binary.LittleEndian, uint16(1))
	_ = binary.Write(&buf, binary.LittleEndian, uint16(1))
	_ = binary.Write(&buf, binary.LittleEndian, uint32(sampleRate))
	_ = binary.Write(&buf, binary.LittleEndian, uint32(sampleRate*2))
	_ = binary.Write(&buf, binary.LittleEndian, uint16(2))
	_ = binary.Write(&buf, binary.LittleEndian, uint16(16))
	buf.WriteString("data")
	_ = binary.Write(&buf, binary.LittleEndian, dataSize)
	buf.Write(make([]byte, dataSize))
	return buf.Bytes()
}
