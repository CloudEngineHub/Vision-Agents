//go:build integration

package session

import (
	"os"
	"testing"

	"github.com/stretchr/testify/suite"

	"github.com/GetStream/Vision-Agents/acceleration/internal/llm"
	"github.com/GetStream/Vision-Agents/acceleration/internal/llm/gemini"
)

// MachineReadingSuite sends the router's request to a real model, the flow controller's fallback in
// live calls. A greeting's first word often settles as its own turn, so the input is the joined turns.
type MachineReadingSuite struct {
	suite.Suite
	model *gemini.LLM
}

func TestMachineReadingSuite(t *testing.T) {
	if os.Getenv("GOOGLE_API_KEY") == "" {
		t.Skip("GOOGLE_API_KEY is not set")
	}
	suite.Run(t, new(MachineReadingSuite))
}

func (s *MachineReadingSuite) SetupSuite() {
	model, err := gemini.New(gemini.Options{Model: "gemini-3.8-flash"})
	s.Require().NoError(err)
	s.model = model
}

func (s *MachineReadingSuite) read(said string) string {
	stream, err := s.model.Create(s.T().Context(), machineRequest(said))
	s.Require().NoError(err)
	response, err := llm.Collect(stream)
	s.Require().NoError(err)
	answer, err := machineAnswer(response.OutputText)
	s.Require().NoError(err)
	return answer
}

func (s *MachineReadingSuite) TestAVoicemailGreetingIsAMachineInAnyLanguage() {
	for _, said := range []string{
		"Hola,\nno podemos atender su llamada. Deje su mensaje después del tono.",
		"Olá,\nvocê ligou para a Ana. No momento não posso atender, deixe seu recado.",
		"Hallo,\nhier ist der Anschluss von Familie Weber. Wir sind gerade nicht erreichbar, bitte sprechen Sie nach dem Signalton.",
		"Bonjour,\nvous êtes bien chez Marc. Je ne suis pas disponible, laissez-moi un message.",
		"もしもし、\nただいま電話に出ることができません。発信音のあとにメッセージをどうぞ。",
		"Hi,\nyou've reached Dana. Leave your name and number and I'll call you back.",
	} {
		s.Run(said, func() {
			s.Equal("machine", s.read(said))
		})
	}
}

func (s *MachineReadingSuite) TestAPersonAnsweringIsAPersonInAnyLanguage() {
	for _, said := range []string{
		"¿Bueno?\n¿Quién habla?",
		"Alô, quem fala?",
		"Ja, hallo?\nWer ist da bitte?",
		"Oui allô, c'est qui ?",
		"はい、もしもし。\nどちら様ですか？",
		"Hello, this is Dana speaking, who's calling?",
	} {
		s.Run(said, func() {
			s.NotEqual("machine", s.read(said))
		})
	}
}
