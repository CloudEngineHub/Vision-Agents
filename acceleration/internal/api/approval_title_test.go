//go:build integration

package api

import (
	"net/http"
	"testing"

	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
)

// ApprovalTitleSuite checks that every write of an agent config refuses a function definition
// whose approval has a blank title, and lets through one that the config already held.
type ApprovalTitleSuite struct {
	RouterSuite
}

func TestApprovalTitleSuite(t *testing.T) {
	runSuite(t, new(ApprovalTitleSuite))
}

func (s *ApprovalTitleSuite) SetupTest() {
	s.useApp(s.data.createApp())
}

const blankTitleRefusal = "tools[0].definitions[0].approval.title must not be blank"

// twoDeviceTools is a group of two functions that ask location and contacts before they run.
func twoDeviceTools(location, contacts string) []any {
	return []any{map[string]any{"name": "device", "tools": []any{"get_location", "get_contacts"}, "definitions": []any{
		map[string]any{"name": "get_location", "description": "Where the person is.", "approval": map[string]any{"title": location}},
		map[string]any{"name": "get_contacts", "description": "Whom the person knows.", "approval": map[string]any{"title": contacts}},
	}}}
}

// deviceTools is a group whose one function asks title before it runs.
func deviceTools(title string) []any {
	return []any{map[string]any{"name": "device", "tools": []any{"get_location"}, "definitions": []any{
		map[string]any{"name": "get_location", "description": "Where the person is.", "approval": map[string]any{"title": title}},
	}}}
}

func (s *ApprovalTitleSuite) TestACreateWithABlankApprovalTitleIsRefused() {
	status, detail := s.serverClient.failureDetail(http.MethodPost, "/v1/agents/configs",
		map[string]any{"name": "assistant", "tools": deviceTools("  ")})

	s.Equal(http.StatusBadRequest, status)
	s.Equal(codeValidationFailed, detail.Code)
	s.Equal(blankTitleRefusal, detail.Message)
	s.Equal(map[string]string{"tools.0.definitions.0.approval.title": "must not be blank"}, detail.ExceptionFields)
}

// The let-through is per function: a stored blank title on one does not let a new one through on
// another.
func (s *ApprovalTitleSuite) TestAStoredBlankApprovalTitleDoesNotLetANewOneThroughOnAnotherFunction() {
	id := s.storedWithBlankTitle(twoDeviceTools("Share your location?", "Share your contacts?"))

	status, detail := s.serverClient.failureDetail(http.MethodPut, "/v1/agents/configs/"+id,
		map[string]any{"name": "assistant", "tools": twoDeviceTools("", "")})

	s.Equal(http.StatusBadRequest, status)
	s.Equal("tools[0].definitions[1].approval.title must not be blank", detail.Message)
	s.Equal(map[string]string{"tools.0.definitions.1.approval.title": "must not be blank"}, detail.ExceptionFields)
}

func (s *ApprovalTitleSuite) TestAnUpdateThatBlanksAnApprovalTitleIsRefused() {
	id := s.created(deviceTools("Share your location?"))

	status, message := s.serverClient.failure(http.MethodPut, "/v1/agents/configs/"+id,
		map[string]any{"name": "assistant", "tools": deviceTools("")})

	s.Equal(http.StatusBadRequest, status, message)
	s.Contains(message, blankTitleRefusal)
}

func (s *ApprovalTitleSuite) TestAPatchThatBlanksAnApprovalTitleIsRefused() {
	id := s.created(deviceTools("Share your location?"))

	status, message := s.serverClient.failure(http.MethodPatch, "/v1/agents/configs/"+id,
		map[string]any{"tools": deviceTools(" ")})

	s.Equal(http.StatusBadRequest, status, message)
	s.Contains(message, blankTitleRefusal)
}

func (s *ApprovalTitleSuite) TestASyncWithABlankApprovalTitleIsRefused() {
	status, message := s.serverClient.failure(http.MethodPost, "/v1/agents/sync",
		map[string]any{"name": "assistant", "hash": "v1", "tools": deviceTools("")})

	s.Equal(http.StatusBadRequest, status, message)
	s.Contains(message, blankTitleRefusal)
}

func (s *ApprovalTitleSuite) TestAnUpdateOfAnotherFieldKeepsAStoredBlankApprovalTitle() {
	id := s.storedWithBlankTitle()

	s.Equal(http.StatusOK, s.serverClient.do(http.MethodPut, "/v1/agents/configs/"+id,
		map[string]any{"name": "assistant", "instructions": "Be brief.", "tools": deviceTools("")}, nil))
}

func (s *ApprovalTitleSuite) TestAPatchOfAnotherFieldKeepsAStoredBlankApprovalTitle() {
	id := s.storedWithBlankTitle()

	s.Equal(http.StatusOK, s.serverClient.do(http.MethodPatch, "/v1/agents/configs/"+id,
		map[string]any{"instructions": "Be brief.", "tools": deviceTools("")}, nil))
}

func (s *ApprovalTitleSuite) TestASyncOfAnotherFieldKeepsAStoredBlankApprovalTitleAndWarnsAboutIt() {
	s.storedWithBlankTitle()

	var result SyncAgentResult
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPost, "/v1/agents/sync",
		map[string]any{"name": "assistant", "hash": "v2", "instructions": "Be brief.", "tools": deviceTools("")}, &result))

	s.Contains(result.Warnings, `tools[0].definitions[0].approval.title is blank, so the approval asks with the name `+
		`of the function "get_location": set a title`)
}

// The dashboard tests an agent's unsaved changes on a copy it creates from the stored config.
func (s *ApprovalTitleSuite) TestATestCopyOfAConfigWithAStoredBlankApprovalTitleIsCreated() {
	id := s.storedWithBlankTitle()

	s.Equal(http.StatusCreated, s.serverClient.do(http.MethodPost, "/v1/agents/configs", map[string]any{
		"name": "assistant-test-a1b2c3", "tools": deviceTools(""), "tags": map[string]any{store.DraftOfTag: id},
	}, nil))
}

func (s *ApprovalTitleSuite) TestATestCopyNamingAConfigOfAnotherAppIsHeldToTheRule() {
	other := s.storedWithBlankTitle()
	s.useApp(s.data.createApp())

	status, message := s.serverClient.failure(http.MethodPost, "/v1/agents/configs", map[string]any{
		"name": "assistant-test-a1b2c3", "tools": deviceTools(""), "tags": map[string]any{store.DraftOfTag: other},
	})

	s.Equal(http.StatusBadRequest, status, message)
	s.Contains(message, blankTitleRefusal)
}

// created is the id of a new config named assistant with tools.
func (s *ApprovalTitleSuite) created(tools []any) string {
	var config AgentConfig
	s.Require().Equal(http.StatusCreated, s.serverClient.do(http.MethodPost, "/v1/agents/configs",
		map[string]any{"name": "assistant", "tools": tools}, &config))
	return config.Id
}

// storedWithBlankTitle is the id of a config named assistant created with tools (deviceTools by
// default) whose first approval title is then blanked, as a config written before the rule holds
// it: written through the store, past the API.
func (s *ApprovalTitleSuite) storedWithBlankTitle(tools ...[]any) string {
	if tools == nil {
		tools = [][]any{deviceTools("Share your location?")}
	}
	id := s.created(tools[0])
	ctx := s.T().Context()
	config, err := s.store.AgentConfigs.Get(ctx, s.customerID(), id)
	s.Require().NoError(err)
	config.ToolGroups[0].Definitions[0].Approval.Title = ""
	s.Require().NoError(s.store.AgentConfigs.Update(ctx, &config))
	return id
}
