//go:build integration

package phone

import (
	"context"

	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
)

// emptiedPassword attaches the suite's number, then stores its trunk with an empty password.
// It gives a test a trunk that has no password.
func (s *AppsSuite) emptiedPassword() store.StreamTrunk {
	s.sealed()
	_, err := s.service.Attach(s.ctx, Attachment{CustomerID: s.customer, E164: s.e164})
	s.Require().NoError(err)
	trunk := s.trunk()
	trunk, err = s.service.withPassword(s.ctx, trunk, "")
	s.Require().NoError(err)
	group := store.TrunkGroup{CustomerID: s.customer, StreamAppPK: trunk.StreamAppPK, Vendor: s.vendor.vendor}
	s.Require().NoError(s.store.StreamTrunks.InGroup(s.ctx, group, func(_ context.Context, tx *store.TrunkGroupTx) error {
		return tx.UpsertTrunk(trunk)
	}))
	password, err := s.service.trunkPassword(s.ctx, s.trunk())
	s.Require().NoError(err)
	s.Require().Empty(password)
	return trunk
}

func (s *AppsSuite) TestANewTrunkKeepsThePasswordTheRouterSentThoughStreamAnswersWithout() {
	s.sealed()

	line, err := s.lineFor(s.customer, s.e164)

	s.Require().NoError(err)
	sent, _ := s.deployment.TrunkAuth(line.TrunkID)
	s.Require().NotEmpty(sent)
	s.Equal(sent, line.Bridge.Password)
	stored, err := s.service.trunkPassword(s.ctx, s.trunk())
	s.Require().NoError(err)
	s.Equal(sent, stored)
}

func (s *AppsSuite) TestANumberOnATrunkStoredWithNoPasswordGivesTheTrunkANewOne() {
	before := s.emptiedPassword()

	line, err := s.lineFor(s.customer, s.e164)

	s.Require().NoError(err)
	s.Equal(before.ID, line.TrunkID)
	atStream, _ := s.deployment.TrunkAuth(before.ID)
	s.Require().NotEmpty(line.Bridge.Password)
	s.Equal(atStream, line.Bridge.Password, "Stream challenges the vendor for the password the bridge has")
	s.Equal([]string{s.e164}, s.deployment.TrunkNumbers(before.ID), "the update keeps the trunk's numbers")
	bridge, err := s.service.InboundBridge(s.ctx, s.vendor.vendor, s.e164)
	s.Require().NoError(err)
	s.Equal(atStream, bridge.Password, "the new password is stored")
}

func (s *AppsSuite) TestANumberJoiningATrunkStoredWithNoPasswordGivesTheTrunkANewOne() {
	before := s.emptiedPassword()
	second := s.anotherNumber(s.customer, s.vendor.vendor)

	joined, err := s.lineFor(s.customer, second)

	s.Require().NoError(err)
	s.Equal(before.ID, joined.TrunkID)
	atStream, _ := s.deployment.TrunkAuth(before.ID)
	s.Require().NotEmpty(joined.Bridge.Password)
	s.Equal(atStream, joined.Bridge.Password)
	bridge, err := s.service.InboundBridge(s.ctx, s.vendor.vendor, s.e164)
	s.Require().NoError(err)
	s.Equal(atStream, bridge.Password, "the number already on the trunk gets the new password too")
}

// A vendor that cannot send a password has a trunk with none by design: a password there would
// make Stream challenge every call the vendor sends.
func (s *AppsSuite) TestAnAddressOnlyVendorsTrunkLinedAgainStaysWithoutAPassword() {
	vonage := s.vendorOnAnAllowlist()
	s.sealed()
	first, err := s.lineFor(s.customer, vonage.e164)
	s.Require().NoError(err)

	again, err := s.lineFor(s.customer, vonage.e164)

	s.Require().NoError(err)
	password, _ := s.deployment.TrunkAuth(first.TrunkID)
	s.Empty(password)
	s.Empty(again.Bridge.Password)
}

func (s *AppsSuite) TestANumberJoiningAnAddressOnlyVendorsTrunkLeavesItWithoutAPassword() {
	vonage := s.vendorOnAnAllowlist()
	s.sealed()
	first, err := s.lineFor(s.customer, vonage.e164)
	s.Require().NoError(err)

	joined, err := s.lineFor(s.customer, s.anotherNumber(s.customer, "vonage"))

	s.Require().NoError(err)
	s.Require().Equal(first.TrunkID, joined.TrunkID)
	password, _ := s.deployment.TrunkAuth(first.TrunkID)
	s.Empty(password)
	s.Empty(joined.Bridge.Password)
}

func (s *AppsSuite) TestAJoinWhoseTrunkUpdateFailsStoresNoNewPassword() {
	before := s.emptiedPassword()
	atStreamBefore, _ := s.deployment.TrunkAuth(before.ID)
	s.deployment.Fail("PUT", "/sip/inbound_trunks/"+before.ID)
	second := s.anotherNumber(s.customer, s.vendor.vendor)

	_, err := s.lineFor(s.customer, second)

	s.Require().Error(err)
	atStream, _ := s.deployment.TrunkAuth(before.ID)
	s.Equal(atStreamBefore, atStream)
	stored, err := s.service.trunkPassword(s.ctx, s.trunk())
	s.Require().NoError(err)
	s.Empty(stored)
	held, err := s.store.PhoneNumbers.GetByE164(s.ctx, s.customer, second)
	s.Require().NoError(err)
	s.Empty(held.StreamTrunkID, "the number is not lined")
}

func (s *AppsSuite) TestRepairingATrunksPasswordKeepsItsAddresses() {
	before := s.emptiedPassword()
	_, allowed := s.deployment.TrunkAuth(before.ID)
	s.Require().NotEmpty(allowed)

	_, err := s.lineFor(s.customer, s.e164)

	s.Require().NoError(err)
	_, after := s.deployment.TrunkAuth(before.ID)
	s.Equal(allowed, after)
}

func (s *AppsSuite) TestRepairingATrunksPasswordKeepsItsName() {
	before := s.emptiedPassword()
	name := s.deployment.TrunkName(before.ID)
	s.Require().NotEmpty(name)

	_, err := s.lineFor(s.customer, s.e164)

	s.Require().NoError(err)
	s.Equal(name, s.deployment.TrunkName(before.ID))
}

// ownTrunkWithNoPassword puts the suite's number on a trunk of its own whose stored password is
// empty, and answers the trunk's id.
func (s *AppsSuite) ownTrunkWithNoPassword() string {
	s.sealed()
	_, attached, bridge := s.onItsOwnTrunk()
	sealed, err := s.service.sealer.SealWithAAD("", bridgeAAD(s.customer, s.e164))
	s.Require().NoError(err)
	group := store.TrunkGroup{CustomerID: s.customer, StreamAppPK: attached.StreamAppPK, Vendor: s.vendor.vendor}
	s.Require().NoError(s.store.StreamTrunks.InGroup(s.ctx, group, func(_ context.Context, tx *store.TrunkGroupTx) error {
		return tx.UpsertTrunk(store.StreamTrunk{
			ID: attached.TrunkID, BridgeURI: bridge.URI, BridgeUsername: bridge.Username,
			BridgePasswordSealed: sealed, BridgePasswordKEKVersion: s.service.sealer.CurrentVersion(), Own: true,
		})
	}))
	return attached.TrunkID
}

func (s *AppsSuite) TestAnInboundCallToANumberOnATrunkStoredWithNoPasswordGetsTheTrunksPassword() {
	s.emptiedPassword()

	bridge, err := s.service.InboundBridge(s.ctx, s.vendor.vendor, s.e164)

	s.Require().NoError(err)
	atStream, _ := s.deployment.TrunkAuth(s.trunk().ID)
	s.NotEmpty(bridge.Password)
	s.Equal(atStream, bridge.Password)
}

func (s *AppsSuite) TestLiningANumberOnItsOwnTrunkStoredWithNoPasswordGivesTheTrunkOne() {
	trunkID := s.ownTrunkWithNoPassword()

	line, err := s.lineFor(s.customer, s.e164)

	s.Require().NoError(err)
	s.Equal(trunkID, line.TrunkID)
	atStream, _ := s.deployment.TrunkAuth(trunkID)
	s.NotEmpty(line.Bridge.Password)
	s.Equal(atStream, line.Bridge.Password)
	stored, err := s.service.trunkPassword(s.ctx, s.trunk())
	s.Require().NoError(err)
	s.Equal(atStream, stored)
}

func (s *AppsSuite) TestAnInboundCallToANumberOnItsOwnTrunkStoredWithNoPasswordGetsTheTrunksPassword() {
	trunkID := s.ownTrunkWithNoPassword()

	bridge, err := s.service.InboundBridge(s.ctx, s.vendor.vendor, s.e164)

	s.Require().NoError(err)
	atStream, _ := s.deployment.TrunkAuth(trunkID)
	s.NotEmpty(bridge.Password)
	s.Equal(atStream, bridge.Password)
}

func (s *AppsSuite) TestANumberOnATrunkStoredWithNoPasswordThatStreamLostGoesOnANewTrunk() {
	before := s.emptiedPassword()
	stream := NewStreamFromClient(s.deployment.Client)
	s.Require().NoError(stream.DeleteRoute(s.ctx, s.number().StreamRouteID))
	s.Require().NoError(stream.DeleteTrunk(s.ctx, before.ID))

	line, err := s.lineFor(s.customer, s.e164)

	s.Require().NoError(err)
	s.NotEqual(before.ID, line.TrunkID)
	atStream, _ := s.deployment.TrunkAuth(line.TrunkID)
	s.NotEmpty(line.Bridge.Password)
	s.Equal(atStream, line.Bridge.Password)
	s.Equal(line.TrunkID, s.number().StreamTrunkID)
}

func (s *AppsSuite) TestAnInboundCallToANumberOnItsOwnTrunkWithAPasswordLeavesTheTrunkAsItIs() {
	s.sealed()
	_, attached, own := s.onItsOwnTrunk()
	s.deployment.Fail("PUT", "/sip/inbound_routing_rules/"+attached.RouteID)

	bridge, err := s.service.InboundBridge(s.ctx, s.vendor.vendor, s.e164)

	s.Require().NoError(err)
	s.Equal(own.Password, bridge.Password)
	s.True(s.trunk().Own, "the call does not adopt the trunk")
}
