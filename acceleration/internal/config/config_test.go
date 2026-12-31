package config

import (
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/suite"

	"github.com/GetStream/Vision-Agents/acceleration/internal/echocancel/echodelay"
	"github.com/GetStream/Vision-Agents/acceleration/internal/egress"
	"github.com/GetStream/Vision-Agents/acceleration/internal/pricing"
)

type ConfigSuite struct {
	suite.Suite
}

func TestConfigSuite(t *testing.T) {
	suite.Run(t, new(ConfigSuite))
}

// clean keeps one test's variables out of the next one's, since Load both reads the
// environment and writes to it.
func (s *ConfigSuite) SetupTest() {
	for _, variable := range variables {
		s.T().Setenv(variable, "")
		s.Require().NoError(os.Unsetenv(variable))
	}
	s.T().Setenv(EnvVar, Local)
	s.T().Setenv(FileVar, "")
	s.Require().NoError(os.Unsetenv(FileVar))
}

func (s *ConfigSuite) TestEveryEnvironmentLoads() {
	for _, name := range []string{Local, Staging, Testing} {
		s.T().Setenv(EnvVar, name)
		config, from, err := Load("")
		s.Require().NoError(err, name)
		s.Equal(name, from)
		s.Equal(":8080", config.Addr, "the default fills in what no file sets")
	}
}

func (s *ConfigSuite) TestTheKnowledgeProvidersCostIsConfigThatAFileReplaces() {
	path := filepath.Join(s.T().TempDir(), "router.yaml")
	s.Require().NoError(os.WriteFile(path, []byte("knowledge:\n  stream_cost:\n    bytes_written:\n      usd: 2.6\n      per: 1000000000\n      minimum: 10000\n"), 0o600))

	config, _, err := Load(path)

	s.Require().NoError(err)
	s.Equal(pricing.Rate{USD: 2.6, Per: 1_000_000_000, Minimum: 10_000}, config.Knowledge.StreamCost["bytes_written"],
		"a price change of the provider's is a line of config")
	s.Equal(pricing.Rate{USD: 0.33, Per: 730_000_000_000}, config.Knowledge.StreamCost["byte_hours"],
		"what the file does not name keeps the provider's list price")
}

func (s *ConfigSuite) TestAKnowledgeCostWithNoUnitIsRefused() {
	path := filepath.Join(s.T().TempDir(), "router.yaml")
	s.Require().NoError(os.WriteFile(path, []byte("knowledge:\n  stream_cost:\n    bytes_written:\n      usd: 2.6\n"), 0o600))

	_, _, err := Load(path)

	s.ErrorContains(err, "knowledge.stream_cost.bytes_written")
}

func (s *ConfigSuite) TestTestingUsesItsOwnDatabase() {
	s.T().Setenv(EnvVar, Local)
	local, _, err := Load("")
	s.Require().NoError(err)

	s.T().Setenv(EnvVar, Testing)
	testing, _, err := Load("")
	s.Require().NoError(err)

	s.NotEqual(local.Postgres.DSN, testing.Postgres.DSN)
	s.Contains(testing.Postgres.DSN, "_test?", "the store suite refuses any other database")
}

func (s *ConfigSuite) TestTheEnvironmentWinsOverTheEmbeddedFile() {
	s.T().Setenv("ROUTER_POSTGRES_DSN", "postgres://elsewhere/db")

	config, _, err := Load("")
	s.Require().NoError(err)

	s.Equal("postgres://elsewhere/db", config.Postgres.DSN)
	s.True(strings.HasPrefix(config.Redis.Addr, "localhost:"), "the file fills in what is unset")
}

func (s *ConfigSuite) TestTheTestingFileWinsOverTheEnvironment() {
	s.T().Setenv(EnvVar, Testing)
	s.T().Setenv("ROUTER_POSTGRES_DSN", "postgres://localhost:55432/model_router")

	config, _, err := Load("")
	s.Require().NoError(err)

	s.Contains(config.Postgres.DSN, "model_router_test")
}

func (s *ConfigSuite) TestTestingPortOverridesKeepTheTestDatabase() {
	s.T().Setenv(EnvVar, Testing)
	s.T().Setenv("ROUTER_POSTGRES_DSN", "postgres://prod.example:5432/model_router")
	s.T().Setenv("ROUTER_TEST_POSTGRES_PORT", "45432")
	s.T().Setenv("ROUTER_TEST_REDIS_PORT", "46379")

	config, _, err := Load("")
	s.Require().NoError(err)

	s.Equal("postgres://postgres:postgres@localhost:45432/model_router_test?sslmode=disable", config.Postgres.DSN)
	s.Equal("localhost:46379", config.Redis.Addr)
}

func (s *ConfigSuite) TestAFileOfYourOwn() {
	path := filepath.Join(s.T().TempDir(), "router.yaml")
	s.Require().NoError(os.WriteFile(path, []byte(`
addr: ":9000"
postgres:
  dsn: postgres://db/self_hosted
redis:
  addr: redis:6379
auth:
  mode: api_key
data_move:
  retention: 48h
`), 0o600))

	config, from, err := Load(path)
	s.Require().NoError(err)

	s.Equal(path, from)
	s.Equal(":9000", config.Addr)
	s.Equal("postgres://db/self_hosted", config.Postgres.DSN)
	s.Equal("redis:6379", config.Redis.Addr)
	s.Equal("api_key", config.Auth.Mode)
	s.Equal(48*time.Hour, config.DataMove.Retention)
	s.EqualValues(200, config.RateLimit.MessagesPerDay, "a file that says nothing keeps the default")
}

func (s *ConfigSuite) TestAFileThatStillHoldsAPlainKEKIsRefused() {
	path := filepath.Join(s.T().TempDir(), "router.yaml")
	s.Require().NoError(os.WriteFile(path, []byte("auth:\n  mode: api_key\n  kek: a-passphrase\n"), 0o600))

	_, _, err := Load(path)
	s.EqualError(err, "config: "+path+": auth.kek is no longer read: set ROUTER_DEV_KEK on a laptop or in CI, "+
		"or ROUTER_AUTH_KEK_V1_WRAPPED with auth.kms_key on a hosted router")
	s.NotContains(err.Error(), "a-passphrase")
}

func (s *ConfigSuite) TestAFileIsFoundThroughTheEnvironmentToo() {
	path := filepath.Join(s.T().TempDir(), "router.yaml")
	s.Require().NoError(os.WriteFile(path, []byte("addr: \":9100\"\n"), 0o600))
	s.T().Setenv(FileVar, path)

	config, _, err := Load("")
	s.Require().NoError(err)

	s.Equal(":9100", config.Addr)
}

func (s *ConfigSuite) TestAMissingFileIsRefused() {
	_, _, err := Load(filepath.Join(s.T().TempDir(), "absent.yaml"))
	s.ErrorContains(err, "absent.yaml")
}

func (s *ConfigSuite) TestAnUnknownEnvironmentIsRefused() {
	s.T().Setenv(EnvVar, "production")
	_, _, err := Load("")
	s.ErrorContains(err, `unknown ROUTER_ENV "production"`)
}

func (s *ConfigSuite) TestDevelopmentStillNamesTheLocalFile() {
	s.T().Setenv(EnvVar, "development")
	config, from, err := Load("")
	s.Require().NoError(err)

	s.Equal(Local, from)
	s.Contains(config.Postgres.DSN, "model_router")
}

func (s *ConfigSuite) TestSettingsAreReadableFromTheEnvironmentAfterwards() {
	path := filepath.Join(s.T().TempDir(), "router.yaml")
	s.Require().NoError(os.WriteFile(path, []byte("postgres:\n  dsn: postgres://db/exported\n"), 0o600))

	_, _, err := Load(path)
	s.Require().NoError(err)

	s.Equal("postgres://db/exported", os.Getenv("ROUTER_POSTGRES_DSN"),
		"cmd/agent and the suites find the database the same way")
}

func (s *ConfigSuite) TestSpeculativeRepliesAreOffUnlessAskedFor() {
	config, _, err := Load("")
	s.Require().NoError(err)
	s.False(config.Agent.SpeculativeReplies)

	s.T().Setenv("ROUTER_SPECULATIVE_REPLIES", "true")
	config, _, err = Load("")
	s.Require().NoError(err)
	s.True(config.Agent.SpeculativeReplies)
}

func (s *ConfigSuite) TestConnectorsAreOffUnlessAskedFor() {
	config, _, err := Load("")
	s.Require().NoError(err)
	s.False(config.Connectors.Enabled)

	s.T().Setenv("ROUTER_CONNECTORS_ENABLED", "true")
	config, _, err = Load("")
	s.Require().NoError(err)
	s.True(config.Connectors.Enabled)
}

// TestDirectCallsAreCappedAtSixtyAMinuteUnlessAskedOtherwise: the default, the variable that
// changes it, 0 that turns it off, and a negative cap refused (AI-958).
func (s *ConfigSuite) TestDirectCallsAreCappedAtSixtyAMinuteUnlessAskedOtherwise() {
	config, _, err := Load("")
	s.Require().NoError(err)
	s.EqualValues(60, config.Connectors.ProxyCallsPerMinute)

	s.T().Setenv("ROUTER_CONNECTORS_PROXY_CALLS_PER_MINUTE", "0")
	config, _, err = Load("")
	s.Require().NoError(err)
	s.Zero(config.Connectors.ProxyCallsPerMinute)

	s.T().Setenv("ROUTER_CONNECTORS_PROXY_CALLS_PER_MINUTE", "-1")
	_, _, err = Load("")
	s.ErrorContains(err, "connectors.proxy_calls_per_minute")
}

// TestRunsAreCappedAtTwentyPerAppUnlessAskedOtherwise: the default, the variable that changes
// it, 0 that turns it off, and a negative cap refused.
func (s *ConfigSuite) TestRunsAreCappedAtTwentyPerAppUnlessAskedOtherwise() {
	config, _, err := Load("")
	s.Require().NoError(err)
	s.EqualValues(20, config.Runs.ConcurrentPerApp)

	s.T().Setenv("ROUTER_RUNS_CONCURRENT_PER_APP", "0")
	config, _, err = Load("")
	s.Require().NoError(err)
	s.Zero(config.Runs.ConcurrentPerApp)

	s.T().Setenv("ROUTER_RUNS_CONCURRENT_PER_APP", "-1")
	_, _, err = Load("")
	s.ErrorContains(err, "runs.concurrent_per_app")
}

func (s *ConfigSuite) TestKnowledgeIsCutByTheIngestLimitsUnlessAskedOtherwise() {
	config, _, err := Load("")
	s.Require().NoError(err)
	s.Equal(500, config.Knowledge.MinChunk)
	s.Equal(128, config.Knowledge.MaxHeading)

	s.T().Setenv("ROUTER_KNOWLEDGE_MIN_CHUNK", "800")
	s.T().Setenv("ROUTER_KNOWLEDGE_MAX_HEADING", "64")
	config, _, err = Load("")
	s.Require().NoError(err)
	s.Equal(800, config.Knowledge.MinChunk)
	s.Equal(64, config.Knowledge.MaxHeading)
}

func (s *ConfigSuite) TestAHeadingLimitNotUnderTheMinimumChunkIsRefused() {
	s.T().Setenv("ROUTER_KNOWLEDGE_MIN_CHUNK", "500")
	s.T().Setenv("ROUTER_KNOWLEDGE_MAX_HEADING", "500")

	_, _, err := Load("")

	s.ErrorContains(err, "knowledge.max_heading")
	s.ErrorContains(err, "knowledge.min_chunk")
}

func (s *ConfigSuite) TestANegativeKnowledgeLimitIsRefused() {
	s.T().Setenv("ROUTER_KNOWLEDGE_MAX_HEADING", "-1")

	_, _, err := Load("")

	s.ErrorContains(err, "knowledge.max_heading")
}

func (s *ConfigSuite) TestKnowledgeLimitsOfZeroAreAccepted() {
	s.T().Setenv("ROUTER_KNOWLEDGE_MIN_CHUNK", "0")
	s.T().Setenv("ROUTER_KNOWLEDGE_MAX_HEADING", "0")

	config, _, err := Load("")

	s.Require().NoError(err)
	s.Zero(config.Knowledge.MinChunk)
	s.Zero(config.Knowledge.MaxHeading)
}

// TestTheCodeSandboxBrokerIsDaytonaAndNamesNoEnvironmentUnlessAskedFor: the defaults, the
// variables that set them, and a broker there is none of refused.
func (s *ConfigSuite) TestTheCodeSandboxBrokerIsDaytonaAndNamesNoEnvironmentUnlessAskedFor() {
	config, _, err := Load("")
	s.Require().NoError(err)
	s.Equal(CodeSandbox{Broker: "daytona", IdleStop: 15 * time.Minute, StoppedDelete: time.Hour}, config.CodeSandbox)

	s.T().Setenv("ROUTER_CODE_SANDBOX_SECRET_PREFIX", "stg")
	config, _, err = Load("")
	s.Require().NoError(err)
	s.Equal(CodeSandbox{Broker: "daytona", SecretPrefix: "stg", IdleStop: 15 * time.Minute, StoppedDelete: time.Hour},
		config.CodeSandbox)

	s.T().Setenv("ROUTER_CODE_SANDBOX_BROKER", "vault")
	_, _, err = Load("")
	s.ErrorContains(err, "code_sandbox.broker is daytona or proxy")
}

// TestASandboxStopsAfter15IdleMinutesAndIsDeletedAnHourLater: the defaults, the variables that
// set them, and intervals Daytona cannot take refused.
func (s *ConfigSuite) TestASandboxStopsAfter15IdleMinutesAndIsDeletedAnHourLater() {
	s.T().Setenv("ROUTER_CODE_SANDBOX_IDLE_STOP", "5m")
	s.T().Setenv("ROUTER_CODE_SANDBOX_STOPPED_DELETE", "2h")
	config, _, err := Load("")
	s.Require().NoError(err)
	s.Equal(5*time.Minute, config.CodeSandbox.IdleStop)
	s.Equal(2*time.Hour, config.CodeSandbox.StoppedDelete)

	for _, interval := range []string{"0s", "30s", "90s"} {
		s.T().Setenv("ROUTER_CODE_SANDBOX_STOPPED_DELETE", interval)
		_, _, err = Load("")
		s.ErrorContains(err, "code_sandbox.stopped_delete (ROUTER_CODE_SANDBOX_STOPPED_DELETE) is a whole number of minutes", interval)
	}
	s.T().Setenv("ROUTER_CODE_SANDBOX_STOPPED_DELETE", "1h")
	s.T().Setenv("ROUTER_CODE_SANDBOX_IDLE_STOP", "-1m")
	_, _, err = Load("")
	s.ErrorContains(err, "code_sandbox.idle_stop (ROUTER_CODE_SANDBOX_IDLE_STOP)")
}

// TestASandboxNamesItsDeploymentOnlyWhenAskedTo: empty by default, set by its variable, and a
// value Daytona could not take as a label refused.
func (s *ConfigSuite) TestASandboxNamesItsDeploymentOnlyWhenAskedTo() {
	config, _, err := Load("")
	s.Require().NoError(err)
	s.Empty(config.CodeSandbox.Deployment)

	s.T().Setenv("ROUTER_CODE_SANDBOX_DEPLOYMENT", "eu-west.blue")
	config, _, err = Load("")
	s.Require().NoError(err)
	s.Equal("eu-west.blue", config.CodeSandbox.Deployment)

	for _, refused := range []string{"Blue", "-blue", "blue deployment"} {
		s.T().Setenv("ROUTER_CODE_SANDBOX_DEPLOYMENT", refused)
		_, _, err = Load("")
		s.ErrorContains(err, "code_sandbox.deployment (ROUTER_CODE_SANDBOX_DEPLOYMENT)", refused)
	}
}

// TestTheProxyBrokerNeedsTheProxysURLAndCA: a sandbox must reach the proxy and trust it, its
// own credential is the URL's user, and the router serves the proxy, with the CA's key.
func (s *ConfigSuite) TestTheProxyBrokerNeedsTheProxysURLAndCA() {
	s.T().Setenv("ROUTER_CODE_SANDBOX_BROKER", "proxy")
	s.T().Setenv("ROUTER_CODE_SANDBOX_PROXY_ADDR", ":8091")
	s.T().Setenv("ROUTER_CODE_SANDBOX_PROXY_CA_KEY", "key")
	s.T().Setenv("ROUTER_CODE_SANDBOX_PROXY_CA_CERT", "cert")
	for _, address := range []string{"", "https://proxy.stg.example:8091", "http://sbx:secret@proxy.stg.example:8091", "http://:8091",
		"proxy.stg.example:8091", "http://203.0.113.7:8091/%zz", "http://sbx:secret@203.0.113.7:8091",
		"http://0.0.0.0:8091", "http://127.0.0.1:8091", "http://10.1.2.3:8091", "http://172.16.0.1:8091", "http://192.168.1.1:8091",
		"http://169.254.169.254:8091", "http://255.255.255.255:8091", "http://203.0.113.7", "http://203.0.113.7:0",
		"http://203.0.113.7:99999", "http://203.0.113.7:8091/", "http://203.0.113.7:8091/path", "http://203.0.113.7:8091?a=b",
		"http://203.0.113.7:8091?", "http://203.0.113.7:8091#frag", "http://100.64.0.1:8091", "http://240.0.0.1:8091"} {
		s.T().Setenv("ROUTER_CODE_SANDBOX_PROXY_PUBLIC_URL", address)
		_, _, err := Load("")
		s.ErrorContains(err, "code_sandbox.proxy_public_url", address)
	}

	s.T().Setenv("ROUTER_CODE_SANDBOX_PROXY_PUBLIC_URL", "http://203.0.113.7:8091")
	config, _, err := Load("")
	s.Require().NoError(err)
	s.Equal(CodeSandbox{Broker: "proxy", ProxyAddr: ":8091", ProxyCACert: "cert", ProxyCAKey: "key",
		ProxyPublicURL: "http://203.0.113.7:8091", IdleStop: 15 * time.Minute, StoppedDelete: time.Hour}, config.CodeSandbox)

	s.T().Setenv("ROUTER_CODE_SANDBOX_PROXY_CA_KEY", "")
	_, _, err = Load("")
	s.ErrorContains(err, "proxy_ca_key")
	s.T().Setenv("ROUTER_CODE_SANDBOX_PROXY_CA_KEY", "key")
	s.T().Setenv("ROUTER_CODE_SANDBOX_PROXY_ADDR", "")
	_, _, err = Load("")
	s.ErrorContains(err, "code_sandbox.proxy_addr")
	s.T().Setenv("ROUTER_CODE_SANDBOX_PROXY_ADDR", ":8091")
	s.T().Setenv("ROUTER_CODE_SANDBOX_PROXY_CA_CERT", "")
	_, _, err = Load("")
	s.ErrorContains(err, "proxy_ca_cert")
}

// TestTheProxyBrokersProxyIsAnIPv4Address: the sandbox may reach that address alone, so it
// has no DNS to look a name up with, and no IPv6.
func (s *ConfigSuite) TestTheProxyBrokersProxyIsAnIPv4Address() {
	s.T().Setenv("ROUTER_CODE_SANDBOX_BROKER", "proxy")
	s.T().Setenv("ROUTER_CODE_SANDBOX_PROXY_ADDR", ":8091")
	s.T().Setenv("ROUTER_CODE_SANDBOX_PROXY_CA_KEY", "key")
	s.T().Setenv("ROUTER_CODE_SANDBOX_PROXY_CA_CERT", "cert")
	for _, address := range []string{"http://proxy.stg.example:8091", "http://[2001:db8::7]:8091", "http://[::ffff:203.0.113.7]:8091"} {
		s.T().Setenv("ROUTER_CODE_SANDBOX_PROXY_PUBLIC_URL", address)
		_, _, err := Load("")
		s.ErrorContains(err, "code_sandbox.proxy_public_url (http://<public IPv4 address>:port or https://<public IPv4 address>:port", address)
	}

	s.T().Setenv("ROUTER_CODE_SANDBOX_BROKER", "daytona")
	_, _, err := Load("")
	s.NoError(err, "only the proxy broker sends a sandbox there")
}

// TestAnHTTPSProxyURLHasTheRulesOfAnHTTPOne: https is the proxy serving TLS, at a public IPv4
// address and a port, and with no user, path, query or fragment.
func (s *ConfigSuite) TestAnHTTPSProxyURLHasTheRulesOfAnHTTPOne() {
	for _, address := range []string{"https://proxy.stg.example:8091", "https://sbx:secret@203.0.113.7:8091",
		"https://10.1.2.3:8091", "https://127.0.0.1:8091", "https://169.254.169.254:8091", "https://[2001:db8::7]:8091",
		"https://203.0.113.7", "https://203.0.113.7:0", "https://203.0.113.7:8091/", "https://203.0.113.7:8091?a=b",
		"https://203.0.113.7:8091?", "https://203.0.113.7:8091#frag", "ftp://203.0.113.7:8091", "httpx://203.0.113.7:8091"} {
		_, ok := ProxyURL(address)
		s.False(ok, address)
	}

	public, ok := ProxyURL("https://203.0.113.7:8091")
	s.Require().True(ok)
	s.Equal("https", public.Scheme)
	s.Equal("203.0.113.7", public.Hostname())
}

// TestAProxyURLInAReservedRangeIsRefused: no proxy's host has an address in IANA's ranges that
// are not globally reachable or deprecated, and the address just outside each is still taken.
// 11.22.33.44 stands in for a proxy at a public address; it is a made-up value in a public range,
// not an address of ours.
func (s *ConfigSuite) TestAProxyURLInAReservedRangeIsRefused() {
	for host, usable := range map[string]bool{
		"0.0.0.1": false, "0.255.255.255": false, "1.0.0.0": true,
		"100.63.255.255": true, "100.64.0.0": false, "100.127.255.255": false, "100.128.0.0": true,
		"191.255.255.255": true, "192.0.0.0": false, "192.0.0.8": false, "192.0.0.255": false, "192.0.1.0": true,
		"192.88.98.255": true, "192.88.99.0": false, "192.88.99.255": false, "192.88.100.0": true,
		"198.17.255.255": true, "198.18.0.0": false, "198.19.255.255": false, "198.20.0.0": true,
		"240.0.0.0": false, "255.255.255.254": false,
		"11.22.33.44": true,
	} {
		for _, scheme := range []string{"http", "https"} {
			_, ok := ProxyURL(scheme + "://" + host + ":8091")
			s.Equal(usable, ok, scheme+"://"+host)
		}
	}
}

// TestReservedRangesCoverWhatEgressRefuses: ProxyURL's list is its own short copy of the ranges
// egress.IsPublic refuses, so a range added there and not here would let a proxy URL start that
// no sandbox reaches. Every /24 egress.IsPublic refuses, but the RFC 5737 documentation ranges
// (tests stand in a public address with them), is refused by ProxyURL; no refused range is
// narrower than a /24.
func (s *ConfigSuite) TestReservedRangesCoverWhatEgressRefuses() {
	documentation := []netip.Prefix{netip.MustParsePrefix("192.0.2.0/24"),
		netip.MustParsePrefix("198.51.100.0/24"), netip.MustParsePrefix("203.0.113.0/24")}
	for block := uint32(0); block < 1<<24; block++ {
		address := netip.AddrFrom4([4]byte{byte(block >> 16), byte(block >> 8), byte(block), 1})
		if egress.IsPublic(address) || slices.ContainsFunc(documentation, func(p netip.Prefix) bool { return p.Contains(address) }) {
			continue
		}
		if _, ok := ProxyURL("http://" + address.String() + ":8091"); ok {
			s.Require().Failf("egress refuses it, ProxyURL takes it", "%s", address)
		}
	}
}

// TestAProxyURLAtAPublicAddressLoads: the proxy broker takes it at start.
func (s *ConfigSuite) TestAProxyURLAtAPublicAddressLoads() {
	s.T().Setenv("ROUTER_CODE_SANDBOX_BROKER", "proxy")
	s.T().Setenv("ROUTER_CODE_SANDBOX_PROXY_ADDR", ":8091")
	s.T().Setenv("ROUTER_CODE_SANDBOX_PROXY_CA_KEY", "key")
	s.T().Setenv("ROUTER_CODE_SANDBOX_PROXY_CA_CERT", "cert")
	s.T().Setenv("ROUTER_CODE_SANDBOX_PROXY_PUBLIC_URL", "https://11.22.33.44:8091")

	config, _, err := Load("")

	s.Require().NoError(err)
	s.Equal("https://11.22.33.44:8091", config.CodeSandbox.ProxyPublicURL)
}

// TestTheProxyBrokerTakesAnHTTPSProxyURL: its sandboxes reach the proxy through their TLS
// tunnel, and the router serves the proxy over TLS.
func (s *ConfigSuite) TestTheProxyBrokerTakesAnHTTPSProxyURL() {
	s.T().Setenv("ROUTER_CODE_SANDBOX_PROXY_ADDR", ":8091")
	s.T().Setenv("ROUTER_CODE_SANDBOX_PROXY_CA_KEY", "key")
	s.T().Setenv("ROUTER_CODE_SANDBOX_PROXY_CA_CERT", "cert")
	s.T().Setenv("ROUTER_CODE_SANDBOX_PROXY_PUBLIC_URL", "https://203.0.113.7:8091")
	s.T().Setenv("ROUTER_CODE_SANDBOX_BROKER", "proxy")

	config, _, err := Load("")

	s.Require().NoError(err)
	s.Equal(CodeSandbox{Broker: "proxy", ProxyAddr: ":8091", ProxyCACert: "cert", ProxyCAKey: "key",
		ProxyPublicURL: "https://203.0.113.7:8091", IdleStop: 15 * time.Minute, StoppedDelete: time.Hour}, config.CodeSandbox)
}

// TestAnHTTPSProxyURLTheListenerCannotServeIsRefused: the daytona broker with a proxy address
// and an https URL a sandbox cannot use would serve plain HTTP in silence. An http URL and no
// URL load as on base.
func (s *ConfigSuite) TestAnHTTPSProxyURLTheListenerCannotServeIsRefused() {
	s.T().Setenv("ROUTER_CODE_SANDBOX_BROKER", "daytona")
	s.T().Setenv("ROUTER_CODE_SANDBOX_PROXY_ADDR", ":8091")
	s.T().Setenv("ROUTER_CODE_SANDBOX_PROXY_CA_KEY", "key")
	s.T().Setenv("ROUTER_CODE_SANDBOX_PROXY_CA_CERT", "cert")
	s.T().Setenv("ROUTER_CODE_SANDBOX_PROXY_PUBLIC_URL", "https://proxy.example:8091")

	_, _, err := Load("")

	s.ErrorContains(err, "an https URL that is not https://<public IPv4 address>:port")
	for _, address := range []string{"http://proxy.example:8091", "", "https://203.0.113.7:8091"} {
		s.T().Setenv("ROUTER_CODE_SANDBOX_PROXY_PUBLIC_URL", address)
		_, _, err = Load("")
		s.NoError(err, address)
	}
}

// TestAnHTTPSProxyURLWithoutAProxyAddressLoadsAsOnBase: with no listener the URL is never served,
// so base loads it.
func (s *ConfigSuite) TestAnHTTPSProxyURLWithoutAProxyAddressLoadsAsOnBase() {
	s.T().Setenv("ROUTER_CODE_SANDBOX_BROKER", "daytona")
	s.T().Setenv("ROUTER_CODE_SANDBOX_PROXY_ADDR", "")
	s.T().Setenv("ROUTER_CODE_SANDBOX_PROXY_PUBLIC_URL", "https://proxy.example:8091")

	_, _, err := Load("")

	s.NoError(err)
}

// TestTheHTTPSSchemeIsRefusedInAnyCase: a URL scheme is case-insensitive (RFC 3986 3.1).
func (s *ConfigSuite) TestTheHTTPSSchemeIsRefusedInAnyCase() {
	s.T().Setenv("ROUTER_CODE_SANDBOX_BROKER", "daytona")
	s.T().Setenv("ROUTER_CODE_SANDBOX_PROXY_ADDR", ":8091")
	s.T().Setenv("ROUTER_CODE_SANDBOX_PROXY_CA_KEY", "key")
	s.T().Setenv("ROUTER_CODE_SANDBOX_PROXY_CA_CERT", "cert")
	s.T().Setenv("ROUTER_CODE_SANDBOX_PROXY_PUBLIC_URL", "HTTPS://proxy.example:8091")

	_, _, err := Load("")

	s.ErrorContains(err, "an https URL that is not https://<public IPv4 address>:port")
}

// TestTheRefusalOfAnHTTPSProxyURLNamesNoCredential: the URL's user is a credential, also when
// the URL does not parse (a port that is no number), where the error names no host at all.
func (s *ConfigSuite) TestTheRefusalOfAnHTTPSProxyURLNamesNoCredential() {
	for address, host := range map[string]string{"https://sbx:canary-tok@proxy.example:8091": "proxy.example:8091",
		"https://sbx:canary-tok@proxy.example:abc": "unparseable"} {
		s.T().Setenv("ROUTER_CODE_SANDBOX_BROKER", "daytona")
		s.T().Setenv("ROUTER_CODE_SANDBOX_PROXY_ADDR", ":8091")
		s.T().Setenv("ROUTER_CODE_SANDBOX_PROXY_CA_KEY", "key")
		s.T().Setenv("ROUTER_CODE_SANDBOX_PROXY_CA_CERT", "cert")
		s.T().Setenv("ROUTER_CODE_SANDBOX_PROXY_PUBLIC_URL", address)

		_, _, err := Load("")

		s.Require().ErrorContains(err, `has host "`+host+`"`, address)
		s.NotContains(err.Error(), "canary-tok", address)
		s.NotContains(err.Error(), "sbx", address)
		s.NotContains(err.Error(), "proxy.example:abc", address)
	}
}

// TestTheProxysCACertificateHoldsNoKey: every sandbox is given it.
func (s *ConfigSuite) TestTheProxysCACertificateHoldsNoKey() {
	s.T().Setenv("ROUTER_CODE_SANDBOX_PROXY_ADDR", ":8091")
	s.T().Setenv("ROUTER_CODE_SANDBOX_PROXY_CA_KEY", "-----BEGIN EC PRIVATE KEY-----\nkey\n-----END EC PRIVATE KEY-----\n")
	s.T().Setenv("ROUTER_CODE_SANDBOX_PROXY_CA_CERT", "-----BEGIN CERTIFICATE-----\ncert\n-----END CERTIFICATE-----\n"+
		"-----BEGIN EC PRIVATE KEY-----\nkey\n-----END EC PRIVATE KEY-----\n")

	_, _, err := Load("")

	s.ErrorContains(err, "code_sandbox.proxy_ca_cert (ROUTER_CODE_SANDBOX_PROXY_CA_CERT) holds a private key")
	s.T().Setenv("ROUTER_CODE_SANDBOX_PROXY_CA_CERT", "-----BEGIN CERTIFICATE-----\ncert\n-----END CERTIFICATE-----\n")
	_, _, err = Load("")
	s.NoError(err)
}

// TestTheProxysPublicURLIsReadableFromTheEnvironmentAfterwards, like every other setting.
func (s *ConfigSuite) TestTheProxysPublicURLIsReadableFromTheEnvironmentAfterwards() {
	path := filepath.Join(s.T().TempDir(), "router.yaml")
	s.Require().NoError(os.WriteFile(path, []byte("code_sandbox:\n  proxy_public_url: http://proxy.stg.example:8091\n"), 0o600))

	_, _, err := Load(path)
	s.Require().NoError(err)

	s.Equal("http://proxy.stg.example:8091", os.Getenv("ROUTER_CODE_SANDBOX_PROXY_PUBLIC_URL"))
}

// TestTheSandboxProxyIsOffUnlessAskedForAndThenNeedsItsCA: no address serves no proxy, and
// an address without the CA's certificate and key does not start.
func (s *ConfigSuite) TestTheSandboxProxyIsOffUnlessAskedForAndThenNeedsItsCA() {
	config, _, err := Load("")
	s.Require().NoError(err)
	s.Empty(config.CodeSandbox.ProxyAddr)

	s.T().Setenv("ROUTER_CODE_SANDBOX_PROXY_ADDR", ":8091")
	_, _, err = Load("")
	s.ErrorContains(err, "code_sandbox.proxy_ca_cert")
	s.T().Setenv("ROUTER_CODE_SANDBOX_PROXY_CA_CERT", "cert")
	_, _, err = Load("")
	s.ErrorContains(err, "code_sandbox.proxy_ca_cert")
	s.T().Setenv("ROUTER_CODE_SANDBOX_PROXY_CA_CERT", "")
	s.T().Setenv("ROUTER_CODE_SANDBOX_PROXY_CA_KEY", "key")
	_, _, err = Load("")
	s.ErrorContains(err, "code_sandbox.proxy_ca_cert")

	s.T().Setenv("ROUTER_CODE_SANDBOX_PROXY_CA_CERT", "cert")
	config, _, err = Load("")
	s.Require().NoError(err)
	s.Equal(CodeSandbox{Broker: "daytona", ProxyAddr: ":8091", ProxyCACert: "cert", ProxyCAKey: "key",
		IdleStop: 15 * time.Minute, StoppedDelete: time.Hour}, config.CodeSandbox)
}

// TestTheProxySocketIsInheritedOnlyWhenAskedFor: unset, the proxy listens on its address as on
// base, which exported no such variable; set, it needs the proxy on and a socket of its own.
func (s *ConfigSuite) TestTheProxySocketIsInheritedOnlyWhenAskedFor() {
	s.T().Setenv("ROUTER_CODE_SANDBOX_PROXY_ADDR", ":8091")
	s.T().Setenv("ROUTER_CODE_SANDBOX_PROXY_CA_CERT", "cert")
	s.T().Setenv("ROUTER_CODE_SANDBOX_PROXY_CA_KEY", "key")
	config, _, err := Load("")
	s.Require().NoError(err)
	s.Zero(config.CodeSandbox.ProxyListenFD)
	s.Empty(os.Getenv("ROUTER_CODE_SANDBOX_PROXY_LISTEN_FD"))

	// From a file, so the variable read afterwards is the one Load wrote.
	s.T().Setenv("ROUTER_LISTEN_FD", "3")
	path := filepath.Join(s.T().TempDir(), "router.yaml")
	s.Require().NoError(os.WriteFile(path, []byte("code_sandbox:\n  proxy_listen_fd: 4\n"), 0o600))
	config, _, err = Load(path)
	s.Require().NoError(err)
	s.Equal(4, config.CodeSandbox.ProxyListenFD)
	s.Equal("4", os.Getenv("ROUTER_CODE_SANDBOX_PROXY_LISTEN_FD"))

	for _, refused := range []struct{ fd, proxyAddr, want string }{
		{"-1", ":8091", "code_sandbox.proxy_listen_fd (ROUTER_CODE_SANDBOX_PROXY_LISTEN_FD) is a file descriptor, got -1"},
		{"4", "", "the proxy is served only with code_sandbox.proxy_addr"},
		{"3", ":8091", "code_sandbox.proxy_listen_fd and listen_fd are both 3"},
		{"four", ":8091", "code_sandbox.proxy_listen_fd"},
	} {
		s.T().Setenv("ROUTER_CODE_SANDBOX_PROXY_LISTEN_FD", refused.fd)
		s.T().Setenv("ROUTER_CODE_SANDBOX_PROXY_ADDR", refused.proxyAddr)
		_, _, err = Load("")
		s.ErrorContains(err, refused.want, "fd %q", refused.fd)
	}
}

// TestTheSecretPrefixHoldsNoUnderscore: a router named stg_dev would be swept by one named stg.
func (s *ConfigSuite) TestTheSecretPrefixHoldsNoUnderscore() {
	for _, prefix := range []string{"stg_dev", "Stg", "stg-dev", "stg.dev"} {
		s.T().Setenv("ROUTER_CODE_SANDBOX_SECRET_PREFIX", prefix)
		_, _, err := Load("")
		s.ErrorContains(err, "code_sandbox.secret_prefix", prefix)
	}
	s.T().Setenv("ROUTER_CODE_SANDBOX_SECRET_PREFIX", "stg2")
	_, _, err := Load("")
	s.NoError(err)
}

func (s *ConfigSuite) TestAnEpisodeIsIdleAfterAnHourUnlessAskedFor() {
	config, _, err := Load("")
	s.Require().NoError(err)
	s.Equal(time.Hour, config.Episodes.IdleAfter)

	s.T().Setenv("ROUTER_EPISODES_IDLE_AFTER", "30m")
	config, _, err = Load("")
	s.Require().NoError(err)
	s.Equal(30*time.Minute, config.Episodes.IdleAfter)
}

func (s *ConfigSuite) TestAPlacedCallWaitsTenSecondsForAnAgentUnlessAskedFor() {
	config, _, err := Load("")
	s.Require().NoError(err)
	s.Equal(10*time.Second, config.Phone.AgentJoinTimeout)

	s.T().Setenv("ROUTER_PHONE_AGENT_JOIN_TIMEOUT", "25s")
	config, _, err = Load("")
	s.Require().NoError(err)
	s.Equal(25*time.Second, config.Phone.AgentJoinTimeout)
}

func (s *ConfigSuite) TestPhoneCallsHaveTheirEchoCancelledOnlyWhenTurnedOn() {
	config, _, err := Load("")
	s.Require().NoError(err)
	s.False(config.Phone.EchoCancellation)

	s.T().Setenv("ROUTER_PHONE_ECHO_CANCELLATION", "true")
	config, _, err = Load("")
	s.Require().NoError(err)
	s.True(config.Phone.EchoCancellation)
}

func (s *ConfigSuite) TestAnEchoIsLookedForASecondLateUnlessAskedFor() {
	config, _, err := Load("")
	s.Require().NoError(err)
	s.Equal(time.Second, config.Phone.EchoMaxDelay)

	s.T().Setenv("ROUTER_PHONE_ECHO_MAX_DELAY", "600ms")
	config, _, err = Load("")
	s.Require().NoError(err)
	s.Equal(600*time.Millisecond, config.Phone.EchoMaxDelay)
}

// The other commands in this repository read the settings from the environment, so echo
// cancellation set in a file has to reach it.
func (s *ConfigSuite) TestPhoneEchoSettingsFromTheFileAreExported() {
	path := filepath.Join(s.T().TempDir(), "router.yaml")
	s.Require().NoError(os.WriteFile(path, []byte("phone:\n  echo_cancellation: true\n  echo_max_delay: 600ms\n"), 0o600))

	_, _, err := Load(path)
	s.Require().NoError(err)

	s.Equal("true", os.Getenv("ROUTER_PHONE_ECHO_CANCELLATION"))
	s.Equal("600ms", os.Getenv("ROUTER_PHONE_ECHO_MAX_DELAY"))
}

// refusesEchoMaxDelay checks a phone.echo_max_delay of delay is refused for being out of bounds.
func (s *ConfigSuite) refusesEchoMaxDelay(delay string) {
	s.T().Setenv("ROUTER_PHONE_ECHO_MAX_DELAY", delay)
	parsed, err := time.ParseDuration(delay)
	s.Require().NoError(err)

	_, _, err = Load("")

	s.ErrorIs(err, echodelay.ErrOutOfBounds)
	s.ErrorContains(err, "phone.echo_max_delay "+parsed.String())
}

// Under one of AEC3's matched filters there is nothing to look with; zero would otherwise read
// as the default and be exported as 0s.
func (s *ConfigSuite) TestAnEchoLookedForLessThanOneMatchedFilterIsRefused() {
	s.refusesEchoMaxDelay("0s")
	s.refusesEchoMaxDelay("100ms")
	s.refusesEchoMaxDelay("-1s")
}

// 1.2 s is half again the longest a voice takes to come back as echo.
func (s *ConfigSuite) TestAnEchoLookedForLaterThanOnePointTwoSecondsIsRefused() {
	s.refusesEchoMaxDelay("1500ms")
}

// Zero is how a deployment turns the agent check off.
func (s *ConfigSuite) TestAWaitForAnAgentOfZeroIsAccepted() {
	s.T().Setenv("ROUTER_PHONE_AGENT_JOIN_TIMEOUT", "0s")

	config, _, err := Load("")

	s.Require().NoError(err)
	s.Zero(config.Phone.AgentJoinTimeout)
}

func (s *ConfigSuite) TestANegativeWaitForAnAgentIsRefused() {
	s.T().Setenv("ROUTER_PHONE_AGENT_JOIN_TIMEOUT", "-1s")

	_, _, err := Load("")

	s.ErrorContains(err, "phone.agent_join_timeout", "-1s")
}

// WhatsApp's window is 24 hours from the person's last message, so an episode closes inside
// it; and an episode that closes at once would summarize every message alone.
func (s *ConfigSuite) TestAnEpisodeIdlePeriodOfADayOrOfNothingIsRefused() {
	for _, idle := range []string{"24h", "0s"} {
		s.T().Setenv("ROUTER_EPISODES_IDLE_AFTER", idle)
		_, _, err := Load("")
		s.ErrorContains(err, "episodes.idle_after", idle)
	}
	s.T().Setenv("ROUTER_EPISODES_IDLE_AFTER", "23h59m")
	_, _, err := Load("")
	s.NoError(err)
}

func (s *ConfigSuite) TestNoAuthRequiresDevelopment() {
	s.T().Setenv("ROUTER_AUTH_MODE", "noauth")
	_, _, err := Load("")
	s.Require().ErrorContains(err, "DEVELOPMENT")

	s.T().Setenv("DEVELOPMENT", "true")
	config, _, err := Load("")
	s.Require().NoError(err)
	s.True(config.Development)
}

func (s *ConfigSuite) TestSigningKeysAndManageKeysAreValidated() {
	sign1 := "signing-key-one-at-least-32-bytes-long"
	sign2 := "signing-key-two-at-least-32-bytes-long"
	manage1 := "manage-key-one-at-least-32-bytes-long!"
	s.T().Setenv("ROUTER_AUTH_SIGNING_KEYS", "k1:"+sign1+",k2:"+sign2)
	s.T().Setenv("ROUTER_AUTH_MANAGE_KEYS", "m1:"+manage1)

	config, _, err := Load("")
	s.Require().NoError(err)
	s.Equal("k1:"+sign1+",k2:"+sign2, config.Auth.SigningKeys)
	s.Equal("m1:"+manage1, config.Auth.ManageKeys)

	s.T().Setenv("ROUTER_AUTH_MANAGE_KEYS", "broken-no-colon")
	_, _, err = Load("")
	s.ErrorContains(err, "auth.manage_keys")

	s.T().Setenv("ROUTER_AUTH_MANAGE_KEYS", "m1:too-short")
	_, _, err = Load("")
	s.ErrorContains(err, "auth.manage_keys")

	// Sharing a secret between signing_keys and manage_keys is refused.
	s.T().Setenv("ROUTER_AUTH_MANAGE_KEYS", "m1:"+sign1)
	_, _, err = Load("")
	s.ErrorContains(err, "auth.manage_keys")
}

// A setting the router stopped reading is refused, not ignored, so a deployment that still sets it
// fails at start and is told what to set instead. A variable set empty, as a compose file passes
// one through from an .env that lacks it, holds nothing to refuse.
func (s *ConfigSuite) TestARetiredAuthSettingRefusesTheStart() {
	for _, row := range []struct{ env, key, instead string }{
		{"ROUTER_AUTH_MANAGE_KEY", "auth.manage_key", "ROUTER_AUTH_MANAGE_KEYS"},
		{"ROUTER_AUTH_OPS_KEY", "auth.ops_key", "ROUTER_AUTH_MANAGE_KEYS"},
		{"ROUTER_AUTH_ACTIVITY_KEY", "auth.activity_key", "ROUTER_AUTH_MANAGE_KEYS"},
		{"ROUTER_AUTH_ACTIVITY_KEY_PREVIOUS", "auth.activity_key_previous", "ROUTER_AUTH_MANAGE_KEYS"},
		{"ROUTER_AUTH_PROXY_DECLARES_KIND", "auth.proxy_declares_kind", "ROUTER_AUTH_SIGNING_KEYS"},
	} {
		s.Run(row.env, func() {
			s.T().Setenv(row.env, "")
			_, _, err := Load("")
			s.Require().NoError(err, "set empty")

			s.T().Setenv(row.env, "an-old-value-that-must-not-be-echoed")
			_, _, err = Load("")

			s.Require().Error(err)
			s.ErrorContains(err, row.key+" ("+row.env+") is no longer read")
			s.ErrorContains(err, row.instead)
			s.NotContains(err.Error(), "an-old-value-that-must-not-be-echoed")
		})
	}
}

// Load's refusal of a key set is what the router logs when it stops, so a secret pasted without
// its key id must not be in it.
func (s *ConfigSuite) TestAKeySetRefusalNamesNoSecret() {
	const secret = "PROBE-SECRET-0123456789abcdefghijklmnop"
	for _, name := range []string{"ROUTER_AUTH_SIGNING_KEYS", "ROUTER_AUTH_MANAGE_KEYS"} {
		s.Run(name, func() {
			s.T().Setenv(name, secret)

			_, _, err := Load("")

			s.Require().Error(err)
			s.ErrorContains(err, name)
			s.NotContains(err.Error(), secret)
		})
	}
}

func (s *ConfigSuite) TestTheInboundKeysAreACommaSeparatedListAndExported() {
	s.T().Setenv("ROUTER_CHAT_INBOUND_KEYS", "current-key=, previous-key=,")

	config, _, err := Load("")

	s.Require().NoError(err)
	s.Equal([]string{"current-key=", "previous-key="}, config.Chat.InboundKeys)
	s.Equal("current-key=,previous-key=", os.Getenv("ROUTER_CHAT_INBOUND_KEYS"))
}

func (s *ConfigSuite) TestTheInboundKeysAreASequenceInAFile() {
	path := filepath.Join(s.T().TempDir(), "router.yaml")
	s.Require().NoError(os.WriteFile(path, []byte("chat:\n  inbound_keys: [current-key=, previous-key=]\n"), 0o600))

	config, _, err := Load(path)

	s.Require().NoError(err)
	s.Equal([]string{"current-key=", "previous-key="}, config.Chat.InboundKeys)
	s.Equal("current-key=,previous-key=", os.Getenv("ROUTER_CHAT_INBOUND_KEYS"), "what a file sets reaches the environment")
}

// Catches a ChatBridge that serves with no callers listed, which would take a call from anyone who
// reaches its port.
func (s *ConfigSuite) TestAChatBridgeWithoutCallersIsRefused() {
	s.T().Setenv("ROUTER_CHAT_BRIDGE_ADDR", ":9443")

	_, _, err := Load("")

	s.ErrorContains(err, "chat.bridge_callers (ROUTER_CHAT_BRIDGE_CALLERS) is not")
}

func (s *ConfigSuite) TestTheChatBridgeCallersAndPeersAreCommaSeparatedLists() {
	s.T().Setenv("ROUTER_CHAT_BRIDGE_ADDR", ":9443")
	s.T().Setenv("ROUTER_CHAT_BRIDGE_CALLERS", "spiffe://chat/c1, spiffe://chat/c2,")
	s.T().Setenv("ROUTER_CHAT_BRIDGE_PEERS", "35.191.0.0/16, 10.1.2.3,")

	config, _, err := Load("")

	s.Require().NoError(err)
	s.Equal([]string{"spiffe://chat/c1", "spiffe://chat/c2"}, config.Chat.BridgeCallers)
	s.Equal([]string{"35.191.0.0/16", "10.1.2.3"}, config.Chat.BridgePeers)
}

// Catches a ChatBridge that trusts the SPIFFE id header from any address: a pod that reaches the
// port directly could send a listed id.
func (s *ConfigSuite) TestAChatBridgeWithoutPeersIsRefused() {
	s.T().Setenv("ROUTER_CHAT_BRIDGE_ADDR", ":9443")
	s.T().Setenv("ROUTER_CHAT_BRIDGE_CALLERS", "spiffe://chat/c1")

	_, _, err := Load("")

	s.ErrorContains(err, "chat.bridge_peers (ROUTER_CHAT_BRIDGE_PEERS) is not")
}

func (s *ConfigSuite) TestAChatBridgePeerThatIsNoRangeIsRefused() {
	s.T().Setenv("ROUTER_CHAT_BRIDGE_ADDR", ":9443")
	s.T().Setenv("ROUTER_CHAT_BRIDGE_CALLERS", "spiffe://chat/c1")
	s.T().Setenv("ROUTER_CHAT_BRIDGE_PEERS", "the-load-balancer")

	_, _, err := Load("")

	s.ErrorContains(err, `chat.bridge_peers (ROUTER_CHAT_BRIDGE_PEERS) holds "the-load-balancer"`)
}

// Catches a worker-only process, which serves no ChatBridge, taken as not bridged: its queued
// status, window and resend tasks would do nothing.
func (s *ConfigSuite) TestAProcessWithCallersAndNoBridgeAddrIsBridged() {
	s.T().Setenv("ROUTER_CHAT_BRIDGE_CALLERS", "spiffe://chat/c1")

	config, _, err := Load("")

	s.Require().NoError(err)
	s.True(config.Chat.Bridged())
}

func (s *ConfigSuite) TestAProcessWithoutCallersIsNotBridged() {
	config, _, err := Load("")

	s.Require().NoError(err)
	s.False(config.Chat.Bridged())
}

func (s *ConfigSuite) TestTheChatBridgeHoldIsTwoSecondsByDefault() {
	config, _, err := Load("")

	s.Require().NoError(err)
	s.Equal(2*time.Second, config.Chat.BridgeHold)
}

func (s *ConfigSuite) TestANegativeChatBridgeHoldIsRefused() {
	s.T().Setenv("ROUTER_CHAT_BRIDGE_HOLD", "-1s")

	_, _, err := Load("")

	s.ErrorContains(err, "chat.bridge_hold")
}

func (s *ConfigSuite) TestNoInboundKeysIsTheDefault() {
	config, _, err := Load("")

	s.Require().NoError(err)
	s.Nil(config.Chat.InboundKeys)
}

func (s *ConfigSuite) TestAUsageServiceWithoutItsTokenIsRefused() {
	s.T().Setenv("ROUTER_USAGE_URL", "http://usage:8070")

	_, _, err := Load("")

	s.Require().ErrorContains(err, "usage.url")
	s.ErrorContains(err, "ROUTER_USAGE_TOKEN")
}

func (s *ConfigSuite) TestAUsageURLThatNamesNoServiceIsRefused() {
	s.T().Setenv("ROUTER_USAGE_TOKEN", "token")
	for _, address := range []string{"usage:8070", "http://", "ftp://usage:8070"} {
		s.T().Setenv("ROUTER_USAGE_URL", address)

		_, _, err := Load("")

		s.ErrorContains(err, "usage.url", address)
	}
}

func (s *ConfigSuite) TestAUsageTokenWithoutTheServiceIsAllowed() {
	s.T().Setenv("ROUTER_USAGE_TOKEN", "the-ingest-token")

	settings, _, err := Load("")

	s.Require().NoError(err, "unsetting the URL alone stops shipping")
	s.Empty(settings.Usage.URL)
}

func (s *ConfigSuite) TestTheUsageServicesRedisNeedsTheService() {
	s.T().Setenv("ROUTER_USAGE_REDIS_URL", "redis://redis:6379")

	_, _, err := Load("")

	s.Require().ErrorContains(err, "ROUTER_USAGE_REDIS_URL")
	s.ErrorContains(err, "ROUTER_USAGE_URL")

	s.T().Setenv("ROUTER_USAGE_URL", "http://usage:8070")
	s.T().Setenv("ROUTER_USAGE_TOKEN", "token")
	settings, _, err := Load("")
	s.Require().NoError(err)
	s.Equal("redis://redis:6379", settings.Usage.RedisURL)
}

func (s *ConfigSuite) TestTheUsageServiceIsReadAndExported() {
	path := filepath.Join(s.T().TempDir(), "router.yaml")
	s.Require().NoError(os.WriteFile(path, []byte("usage:\n  url: http://usage:8070\n  token: from-the-file\n"), 0o600))
	s.T().Setenv("ROUTER_USAGE_TOKEN", "from-the-environment")

	config, _, err := Load(path)

	s.Require().NoError(err)
	s.Equal(Usage{URL: "http://usage:8070", Token: "from-the-environment"}, config.Usage)
	s.Equal("http://usage:8070", os.Getenv("ROUTER_USAGE_URL"), "what a file sets reaches the environment")
}

func (s *ConfigSuite) TestTheUsageManageKeyIsReadAndExported() {
	s.T().Setenv("ROUTER_USAGE_URL", "http://usage:8070")
	s.T().Setenv("ROUTER_USAGE_TOKEN", "token")
	s.T().Setenv("ROUTER_USAGE_MANAGE_KEY", "the-manage-key")

	config, _, err := Load("")

	s.Require().NoError(err)
	s.Equal("the-manage-key", config.Usage.ManageKey)
	s.Equal("the-manage-key", os.Getenv("ROUTER_USAGE_MANAGE_KEY"))
}

// A region's own URL is read from a file and exported, and none is the default, which gives
// vendors the public URL.
func (s *ConfigSuite) TestARegionsOwnURLIsReadAndExported() {
	config, _, err := Load("")
	s.Require().NoError(err)
	s.Empty(config.RegionPublicURL)

	path := filepath.Join(s.T().TempDir(), "router.yaml")
	s.Require().NoError(os.WriteFile(path, []byte("public_url: https://router.example.com\n"+
		"region_public_url: https://region-1.router.example.com\n"), 0o600))
	config, _, err = Load(path)

	s.Require().NoError(err)
	s.Equal("https://region-1.router.example.com", config.RegionPublicURL)
	s.Equal("https://region-1.router.example.com", os.Getenv("ROUTER_REGION_PUBLIC_URL"))
}

// Vendors get the region's own URL with a path after it, so its trailing slashes are cut once, as
// it is read, and every URL built on it has one slash before the path.
func (s *ConfigSuite) TestARegionsOwnURLIsReadWithoutItsTrailingSlashes() {
	s.T().Setenv("ROUTER_PUBLIC_URL", "https://router.example.com")
	s.T().Setenv("ROUTER_REGION_PUBLIC_URL", "https://region-1.router.example.com//")

	config, _, err := Load("")

	s.Require().NoError(err)
	s.Equal("https://region-1.router.example.com", config.RegionPublicURL)
	s.Equal("https://region-1.router.example.com", os.Getenv("ROUTER_REGION_PUBLIC_URL"))
}

// Vendors get the region's own URL with a path after it, so only a bare http or https address
// is taken.
func (s *ConfigSuite) TestARegionsOwnURLThatNoPathCanFollowIsRefused() {
	for _, region := range []string{
		"region-1.router.example.com",
		"ftp://region-1.router.example.com",
		"https://",
		"https://:8080",
		"https://user@region-1.router.example.com",
		"https://region-1.router.example.com/?region=1",
		"https://region-1.router.example.com?",
		"https://region-1.router.example.com/#region",
		"https://region-1.router.example.com#",
		`https://region-1.router.example.com\bad`,
		"https://region-1.router.example.com/\x80",
		"HTTPS://region-1.router.example.com",
		"https://region-1.router.example.com:0",
		"https://region-1.router.example.com:65536",
		"https://region 1.router.example.com",
	} {
		s.T().Setenv("ROUTER_REGION_PUBLIC_URL", region)

		_, _, err := Load("")

		s.ErrorContains(err, "region_public_url (ROUTER_REGION_PUBLIC_URL) must be an http or https address", region)
	}
	s.T().Setenv("ROUTER_PUBLIC_URL", "http://localhost:8080")
	s.T().Setenv("ROUTER_REGION_PUBLIC_URL", "http://localhost:8080/")
	_, _, err := Load("")
	s.NoError(err, "a local router's address is taken")
}

func (s *ConfigSuite) TestInvalidPublicURLIsRefusedWithoutEchoingPassword() {
	s.T().Setenv("ROUTER_PUBLIC_URL", "https://ops:public-password@router.example.com")
	_, _, err := Load("")
	s.Require().ErrorContains(err, "public_url (ROUTER_PUBLIC_URL) must be an http or https address")
	s.NotContains(err.Error(), "public-password")

	for _, bad := range []string{
		"https://:8080", "https://router.example.com?a=1", "https://router.example.com#",
		`https://router.example.com\bad`, "https://router.example.com/\x80",
		"https://router.example.com:0", "https://router.example.com:65536",
	} {
		s.T().Setenv("ROUTER_PUBLIC_URL", bad)
		_, _, err = Load("")
		s.ErrorContains(err, "public_url (ROUTER_PUBLIC_URL) must be an http or https address", bad)
	}
}

// A region URL with a password in it is refused without the password, since the error goes to
// the router's log.
func (s *ConfigSuite) TestARefusedRegionURLLeavesItsPasswordOutOfTheError() {
	s.T().Setenv("ROUTER_PUBLIC_URL", "https://router.example.com")
	s.T().Setenv("ROUTER_REGION_PUBLIC_URL", "https://ops:region-password@region-1.router.example.com")

	_, _, err := Load("")

	s.Require().ErrorContains(err, "region_public_url (ROUTER_REGION_PUBLIC_URL) must be an http or https address")
	s.NotContains(err.Error(), "region-password")
}

// The app's Stream call hook only goes to the public URL, so a region URL without one would
// leave every inbound call unanswered: the router does not start.
func (s *ConfigSuite) TestARegionsOwnURLWithoutAPublicURLIsRefused() {
	s.T().Setenv("ROUTER_REGION_PUBLIC_URL", "https://region-1.router.example.com")

	_, _, err := Load("")

	s.ErrorContains(err, "public_url (ROUTER_PUBLIC_URL) is not: set public_url as well")

	s.T().Setenv("ROUTER_PUBLIC_URL", "https://router.example.com")
	_, _, err = Load("")
	s.NoError(err)
}

func (s *ConfigSuite) TestNoUsageServiceIsTheDefault() {
	config, _, err := Load("")

	s.Require().NoError(err)
	s.Empty(config.Usage.URL)
}

func (s *ConfigSuite) TestPermissionsModeMustBeKnown() {
	config, _, err := Load("")
	s.Require().NoError(err)
	s.Equal(PermissionsShadow, config.Permissions.Mode, "a deployment that says nothing runs in shadow")

	for _, mode := range []PermissionsMode{PermissionsEnforce, PermissionsShadow, PermissionsOff} {
		s.T().Setenv("ROUTER_PERMISSIONS_MODE", string(mode))
		config, _, err := Load("")
		s.Require().NoError(err, mode)
		s.Equal(mode, config.Permissions.Mode)
		s.Equal(string(mode), os.Getenv("ROUTER_PERMISSIONS_MODE"), "exported")
	}

	for _, mode := range []string{"Enforce", "strict", "true"} {
		s.T().Setenv("ROUTER_PERMISSIONS_MODE", mode)
		_, _, err := Load("")
		s.Require().ErrorContains(err, "permissions.mode (ROUTER_PERMISSIONS_MODE)", mode)
		s.ErrorContains(err, "enforce, shadow or off")
	}
}

// A deployment manifest can set the variable to an empty value. The router then runs in shadow, as when the variable is
// not set. It does not refuse to start.
func (s *ConfigSuite) TestAnEmptyPermissionsModeRunsInShadow() {
	s.T().Setenv("ROUTER_PERMISSIONS_MODE", "")

	config, _, err := Load("")

	s.Require().NoError(err)
	s.Equal(PermissionsShadow, config.Permissions.Mode)
}

func (s *ConfigSuite) TestTheAppsInEnforceAreACommaSeparatedListAndExported() {
	s.T().Setenv("ROUTER_PERMISSIONS_ENFORCE_APPS", " app-1, app-2,,")

	config, _, err := Load("")

	s.Require().NoError(err)
	s.Equal([]string{"app-1", "app-2"}, config.Permissions.EnforceApps)
	s.Equal("app-1,app-2", os.Getenv("ROUTER_PERMISSIONS_ENFORCE_APPS"))
}

// A file is not split like a variable, so an id with spaces or an empty one would never match an app.
func (s *ConfigSuite) TestAnAppInEnforceWithSpacesOrNoIDIsRefused() {
	for _, apps := range []string{`[" app-1"]`, `["app-1", ""]`} {
		path := filepath.Join(s.T().TempDir(), "router.yaml")
		s.Require().NoError(os.WriteFile(path, []byte("permissions:\n  enforce_apps: "+apps+"\n"), 0o600))

		_, _, err := Load(path)

		s.Require().ErrorContains(err, "permissions.enforce_apps (ROUTER_PERMISSIONS_ENFORCE_APPS)", apps)
	}
}

// A file is not split at commas either, so "a1,b2", "a1 b2" or "a1;b2" would be one id that matches no app.
func (s *ConfigSuite) TestAnAppInEnforceWithACommaIsRefused() {
	for _, apps := range []string{`"app-1,app-2"`, `["app-1,app-2"]`, `["a1 b2"]`, `["a1;b2"]`, `["a1\tb2"]`} {
		path := filepath.Join(s.T().TempDir(), "router.yaml")
		s.Require().NoError(os.WriteFile(path, []byte("permissions:\n  enforce_apps: "+apps+"\n"), 0o600))

		_, _, err := Load(path)

		s.Require().ErrorContains(err, "permissions.enforce_apps holds one app id per item", apps)
	}
}

// Catches an id rule that refuses a real app id: real Stream ids are digits, and the rule also allows letters, '.', '_', '~' and '-'.
func (s *ConfigSuite) TestAnAppInEnforceMayBeDigitsOrLettersAndDotsDashes() {
	for _, apps := range []string{`["123456"]`, `["App_1.x~y-z"]`, `[1234, "654321"]`} {
		path := filepath.Join(s.T().TempDir(), "router.yaml")
		s.Require().NoError(os.WriteFile(path, []byte("permissions:\n  enforce_apps: "+apps+"\n"), 0o600))

		_, _, err := Load(path)

		s.Require().NoError(err, apps)
	}
}

func (s *ConfigSuite) TestTheRefusalsByAppOrganizationsAreACommaSeparatedListAndExported() {
	s.T().Setenv("ROUTER_LIMITS_REFUSALS_BY_APP_ORGANIZATIONS", " org-1, org-2,,")

	config, _, err := Load("")

	s.Require().NoError(err)
	s.Equal([]string{"org-1", "org-2"}, config.Limits.RefusalsByAppOrganizations)
	s.Equal("org-1,org-2", os.Getenv("ROUTER_LIMITS_REFUSALS_BY_APP_ORGANIZATIONS"))
}

// A file is not split like a variable, so an id with spaces or an empty one would never match an organization.
func (s *ConfigSuite) TestARefusalsByAppOrganizationWithSpacesOrNoIDIsRefused() {
	for _, organizations := range []string{`[" org-1"]`, `["org-1", ""]`} {
		path := filepath.Join(s.T().TempDir(), "router.yaml")
		s.Require().NoError(os.WriteFile(path, []byte("limits:\n  refusals_by_app_organizations: "+organizations+"\n"), 0o600))

		_, _, err := Load(path)

		s.Require().ErrorContains(err, "limits.refusals_by_app_organizations (ROUTER_LIMITS_REFUSALS_BY_APP_ORGANIZATIONS)", organizations)
	}
}

// A file is not split at commas either, so "o1,o2", "o1 o2" or "o1;o2" would be one id that matches no organization.
func (s *ConfigSuite) TestARefusalsByAppOrganizationWithACommaIsRefused() {
	for _, organizations := range []string{`"org-1,org-2"`, `["org-1,org-2"]`, `["o1 o2"]`, `["o1;o2"]`, `["o1\to2"]`} {
		path := filepath.Join(s.T().TempDir(), "router.yaml")
		s.Require().NoError(os.WriteFile(path, []byte("limits:\n  refusals_by_app_organizations: "+organizations+"\n"), 0o600))

		_, _, err := Load(path)

		s.Require().ErrorContains(err, "limits.refusals_by_app_organizations holds one organization id per item", organizations)
	}
}

// Catches an empty item in enforce_apps passing as an id, or getting the message for a bad character.
func (s *ConfigSuite) TestAnEmptyAppInEnforceIsRefused() {
	path := filepath.Join(s.T().TempDir(), "router.yaml")
	s.Require().NoError(os.WriteFile(path, []byte("permissions:\n  enforce_apps: [app-1, \"\"]\n"), 0o600))

	_, _, err := Load(path)

	s.Require().ErrorContains(err, "permissions.enforce_apps (ROUTER_PERMISSIONS_ENFORCE_APPS) has an empty app id: remove the empty item")
}

// Catches the comma rule refusing a YAML list of two ids.
func (s *ConfigSuite) TestTheAppsInEnforceAreAYAMLList() {
	path := filepath.Join(s.T().TempDir(), "router.yaml")
	s.Require().NoError(os.WriteFile(path, []byte("permissions:\n  enforce_apps: [app-1, app-2]\n"), 0o600))

	config, _, err := Load(path)

	s.Require().NoError(err)
	s.Equal([]string{"app-1", "app-2"}, config.Permissions.EnforceApps)
}

func (s *ConfigSuite) TestLimitsModeMustBeKnown() {
	config, _, err := Load("")
	s.Require().NoError(err)
	s.Equal(LimitsEnforce, config.Limits.Mode, "a deployment that says nothing enforces")

	for _, mode := range []LimitsMode{LimitsEnforce, LimitsShadow, LimitsOff} {
		s.T().Setenv("ROUTER_LIMITS_MODE", string(mode))
		config, _, err := Load("")
		s.Require().NoError(err, mode)
		s.Equal(mode, config.Limits.Mode)
		s.Equal(string(mode), os.Getenv("ROUTER_LIMITS_MODE"), "exported")
	}

	for _, mode := range []string{"Enforce", "disabled", "true"} {
		s.T().Setenv("ROUTER_LIMITS_MODE", mode)
		_, _, err := Load("")
		s.Require().ErrorContains(err, "ROUTER_LIMITS_MODE", mode)
		s.ErrorContains(err, "enforce, shadow or off")
	}
}

func (s *ConfigSuite) TestUnfundedLimitsAndPlatformAlertDefaultToOffAndParseFromEnv() {
	config, _, err := Load("")
	s.Require().NoError(err)
	s.Zero(config.Limits.UnfundedHourlyLimitMicros)
	s.Zero(config.Limits.UnfundedDailyLimitMicros)
	s.Zero(config.Limits.PlatformHourlyAlertMicros)

	s.T().Setenv("ROUTER_UNFUNDED_HOURLY_LIMIT_MICROS", "50000000")
	s.T().Setenv("ROUTER_UNFUNDED_DAILY_LIMIT_MICROS", "200000000")
	s.T().Setenv("ROUTER_PLATFORM_HOURLY_ALERT_MICROS", "100000000")
	config, _, err = Load("")
	s.Require().NoError(err)
	s.EqualValues(50_000_000, config.Limits.UnfundedHourlyLimitMicros)
	s.EqualValues(200_000_000, config.Limits.UnfundedDailyLimitMicros)
	s.EqualValues(100_000_000, config.Limits.PlatformHourlyAlertMicros)
	s.Equal("50000000", os.Getenv("ROUTER_UNFUNDED_HOURLY_LIMIT_MICROS"))
	s.Equal("200000000", os.Getenv("ROUTER_UNFUNDED_DAILY_LIMIT_MICROS"))
	s.Equal("100000000", os.Getenv("ROUTER_PLATFORM_HOURLY_ALERT_MICROS"))
}

func (s *ConfigSuite) TestUnfundedLimitsAndPlatformAlertParseFromYAML() {
	path := filepath.Join(s.T().TempDir(), "router.yaml")
	s.Require().NoError(os.WriteFile(path, []byte(`
limits:
  unfunded_hourly_limit_micros: 25000000
  unfunded_daily_limit_micros: 150000000
  platform_hourly_alert_micros: 75000000
`), 0o600))

	config, _, err := Load(path)
	s.Require().NoError(err)
	s.EqualValues(25_000_000, config.Limits.UnfundedHourlyLimitMicros)
	s.EqualValues(150_000_000, config.Limits.UnfundedDailyLimitMicros)
	s.EqualValues(75_000_000, config.Limits.PlatformHourlyAlertMicros)
}

func (s *ConfigSuite) TestNegativeUnfundedLimitsAndPlatformAlertAreRefused() {
	for envVar, field := range map[string]string{
		"ROUTER_UNFUNDED_HOURLY_LIMIT_MICROS": "limits.unfunded_hourly_limit_micros",
		"ROUTER_UNFUNDED_DAILY_LIMIT_MICROS":  "limits.unfunded_daily_limit_micros",
		"ROUTER_PLATFORM_HOURLY_ALERT_MICROS": "limits.platform_hourly_alert_micros",
	} {
		s.Run(envVar, func() {
			s.T().Setenv(envVar, "-1")
			_, _, err := Load("")
			s.Require().ErrorContains(err, field)
			s.ErrorContains(err, envVar)
		})
	}
}

func (s *ConfigSuite) TestTheKMSKeyIsReadFromTheEnvironment() {
	config, _, err := Load("")
	s.Require().NoError(err)
	s.Empty(config.Auth.KMSKey, "no KMS key unless one is named")

	s.T().Setenv("ROUTER_AUTH_KMS_KEY", "projects/p/locations/l/keyRings/r/cryptoKeys/k")
	config, _, err = Load("")
	s.Require().NoError(err)
	s.Equal("projects/p/locations/l/keyRings/r/cryptoKeys/k", config.Auth.KMSKey)
}

func (s *ConfigSuite) TestTheAppKeysKMSKeyIsReadFromTheEnvironmentAndExported() {
	config, _, err := Load("")
	s.Require().NoError(err)
	s.Empty(config.Auth.AppKeysKMSKey, "no data keys unless a KMS key for them is named")

	path := filepath.Join(s.T().TempDir(), "router.yaml")
	s.Require().NoError(os.WriteFile(path, []byte("auth:\n  app_keys_kms_key: projects/p/locations/l/keyRings/r/cryptoKeys/data\n"), 0o600))
	config, _, err = Load(path)
	s.Require().NoError(err)
	s.Equal("projects/p/locations/l/keyRings/r/cryptoKeys/data", config.Auth.AppKeysKMSKey)
	s.Equal("projects/p/locations/l/keyRings/r/cryptoKeys/data", os.Getenv("ROUTER_AUTH_APP_KEYS_KMS_KEY"))
}

// TestSealingUnderDataKeysIsOffUnlessTurnedOnAndNeedsTheirKMSKey: the KMS key alone only
// opens, so a build that can open runs everywhere before any row is sealed.
func (s *ConfigSuite) TestSealingUnderDataKeysIsOffUnlessTurnedOnAndNeedsTheirKMSKey() {
	config, _, err := Load("")
	s.Require().NoError(err)
	s.False(config.Auth.AppKeysSeal)

	s.T().Setenv("ROUTER_AUTH_APP_KEYS_SEAL", "true")
	_, _, err = Load("")
	s.ErrorContains(err, "auth.app_keys_seal (ROUTER_AUTH_APP_KEYS_SEAL) is on, and auth.app_keys_kms_key")

	s.T().Setenv("ROUTER_AUTH_APP_KEYS_KMS_KEY", "projects/p/locations/l/keyRings/r/cryptoKeys/data")
	config, _, err = Load("")
	s.Require().NoError(err)
	s.True(config.Auth.AppKeysSeal)
}

func (s *ConfigSuite) TestAnAppsDataKeyIsKeptTenMinutesAndUsedAnHourWhileKMSFailsUnlessAskedFor() {
	config, _, err := Load("")
	s.Require().NoError(err)
	s.Equal(10*time.Minute, config.Auth.AppKeysTTL)
	s.Equal(time.Hour, config.Auth.AppKeysStaleLimit)
	s.Equal(3*time.Second, config.Auth.AppKeysKMSTimeout)

	s.T().Setenv("ROUTER_AUTH_APP_KEYS_TTL", "5m")
	s.T().Setenv("ROUTER_AUTH_APP_KEYS_STALE_LIMIT", "5m")
	s.T().Setenv("ROUTER_AUTH_APP_KEYS_KMS_TIMEOUT", "1500ms")
	config, _, err = Load("")
	s.Require().NoError(err)
	s.Equal(5*time.Minute, config.Auth.AppKeysTTL)
	s.Equal(5*time.Minute, config.Auth.AppKeysStaleLimit, "a stale limit equal to the time limit is accepted")
	s.Equal(1500*time.Millisecond, config.Auth.AppKeysKMSTimeout)
}

func (s *ConfigSuite) TestANoTimeLimitOrNoKMSDeadlineForDataKeysIsRefused() {
	for _, variable := range []string{"ROUTER_AUTH_APP_KEYS_TTL", "ROUTER_AUTH_APP_KEYS_KMS_TIMEOUT"} {
		s.Run(variable, func() {
			s.T().Setenv(variable, "0s")
			_, _, err := Load("")
			s.ErrorContains(err, variable+") must be more than zero, got 0s")
		})
	}
}

func (s *ConfigSuite) TestADataKeyStaleLimitShorterThanItsTimeLimitIsRefused() {
	s.T().Setenv("ROUTER_AUTH_APP_KEYS_STALE_LIMIT", "9m59s")

	_, _, err := Load("")

	s.ErrorContains(err, "auth.app_keys_stale_limit (ROUTER_AUTH_APP_KEYS_STALE_LIMIT) is 9m59s, shorter than auth.app_keys_ttl (10m0s)")
}

func (s *ConfigSuite) TestAKMSKeyFromAFileIsExported() {
	path := filepath.Join(s.T().TempDir(), "router.yaml")
	s.Require().NoError(os.WriteFile(path, []byte("auth:\n  kms_key: projects/p/locations/l/keyRings/r/cryptoKeys/k\n"), 0o600))

	_, _, err := Load(path)
	s.Require().NoError(err)
	s.Equal("projects/p/locations/l/keyRings/r/cryptoKeys/k", os.Getenv("ROUTER_AUTH_KMS_KEY"))
}

func (s *ConfigSuite) TestStreamTenancyDefaultsToDeployment() {
	config, _, err := Load("")
	s.Require().NoError(err)
	s.Empty(config.Stream.Tenancy)

	s.T().Setenv("ROUTER_STREAM_TENANCY", TenancyDeployment)
	config, _, err = Load("")
	s.Require().NoError(err)
	s.Equal(TenancyDeployment, config.Stream.Tenancy)
}

func (s *ConfigSuite) TestStreamTenancyIsDeploymentOrApp() {
	s.T().Setenv("ROUTER_STREAM_TENANCY", "shared")
	_, _, err := Load("")
	s.ErrorContains(err, "stream.tenancy")
}

// The router's floor control is gone: each agent opts in to chorus-asr's itself. A router
// still given it starts, acts on it for nothing, and says what took its place.
func (s *ConfigSuite) TestTheRoutersFloorControlIsNoLongerRead() {
	settings, _, err := Load("")
	s.Require().NoError(err)
	s.Empty(settings.Retired)

	for _, mode := range []string{"act", "shadow", "on"} {
		s.T().Setenv("ROUTER_CHORUS_ASR_MODE", mode)
		settings, _, err = Load("")
		s.Require().NoError(err, "a router given %q starts", mode)
		s.Equal([]string{chorusASRModeRetired}, settings.Retired)
		s.Contains(settings.Retired[0], "floor_control")
	}

	file := filepath.Join(s.T().TempDir(), "router.yaml")
	s.Require().NoError(os.WriteFile(file, []byte("agent:\n  chorus_asr_mode: act\n"), 0o600))
	s.T().Setenv("ROUTER_CHORUS_ASR_MODE", "")
	settings, _, err = Load("")
	s.Require().NoError(err)
	s.Empty(settings.Retired, "an empty variable sets nothing")
	settings, _, err = Load(file)
	s.Require().NoError(err)
	s.Equal([]string{chorusASRModeRetired}, settings.Retired, "and so is a file that names it")
}

// What an agent that chose no floor control gets is the router's to say: nothing by default,
// the flow controller, which flow-controller names too, or stream/chorus-asr for every such
// agent. It is a default of the model alone, and the retired mode names it as what took its
// place.
func (s *ConfigSuite) TestTheFloorControlDefaultIsChorusASROrTheFlowController() {
	settings, _, err := Load("")
	s.Require().NoError(err)
	s.Empty(settings.Agent.FloorControlDefault)

	// Before the variable is set at all: present and empty, it wins over the file, as every
	// setting's does.
	file := filepath.Join(s.T().TempDir(), "router.yaml")
	s.Require().NoError(os.WriteFile(file, []byte("agent:\n  floor_control_default: stream/chorus-asr\n"), 0o600))
	settings, _, err = Load(file)
	s.Require().NoError(err)
	s.Equal("stream/chorus-asr", settings.Agent.FloorControlDefault, "a file names it too")

	for _, named := range []string{"stream/chorus-asr", "flow-controller", ""} {
		s.T().Setenv("ROUTER_FLOOR_CONTROL_DEFAULT", named)
		settings, _, err = Load("")
		s.Require().NoError(err, named)
		s.Equal(named, settings.Agent.FloorControlDefault)
	}
	for _, bad := range []string{"act", "shadow", "on", "chorus-asr", "default"} {
		s.T().Setenv("ROUTER_FLOOR_CONTROL_DEFAULT", bad)
		_, _, err = Load("")
		s.Require().Error(err, bad)
		s.ErrorContains(err, "agent.floor_control_default (ROUTER_FLOOR_CONTROL_DEFAULT) is stream/chorus-asr, or flow-controller or empty", bad)
	}
	s.Contains(chorusASRModeRetired, "ROUTER_FLOOR_CONTROL_DEFAULT")
}

func (s *ConfigSuite) TestTheAgentTransportIsWebRTCPiccoloOrAuto() {
	settings, _, err := Load("")
	s.Require().NoError(err)
	s.Empty(settings.Agent.Transport)

	file := filepath.Join(s.T().TempDir(), "router.yaml")
	s.Require().NoError(os.WriteFile(file, []byte("agent:\n  transport: piccolo\n"), 0o600))
	settings, _, err = Load(file)
	s.Require().NoError(err)
	s.Equal("piccolo", settings.Agent.Transport)

	for _, named := range []string{"webrtc", "piccolo", "auto", ""} {
		s.T().Setenv("ROUTER_AGENT_TRANSPORT", named)
		settings, _, err = Load("")
		s.Require().NoError(err, named)
		s.Equal(named, settings.Agent.Transport)
	}
	s.T().Setenv("ROUTER_AGENT_TRANSPORT", "carrier-pigeon")
	_, _, err = Load("")
	s.Require().Error(err)
	s.ErrorContains(err, "agent.transport (ROUTER_AGENT_TRANSPORT)")
}

func (s *ConfigSuite) TestTheLogLevelIsOneOrOnePerLogger() {
	for _, level := range []string{"warn", `{"*": "warn", "turn": "info"}`} {
		s.T().Setenv("ROUTER_LOG_LEVEL", level)
		settings, _, err := Load("")
		s.Require().NoError(err, level)
		s.Equal(level, settings.LogLevel)
	}
	for _, bad := range []string{"loud", `{"turn": "loud"}`, "turn=info"} {
		s.T().Setenv("ROUTER_LOG_LEVEL", bad)
		_, _, err := Load("")
		s.ErrorContains(err, "log_level (ROUTER_LOG_LEVEL)", bad)
	}
}

func (s *ConfigSuite) TestTheAudioFloorsAudioIsOpusOrPCM() {
	s.T().Setenv("ROUTER_CHORUS_ASR_AUDIO", "mp3")
	_, _, err := Load("")
	s.ErrorContains(err, "ROUTER_CHORUS_ASR_AUDIO")
	s.T().Setenv("ROUTER_CHORUS_ASR_AUDIO", "pcm")
	settings, _, err := Load("")
	s.Require().NoError(err)
	s.Equal("pcm", settings.Agent.AudioFloorAudio)
}

// The router waits 250ms for a ruling while the caller talks over the agent unless the
// deployment says otherwise, from 100ms to 450ms: a longer wait can't keep the agent's stop
// within 800 ms of the caller's first word, and is refused when the settings load.
func (s *ConfigSuite) TestTheAudioFloorsWaitOverTheAgentIsFrom100To450ms() {
	settings, _, err := Load("")
	s.Require().NoError(err)
	s.Equal(250*time.Millisecond, settings.Agent.AudioFloorOverlapTimeout)
	for setting, wait := range map[string]time.Duration{"100ms": 100 * time.Millisecond, "400ms": 400 * time.Millisecond, "450ms": 450 * time.Millisecond} {
		s.T().Setenv("ROUTER_CHORUS_ASR_OVERLAP_TIMEOUT", setting)
		settings, _, err = Load("")
		s.Require().NoError(err, setting)
		s.Equal(wait, settings.Agent.AudioFloorOverlapTimeout)
	}
	for _, setting := range []string{"0", "99ms", "451ms", "1s"} {
		s.T().Setenv("ROUTER_CHORUS_ASR_OVERLAP_TIMEOUT", setting)
		_, _, err = Load("")
		s.Require().Error(err, setting)
		s.ErrorContains(err, "(ROUTER_CHORUS_ASR_OVERLAP_TIMEOUT) is from 100ms to 450ms", setting)
		s.ErrorContains(err, "800 ms", setting)
	}
	s.T().Setenv("ROUTER_CHORUS_ASR_OVERLAP_TIMEOUT", "400")
	_, _, err = Load("")
	s.ErrorContains(err, "chorus_asr_overlap_timeout", "a duration has its unit")
}

// The server's address is an http or https URL the client appends its paths to, so one with
// a query or fragment, or of another scheme, is refused when the settings load rather than
// at the first call.
func (s *ConfigSuite) TestTheAudioFloorsURLIsAServersAddress() {
	const wantErr = "config: agent.chorus_asr_url (ROUTER_CHORUS_ASR_URL) must be an http or https address " +
		"with a host and no userinfo, query, or fragment, such as http://floor:8080"
	badURLs := []string{
		"floor:8080",
		"ftp://floor:8080",
		"http:///v1",
		"http://:8080",
		"http://floor:8080/v1?x=1",
		"http://floor:8080/#v1",
		"://floor",
		"https://user:supersecret@floor.example",
		"http://floor:99999",
		"http://floor:08080",
		`http://floor\evil`,
		"http://floor/a%20b",
		"http://floor/\x80",
		"http://floor/\n",
		"HTTP://floor:8080",
		"http://floor/a/../b",
		"http://floor//v1",
	}
	for _, bad := range badURLs {
		s.T().Setenv("ROUTER_CHORUS_ASR_URL", bad)
		_, _, err := Load("")
		s.Require().EqualError(err, wantErr, bad)
		s.NotContains(err.Error(), "supersecret", bad)
		s.NotContains(err.Error(), "user:supersecret", bad)
	}
	for _, good := range []string{"http://floor:8080", "https://floor.example/chorus-asr/", "http://127.0.0.1:8792", "https://model-x.api.baseten.co/environments/production/sync"} {
		s.T().Setenv("ROUTER_CHORUS_ASR_URL", good)
		settings, _, err := Load("")
		s.Require().NoError(err, good)
		s.Equal(good, settings.Agent.AudioFloorURL)
	}
}

func (s *ConfigSuite) TestAnEmptyAudioFloorURLIsAccepted() {
	s.T().Setenv("ROUTER_CHORUS_ASR_URL", "")
	settings, _, err := Load("")
	s.Require().NoError(err)
	s.Empty(settings.Agent.AudioFloorURL)
}

func (s *ConfigSuite) TestTheAudioFloorsKeyIsRead() {
	s.T().Setenv("ROUTER_CHORUS_ASR_API_KEY", "a-key")
	settings, _, err := Load("")
	s.Require().NoError(err)
	s.Equal("a-key", settings.Agent.AudioFloorAPIKey)
}

func (s *ConfigSuite) TestAppModeIsRefusedWithoutPostgres() {
	s.T().Setenv("ROUTER_STREAM_TENANCY", TenancyApp)
	s.T().Setenv("ROUTER_POSTGRES_DSN", "")

	_, _, err := Load("")

	s.ErrorContains(err, "postgres.dsn")
}

// behindTheGateway sets what app mode needs: Postgres, proxy mode, and the
// gateway's mint endpoint.
func (s *ConfigSuite) behindTheGateway() {
	s.T().Setenv("ROUTER_STREAM_TENANCY", TenancyApp)
	s.T().Setenv("ROUTER_POSTGRES_DSN", "postgres://localhost/router")
	s.T().Setenv("ROUTER_AUTH_MODE", "proxy")
	s.T().Setenv("ROUTER_AUTH_SIGNING_KEYS", "v1:test-signing-key-at-least-32-bytes")
	s.T().Setenv("ROUTER_STREAM_MINT_URL", "http://gateway-internal:8082")
	s.T().Setenv("ROUTER_STREAM_MINT_TOKEN", "the-routers-bearer")
}

func (s *ConfigSuite) TestAppModeRefusesAUserTokenInTheEnvironment() {
	s.behindTheGateway()
	s.T().Setenv("STREAM_USER_TOKEN", "one-apps-token")

	_, _, err := Load("")

	s.ErrorContains(err, "stream.user_token")
	s.NotContains(err.Error(), "one-apps-token")
}

func (s *ConfigSuite) TestAppModeStartsBehindTheGateway() {
	s.behindTheGateway()

	config, _, err := Load("")

	s.Require().NoError(err)
	s.Equal(TenancyApp, config.Stream.Tenancy)
	s.Equal("http://gateway-internal:8082", config.Stream.MintURL)
}

func (s *ConfigSuite) TestAppModeRefusesAnythingButAProxy() {
	for _, mode := range []string{"noauth", "api_key"} {
		s.Run(mode, func() {
			s.behindTheGateway()
			s.T().Setenv("DEVELOPMENT", "true")
			s.T().Setenv("ROUTER_AUTH_MODE", mode)

			_, _, err := Load("")

			s.ErrorContains(err, "auth.mode=proxy")
		})
	}
}

func (s *ConfigSuite) TestAppModeRefusesToStartWithoutTheMintEndpoint() {
	s.behindTheGateway()
	s.T().Setenv("ROUTER_STREAM_MINT_TOKEN", "")

	_, _, err := Load("")

	s.ErrorContains(err, "stream.mint_url")
}

func (s *ConfigSuite) TestStreamFallbackDefaultsToRefuseInAppMode() {
	config, _, err := Load("")
	s.Require().NoError(err)
	s.Empty(config.Stream.Fallback)
	s.Equal(FallbackRefuse, config.Stream.EffectiveFallback())

	s.T().Setenv("ROUTER_STREAM_FALLBACK", FallbackDeployment)
	config, _, err = Load("")
	s.Require().NoError(err)
	s.Equal(FallbackDeployment, config.Stream.EffectiveFallback())

	s.T().Setenv("ROUTER_STREAM_FALLBACK", "maybe")
	_, _, err = Load("")
	s.ErrorContains(err, "stream.fallback")
}

func (s *ConfigSuite) TestTheDeploymentsAppIDIsReadAsANumber() {
	s.T().Setenv("ROUTER_STREAM_APP_ID", "1234")
	config, _, err := Load("")
	s.Require().NoError(err)
	s.Equal(int64(1234), config.Stream.AppID)

	s.T().Setenv("ROUTER_STREAM_APP_ID", "-4")
	_, _, err = Load("")
	s.ErrorContains(err, "stream.app_id")
}

func (s *ConfigSuite) TestTheStreamBaseURLIsReadOnce() {
	s.T().Setenv("STREAM_BASE_URL", "https://chat.example.test")
	config, _, err := Load("")
	s.Require().NoError(err)
	s.Equal("https://chat.example.test", config.Stream.BaseURL)
}

func (s *ConfigSuite) TestANegativeLimitIsRefused() {
	s.T().Setenv("ROUTER_RATE_LIMIT_MESSAGES_PER_DAY", "-1")
	_, _, err := Load("")
	s.ErrorContains(err, "cannot be negative")
}

func (s *ConfigSuite) TestALimitThatIsNotANumberIsRefused() {
	s.T().Setenv("ROUTER_RATE_LIMIT_TOKENS_PER_DAY", "lots")
	_, _, err := Load("")
	s.Error(err)
}

func (s *ConfigSuite) TestALateReplyIsAskedOfAnotherCandidateAfterTheHedgeUnlessTurnedOff() {
	config, _, err := Load("")
	s.Require().NoError(err)
	s.Equal(1200*time.Millisecond, config.Agent.ReplyHedge)

	s.T().Setenv("ROUTER_REPLY_HEDGE", "800ms")
	config, _, err = Load("")
	s.Require().NoError(err)
	s.Equal(800*time.Millisecond, config.Agent.ReplyHedge)

	s.T().Setenv("ROUTER_REPLY_HEDGE", "0")
	config, _, err = Load("")
	s.Require().NoError(err)
	s.Zero(config.Agent.ReplyHedge, "zero asks once rather than falling back to the default")
	s.Equal("0s", os.Getenv("ROUTER_REPLY_HEDGE"), "what is exported says the same")

	s.T().Setenv("ROUTER_REPLY_HEDGE", "-1s")
	_, _, err = Load("")
	s.Require().Error(err)
	s.Contains(err.Error(), "agent.reply_hedge")
}

func (s *ConfigSuite) TestALateFlowDecisionIsAskedOfAnotherCandidateAfterItsOwnHedgeUnlessTurnedOff() {
	config, _, err := Load("")
	s.Require().NoError(err)
	s.Equal(400*time.Millisecond, config.Agent.FlowHedge, "a decision is hedged sooner than a reply")

	s.T().Setenv("ROUTER_FLOW_HEDGE", "250ms")
	config, _, err = Load("")
	s.Require().NoError(err)
	s.Equal(250*time.Millisecond, config.Agent.FlowHedge)
	s.Equal(1200*time.Millisecond, config.Agent.ReplyHedge, "the reply's hedge is its own")

	s.T().Setenv("ROUTER_FLOW_HEDGE", "0")
	config, _, err = Load("")
	s.Require().NoError(err)
	s.Zero(config.Agent.FlowHedge, "zero asks once rather than falling back to the default")
	s.Equal("0s", os.Getenv("ROUTER_FLOW_HEDGE"), "what is exported says the same")

	s.T().Setenv("ROUTER_FLOW_HEDGE", "-1s")
	_, _, err = Load("")
	s.Require().Error(err)
	s.Contains(err.Error(), "agent.flow_hedge")
}

func (s *ConfigSuite) TestChatTimingsAreOffUnlessTurnedOn() {
	config, _, err := Load("")
	s.Require().NoError(err)
	s.False(config.Agent.ChatTimings)

	s.T().Setenv("ROUTER_CHAT_TIMINGS", "true")
	config, _, err = Load("")
	s.Require().NoError(err)
	s.True(config.Agent.ChatTimings)
	s.Equal("true", os.Getenv("ROUTER_CHAT_TIMINGS"), "what is exported says the same")
}

func (s *ConfigSuite) TestTelnyxSettingsAreReadFromTheEnvironment() {
	s.T().Setenv("TELNYX_API_KEY", "KEY123")
	s.T().Setenv("TELNYX_CONNECTION_ID", "conn-1")
	s.T().Setenv("TELNYX_PUBLIC_KEY", "cHVibGlj")

	config, _, err := Load("")
	s.Require().NoError(err)

	s.Equal(Telnyx{APIKey: "KEY123", ConnectionID: "conn-1", PublicKey: "cHVibGlj"}, config.Telnyx)
}

// The Telnyx provider reads its own variables, so settings from a file have to reach them.
func (s *ConfigSuite) TestTelnyxSettingsInAFileReachTheEnvironment() {
	path := filepath.Join(s.T().TempDir(), "router.yaml")
	s.Require().NoError(os.WriteFile(path, []byte(
		"telnyx:\n  api_key: KEY123\n  connection_id: conn-1\n  public_key: cHVibGlj\n"), 0o600))

	_, _, err := Load(path)
	s.Require().NoError(err)

	s.Equal("KEY123", os.Getenv("TELNYX_API_KEY"))
	s.Equal("conn-1", os.Getenv("TELNYX_CONNECTION_ID"))
	s.Equal("cHVibGlj", os.Getenv("TELNYX_PUBLIC_KEY"))
}

func (s *ConfigSuite) TestTheTwilioWebhookAuthTokenIsReadFromTheEnvironment() {
	config, _, err := Load("")
	s.Require().NoError(err)
	s.Empty(config.Twilio.WebhookAuthToken, "unset, no Twilio webhook is believed")

	s.T().Setenv("TWILIO_WEBHOOK_AUTH_TOKEN", "token-from-env")
	config, _, err = Load("")
	s.Require().NoError(err)

	s.Equal("token-from-env", config.Twilio.WebhookAuthToken)
}

func (s *ConfigSuite) TestTheTwilioWebhookAuthTokenInAFileReachesTheEnvironment() {
	path := filepath.Join(s.T().TempDir(), "router.yaml")
	s.Require().NoError(os.WriteFile(path, []byte("twilio:\n  webhook_auth_token: token-from-file\n"), 0o600))

	config, _, err := Load(path)
	s.Require().NoError(err)

	s.Equal("token-from-file", config.Twilio.WebhookAuthToken)
	s.Equal("token-from-file", os.Getenv("TWILIO_WEBHOOK_AUTH_TOKEN"))
}

func (s *ConfigSuite) TestTheTwilioAccountSIDIsReadFromTheEnvironment() {
	config, _, err := Load("")
	s.Require().NoError(err)
	s.Empty(config.Twilio.AccountSID, "unset, no Twilio call is answered")

	s.T().Setenv("TWILIO_ACCOUNT_SID", "AC-from-env")
	config, _, err = Load("")
	s.Require().NoError(err)

	s.Equal("AC-from-env", config.Twilio.AccountSID)
}

// The Twilio provider reads TWILIO_ACCOUNT_SID itself, so the setting in a file has to reach it.
func (s *ConfigSuite) TestTheTwilioAccountSIDInAFileReachesTheEnvironment() {
	path := filepath.Join(s.T().TempDir(), "router.yaml")
	s.Require().NoError(os.WriteFile(path, []byte("twilio:\n  account_sid: AC-from-file\n"), 0o600))

	config, _, err := Load(path)
	s.Require().NoError(err)

	s.Equal("AC-from-file", config.Twilio.AccountSID)
	s.Equal("AC-from-file", os.Getenv("TWILIO_ACCOUNT_SID"))
}

func (s *ConfigSuite) TestASingleNodeSetsNoShard() {
	config, _, err := Load("")
	s.Require().NoError(err)

	s.Empty(config.Shard)
	s.Empty(config.Postgres.ShardDSN)
	s.Empty(config.Shards)
	s.Empty(config.Redis.Shard.Addr)
}

func (s *ConfigSuite) TestAShardIsReadFromAFile() {
	path := filepath.Join(s.T().TempDir(), "router.yaml")
	s.Require().NoError(os.WriteFile(path, []byte(`
shard: us-west1
shards: [us-east4, us-west1]
postgres:
  dsn: postgres://global/router
  shard_dsn: postgres://usw/router
redis:
  addr: global:6379
  shard:
    addr: usw:6379
usage:
  url: http://usage:8070
  token: ingest
`), 0o600))

	config, _, err := Load(path)
	s.Require().NoError(err)

	s.Equal("us-west1", config.Shard)
	s.Equal("postgres://usw/router", config.Postgres.ShardDSN)
	s.Equal([]string{"us-east4", "us-west1"}, config.Shards)
	s.Equal("usw:6379", config.Redis.Shard.Addr)
}

func (s *ConfigSuite) TestAShardIsReadFromTheEnvironment() {
	s.T().Setenv("ROUTER_SHARD", "us-west1")
	s.T().Setenv("ROUTER_POSTGRES_DSN", "postgres://global/router")
	s.T().Setenv("ROUTER_POSTGRES_SHARD_DSN", "postgres://usw/router")
	s.T().Setenv("ROUTER_SHARDS", "us-east4, us-west1")
	s.T().Setenv("ROUTER_REDIS_SHARD_ADDR", "usw:6379")
	s.T().Setenv("ROUTER_USAGE_URL", "http://usage:8070")
	s.T().Setenv("ROUTER_USAGE_TOKEN", "ingest")

	config, _, err := Load("")
	s.Require().NoError(err)

	s.Equal([]string{"us-east4", "us-west1"}, config.Shards)
	s.Equal("usw:6379", config.Redis.Shard.Addr)
	s.Equal("us-east4,us-west1", os.Getenv("ROUTER_SHARDS"), "written back the way it is read")
}

// A router upgraded with the list of every shard's DSN still set would otherwise start without
// knowing the other shards, and queue no work for them.
func (s *ConfigSuite) TestTheOldListOfShardDatabasesIsRefusedFromTheEnvironment() {
	s.T().Setenv("ROUTER_SHARD", "us-west1")
	s.T().Setenv("ROUTER_POSTGRES_SHARD_DSN", "postgres://usw/router")
	s.T().Setenv("ROUTER_POSTGRES_SHARDS", "us-east4=postgres://use/router,us-west1=postgres://usw/router")
	s.T().Setenv("ROUTER_USAGE_URL", "http://usage:8070")
	s.T().Setenv("ROUTER_USAGE_TOKEN", "ingest")

	_, _, err := Load("")
	s.ErrorContains(err, "postgres.shards (ROUTER_POSTGRES_SHARDS) is no longer read")
	s.ErrorContains(err, "set shards (ROUTER_SHARDS)")
}

func (s *ConfigSuite) TestTheOldListOfShardDatabasesIsRefusedFromAFile() {
	path := filepath.Join(s.T().TempDir(), "router.yaml")
	s.Require().NoError(os.WriteFile(path, []byte(`
shard: us-west1
shards: [us-east4, us-west1]
postgres:
  dsn: postgres://global/router
  shard_dsn: postgres://usw/router
  shards:
    us-east4: postgres://use/router
    us-west1: postgres://usw/router
usage:
  url: http://usage:8070
  token: ingest
`), 0o600))

	_, _, err := Load(path)
	s.ErrorContains(err, "postgres.shards (ROUTER_POSTGRES_SHARDS) is no longer read")
}

func (s *ConfigSuite) TestKnowledgeAndSandboxRegionsAreReadFromAFile() {
	path := filepath.Join(s.T().TempDir(), "router.yaml")
	s.Require().NoError(os.WriteFile(path, []byte(`
knowledge:
  regions:
    eu: aws-eu-central-1
code_sandbox:
  targets:
    eu: eu
`), 0o600))

	config, _, err := Load(path)
	s.Require().NoError(err)

	s.Equal(map[string]string{"eu": "aws-eu-central-1"}, config.Knowledge.Regions)
	s.Equal(map[string]string{"eu": "eu"}, config.CodeSandbox.Targets)
}

func (s *ConfigSuite) TestKnowledgeAndSandboxRegionsAreReadFromTheEnvironment() {
	s.T().Setenv("ROUTER_KNOWLEDGE_REGIONS", "us=gcp-us-east4, eu=aws-eu-central-1")
	s.T().Setenv("ROUTER_CODE_SANDBOX_TARGETS", "eu=eu")

	config, _, err := Load("")
	s.Require().NoError(err)

	s.Equal(map[string]string{"us": "gcp-us-east4", "eu": "aws-eu-central-1"}, config.Knowledge.Regions)
	s.Equal(map[string]string{"eu": "eu"}, config.CodeSandbox.Targets)
	s.Equal("eu=aws-eu-central-1,us=gcp-us-east4", os.Getenv("ROUTER_KNOWLEDGE_REGIONS"), "written back the way it is read")
}

func (s *ConfigSuite) TestADeploymentThatSaysNothingKeepsKnowledgeAndSandboxesAsBefore() {
	config, _, err := Load("")
	s.Require().NoError(err)

	s.Empty(config.Knowledge.Regions)
	s.Empty(config.CodeSandbox.Targets)
}

func (s *ConfigSuite) TestShardRoutingIsReadFromAFile() {
	path := filepath.Join(s.T().TempDir(), "router.yaml")
	s.Require().NoError(os.WriteFile(path, []byte(`
shard_routing:
  default: us-east4
  countries:
    DE: europe-west4
    NL: europe-west4
  regions:
    eu: europe-west4
`), 0o600))

	config, _, err := Load(path)
	s.Require().NoError(err)

	s.Equal(ShardRouting{
		Default:   "us-east4",
		Countries: map[string]string{"DE": "europe-west4", "NL": "europe-west4"},
		Regions:   map[string]string{"eu": "europe-west4"},
	}, config.ShardRouting)
}

func (s *ConfigSuite) TestShardRoutingIsReadFromTheEnvironmentAndWrittenBack() {
	s.T().Setenv("ROUTER_SHARD_ROUTING_DEFAULT", "us-east4")
	s.T().Setenv("ROUTER_SHARD_ROUTING_COUNTRIES", "NL=europe-west4, DE=europe-west4")
	s.T().Setenv("ROUTER_SHARD_ROUTING_REGIONS", "eu=europe-west4")

	config, _, err := Load("")
	s.Require().NoError(err)

	s.Equal(map[string]string{"DE": "europe-west4", "NL": "europe-west4"}, config.ShardRouting.Countries)
	s.Equal(map[string]string{"eu": "europe-west4"}, config.ShardRouting.Regions)
	s.Equal("us-east4", config.ShardRouting.Default)
	s.Equal("DE=europe-west4,NL=europe-west4", os.Getenv("ROUTER_SHARD_ROUTING_COUNTRIES"), "written back the way it is read")
}

func (s *ConfigSuite) TestTheHomeAndResidencyAreReadFromAFile() {
	path := filepath.Join(s.T().TempDir(), "router.yaml")
	s.Require().NoError(os.WriteFile(path, []byte(`
shard_routing:
  home: us-east4
  residency:
    us: [us-east4, us-west1]
    ca: [northamerica-northeast1]
`), 0o600))

	config, _, err := Load(path)
	s.Require().NoError(err)

	s.Equal("us-east4", config.ShardRouting.Home)
	s.Equal(map[string][]string{"us": {"us-east4", "us-west1"}, "ca": {"northamerica-northeast1"}},
		config.ShardRouting.Residency)
}

func (s *ConfigSuite) TestTheHomeAndResidencyAreReadFromTheEnvironmentInOrderAndWrittenBack() {
	s.T().Setenv("ROUTER_SHARD_ROUTING_HOME", "us-east4")
	s.T().Setenv("ROUTER_SHARD_ROUTING_RESIDENCY", "us=us-west1 | us-east4, eu=europe-west4,ca=northamerica-northeast1")

	config, _, err := Load("")
	s.Require().NoError(err)

	s.Equal("us-east4", config.ShardRouting.Home)
	s.Equal(map[string][]string{"us": {"us-west1", "us-east4"}, "eu": {"europe-west4"}, "ca": {"northamerica-northeast1"}},
		config.ShardRouting.Residency)
	s.Equal("ca=northamerica-northeast1,eu=europe-west4,us=us-west1|us-east4", os.Getenv("ROUTER_SHARD_ROUTING_RESIDENCY"),
		"written back the way it is read")
}

func (s *ConfigSuite) TestAResidencyOfAGeographyOtherThanUSEUOrCanadaIsRefused() {
	s.T().Setenv("ROUTER_SHARD_ROUTING_RESIDENCY", "asia=asia-east1")

	_, _, err := Load("")
	s.ErrorContains(err, `shard_routing.residency (ROUTER_SHARD_ROUTING_RESIDENCY)`)
	s.ErrorContains(err, `got asia="asia-east1"`)
}

func (s *ConfigSuite) TestAResidencyOfNoShardIsRefused() {
	s.T().Setenv("ROUTER_SHARD_ROUTING_RESIDENCY", "eu=")

	_, _, err := Load("")
	s.ErrorContains(err, `shard_routing.residency (ROUTER_SHARD_ROUTING_RESIDENCY)`)
}

func (s *ConfigSuite) TestAResidencyShardThatCannotBeAShardNameIsRefused() {
	s.T().Setenv("ROUTER_SHARD_ROUTING_RESIDENCY", "eu=europe-west4|Europe West")

	_, _, err := Load("")
	s.ErrorContains(err, `shard_routing.residency (ROUTER_SHARD_ROUTING_RESIDENCY)`)
}

// Work kept in one geography would be done in the other.
func (s *ConfigSuite) TestAResidencyShardInTwoGeographiesIsRefused() {
	s.T().Setenv("ROUTER_SHARD_ROUTING_RESIDENCY", "us=northamerica-northeast1,ca=northamerica-northeast1")

	_, _, err := Load("")
	s.ErrorContains(err, `shard_routing.residency (ROUTER_SHARD_ROUTING_RESIDENCY)`)
	s.ErrorContains(err, `"northamerica-northeast1" in both ca and us`)
}

func (s *ConfigSuite) TestAHomeThatCannotBeAShardNameIsRefused() {
	s.T().Setenv("ROUTER_SHARD_ROUTING_HOME", "US East")

	_, _, err := Load("")
	s.ErrorContains(err, `shard_routing.home (ROUTER_SHARD_ROUTING_HOME)`)
}

func (s *ConfigSuite) TestAResidencyShardTheShardsDoNotListIsRefused() {
	s.T().Setenv("ROUTER_SHARD", "us-east4")
	s.T().Setenv("ROUTER_SHARDS", "us-east4,europe-west4")
	s.T().Setenv("ROUTER_USAGE_URL", "http://usage:8070")
	s.T().Setenv("ROUTER_USAGE_TOKEN", "ingest")
	s.T().Setenv("ROUTER_SHARD_ROUTING_HOME", "us-east4")
	s.T().Setenv("ROUTER_SHARD_ROUTING_RESIDENCY", "eu=europe-west4,ca=northamerica-northeast1")

	_, _, err := Load("")
	s.ErrorContains(err, `does not list "northamerica-northeast1"`)
}

func (s *ConfigSuite) TestAHomeTheShardsDoNotListIsRefused() {
	s.T().Setenv("ROUTER_SHARD", "us-west1")
	s.T().Setenv("ROUTER_SHARDS", "us-west1")
	s.T().Setenv("ROUTER_USAGE_URL", "http://usage:8070")
	s.T().Setenv("ROUTER_USAGE_TOKEN", "ingest")
	s.T().Setenv("ROUTER_SHARD_ROUTING_HOME", "us-east4")

	_, _, err := Load("")
	s.ErrorContains(err, `does not list "us-east4"`)
}

func (s *ConfigSuite) TestAHomeAndResidencyTheShardsListAreTaken() {
	s.T().Setenv("ROUTER_SHARD", "us-east4")
	s.T().Setenv("ROUTER_SHARDS", "us-east4,europe-west4")
	s.T().Setenv("ROUTER_USAGE_URL", "http://usage:8070")
	s.T().Setenv("ROUTER_USAGE_TOKEN", "ingest")
	s.T().Setenv("ROUTER_SHARD_ROUTING_HOME", "us-east4")
	s.T().Setenv("ROUTER_SHARD_ROUTING_RESIDENCY", "us=us-east4,eu=europe-west4")

	_, _, err := Load("")
	s.NoError(err)
}

func (s *ConfigSuite) TestACountryThatIsNoCountryCodeIsRefusedAShard() {
	s.T().Setenv("ROUTER_SHARD_ROUTING_COUNTRIES", "Germany=europe-west4")

	_, _, err := Load("")
	s.ErrorContains(err, `shard_routing.countries (ROUTER_SHARD_ROUTING_COUNTRIES)`)
}

// The default region's agents follow their users, so a shard for it would pin every agent.
func (s *ConfigSuite) TestTheDefaultRegionIsRefusedAShard() {
	s.T().Setenv("ROUTER_SHARD_ROUTING_REGIONS", "us=us-east4")

	_, _, err := Load("")
	s.ErrorContains(err, `shard_routing.regions (ROUTER_SHARD_ROUTING_REGIONS)`)
}

func (s *ConfigSuite) TestARegionMappedToNothingIsRefused() {
	s.T().Setenv("ROUTER_KNOWLEDGE_REGIONS", "eu=")

	_, _, err := Load("")
	s.ErrorContains(err, `knowledge.regions (ROUTER_KNOWLEDGE_REGIONS)`)
	s.ErrorContains(err, `got eu=""`)
}

func (s *ConfigSuite) TestATargetForARegionOfAnotherFormIsRefused() {
	s.T().Setenv("ROUTER_CODE_SANDBOX_TARGETS", "EU=eu")

	_, _, err := Load("")
	s.ErrorContains(err, `code_sandbox.targets (ROUTER_CODE_SANDBOX_TARGETS)`)
}

func (s *ConfigSuite) TestAShardDatabaseWithoutTheSharedOneIsRefused() {
	path := filepath.Join(s.T().TempDir(), "router.yaml")
	s.Require().NoError(os.WriteFile(path, []byte("postgres:\n  dsn: \"\"\n  shard_dsn: postgres://usw/router\n"), 0o600))

	_, _, err := Load(path)
	s.ErrorContains(err, "set postgres.dsn")
}

func (s *ConfigSuite) TestNoMigrateDSNIsSetByDefault() {
	config, _, err := Load("")
	s.Require().NoError(err)

	s.Empty(config.Postgres.MigrateDSN)
	s.Empty(config.Postgres.ShardMigrateDSN)
}

func (s *ConfigSuite) TestTheMigrateDSNsAreReadFromAFileAndExported() {
	path := filepath.Join(s.T().TempDir(), "router.yaml")
	s.Require().NoError(os.WriteFile(path, []byte(`
shard: us-west1
shards:
  - us-west1
usage:
  url: http://usage:8080
  token: ingest-secret
postgres:
  dsn: postgres://global/router
  migrate_dsn: postgres://owner@global/router
  shard_dsn: postgres://usw/router
  shard_migrate_dsn: postgres://owner@usw/router
`), 0o600))

	config, _, err := Load(path)
	s.Require().NoError(err)

	s.Equal("postgres://owner@global/router", config.Postgres.MigrateDSN)
	s.Equal("postgres://owner@usw/router", config.Postgres.ShardMigrateDSN)
	s.Equal("postgres://owner@global/router", os.Getenv("ROUTER_POSTGRES_MIGRATE_DSN"))
	s.Equal("postgres://owner@usw/router", os.Getenv("ROUTER_POSTGRES_SHARD_MIGRATE_DSN"))
}

func (s *ConfigSuite) TestTheMigrateDSNsAreReadFromTheEnvironment() {
	s.T().Setenv("ROUTER_SHARD", "us-west1")
	s.T().Setenv("ROUTER_SHARDS", "us-west1")
	s.T().Setenv("ROUTER_USAGE_URL", "http://usage:8080")
	s.T().Setenv("ROUTER_USAGE_TOKEN", "ingest-secret")
	s.T().Setenv("ROUTER_POSTGRES_SHARD_DSN", "postgres://usw/router")
	s.T().Setenv("ROUTER_POSTGRES_MIGRATE_DSN", "postgres://owner@global/router")
	s.T().Setenv("ROUTER_POSTGRES_SHARD_MIGRATE_DSN", "postgres://owner@usw/router")

	config, _, err := Load("")
	s.Require().NoError(err)

	s.Equal("postgres://owner@global/router", config.Postgres.MigrateDSN)
	s.Equal("postgres://owner@usw/router", config.Postgres.ShardMigrateDSN)
}

func (s *ConfigSuite) TestADeploymentOfOneDatabaseNeedsNoShardMigrateDSN() {
	s.T().Setenv("ROUTER_POSTGRES_DSN", "postgres://global/router")
	s.T().Setenv("ROUTER_POSTGRES_MIGRATE_DSN", "postgres://owner@global/router")
	_, _, err := Load("")
	s.NoError(err)

	s.T().Setenv("ROUTER_SHARD", "us-west1")
	s.T().Setenv("ROUTER_SHARDS", "us-west1")
	s.T().Setenv("ROUTER_USAGE_URL", "http://usage:8080")
	s.T().Setenv("ROUTER_USAGE_TOKEN", "ingest-secret")
	s.T().Setenv("ROUTER_POSTGRES_SHARD_DSN", "postgres://global/router")
	_, _, err = Load("")
	s.NoError(err)
}

func (s *ConfigSuite) TestAMigrateDSNWithoutTheDatabaseItMigratesIsRefused() {
	path := filepath.Join(s.T().TempDir(), "router.yaml")
	s.Require().NoError(os.WriteFile(path, []byte("postgres:\n  dsn: \"\"\n  migrate_dsn: postgres://owner@global/router\n"), 0o600))

	_, _, err := Load(path)
	s.ErrorContains(err, "postgres.migrate_dsn migrates postgres.dsn's database: set postgres.dsn")
}

func (s *ConfigSuite) TestAShardWithOnlyTheSharedMigrateDSNIsRefused() {
	s.T().Setenv("ROUTER_POSTGRES_SHARD_DSN", "postgres://usw/router")
	s.T().Setenv("ROUTER_POSTGRES_MIGRATE_DSN", "postgres://owner@global/router")

	_, _, err := Load("")
	s.ErrorContains(err, "set postgres.shard_migrate_dsn too")
}

func (s *ConfigSuite) TestAShardMigrateDSNWithoutTheSharedOneIsRefused() {
	s.T().Setenv("ROUTER_POSTGRES_SHARD_DSN", "postgres://usw/router")
	s.T().Setenv("ROUTER_POSTGRES_SHARD_MIGRATE_DSN", "postgres://owner@usw/router")

	_, _, err := Load("")
	s.ErrorContains(err, "set postgres.shard_dsn and postgres.migrate_dsn")
}

func (s *ConfigSuite) TestAShardMigrateDSNForTheSharedDatabaseIsRefused() {
	s.T().Setenv("ROUTER_POSTGRES_DSN", "postgres://global/router")
	s.T().Setenv("ROUTER_POSTGRES_SHARD_DSN", "postgres://global/router")
	s.T().Setenv("ROUTER_POSTGRES_MIGRATE_DSN", "postgres://owner@global/router")
	s.T().Setenv("ROUTER_POSTGRES_SHARD_MIGRATE_DSN", "postgres://owner@global/router")

	_, _, err := Load("")
	s.ErrorContains(err, "postgres.shard_dsn's own database")
}

func (s *ConfigSuite) TestAShardMigrateDSNWithoutAShardIsRefused() {
	s.T().Setenv("ROUTER_POSTGRES_MIGRATE_DSN", "postgres://owner@global/router")
	s.T().Setenv("ROUTER_POSTGRES_SHARD_MIGRATE_DSN", "postgres://owner@usw/router")

	_, _, err := Load("")
	s.ErrorContains(err, "set postgres.shard_dsn and postgres.migrate_dsn")
}

func (s *ConfigSuite) TestAShardRedisWithoutTheSharedOneIsRefused() {
	path := filepath.Join(s.T().TempDir(), "router.yaml")
	s.Require().NoError(os.WriteFile(path, []byte("redis:\n  addr: \"\"\n  shard:\n    addr: usw:6379\n"), 0o600))

	_, _, err := Load(path)
	s.ErrorContains(err, "set redis.addr")
}

func (s *ConfigSuite) TestAShardDatabaseWithoutTheShardListIsRefused() {
	s.T().Setenv("ROUTER_SHARD", "us-west1")
	s.T().Setenv("ROUTER_POSTGRES_SHARD_DSN", "postgres://usw/router")

	_, _, err := Load("")
	s.ErrorContains(err, "set shards (ROUTER_SHARDS)")
}

func (s *ConfigSuite) TestShardsThatLeaveThisOneOutAreRefused() {
	s.T().Setenv("ROUTER_SHARD", "us-west1")
	s.T().Setenv("ROUTER_POSTGRES_SHARD_DSN", "postgres://usw/router")
	s.T().Setenv("ROUTER_SHARDS", "us-east4")

	_, _, err := Load("")
	s.ErrorContains(err, `does not list this shard, "us-west1"`)
}

func (s *ConfigSuite) TestShardsWithoutThisOnesNameAreRefused() {
	s.T().Setenv("ROUTER_SHARDS", "us-east4")

	_, _, err := Load("")
	s.ErrorContains(err, "set shard")
}

// No shard reads another's requests, so only the usage service sees a customer's spend whole.
func (s *ConfigSuite) TestShardsWithoutTheUsageServiceAreRefused() {
	s.T().Setenv("ROUTER_SHARD", "us-west1")
	s.T().Setenv("ROUTER_POSTGRES_SHARD_DSN", "postgres://usw/router")
	s.T().Setenv("ROUTER_SHARDS", "us-west1")

	_, _, err := Load("")
	s.ErrorContains(err, "set usage.url")
}

func (s *ConfigSuite) TestMetricsAreNotServedUnlessAnAddressIsSet() {
	config, _, err := Load("")
	s.Require().NoError(err)
	s.Empty(config.MetricsAddr)

	s.T().Setenv("ROUTER_METRICS_ADDR", ":9091")
	config, _, err = Load("")
	s.Require().NoError(err)
	s.Equal(":9091", config.MetricsAddr)
}

// Defect: a router told its metrics address is its own by a supervisor does not read it, so it
// hands the address over at its drain; or one told nothing reads it as set.
func (s *ConfigSuite) TestAMetricsAddressIsSharedUnlessItIsSaidToBeTheRoutersOwn() {
	config, _, err := Load("")
	s.Require().NoError(err)
	s.False(config.MetricsOwn)

	s.T().Setenv("ROUTER_METRICS_OWN", "true")
	config, _, err = Load("")
	s.Require().NoError(err)
	s.True(config.MetricsOwn)
}

func (s *ConfigSuite) TestProviderAccountsDefaultsToLegacyAndAcceptsEnvSettings() {
	config, _, err := Load("")
	s.Require().NoError(err)
	s.Equal(ProviderAccountsLegacy, config.ProviderAccounts.Mode)
	s.Empty(config.ProviderAccounts.File)
	s.Empty(config.ProviderAccounts.YAML)

	s.T().Setenv("ROUTER_PROVIDER_ACCOUNTS_MODE", "shadow")
	s.T().Setenv("ROUTER_PROVIDER_ACCOUNTS_FILE", "/etc/router/provider-accounts.yaml")
	s.T().Setenv("ROUTER_PROVIDER_ACCOUNTS_ENFORCE_APPS", "app-1,app-2")
	s.T().Setenv("ROUTER_PROVIDER_ACCOUNTS_ENFORCE_REGIONS", "us,eu")
	s.T().Setenv("ROUTER_PROVIDER_ACCOUNTS_ENFORCE_OPERATIONS", "llm.generate,stt.realtime")

	config, _, err = Load("")
	s.Require().NoError(err)
	s.Equal(ProviderAccountsShadow, config.ProviderAccounts.Mode)
	s.Equal("/etc/router/provider-accounts.yaml", config.ProviderAccounts.File)
	s.Equal([]string{"app-1", "app-2"}, config.ProviderAccounts.EnforceApps)
	s.Equal([]string{"us", "eu"}, config.ProviderAccounts.EnforceRegions)
	s.Equal([]string{"llm.generate", "stt.realtime"}, config.ProviderAccounts.EnforceOperations)
}

func (s *ConfigSuite) TestProviderAccountsRefusesBothFileAndInlineYAML() {
	s.T().Setenv("ROUTER_PROVIDER_ACCOUNTS_FILE", "/etc/router/provider-accounts.yaml")
	s.T().Setenv("ROUTER_PROVIDER_ACCOUNTS_YAML", "accounts: {}\nprofiles: {}\n")

	_, _, err := Load("")
	s.ErrorContains(err, "cannot both be set")
}

func (s *ConfigSuite) TestProviderAccountsRefusesInvalidModeOrRegion() {
	s.T().Setenv("ROUTER_PROVIDER_ACCOUNTS_MODE", "bogus")
	_, _, err := Load("")
	s.ErrorContains(err, "provider_accounts.mode")

	s.T().Setenv("ROUTER_PROVIDER_ACCOUNTS_MODE", "enforce")
	s.T().Setenv("ROUTER_PROVIDER_ACCOUNTS_ENFORCE_REGIONS", "bad region")
	_, _, err = Load("")
	s.ErrorContains(err, "invalid region")
}
