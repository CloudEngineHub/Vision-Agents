//go:build integration

package session

import (
	"fmt"
	"math/rand/v2"
	"os"

	"github.com/GetStream/Vision-Agents/acceleration/internal/phone"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
	"github.com/GetStream/Vision-Agents/acceleration/internal/testenv"
)

// The vendor of the stored number decides whether the router reads the call. A session that names
// Telnyx, which reports who answered, is still read when the number is on the customer's own trunk.
func (s *SessionSuite) TestTheStoredNumbersVendorDecidesWhetherTheRouterReadsTheCall() {
	dsn := os.Getenv("ROUTER_POSTGRES_DSN")
	if dsn == "" {
		s.T().Skip("ROUTER_POSTGRES_DSN is not set")
	}
	db, err := store.Open(testenv.Database(dsn, "voicemail_reader"))
	s.Require().NoError(err)
	s.T().Cleanup(func() { s.Require().NoError(db.Close()) })
	s.Require().NoError(migrateSharedOnce(s.ctx, db))
	number := fmt.Sprintf("+1555%07d", rand.IntN(10_000_000))
	s.Require().NoError(db.PhoneNumbers.Insert(s.ctx, &store.PhoneNumber{E164: number, Vendor: phone.SIPTrunkVendor, CustomerID: "acme"}))

	s.phones = s.telephonyFor(reporting{}, db)
	s.who = &whoModel{answer: "machine"}
	s.manages()
	spec := leavesVoicemail(machineMessage)
	spec.Phone.Vendor = "telnyx"
	spec.Phone.Number = number
	created := s.rings(spec, caller)
	s.settles(created)

	s.callerSays(greeting)

	s.endedForVoicemail(created)
	s.Require().Len(s.who.questions(), 1, "the router did not read a call from a number on the customer's own trunk")
}
