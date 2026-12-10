package phone

import (
	"context"
	"errors"

	"github.com/GetStream/Vision-Agents/acceleration/internal/appkeys/appkeystest"
)

// trunkProvider stands in for the sip_trunk provider. Methods it does not override panic
// on the nil Provider, which is how a test proves they were never reached.
type trunkProvider struct {
	Provider
	digits []string
}

func (p *trunkProvider) Vendor() string { return SIPTrunkVendor }

func (p *trunkProvider) SendDigits(_ context.Context, vendorCallID, digits string) error {
	p.digits = append(p.digits, vendorCallID+":"+digits)
	return errors.New("the router cannot press digits on a call through your own SIP trunk")
}

func (s *PhoneSuite) TestSIPTrunksAreOffWithoutAKey() {
	service, err := NewService(ServiceOptions{Registry: NewRegistry(s.config()), SIPTrunks: &trunkProvider{}})
	s.Require().NoError(err)

	password := "secret"
	_, err = service.CreateSIPTrunk(s.ctx, "acme", SIPTrunkSettings{
		Name: "main", Host: "trunk.example.com", Username: "agent", Password: &password,
	})
	s.ErrorIs(err, ErrSIPTrunksDisabled)
	_, err = service.SIPTrunks(s.ctx, "acme")
	s.ErrorIs(err, ErrSIPTrunksDisabled)
}

func (s *PhoneSuite) TestSIPTrunkIsNotAVendorAnyoneIsOffered() {
	config, err := DefaultConfig()
	s.Require().NoError(err)
	registry := NewRegistry(config)

	_, declared := registry.Lookup(SIPTrunkVendor)
	s.False(declared, "the registry is what every customer is offered to buy from")
	s.NotContains(registry.Available(), SIPTrunkVendor)
	_, err = registry.Open(SIPTrunkVendor)
	s.EqualError(err, `the vendor "sip_trunk" does not exist`)
}

func (s *PhoneSuite) TestSIPTrunkSettingsAreCheckedInOnePass() {
	empty := ""
	settings := SIPTrunkSettings{
		Host: "sip:trunk.example.com:5060", Port: 70000, Transport: "sctp",
		Password: &empty, Codecs: []string{"OPUS"},
	}.normalized()

	err := settings.validate(false)
	s.ErrorIs(err, ErrInvalidSIPTrunk)
	s.EqualError(err, `name must not be empty; `+
		`host must not contain ":", "@", "/", ";" or a space; `+
		`port must be 1 or higher and 65535 or lower; transport must be "udp", "tcp" or "tls"; `+
		`username must not be empty; password must not be empty; `+
		`the codec "OPUS" is not available: use "PCMU", "PCMA" or "G722"`)

	s.EqualError(SIPTrunkSettings{Name: "main", Username: "agent"}.normalized().validate(true),
		"host must not be empty; password must not be empty")
	password := "s3cret"
	s.NoError(SIPTrunkSettings{Name: "main", Host: "trunk.example.com", Username: "agent", Password: &password}.
		normalized().validate(true))
}

func (s *PhoneSuite) TestASIPTrunkCannotPointToAPrivateAddress() {
	password := "s3cret"
	for _, host := range []string{"10.0.0.1", "127.0.0.1", "169.254.169.254"} {
		err := SIPTrunkSettings{Name: "main", Host: host, Username: "agent", Password: &password}.
			normalized().validate(true)

		s.EqualError(err, "host must be a public address", host)
	}
	s.NoError(SIPTrunkSettings{Name: "main", Host: "8.8.8.8", Username: "agent", Password: &password}.
		normalized().validate(true))
}

func (s *PhoneSuite) TestSIPTrunkSettingsFillTheirDefaults() {
	settings := SIPTrunkSettings{Name: "main", Host: " trunk.example.com ", Transport: "TCP", Codecs: []string{"pcma"}}.normalized()

	s.Equal(SIPTrunkSettings{
		Name: "main", Host: "trunk.example.com", Port: 5060, Transport: "tcp", Codecs: []string{"PCMA"},
	}, settings)
	s.Equal([]string{"PCMU", "PCMA"}, SIPTrunkSettings{}.normalized().Codecs)
}

func (s *PhoneSuite) TestClosingWithoutATrunkProviderDoesNothing() {
	service, err := NewService(ServiceOptions{Registry: NewRegistry(s.config())})
	s.Require().NoError(err)
	s.NoError(service.Close(s.ctx))
}

func (s *PhoneSuite) TestTheCountersOfSIPTrunkPasswordsAreServedFromTheStart() {
	s.True(appkeystest.Served(s.T(), "sip_trunk"))
}

func (s *PhoneSuite) TestEachReasonOfARefusedTrunkIsAtItsField() {
	password := "s3cret"
	settings := SIPTrunkSettings{Name: "main", Transport: "udp", Username: "agent", Password: &password, Codecs: []string{"PCMU", "xyz"}}

	fields := InvalidFields(settings.validate(true))

	s.Equal(map[string]string{
		"host":     "host must not be empty",
		"port":     "port must be 1 or higher and 65535 or lower",
		"codecs.1": `the codec "xyz" is not available: use "PCMU", "PCMA" or "G722"`,
	}, fields)
}
