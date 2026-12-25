//go:build integration

package api

import (
	"fmt"
	"net/http"
	"slices"
	"testing"

	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
)

// SandboxEntriesSuite checks the entries of sandbox_options.allowed_domains and
// sandbox_options.network_allow_list that every write of an agent config refuses: an entry that
// cannot work, or one that names a private range. A new entry is refused; one the config
// already held is let through, and a sync warns about it.
type SandboxEntriesSuite struct {
	RouterSuite
}

func TestSandboxEntriesSuite(t *testing.T) {
	runSuite(t, new(SandboxEntriesSuite))
}

func (s *SandboxEntriesSuite) SetupTest() {
	s.useApp(s.data.createApp())
}

// ranges is a sandbox_options of the network allow list entries.
func ranges(entries ...string) map[string]any {
	return map[string]any{"network_allow_list": entries}
}

// domains is a sandbox_options of the allowed domains entries.
func domains(entries ...string) map[string]any {
	return map[string]any{"allowed_domains": entries}
}

// created is the id of a new config named researcher with a sandbox and options.
func (s *SandboxEntriesSuite) created(options map[string]any) string {
	var config AgentConfig
	s.Require().Equal(http.StatusCreated, s.serverClient.do(http.MethodPost, "/v1/agents/configs",
		map[string]any{"name": "researcher", "sandbox": "daytona", "sandbox_options": options}, &config))
	return config.Id
}

// stored is the id of a config named researcher whose network allow list is cidrs and whose
// allowed domains are names, written through the store, past the API, as a config written
// before the rule holds it.
func (s *SandboxEntriesSuite) stored(cidrs, names []string) string {
	id := s.created(nil)
	ctx := s.T().Context()
	config, err := s.store.AgentConfigs.Get(ctx, s.customerID(), id)
	s.Require().NoError(err)
	config.Sandbox.Options.NetworkAllowList, config.Sandbox.Options.AllowedDomains = cidrs, names
	s.Require().NoError(s.store.AgentConfigs.Update(ctx, &config))
	return id
}

func (s *SandboxEntriesSuite) TestACreateWithARangeOfEveryAddressIsRefused() {
	status, detail := s.serverClient.failureDetail(http.MethodPost, "/v1/agents/configs",
		map[string]any{"name": "researcher", "sandbox": "daytona", "sandbox_options": ranges("203.0.113.0/24", "0.0.0.0/0")})

	s.Equal(http.StatusBadRequest, status)
	s.Equal(codeValidationFailed, detail.Code)
	s.Equal(`sandbox_options.network_allow_list[1] "0.0.0.0/0" is wider than /8: set the ranges of the hosts that the code uses`, detail.Message)
	s.Equal(map[string]string{"sandbox_options.network_allow_list.1": "is wider than /8: set the ranges of the hosts that the code uses"},
		detail.ExceptionFields)
}

func (s *SandboxEntriesSuite) TestACreateWithAnIPv6RangeIsRefused() {
	status, message := s.serverClient.failure(http.MethodPost, "/v1/agents/configs",
		map[string]any{"name": "researcher", "sandbox": "daytona", "sandbox_options": ranges("2001:db8::/32")})

	s.Equal(http.StatusBadRequest, status, message)
	s.Equal(`sandbox_options.network_allow_list[0] "2001:db8::/32" is an IPv6 range: the sandbox takes IPv4 ranges only`, message)
}

func (s *SandboxEntriesSuite) TestASyncWithANameThatIsNotOnTheInternetIsRefused() {
	status, message := s.serverClient.failure(http.MethodPost, "/v1/agents/sync",
		map[string]any{"name": "researcher", "hash": "v1", "sandbox": "daytona", "sandbox_options": domains("metadata.google.internal")})

	s.Equal(http.StatusBadRequest, status, message)
	s.Equal(`sandbox_options.allowed_domains[0] "metadata.google.internal" is not a public domain: set a domain that the code reaches on the internet`, message)
}

func (s *SandboxEntriesSuite) TestMoreThanTenRangesAreRefused() {
	entries := make([]string, 11)
	for i := range entries {
		entries[i] = fmt.Sprintf("203.0.%d.0/24", i)
	}
	status, message := s.serverClient.failure(http.MethodPost, "/v1/agents/sync",
		map[string]any{"name": "researcher", "hash": "v1", "sandbox": "daytona", "sandbox_options": ranges(entries...)})

	s.Equal(http.StatusBadRequest, status, message)
	s.Equal("sandbox_options.network_allow_list must have 10 items or fewer", message)
}

// A list stored before the limit is still saved, so an unrelated change is not refused for it,
// and each sync says what is wrong. A shorter list of the stored ranges is not new either.
func (s *SandboxEntriesSuite) TestAStoredListOfMoreThanTenRangesIsKeptAndWarnedAbout() {
	entries := make([]string, 12)
	for i := range entries {
		entries[i] = fmt.Sprintf("203.0.%d.0/24", i)
	}
	id := s.stored(entries, nil)

	s.Equal(http.StatusOK, s.serverClient.do(http.MethodPatch, "/v1/agents/configs/"+id,
		map[string]any{"instructions": "Be brief."}, nil))
	s.Equal(http.StatusOK, s.serverClient.do(http.MethodPatch, "/v1/agents/configs/"+id,
		map[string]any{"sandbox_options": ranges(entries[1:]...)}, nil))

	var result SyncAgentResult
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPost, "/v1/agents/sync",
		map[string]any{"name": "researcher", "hash": "v2", "sandbox": "daytona", "sandbox_options": ranges(entries[1:]...)}, &result))
	s.Contains(result.Warnings, "sandbox_options.network_allow_list in agent.yaml has 11 items, and the sandbox takes 10 or fewer: "+
		"a sandbox of the agent cannot be made until you remove some")

	status, message := s.serverClient.failure(http.MethodPatch, "/v1/agents/configs/"+id,
		map[string]any{"sandbox_options": ranges(append(entries[1:], "198.51.100.0/24")...)})
	s.Equal(http.StatusBadRequest, status, message)
	s.Equal("sandbox_options.network_allow_list must have 10 items or fewer", message)
}

func (s *SandboxEntriesSuite) TestAReorderedStoredListOfMoreThanTenRangesIsKept() {
	entries := make([]string, 12)
	for i := range entries {
		entries[i] = fmt.Sprintf("203.0.%d.0/24", i)
	}
	id := s.stored(entries, nil)
	reordered := slices.Clone(entries)
	slices.Reverse(reordered)

	s.Equal(http.StatusOK, s.serverClient.do(http.MethodPatch, "/v1/agents/configs/"+id,
		map[string]any{"sandbox_options": ranges(reordered...)}, nil))
}

// A list of the same length that repeats a stored range in place of another holds no new range
// and is no longer than the stored one.
func (s *SandboxEntriesSuite) TestAStoredListOfMoreThanTenRangesWithARepeatedRangeIsKept() {
	entries := make([]string, 12)
	for i := range entries {
		entries[i] = fmt.Sprintf("203.0.%d.0/24", i)
	}
	id := s.stored(entries, nil)
	repeated := slices.Clone(entries)
	repeated[11] = entries[0]

	s.Equal(http.StatusOK, s.serverClient.do(http.MethodPatch, "/v1/agents/configs/"+id,
		map[string]any{"sandbox_options": ranges(repeated...)}, nil))
}

func (s *SandboxEntriesSuite) TestAStoredListThatGrowsPastTenByRepeatingARangeIsRefused() {
	entries := make([]string, 10)
	for i := range entries {
		entries[i] = fmt.Sprintf("203.0.%d.0/24", i)
	}
	id := s.stored(entries, nil)

	status, message := s.serverClient.failure(http.MethodPatch, "/v1/agents/configs/"+id,
		map[string]any{"sandbox_options": ranges(append(entries, entries[0])...)})
	s.Equal(http.StatusBadRequest, status, message)
	s.Equal("sandbox_options.network_allow_list must have 10 items or fewer", message)
}

func (s *SandboxEntriesSuite) TestAnUpdateWithALinkLocalAddressIsRefused() {
	id := s.created(ranges("203.0.113.0/24"))

	status, message := s.serverClient.failure(http.MethodPut, "/v1/agents/configs/"+id,
		map[string]any{"name": "researcher", "sandbox": "daytona", "sandbox_options": ranges("169.254.169.254/32")})

	s.Equal(http.StatusBadRequest, status, message)
	s.Equal(`sandbox_options.network_allow_list[0] "169.254.169.254/32" includes the link-local range 169.254.0.0/16: set only public ranges`, message)
}

func (s *SandboxEntriesSuite) TestAPatchWithAPrivateRangeIsRefused() {
	id := s.created(nil)

	status, message := s.serverClient.failure(http.MethodPatch, "/v1/agents/configs/"+id,
		map[string]any{"sandbox_options": ranges("10.0.0.0/8")})

	s.Equal(http.StatusBadRequest, status, message)
	s.Equal(`sandbox_options.network_allow_list[0] "10.0.0.0/8" includes the private range 10.0.0.0/8: set only public ranges`, message)
}

func (s *SandboxEntriesSuite) TestASyncWithATopLevelDomainIsRefused() {
	status, detail := s.serverClient.failureDetail(http.MethodPost, "/v1/agents/sync",
		map[string]any{"name": "researcher", "hash": "v1", "sandbox": "daytona", "sandbox_options": domains("api.example.org", "*.com")})

	s.Equal(http.StatusBadRequest, status)
	s.Equal(codeValidationFailed, detail.Code)
	s.Equal(`sandbox_options.allowed_domains[1] "*.com" covers a whole top-level domain: set a domain under it`, detail.Message)
	s.Equal(map[string]string{"sandbox_options.allowed_domains.1": "covers a whole top-level domain: set a domain under it"},
		detail.ExceptionFields)
}

func (s *SandboxEntriesSuite) TestASyncWithEveryDomainIsRefused() {
	status, message := s.serverClient.failure(http.MethodPost, "/v1/agents/sync",
		map[string]any{"name": "researcher", "hash": "v1", "sandbox": "daytona", "sandbox_options": domains("*")})

	s.Equal(http.StatusBadRequest, status, message)
	s.Equal(`sandbox_options.allowed_domains[0] "*" covers every domain: set the domains that the code uses`, message)
}

func (s *SandboxEntriesSuite) TestACreateWithADomainAndAPortIsRefused() {
	status, message := s.serverClient.failure(http.MethodPost, "/v1/agents/configs",
		map[string]any{"name": "researcher", "sandbox": "daytona", "sandbox_options": domains("example.com:8443")})

	s.Equal(http.StatusBadRequest, status, message)
	s.Equal(`sandbox_options.allowed_domains[0] "example.com:8443" is not a domain: set only the host name, with no scheme, port or path`, message)
}

func (s *SandboxEntriesSuite) TestAPublicRangeAndAWildcardDomainAreStored() {
	id := s.created(ranges("203.0.113.0/24", "198.51.100.0/24"))

	var read AgentConfig
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodGet, "/v1/agents/configs/"+id, nil, &read))
	s.Equal([]string{"203.0.113.0/24", "198.51.100.0/24"}, value(value(read.SandboxOptions).NetworkAllowList))

	var result SyncAgentResult
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPost, "/v1/agents/sync",
		map[string]any{"name": "analyst", "hash": "v1", "sandbox": "daytona", "sandbox_options": domains("*.example.org")}, &result))
	s.Empty(result.Warnings)
}

// A config stored with the entry before the rule is still saved, so an unrelated change is not
// refused for it, and each sync says what is wrong.
func (s *SandboxEntriesSuite) TestASyncOfAnotherFieldKeepsAStoredEntryAndWarnsAboutIt() {
	s.stored([]string{"0.0.0.0/0"}, nil)
	warning := `sandbox_options.network_allow_list[0] "0.0.0.0/0" in agent.yaml is wider than /8: set the ranges of the hosts that the code uses. ` +
		`The entry covers the whole network, which counts as full network access: where the sandbox limits allow only allow lists, ` +
		`sessions of the agent run without the sandbox until you change it`

	var result SyncAgentResult
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPost, "/v1/agents/sync",
		map[string]any{"name": "researcher", "hash": "v2", "instructions": "Be brief.", "sandbox": "daytona",
			"sandbox_options": ranges("0.0.0.0/0")}, &result))
	s.Contains(result.Warnings, warning)

	var again SyncAgentResult
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPost, "/v1/agents/sync",
		map[string]any{"name": "researcher", "hash": "v2", "instructions": "Be brief.", "sandbox": "daytona",
			"sandbox_options": ranges("0.0.0.0/0")}, &again))
	s.True(again.Unchanged)
	s.Contains(again.Warnings, warning)
}

func (s *SandboxEntriesSuite) TestASyncThatAddsAnEntryBesideAStoredOneIsRefused() {
	s.stored(nil, []string{"*.com"})

	status, message := s.serverClient.failure(http.MethodPost, "/v1/agents/sync",
		map[string]any{"name": "researcher", "hash": "v2", "sandbox": "daytona", "sandbox_options": domains("*.com", "*.net")})

	s.Equal(http.StatusBadRequest, status, message)
	s.Equal(`sandbox_options.allowed_domains[1] "*.net" covers a whole top-level domain: set a domain under it`, message)
}

func (s *SandboxEntriesSuite) TestAPatchOrAnUpdateOfAnotherFieldKeepsAStoredEntry() {
	id := s.stored(nil, []string{"api.example.com:8443"})

	s.Equal(http.StatusOK, s.serverClient.do(http.MethodPatch, "/v1/agents/configs/"+id,
		map[string]any{"instructions": "Be brief."}, nil))
	s.Equal(http.StatusOK, s.serverClient.do(http.MethodPut, "/v1/agents/configs/"+id,
		map[string]any{"name": "researcher", "instructions": "Be brief.", "sandbox": "daytona",
			"sandbox_options": domains("api.example.com:8443")}, nil))
}

// The dashboard tests unsaved changes on a test copy that has the stored values of the agent.
func (s *SandboxEntriesSuite) TestATestCopyKeepsAStoredEntryAndRefusesANewOne() {
	id := s.stored([]string{"0.0.0.0/0"}, nil)

	copied := map[string]any{"name": "researcher-test", "sandbox": "daytona", "sandbox_options": ranges("0.0.0.0/0"),
		"tags": map[string]any{store.DraftOfTag: id}}
	s.Equal(http.StatusCreated, s.serverClient.do(http.MethodPost, "/v1/agents/configs", copied, nil))

	widened := map[string]any{"name": "researcher-test-2", "sandbox": "daytona", "sandbox_options": ranges("0.0.0.0/0", "10.0.0.0/8"),
		"tags": map[string]any{store.DraftOfTag: id}}
	status, message := s.serverClient.failure(http.MethodPost, "/v1/agents/configs", widened)
	s.Equal(http.StatusBadRequest, status, message)
	s.Contains(message, `sandbox_options.network_allow_list[1] "10.0.0.0/8"`)
}

func (s *SandboxEntriesSuite) TestAReorderedStoredListIsNotNew() {
	id := s.stored(nil, []string{"api.example.org", "*.com", "*.net"})

	s.Equal(http.StatusOK, s.serverClient.do(http.MethodPatch, "/v1/agents/configs/"+id,
		map[string]any{"sandbox_options": domains("*.net", "api.example.org", "*.com")}, nil))
}
