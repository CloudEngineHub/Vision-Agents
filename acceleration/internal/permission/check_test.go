package permission

import (
	"bytes"
	"log/slog"
	"strings"
	"testing"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"
	"github.com/stretchr/testify/suite"

	"github.com/GetStream/Vision-Agents/acceleration/internal/auth"
	"github.com/GetStream/Vision-Agents/acceleration/internal/config"
	"github.com/GetStream/Vision-Agents/acceleration/internal/routing"
)

type CheckSuite struct {
	suite.Suite
	guest, user Set
	// every is a session with each feature on.
	every Features
}

func TestCheckSuite(t *testing.T) {
	suite.Run(t, new(CheckSuite))
}

func (s *CheckSuite) SetupTest() {
	s.guest = For(auth.KindGuest, routing.Caller{})
	s.user = For(auth.KindAuthenticated, routing.Caller{})
	s.every = Features{
		SessionVoice, SessionVideo, SessionIncognito, SessionNavigate, SessionMemory, SessionTools,
		SessionConnectors, SearchRun, TaskManage,
	}
}

func (s *CheckSuite) checker(mode config.PermissionsMode) *Checker {
	return NewChecker(config.Permissions{Mode: mode}, slog.New(slog.DiscardHandler))
}

// counted reads the series by label name, so a label that is not called auth fails the test.
func (s *CheckSuite) counted(check string, name string) float64 {
	return testutil.ToFloat64(WouldRefuse.With(prometheus.Labels{
		"check": check, "auth": string(auth.KindGuest), "operation": name,
	}))
}

// Catches a feature the device asked for taken out instead of refused, or one left out: the refusal
// names each in order, and the guest it refuses.
func (s *CheckSuite) TestEnforceRefusesAGuestEachFeatureItAskedForInOrder() {
	result := decideSession(config.PermissionsEnforce, s.guest, s.every, Features{}, nil)

	s.Equal([]Name{SessionVideo, SessionIncognito, SessionNavigate, SessionMemory,
		SessionTools, SessionConnectors, SearchRun, TaskManage}, result.Missing)
	s.Nil(result.Drop())
	s.Equal(&DeniedError{Kind: auth.KindGuest, Missing: result.Missing}, result.Err())
}

// Catches a feature of the agent config refused instead of taken out, or taken out unsorted: the
// guest cannot change the config, so a refusal would shut it out of every session of it.
func (s *CheckSuite) TestEnforceDropsEachFeatureOfTheConfigSorted() {
	result := decideSession(config.PermissionsEnforce, s.guest, Features{}, s.every, nil)

	s.NoError(result.Err())
	s.Equal([]Name{SearchRun, SessionConnectors, SessionIncognito, SessionMemory, SessionNavigate,
		SessionTools, SessionVideo, TaskManage}, result.Drop())
}

// Catches a feature both the request and the config turn on being taken out: the device asked for
// it, so it is refused, and only once.
func (s *CheckSuite) TestAFeatureTheDeviceAlsoAskedForIsRefusedAndNotDropped() {
	result := decideSession(config.PermissionsEnforce, s.guest, Features{SessionVideo},
		Features{SessionVideo, SearchRun}, nil)

	s.Equal([]Name{SessionVideo}, result.Missing)
	s.Equal([]Name{SearchRun}, result.Dropped)
}

// Catches a feature that is off being dropped or refused anyway.
func (s *CheckSuite) TestAFeatureThatIsOffIsNeitherDroppedNorRefused() {
	result := decideSession(config.PermissionsEnforce, s.guest, Features{}, Features{TaskManage}, nil)

	s.Equal([]Name{TaskManage}, result.Drop())
	s.Nil(result.Missing)
}

// Catches a carry-on asked again for what the session it carries on already used, asked for or
// turned on by the config.
func (s *CheckSuite) TestInheritedPermissionsAreNotAskedForAgain() {
	result := decideSession(config.PermissionsEnforce, s.guest, Features{SessionMemory, SessionTools},
		Features{SearchRun, SessionVideo}, []Name{SessionMemory, SearchRun})

	s.Equal([]Name{SessionTools}, result.Missing)
	s.Equal([]Name{SessionVideo}, result.Drop())
}

// Catches a caller with every permission losing a feature.
func (s *CheckSuite) TestASignedInUserKeepsEveryFeature() {
	result := decideSession(config.PermissionsEnforce, s.user, s.every, s.every, nil)

	s.NoError(result.Err())
	s.Nil(result.Drop())
}

// Catches off still refusing, dropping or counting.
func (s *CheckSuite) TestOffChecksNothing() {
	refused, dropped := s.counted(CheckSessionRefuse, string(SessionVideo)), s.counted(CheckSessionDrop, string(SessionVideo))

	result := s.checker(config.PermissionsOff).Session(s.T().Context(), s.guest, s.every, s.every, nil, "app", "session")

	s.Equal(SessionResult{}, result)
	s.Equal(refused, s.counted(CheckSessionRefuse, string(SessionVideo)))
	s.Equal(dropped, s.counted(CheckSessionDrop, string(SessionVideo)))
}

// Catches the apps in enforce_apps still refused when the mode is off: off is what an operator sets
// to stop every refusal at once.
func (s *CheckSuite) TestOffWinsOverTheAppsInEnforce() {
	checker := NewChecker(config.Permissions{Mode: config.PermissionsOff, EnforceApps: []string{"listed"}},
		slog.New(slog.DiscardHandler))

	s.Equal(OperationResult{}, checker.Operation(s.T().Context(), s.guest, "search", "listed"))
	s.Equal(SessionResult{}, checker.Session(s.T().Context(), s.guest, s.every, s.every, nil, "listed", "s1"))
}

// Catches shadow refusing or dropping, or not saying and counting what enforce would.
func (s *CheckSuite) TestShadowRefusesAndDropsNothingButCountsIt() {
	video, search := s.counted(CheckSessionRefuse, string(SessionVideo)), s.counted(CheckSessionDrop, string(SearchRun))
	videoDropped, searchRefused := s.counted(CheckSessionDrop, string(SessionVideo)), s.counted(CheckSessionRefuse, string(SearchRun))

	result := s.checker(config.PermissionsShadow).Session(s.T().Context(), s.guest, Features{SessionVideo},
		Features{SearchRun}, nil, "app", "session")

	s.NoError(result.Err())
	s.Nil(result.Drop())
	s.True(result.Shadow)
	s.Equal([]Name{SessionVideo}, result.Missing)
	s.Equal([]Name{SearchRun}, result.Dropped)
	s.Equal(1.0, s.counted(CheckSessionRefuse, string(SessionVideo))-video)
	s.Equal(1.0, s.counted(CheckSessionDrop, string(SearchRun))-search)
	s.Equal(videoDropped, s.counted(CheckSessionDrop, string(SessionVideo)), "the refusal is counted as a drop")
	s.Equal(searchRefused, s.counted(CheckSessionRefuse, string(SearchRun)), "the drop is counted as a refusal")
}

// Catches shadow counting a feature the session does not have.
func (s *CheckSuite) TestShadowCountsNoFeatureThatIsOff() {
	search := s.counted(CheckSessionDrop, string(SearchRun))

	result := s.checker(config.PermissionsShadow).Session(s.T().Context(), s.guest, Features{}, Features{}, nil, "app", "session")

	s.False(result.Shadow)
	s.Equal(search, s.counted(CheckSessionDrop, string(SearchRun)))
}

// Catches enforce admitting an operation the guest may not call.
func (s *CheckSuite) TestEnforceRefusesAnOperationWithMissingPermissions() {
	result := decideOperation(config.PermissionsEnforce, s.guest, "search")

	s.Equal(OperationResult{Listed: true, Missing: []Name{SearchRun}, Refuse: true}, result)
}

// Catches an operation Operations does not name being admitted.
func (s *CheckSuite) TestEnforceRefusesAnUnlistedOperation() {
	result := decideOperation(config.PermissionsEnforce, s.user, "deleteAgent")

	s.Equal(OperationResult{Refuse: true}, result)
}

// Catches an operation refused to a caller that has what it needs.
func (s *CheckSuite) TestEnforceAdmitsAnOperationTheCallerMayCall() {
	s.Equal(OperationResult{Listed: true}, decideOperation(config.PermissionsEnforce, s.guest, "createSession"))
}

// Catches shadow refusing an operation, or not counting it.
func (s *CheckSuite) TestShadowAdmitsAnOperationButCountsIt() {
	before := s.counted(CheckOperation, "search")

	result := s.checker(config.PermissionsShadow).Operation(s.T().Context(), s.guest, "search", "app")

	s.False(result.Refuse)
	s.True(result.Shadow)
	s.Equal(1.0, s.counted(CheckOperation, "search")-before)
}

// Catches off refusing or counting an operation.
func (s *CheckSuite) TestOffRefusesNoOperation() {
	before := s.counted(CheckOperation, "deleteAgent")

	s.Equal(OperationResult{}, s.checker(config.PermissionsOff).Operation(s.T().Context(), s.guest, "deleteAgent", "app"))
	s.Equal(before, s.counted(CheckOperation, "deleteAgent"))
}

// Catches a router started in off or shadow without saying so, or enforce warning of nothing.
func (s *CheckSuite) TestPermissionsOffAndShadowAreWarnedOf() {
	for mode, warned := range map[config.PermissionsMode]string{
		config.PermissionsOff:     "permissions are off",
		config.PermissionsShadow:  "permissions are in shadow",
		config.PermissionsEnforce: "",
	} {
		var logs bytes.Buffer

		NewChecker(config.Permissions{Mode: mode}, slog.New(slog.NewTextHandler(&logs, nil)))

		if warned == "" {
			s.Empty(logs.String(), mode)
			continue
		}
		s.Contains(logs.String(), "level=WARN", mode)
		s.Contains(logs.String(), warned, mode)
		s.Contains(logs.String(), "ROUTER_PERMISSIONS_MODE", mode)
	}
}

// Catches a list of apps in enforce that nobody is told about at start, or told about by count
// only, so that a wrong id goes unseen.
func (s *CheckSuite) TestTheWarningListsTheAppsInEnforce() {
	var listed, unlisted bytes.Buffer

	NewChecker(config.Permissions{Mode: config.PermissionsShadow, EnforceApps: []string{"a1", "b2"}},
		slog.New(slog.NewTextHandler(&listed, nil)))
	NewChecker(config.Permissions{Mode: config.PermissionsShadow}, slog.New(slog.NewTextHandler(&unlisted, nil)))

	s.Contains(listed.String(), `enforce_apps="[a1 b2]"`)
	s.Contains(listed.String(), "in enforce for the listed apps")
	s.NotContains(unlisted.String(), "enforce_apps")
	s.NotContains(unlisted.String(), "listed apps")
}

// Catches off with a list saying that it refuses nothing while it refuses the listed apps, or
// saying nothing of the list.
func (s *CheckSuite) TestTheWarningOfOffSaysTheListedAppsAreRefusedNothingToo() {
	var logs bytes.Buffer

	NewChecker(config.Permissions{Mode: config.PermissionsOff, EnforceApps: []string{"a1"}},
		slog.New(slog.NewTextHandler(&logs, nil)))

	s.Contains(logs.String(), "refused nothing, in the listed apps too")
	s.Contains(logs.String(), `enforce_apps=[a1]`)
}

// Catches enforce warning of a list that changes nothing in it.
func (s *CheckSuite) TestEnforceWithAListWarnsOfNothing() {
	var logs bytes.Buffer

	NewChecker(config.Permissions{Mode: config.PermissionsEnforce, EnforceApps: []string{"a1"}},
		slog.New(slog.NewTextHandler(&logs, nil)))

	s.Empty(logs.String())
}

// Catches the list ignored, or applied to every app: in shadow, a listed app is refused and
// another is only counted.
func (s *CheckSuite) TestAnAppInEnforceIsRefusedInShadow() {
	checker := NewChecker(config.Permissions{Mode: config.PermissionsShadow, EnforceApps: []string{"listed"}},
		slog.New(slog.DiscardHandler))
	before := s.counted(CheckOperation, "search")

	s.True(checker.Operation(s.T().Context(), s.guest, "search", "listed").Refuse)
	s.Error(checker.Session(s.T().Context(), s.guest, Features{SessionVideo}, Features{}, nil, "listed", "s1").Err())
	other := checker.Operation(s.T().Context(), s.guest, "search", "other")

	s.False(other.Refuse)
	s.True(other.Shadow)
	s.NoError(checker.Session(s.T().Context(), s.guest, Features{SessionVideo}, Features{}, nil, "other", "s2").Err())
	s.Equal(1.0, s.counted(CheckOperation, "search")-before, "only the other app is counted")
}

// Catches shadow logging every request of an app, or one app's line hiding another's.
func (s *CheckSuite) TestShadowLogsOnceAMinutePerAppAndOperation() {
	var logs bytes.Buffer
	checker := NewChecker(config.Permissions{Mode: config.PermissionsShadow}, slog.New(slog.NewTextHandler(&logs, nil)))
	logs.Reset()

	checker.Operation(s.T().Context(), s.guest, "search", "a")
	checker.Operation(s.T().Context(), s.guest, "search", "a")
	checker.Operation(s.T().Context(), s.guest, "search", "b")
	checker.Operation(s.T().Context(), s.guest, "deleteAgent", "a")
	checker.Session(s.T().Context(), s.guest, Features{SessionVideo}, Features{}, nil, "a", "s1")
	checker.Session(s.T().Context(), s.guest, Features{SessionVideo}, Features{}, nil, "a", "s2")

	s.Equal(3, strings.Count(logs.String(), "would refuse a device an operation"))
	s.Equal(1, strings.Count(logs.String(), "would refuse a device a session feature"))
	s.Contains(logs.String(), "session=s1")
	s.NotContains(logs.String(), "session=s2")
}

// Catches the app's frequent drops taking the log slot of its rarer refusal: the refusal is the
// line that says which apps would get a 403.
func (s *CheckSuite) TestShadowLogsARefusalOfAnAppThatAlsoDrops() {
	var logs bytes.Buffer
	checker := NewChecker(config.Permissions{Mode: config.PermissionsShadow}, slog.New(slog.NewTextHandler(&logs, nil)))
	logs.Reset()

	checker.Session(s.T().Context(), s.guest, Features{}, Features{SearchRun}, nil, "a", "s1")
	checker.Session(s.T().Context(), s.guest, Features{}, Features{SearchRun}, nil, "a", "s2")
	checker.Session(s.T().Context(), s.guest, Features{SessionMemory}, Features{SearchRun}, nil, "a", "s3")

	s.Equal(1, strings.Count(logs.String(), "would take a feature out of a device's session"))
	s.Contains(logs.String(), "session=s1 kind=guest dropped=[search.run]")
	s.Equal(1, strings.Count(logs.String(), "would refuse a device a session feature"))
	s.Contains(logs.String(), "session=s3 kind=guest missing=[session.memory]")
}

// Catches a shadow line without its app, when the context it is logged with does not name it.
func (s *CheckSuite) TestShadowLinesNameTheApp() {
	var logs bytes.Buffer
	checker := NewChecker(config.Permissions{Mode: config.PermissionsShadow}, slog.New(slog.NewTextHandler(&logs, nil)))
	logs.Reset()

	checker.Operation(s.T().Context(), s.guest, "search", "app-1")
	checker.Session(s.T().Context(), s.guest, Features{SessionVideo}, Features{SearchRun}, nil, "app-1", "s1")

	s.Equal(3, strings.Count(logs.String(), " app_id=app-1 "), logs.String())
}
