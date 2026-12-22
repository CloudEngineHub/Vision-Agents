package sipuri

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/suite"
)

type SIPURISuite struct{ suite.Suite }

func TestSIPURI(t *testing.T) { suite.Run(t, new(SIPURISuite)) }

func (s *SIPURISuite) TestAnAddressWithAUserAndAHostNameIsDialable() {
	for _, address := range []string{"sip:queue@pbx.example.com", "sips:queue@pbx.example.com", "SIPS:Queue.1@cc-1.example.co.uk"} {
		s.Empty(Problem(address), address)
	}
}

func (s *SIPURISuite) TestAnIPAddressIsRefusedSinceItCouldReachAPrivateNetwork() {
	for _, address := range []string{"sip:queue@10.0.0.5", "sip:queue@127.0.0.1", "sip:queue@169.254.169.254", "sips:queue@[::1]", "sip:queue@::1"} {
		s.Contains(Problem(address), "not an IP address", address)
	}
}

func (s *SIPURISuite) TestAnAddressWithoutAUserOrAHostIsRefused() {
	for _, address := range []string{"sip:pbx.example.com", "sip:queue@", "sip:@pbx.example.com", "sip:"} {
		s.Contains(Problem(address), "with a user and a host", address)
	}
}

func (s *SIPURISuite) TestAHostThatIsNotAFullNameIsRefused() {
	for _, address := range []string{"sip:queue@pbx", "sip:queue@pbx.example.123", "sip:queue@-pbx.example.com"} {
		s.Contains(Problem(address), "host name", address)
	}
}

func (s *SIPURISuite) TestParametersHeadersAndPortsAreRefused() {
	s.Contains(Problem("sip:queue@pbx.example.com;transport=udp"), "parameters or headers")
	s.Contains(Problem("sip:queue@pbx.example.com?X-Agent=1"), "parameters or headers")
	s.Contains(Problem("sip:queue@pbx.example.com:5070"), "must not have a port")
	s.Contains(Problem("sip:queue:secret@pbx.example.com"), "with a user and a host", "a password is not a user")
}

func (s *SIPURISuite) TestAnotherSchemeIsRefused() {
	for _, address := range []string{"tel:+15550001111", "queue@pbx.example.com", "http://pbx.example.com", "+15550001111"} {
		s.Contains(Problem(address), "starts with sip: or sips:", address)
	}
}

func (s *SIPURISuite) TestAnAddressOverTheVendorLimitIsRefused() {
	of := func(length int) string {
		const host = "@pbx.example.com"
		return "sip:" + strings.Repeat("q", length-len("sip:")-len(host)) + host
	}
	s.Empty(Problem(of(MaxLength)), "an address of exactly 255 characters is taken")
	s.Contains(Problem(of(MaxLength+1)), "255 characters or fewer")
}

func (s *SIPURISuite) TestASecureAddressIsMeasuredAsItIsSentToTheVendor() {
	const host = "@pbx.example.com"
	secure := "sips:" + strings.Repeat("a", 234) + host
	plain := "sip:" + strings.Repeat("a", 235) + host
	s.Require().Len(secure, MaxLength)
	s.Require().Len(plain, MaxLength)

	s.Contains(Problem(secure), "255 characters or fewer", "sent as sip: with ;transport=tls, it is 268 characters")
	s.Empty(Problem(plain))
}

func (s *SIPURISuite) TestAUserWithACharacterThatMustBeEscapedIsRefused() {
	for _, mark := range []string{"<", ">", `"`, "%", " ", "\t", "[", "]", "{", "}", "|", `\`, "^", "`", "#"} {
		s.Contains(Problem("sip:que"+mark+"ue@pbx.example.com"), "with a user and a host", "%q", mark)
	}
}

func (s *SIPURISuite) TestOnlyASipSchemeIsASipAddress() {
	s.True(Is("sip:queue@pbx.example.com"))
	s.True(Is(" SIPS:queue@pbx.example.com"))
	s.False(Is("+15550001111"))
	s.False(Is("tel:+15550001111"))
	s.False(Is("sipper@example.com"))
}

func (s *SIPURISuite) TestASecureAddressIsDialedAsSipOverTLS() {
	s.Equal("sip:queue@pbx.example.com;transport=tls", Dialed("sips:queue@pbx.example.com"))
	s.Equal("sip:queue@pbx.example.com;transport=tls", Dialed("SIPS:queue@pbx.example.com"))
	s.Equal("sip:queue@pbx.example.com", Dialed("sip:queue@pbx.example.com"))
	s.Equal("sip:queue@pbx.example.com", Dialed("SIP:queue@pbx.example.com"))
	s.Equal("+15550001111", Dialed("+15550001111"), "a number is dialed as it is")
}
