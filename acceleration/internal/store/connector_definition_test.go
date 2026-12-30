//go:build integration

package store

import (
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing/fstest"
	"time"

	"github.com/uptrace/bun"

	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/core"
	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/internaltest"
	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/providers"
)

// seed runs the seeder over one built-in file, as a router start with that file would.
func (s *StoreSuite) seed(raw string) {
	s.Require().NoError(s.store.ConnectorDefinitions.Seed(s.ctx, fstest.MapFS{"acme.yaml": {Data: []byte(raw)}}))
}

// revisions is every stored revision of a built-in, oldest first.
func (s *StoreSuite) revisions(id string) []ConnectorDefinition {
	var definitions []ConnectorDefinition
	s.Require().NoError(s.store.GlobalDB().NewSelect().Model(&definitions).
		Where("customer_id = ?", BuiltinCustomer).Where("id = ?", id).
		Order("revision").Scan(s.ctx))
	return definitions
}

// AI-863: linq.yaml is a new file, so a router that ships it, starting on a database the
// build before it seeded, adds linq at revision 1 and leaves every other built-in's latest
// revision as it was.
func (s *StoreSuite) TestSeedingLinqLeavesEveryOtherBuiltInsLatestRevisionAsItWas() {
	s.seedingANewBuiltInLeavesTheOthersAsTheyWere("linq")
}

// AI-881: telnyx.yaml is a new file too.
func (s *StoreSuite) TestSeedingTelnyxLeavesEveryOtherBuiltInsLatestRevisionAsItWas() {
	s.seedingANewBuiltInLeavesTheOthersAsTheyWere("telnyx")
}

// AI-879: whatsapp.yaml is a new file too.
func (s *StoreSuite) TestSeedingWhatsAppLeavesEveryOtherBuiltInsLatestRevisionAsItWas() {
	s.seedingANewBuiltInLeavesTheOthersAsTheyWere("whatsapp")
}

// AI-1292: notion.yaml is a new file too.
func (s *StoreSuite) TestSeedingNotionLeavesEveryOtherBuiltInsLatestRevisionAsItWas() {
	s.seedingANewBuiltInLeavesTheOthersAsTheyWere("notion")
}

// AI-1381: bigquery.yaml and metabase.yaml are new files too.
func (s *StoreSuite) TestSeedingBigQueryLeavesEveryOtherBuiltInsLatestRevisionAsItWas() {
	s.seedingANewBuiltInLeavesTheOthersAsTheyWere("bigquery")
}

func (s *StoreSuite) TestSeedingMetabaseLeavesEveryOtherBuiltInsLatestRevisionAsItWas() {
	s.seedingANewBuiltInLeavesTheOthersAsTheyWere("metabase")
}

// seedingANewBuiltInLeavesTheOthersAsTheyWere seeds every shipped built-in but id, as the
// build before id's file did, then every one, and checks id lands at the revision its file
// names and no other built-in's latest revision moves.
func (s *StoreSuite) seedingANewBuiltInLeavesTheOthersAsTheyWere(id string) {
	before := fstest.MapFS{}
	files, err := fs.ReadDir(providers.FS, ".")
	s.Require().NoError(err)
	for _, file := range files {
		if file.Name() == id+".yaml" {
			continue
		}
		raw, err := fs.ReadFile(providers.FS, file.Name())
		s.Require().NoError(err)
		before[file.Name()] = &fstest.MapFile{Data: raw}
	}
	s.Require().NoError(s.store.ConnectorDefinitions.Seed(s.ctx, before))
	latest := func() map[string]int {
		revisions := map[string]int{}
		for name := range before {
			definition, err := s.store.ConnectorDefinitions.LatestBuiltin(s.ctx, strings.TrimSuffix(name, ".yaml"))
			s.Require().NoError(err)
			revisions[definition.ID] = definition.Revision
		}
		return revisions
	}
	was := latest()

	s.Require().NoError(s.store.ConnectorDefinitions.Seed(s.ctx, providers.FS))

	s.Equal(was, latest())
	added, err := s.store.ConnectorDefinitions.LatestBuiltin(s.ctx, id)
	s.Require().NoError(err)
	raw, err := fs.ReadFile(providers.FS, id+".yaml")
	s.Require().NoError(err)
	manifest, err := core.ParseManifest(raw)
	s.Require().NoError(err)
	s.Equal(manifest.Revision, added.Revision)
}

// TestMetabaseRevisionTwoSeedsOverTheRevisionOneTheBuildBeforeStored: revision 2 names the
// tools that need a scope revision 1 never asks for (AI-1394). testdata/metabase-revision-1.yaml
// is the file a database already holds. Revision 1 stays, unmarked, for the connections pinned
// to it until they consent again, and every other built-in stays. Revision 3 keeps the tools and
// lists the ones that only read (AI-2777).
func (s *StoreSuite) TestMetabaseRevisionTwoSeedsOverTheRevisionOneTheBuildBeforeStored() {
	one, err := os.ReadFile("testdata/metabase-revision-1.yaml")
	s.Require().NoError(err)
	before := fstest.MapFS{}
	files, err := fs.ReadDir(providers.FS, ".")
	s.Require().NoError(err)
	for _, file := range files {
		raw, err := fs.ReadFile(providers.FS, file.Name())
		s.Require().NoError(err)
		before[file.Name()] = &fstest.MapFile{Data: raw}
	}
	before["metabase.yaml"] = &fstest.MapFile{Data: one}
	s.Require().NoError(s.store.ConnectorDefinitions.Seed(s.ctx, before))
	latest := func() map[string]int {
		revisions := map[string]int{}
		for name := range before {
			definition, err := s.store.ConnectorDefinitions.LatestBuiltin(s.ctx, strings.TrimSuffix(name, ".yaml"))
			s.Require().NoError(err)
			revisions[definition.ID] = definition.Revision
		}
		return revisions
	}
	was := latest()
	s.Require().Equal(1, was["metabase"])

	s.Require().NoError(s.store.ConnectorDefinitions.Seed(s.ctx, providers.FS))

	now := latest()
	s.Equal(3, now["metabase"])
	delete(was, "metabase")
	delete(now, "metabase")
	s.Equal(was, now)
	first, err := s.store.ConnectorDefinitions.Get(s.ctx, "app_1", "metabase", 1)
	s.Require().NoError(err)
	s.Empty(first.Manifest.ToolSources[0].Tools, "revision 1 names no tool")
	_, broken, err := s.store.ConnectorBrokenRevisions.Get(s.ctx, "metabase", 1)
	s.Require().NoError(err)
	s.False(broken)
}

// TestGoogleDriveRevisionSixSeedsOverTheRevisionFourTheBuildBeforeStored: revision 6 takes a
// grant of drive in place of drive.file (AI-1935), and the latest (8) keeps it.
// testdata/google_drive-revision-4.yaml is the file a database already holds.
func (s *StoreSuite) TestGoogleDriveRevisionSixSeedsOverTheRevisionFourTheBuildBeforeStored() {
	four, err := os.ReadFile("testdata/google_drive-revision-4.yaml")
	s.Require().NoError(err)
	s.Require().NoError(s.store.ConnectorDefinitions.Seed(s.ctx, fstest.MapFS{"google_drive.yaml": &fstest.MapFile{Data: four}}))
	was, err := s.store.ConnectorDefinitions.LatestBuiltin(s.ctx, "google_drive")
	s.Require().NoError(err)
	s.Require().Equal(4, was.Revision)

	s.Require().NoError(s.store.ConnectorDefinitions.Seed(s.ctx, providers.FS))

	now, err := s.store.ConnectorDefinitions.LatestBuiltin(s.ctx, "google_drive")
	s.Require().NoError(err)
	s.Equal(8, now.Revision)
	s.NotEmpty(now.Manifest.Scopes.CoveredBy)
}

// AI-816: slack.yaml at revision 5 reads the user from $.user_id. A router that ships it,
// starting on a database the build before it seeded with revision 4, stores 5 as the latest,
// keeps 4 for the connections pinned to it, and moves no other built-in.
// TestSlackRevisionSixSeedsOverTheRevisionFiveTheBuildBeforeStored: revision 6 says what 5
// says and marks 1 to 4 broken, which is a change, so it is a new revision rather than an
// edit the seeder refuses. The marks are stored with it, and every other built-in stays.
// Revision 7 keeps the marks and lists the tools that only read (AI-2756), and later revisions keep them.
// Revision 14 marks 5 to 7 too, since they took only Stream's own Slack app.
func (s *StoreSuite) TestSlackRevisionSixSeedsOverTheRevisionFiveTheBuildBeforeStored() {
	before := fstest.MapFS{}
	files, err := fs.ReadDir(providers.FS, ".")
	s.Require().NoError(err)
	for _, file := range files {
		raw, err := fs.ReadFile(providers.FS, file.Name())
		s.Require().NoError(err)
		before[file.Name()] = &fstest.MapFile{Data: raw}
	}
	// Revision 5 is this file with its revision put back and without the marks.
	five, marks, found := strings.Cut(string(before["slack.yaml"].Data), "\nbroken_revisions:\n")
	s.Require().True(found)
	_, rest, found := strings.Cut(marks, "\n# [proto]:3-5\n")
	s.Require().True(found)
	five = strings.Replace(five, "\nrevision: 18\n", "\nrevision: 5\n", 1) + "\n# [proto]:3-5\n" + rest
	before["slack.yaml"] = &fstest.MapFile{Data: []byte(five)}
	s.Require().NoError(s.store.ConnectorDefinitions.Seed(s.ctx, before))
	latest := func() map[string]int {
		revisions := map[string]int{}
		for name := range before {
			definition, err := s.store.ConnectorDefinitions.LatestBuiltin(s.ctx, strings.TrimSuffix(name, ".yaml"))
			s.Require().NoError(err)
			revisions[definition.ID] = definition.Revision
		}
		return revisions
	}
	was := latest()
	s.Require().Equal(5, was["slack"])
	_, broken, err := s.store.ConnectorBrokenRevisions.Get(s.ctx, "slack", 4)
	s.Require().NoError(err)
	s.Require().False(broken, "revision 5 marks nothing")

	s.Require().NoError(s.store.ConnectorDefinitions.Seed(s.ctx, providers.FS), "the marks are a new revision, not refused")

	now := latest()
	s.Equal(18, now["slack"])
	delete(was, "slack")
	delete(now, "slack")
	s.Equal(was, now)
	authedUser := "user_id read from $.authed_user.id; live Slack sends top-level user_id"
	for revision, want := range map[int]string{1: authedUser, 2: authedUser, 3: authedUser, 4: authedUser,
		5: streamsSlackAppReason, 6: streamsSlackAppReason, 7: streamsSlackAppReason, 8: "", 9: "", 10: "", 13: "", 14: "", 15: "", 16: "", 17: ""} {
		reason, broken, err := s.store.ConnectorBrokenRevisions.Get(s.ctx, "slack", revision)
		s.Require().NoError(err)
		s.Equal(want != "", broken, "revision %d", revision)
		s.Equal(want, reason, "revision %d", revision)
	}
}

// TestTheReadOnlyToolsSeedOverTheRevisionsTheBuildBeforeStored (AI-2777): each of these files
// lists read_only_tools at the revision here, which is a change, so a new revision rather than
// an edit the seeder refuses. The build before held each file without the list, one revision
// down. Every other built-in stays. github's list came at 10 and its file is at 12 (an LFS read,
// then fewer scopes), so its build before is taken as 12 without the list, at 11: the table is
// emptied for each test, and a list added at a new revision is what this checks. hubspot's list
// came at revision 2 and revision 4 is the latest, so its build before is revision 4 without the
// list, stored at 3. gong and calcom are the same at 4: their list came at 3 and revision 4
// added setup steps (calcom: `cimd`), so the build before is revision 4 without the list, stored
// at 3. linear is at 4 and linear_app at 5, the revisions that add Linear's new tool names. Their
// real builds before already listed the old names, so stripping the list here only checks that a
// list at a new revision seeds over a build without one.
func (s *StoreSuite) TestTheReadOnlyToolsSeedOverTheRevisionsTheBuildBeforeStored() {
	listed := map[string]int{"calcom": 4, "calendly": 3, "github": 12, "gong": 4, "hubspot": 4, "linear": 4, "linear_app": 5,
		"metabase": 3, "notion": 2, "sentry": 2}
	before := fstest.MapFS{}
	files, err := fs.ReadDir(providers.FS, ".")
	s.Require().NoError(err)
	for _, file := range files {
		raw, err := fs.ReadFile(providers.FS, file.Name())
		s.Require().NoError(err)
		before[file.Name()] = &fstest.MapFile{Data: raw}
	}
	for id, revision := range listed {
		var kept []string
		listing := false
		for line := range strings.Lines(string(before[id+".yaml"].Data)) {
			if line == "    read_only_tools:\n" {
				listing = true
				continue
			}
			if listing && strings.HasPrefix(line, "      - ") {
				continue
			}
			listing = false
			kept = append(kept, line)
		}
		was := strings.Join(kept, "")
		s.Require().Contains(was, fmt.Sprintf("\nrevision: %d\n", revision), id)
		was = strings.Replace(was, fmt.Sprintf("\nrevision: %d\n", revision), fmt.Sprintf("\nrevision: %d\n", revision-1), 1)
		before[id+".yaml"] = &fstest.MapFile{Data: []byte(was)}
	}
	s.Require().NoError(s.store.ConnectorDefinitions.Seed(s.ctx, before))
	latest := func() map[string]int {
		revisions := map[string]int{}
		for name := range before {
			definition, err := s.store.ConnectorDefinitions.LatestBuiltin(s.ctx, strings.TrimSuffix(name, ".yaml"))
			s.Require().NoError(err)
			revisions[definition.ID] = definition.Revision
		}
		return revisions
	}
	was := latest()

	s.Require().NoError(s.store.ConnectorDefinitions.Seed(s.ctx, providers.FS), "the lists are new revisions, not refused")

	now := latest()
	for id, revision := range listed {
		s.Equal(revision-1, was[id], id)
		s.Equal(revision, now[id], id)
		definition, err := s.store.ConnectorDefinitions.LatestBuiltin(s.ctx, id)
		s.Require().NoError(err)
		s.NotEmpty(definition.Manifest.ToolSources[0].ReadOnlyTools, id)
		delete(was, id)
		delete(now, id)
	}
	s.Equal(was, now)
}

// TestShopifyRevisionTwoSeedsOverTheRevisionOneTheBuildBeforeStored: revision 1 sent the
// browser to log in. The storefront MCP at /api/mcp needs none, so revision 2 says that and
// marks 1 broken. testdata/shopify-revision-1.yaml is the file a database already holds.
// The marks are stored with revision 2, and every other built-in stays.
func (s *StoreSuite) TestShopifyRevisionTwoSeedsOverTheRevisionOneTheBuildBeforeStored() {
	one, err := os.ReadFile("testdata/shopify-revision-1.yaml")
	s.Require().NoError(err)
	before := fstest.MapFS{}
	files, err := fs.ReadDir(providers.FS, ".")
	s.Require().NoError(err)
	for _, file := range files {
		raw, err := fs.ReadFile(providers.FS, file.Name())
		s.Require().NoError(err)
		before[file.Name()] = &fstest.MapFile{Data: raw}
	}
	before["shopify.yaml"] = &fstest.MapFile{Data: one}
	s.Require().NoError(s.store.ConnectorDefinitions.Seed(s.ctx, before))
	latest := func() map[string]int {
		revisions := map[string]int{}
		for name := range before {
			definition, err := s.store.ConnectorDefinitions.LatestBuiltin(s.ctx, strings.TrimSuffix(name, ".yaml"))
			s.Require().NoError(err)
			revisions[definition.ID] = definition.Revision
		}
		return revisions
	}
	was := latest()
	s.Require().Equal(1, was["shopify"])
	_, broken, err := s.store.ConnectorBrokenRevisions.Get(s.ctx, "shopify", 1)
	s.Require().NoError(err)
	s.Require().False(broken, "revision 1 marks nothing")

	s.Require().NoError(s.store.ConnectorDefinitions.Seed(s.ctx, providers.FS))

	now := latest()
	s.Equal(2, now["shopify"])
	delete(was, "shopify")
	delete(now, "shopify")
	s.Equal(was, now)
	reason, broken, err := s.store.ConnectorBrokenRevisions.Get(s.ctx, "shopify", 1)
	s.Require().NoError(err)
	s.True(broken)
	s.Equal("asked for an OAuth login; the storefront MCP at /api/mcp needs none", reason)
	_, broken, err = s.store.ConnectorBrokenRevisions.Get(s.ctx, "shopify", 2)
	s.Require().NoError(err)
	s.False(broken)
}

// The shipped whatsapp.yaml is stored beside the revisions 4 to 6 a shared database holds and becomes
// the latest, and the stored revisions and every other built-in stay as they were.
func (s *StoreSuite) TestWhatsAppRevisionSevenSeedsOverTheRevisionsFourToSixTheDatabaseHolds() {
	before := fstest.MapFS{}
	files, err := fs.ReadDir(providers.FS, ".")
	s.Require().NoError(err)
	for _, file := range files {
		raw, err := fs.ReadFile(providers.FS, file.Name())
		s.Require().NoError(err)
		before[file.Name()] = &fstest.MapFile{Data: raw}
	}
	stored := map[int]core.Manifest{}
	for _, revision := range []int{4, 5, 6} {
		raw, err := os.ReadFile(fmt.Sprintf("testdata/whatsapp-revision-%d.yaml", revision))
		s.Require().NoError(err)
		stored[revision], err = core.ParseManifest(raw)
		s.Require().NoError(err)
		before["whatsapp.yaml"] = &fstest.MapFile{Data: raw}
		s.Require().NoError(s.store.ConnectorDefinitions.Seed(s.ctx, before))
	}
	latest := func() map[string]int {
		revisions := map[string]int{}
		for name := range before {
			definition, err := s.store.ConnectorDefinitions.LatestBuiltin(s.ctx, strings.TrimSuffix(name, ".yaml"))
			s.Require().NoError(err)
			revisions[definition.ID] = definition.Revision
		}
		return revisions
	}
	was := latest()
	s.Require().Equal(6, was["whatsapp"])
	shipped, err := fs.ReadFile(providers.FS, "whatsapp.yaml")
	s.Require().NoError(err)
	asFour := strings.Replace(string(shipped), "\nrevision: 12\n", "\nrevision: 4\n", 1)
	s.Require().Contains(asFour, "\nrevision: 4\n")
	s.ErrorContains(s.store.ConnectorDefinitions.Seed(s.ctx, fstest.MapFS{"whatsapp.yaml": {Data: []byte(asFour)}}),
		"whatsapp.yaml says revision 4, which is already stored with other content")

	s.Require().NoError(s.store.ConnectorDefinitions.Seed(s.ctx, providers.FS), "the shipped revision is new, not an edit of 4 to 6")

	now := latest()
	s.Equal(12, now["whatsapp"])
	delete(was, "whatsapp")
	delete(now, "whatsapp")
	s.Equal(was, now)
	var revisions []int
	for _, definition := range s.revisions("whatsapp") {
		revisions = append(revisions, definition.Revision)
		if want, ok := stored[definition.Revision]; ok {
			s.Equal(want, definition.Manifest, "revision %d stays as it was stored", definition.Revision)
		}
	}
	s.Equal([]int{4, 5, 6, 12}, revisions)
}

// acmeMarking is acme at revision 3, marking revisions 1 and 2 broken.
var acmeMarking = strings.Replace(acmeManifest, "revision: 1", "revision: 3", 1) +
	"broken_revisions:\n  - revisions: [1, 2]\n    reason: the first reason\n"

func (s *StoreSuite) TestSeedingABuiltInStoresTheRevisionsItMarksBroken() {
	s.seed(acmeManifest)
	s.seed(acmeMarking)

	for revision, want := range map[int]bool{1: true, 2: true, 3: false} {
		reason, broken, err := s.store.ConnectorBrokenRevisions.Get(s.ctx, "acme", revision)
		s.Require().NoError(err)
		s.Equal(want, broken, "revision %d", revision)
		if want {
			s.Equal("the first reason", reason)
		}
	}
	var stored []ConnectorBrokenRevision
	s.Require().NoError(s.store.GlobalDB().NewSelect().Model(&stored).Order("revision").Scan(s.ctx))
	s.Require().Len(stored, 2)
	s.Equal(3, stored[0].MarkedBy)
	s.seed(acmeMarking)
	marks, err := s.store.GlobalDB().NewSelect().Model((*ConnectorBrokenRevision)(nil)).Count(s.ctx)
	s.Require().NoError(err)
	s.Equal(2, marks, "a restart stores no mark twice")
}

// TestAMarkStaysWhenALaterRevisionDropsItOrGivesAnotherReason: marks only accumulate, so a
// manifest reverted to one without them is a new revision that unmarks nothing.
func (s *StoreSuite) TestAMarkStaysWhenALaterRevisionDropsItOrGivesAnotherReason() {
	s.seed(acmeMarking)
	s.seed(strings.Replace(acmeManifest, "revision: 1", "revision: 4", 1))
	s.seed(strings.Replace(acmeManifest, "revision: 1", "revision: 5", 1) +
		"broken_revisions:\n  - revisions: [1]\n    reason: another reason\n")

	reason, broken, err := s.store.ConnectorBrokenRevisions.Get(s.ctx, "acme", 1)
	s.Require().NoError(err)
	s.True(broken)
	s.Equal("the first reason", reason)
	_, broken, err = s.store.ConnectorBrokenRevisions.Get(s.ctx, "acme", 2)
	s.Require().NoError(err)
	s.True(broken)
}

// TestARestartRestoresAMarkThatWasMissingFromAnAlreadyStoredRevision: the revision is stored
// already, as when an earlier build stored it, so the seeder finds it unchanged and still
// records the marks it names.
func (s *StoreSuite) TestARestartRestoresAMarkThatWasMissingFromAnAlreadyStoredRevision() {
	s.seed(acmeManifest)
	s.seed(acmeMarking)
	_, err := s.store.GlobalDB().NewDelete().Model((*ConnectorBrokenRevision)(nil)).Where("connector_id = ?", "acme").Exec(s.ctx)
	s.Require().NoError(err)
	_, broken, err := s.store.ConnectorBrokenRevisions.Get(s.ctx, "acme", 1)
	s.Require().NoError(err)
	s.Require().False(broken)

	s.seed(acmeMarking)

	for _, revision := range []int{1, 2} {
		reason, broken, err := s.store.ConnectorBrokenRevisions.Get(s.ctx, "acme", revision)
		s.Require().NoError(err)
		s.True(broken, "revision %d", revision)
		s.Equal("the first reason", reason)
	}
}

// TestAnotherConnectorsMarkDoesNotBreakAConnectionOnTheSameRevisionNumber: marks are per
// connector, so acme marking its revision 1 broken leaves a connection on another connector's
// revision 1 current, in the same listing as acme's own broken one.
func (s *StoreSuite) TestAnotherConnectorsMarkDoesNotBreakAConnectionOnTheSameRevisionNumber() {
	s.seed(acmeManifest)
	s.seed(acmeMarking)
	other := strings.Replace(acmeManifest, "id: acme", "id: other", 1)
	s.Require().Contains(other, "id: other")
	s.Require().NoError(s.store.ConnectorDefinitions.Seed(s.ctx, fstest.MapFS{"other.yaml": {Data: []byte(other)}}))
	mine, theirs := appConnection(), appConnection()
	theirs.ConnectorID = "other"
	s.Require().NoError(s.store.ConnectorConnections.Insert(s.ctx, testSchemes, mine))
	s.Require().NoError(s.store.ConnectorConnections.Insert(s.ctx, testSchemes, theirs))

	statuses, err := s.store.ConnectorDefinitions.Statuses(s.ctx, "acme-app", []ConnectorConnection{*mine, *theirs})
	s.Require().NoError(err)

	s.Equal(map[string]DefinitionStatus{
		mine.ID:   {Status: DefinitionBroken, Reason: "the first reason"},
		theirs.ID: {Status: DefinitionCurrent},
	}, statuses)
}

func (s *StoreSuite) TestAConnectionsDefinitionIsCurrentOutdatedOrBroken() {
	s.seed(acmeManifest)
	s.seed(acmeChanged)
	at := func(revision int) ConnectorConnection {
		connection := appConnection()
		connection.DefinitionRevision = revision
		s.Require().NoError(s.store.ConnectorConnections.Insert(s.ctx, testSchemes, connection))
		return *connection
	}
	one, two := at(1), at(2)

	statuses, err := s.store.ConnectorDefinitions.Statuses(s.ctx, "acme-app", []ConnectorConnection{one, two})
	s.Require().NoError(err)
	s.Equal(map[string]DefinitionStatus{one.ID: {Status: DefinitionOutdated}, two.ID: {Status: DefinitionCurrent}}, statuses)

	s.seed(acmeMarking)
	three := at(3)
	statuses, err = s.store.ConnectorDefinitions.Statuses(s.ctx, "acme-app", []ConnectorConnection{one, two, three})
	s.Require().NoError(err)
	s.Equal(map[string]DefinitionStatus{
		one.ID:   {Status: DefinitionBroken, Reason: "the first reason"},
		two.ID:   {Status: DefinitionBroken, Reason: "the first reason"},
		three.ID: {Status: DefinitionCurrent},
	}, statuses)
}

// acmeReadOnly is acmeManifest at revision 2 with its source listing a tool that only reads.
var acmeReadOnly = strings.Replace(acmeManifest, "revision: 1", "revision: 2", 1) + "    read_only_tools: [search]\n"

// testKey is the store tests' static scheme, which acmeManifest takes beside oauth2_code.
const testKey = "test_key"

// pinnedTo is a connection to connector by oauth2_code pinned to revision, as the statuses read
// takes it. Every connector these tests pin takes oauth2_code but whatsapp, which takes bearer.
func pinnedTo(id, connector string, revision int) ConnectorConnection {
	scheme := "oauth2_code"
	if connector == "whatsapp" {
		scheme = "bearer"
	}
	return ConnectorConnection{ID: id, CustomerID: "acme-app", ConnectorID: connector, DefinitionRevision: revision, AuthScheme: scheme}
}

// A later revision that changes only which tools only read changes nothing a connection
// reads, so the connection pinned before it is current; one that asks for other scopes makes
// every connection before it outdated.
func (s *StoreSuite) TestOnlyARevisionChangingWhatAConnectionReadsMakesItOutdated() {
	s.seed(acmeManifest)
	s.seed(acmeReadOnly)

	statuses, err := s.store.ConnectorDefinitions.Statuses(s.ctx, "acme-app", []ConnectorConnection{pinnedTo("one", "acme", 1)})
	s.Require().NoError(err)
	s.Equal(map[string]DefinitionStatus{"one": {Status: DefinitionCurrent}}, statuses)

	s.seed(strings.Replace(strings.Replace(acmeReadOnly, "revision: 2", "revision: 3", 1), "list: [read, write]", "list: [read]", 1))
	statuses, err = s.store.ConnectorDefinitions.Statuses(s.ctx, "acme-app",
		[]ConnectorConnection{pinnedTo("one", "acme", 1), pinnedTo("two", "acme", 2), pinnedTo("three", "acme", 3)})

	s.Require().NoError(err)
	s.Equal(map[string]DefinitionStatus{
		"one": {Status: DefinitionOutdated}, "two": {Status: DefinitionOutdated}, "three": {Status: DefinitionCurrent},
	}, statuses)
}

// acmeKeyEndpoints is acmeManifest with test_key's own endpoints, at revision.
func acmeKeyEndpoints(revision int, mcp string) string {
	return strings.Replace(acmeManifest, "revision: 1", fmt.Sprintf("revision: %d", revision), 1) +
		"scheme_endpoints:\n  test_key:\n    mcp: " + mcp + "\n"
}

// Each connection is compared by its own scheme. A revision that moves only test_key's MCP
// server leaves an oauth2_code connection current. Defect caught: every connection of the
// connector shown as outdated.
func (s *StoreSuite) TestARevisionChangingOneSchemesEndpointsOutdatesOnlyThatSchemesConnections() {
	s.seed(acmeKeyEndpoints(1, "https://keys.acme.example/mcp"))
	s.seed(acmeKeyEndpoints(2, "https://keys.acme.example/v2/mcp"))
	code, key := pinnedTo("code", "acme", 1), pinnedTo("key", "acme", 1)
	key.AuthScheme = testKey

	statuses, err := s.store.ConnectorDefinitions.Statuses(s.ctx, "acme-app", []ConnectorConnection{code, key})

	s.Require().NoError(err)
	s.Equal(map[string]DefinitionStatus{"code": {Status: DefinitionCurrent}, "key": {Status: DefinitionOutdated}}, statuses)
}

// A revision that drops oauth2_code makes an oauth2_code connection outdated, as before. A
// test_key connection stays current, since it never used oauth2_code. Defect caught: a
// connection compared without its scheme, which reads both as current.
func (s *StoreSuite) TestARevisionDroppingAConnectionsOwnSchemeOutdatesOnlyThatSchemesConnections() {
	s.seed(acmeManifest)
	s.seed(strings.Replace(strings.Replace(acmeManifest, "revision: 1", "revision: 2", 1),
		"schemes: [oauth2_code, test_key, test_mtls]", "schemes: [test_key, test_mtls]", 1))
	code, key := pinnedTo("code", "acme", 1), pinnedTo("key", "acme", 1)
	key.AuthScheme = testKey

	statuses, err := s.store.ConnectorDefinitions.Statuses(s.ctx, "acme-app", []ConnectorConnection{code, key})

	s.Require().NoError(err)
	s.Equal(map[string]DefinitionStatus{"code": {Status: DefinitionOutdated}, "key": {Status: DefinitionCurrent}}, statuses)
}

// Each connection is compared with its own connector's latest revision, from the revision it
// pins: a revert makes the revision it reverts to current again, and the one between outdated.
func (s *StoreSuite) TestEachConnectionIsComparedFromItsOwnRevisionWithItsOwnConnectorsLatest() {
	s.seed(acmeManifest)
	s.seed(acmeChanged)
	s.seed(acmeReverted)
	for _, raw := range []string{acmeManifest, acmeChanged} {
		other := strings.Replace(raw, "id: acme", "id: other", 1)
		s.Require().NoError(s.store.ConnectorDefinitions.Seed(s.ctx, fstest.MapFS{"other.yaml": {Data: []byte(other)}}))
	}

	statuses, err := s.store.ConnectorDefinitions.Statuses(s.ctx, "acme-app", []ConnectorConnection{
		pinnedTo("acme 1", "acme", 1), pinnedTo("acme 2", "acme", 2), pinnedTo("acme 3", "acme", 3),
		pinnedTo("other 1", "other", 1), pinnedTo("other 2", "other", 2),
	})

	s.Require().NoError(err)
	s.Equal(map[string]DefinitionStatus{
		"acme 1": {Status: DefinitionCurrent}, "acme 2": {Status: DefinitionOutdated}, "acme 3": {Status: DefinitionCurrent},
		"other 1": {Status: DefinitionOutdated}, "other 2": {Status: DefinitionCurrent},
	}, statuses)
}

// A connection pinned to a revision the customer cannot read is outdated, as it was before a
// revision's content was compared: here revision 2 was never stored.
func (s *StoreSuite) TestAConnectionOnARevisionNotStoredIsOutdated() {
	s.seed(acmeManifest)
	s.seed(strings.Replace(acmeManifest, "revision: 1", "revision: 3", 1))

	statuses, err := s.store.ConnectorDefinitions.Statuses(s.ctx, "acme-app", []ConnectorConnection{pinnedTo("two", "acme", 2)})

	s.Require().NoError(err)
	s.Equal(map[string]DefinitionStatus{"two": {Status: DefinitionOutdated}}, statuses)
}

// Custom ids are each customer's own, so another customer's custom_crm at the same revision,
// which asks for another scope, is not what the customer's connection reads.
func (s *StoreSuite) TestAConnectionIsComparedWithItsOwnCustomersRevisionsOnly() {
	s.crm("acme-app")
	_, err := s.store.ConnectorDefinitions.Revise(s.ctx, "acme-app", parsed(s.T(), customCRM+"    read_only_tools: [search]\n"))
	s.Require().NoError(err)
	_, err = s.store.ConnectorDefinitions.Revise(s.ctx, "other-app", parsed(s.T(), customCRM+"scopes:\n  list: [admin]\n"))
	s.Require().NoError(err)

	statuses, err := s.store.ConnectorDefinitions.Statuses(s.ctx, "acme-app", []ConnectorConnection{pinnedTo("one", "custom_crm", 1)})

	s.Require().NoError(err)
	s.Equal(map[string]DefinitionStatus{"one": {Status: DefinitionCurrent}}, statuses)
}

// bigquery.yaml revision 3 takes execute_sql_readonly out of read_only_tools, which only the
// sensitive-connector check reads, from the latest revision. A router that ships it, on a
// database the build before it seeded with revision 2, stores 3 as the latest, keeps 2
// unmarked, moves no other built-in, and leaves a connection pinned to 2 current.
// testdata/bigquery-revision-2.yaml is the file the base, 8e132bd37, shipped; revision 3 is
// testdata/bigquery-revision-4.yaml without the sandbox block revision 4 adds.
func (s *StoreSuite) TestBigQueryRevisionThreeLeavesAConnectionOnRevisionTwoCurrent() {
	two, err := os.ReadFile("testdata/bigquery-revision-2.yaml")
	s.Require().NoError(err)
	four, err := os.ReadFile("testdata/bigquery-revision-4.yaml")
	s.Require().NoError(err)
	before := fstest.MapFS{}
	files, err := fs.ReadDir(providers.FS, ".")
	s.Require().NoError(err)
	for _, file := range files {
		raw, err := fs.ReadFile(providers.FS, file.Name())
		s.Require().NoError(err)
		before[file.Name()] = &fstest.MapFile{Data: raw}
	}
	after := maps.Clone(before)
	before["bigquery.yaml"] = &fstest.MapFile{Data: two}
	threeAndFour, _, found := strings.Cut(string(four), "\nsandbox:\n")
	s.Require().True(found)
	after["bigquery.yaml"] = &fstest.MapFile{Data: []byte(strings.Replace(threeAndFour, "revision: 4\n", "revision: 3\n", 1))}
	s.Require().NoError(s.store.ConnectorDefinitions.Seed(s.ctx, before))
	latest := func() map[string]int {
		revisions := map[string]int{}
		for name := range before {
			definition, err := s.store.ConnectorDefinitions.LatestBuiltin(s.ctx, strings.TrimSuffix(name, ".yaml"))
			s.Require().NoError(err)
			revisions[definition.ID] = definition.Revision
		}
		return revisions
	}
	was := latest()
	s.Require().Equal(2, was["bigquery"])
	pinned := []ConnectorConnection{pinnedTo("bigquery 2", "bigquery", 2)}
	statuses, err := s.store.ConnectorDefinitions.Statuses(s.ctx, "acme-app", pinned)
	s.Require().NoError(err)
	s.Require().Equal(DefinitionCurrent, statuses["bigquery 2"].Status)

	s.Require().NoError(s.store.ConnectorDefinitions.Seed(s.ctx, after))

	now := latest()
	s.Equal(3, now["bigquery"])
	delete(was, "bigquery")
	delete(now, "bigquery")
	s.Equal(was, now)
	third, err := s.store.ConnectorDefinitions.LatestBuiltin(s.ctx, "bigquery")
	s.Require().NoError(err)
	s.NotContains(third.Manifest.ToolSources[0].ReadOnlyTools, "execute_sql_readonly")
	_, broken, err := s.store.ConnectorBrokenRevisions.Get(s.ctx, "bigquery", 2)
	s.Require().NoError(err)
	s.False(broken)
	statuses, err = s.store.ConnectorDefinitions.Statuses(s.ctx, "acme-app", pinned)
	s.Require().NoError(err)
	s.Equal(map[string]DefinitionStatus{"bigquery 2": {Status: DefinitionCurrent}}, statuses)
}

// Revisions 7 and 8 add only catalog text and owners, so a connection pinned to 6 stays current
// until revision 12, whose placeholder kinds are part of what a connection reads. One pinned
// to 3, which has no waba_id input, is outdated before and after.
func (s *StoreSuite) TestWhatsAppRevisionSevenLeavesAConnectionOnRevisionSixCurrent() {
	for _, revision := range []int{3, 6} {
		raw, err := os.ReadFile(fmt.Sprintf("testdata/whatsapp-revision-%d.yaml", revision))
		s.Require().NoError(err)
		s.Require().NoError(s.store.ConnectorDefinitions.Seed(s.ctx, fstest.MapFS{"whatsapp.yaml": {Data: raw}}))
	}
	pinned := []ConnectorConnection{pinnedTo("whatsapp 3", "whatsapp", 3), pinnedTo("whatsapp 6", "whatsapp", 6)}
	want := map[string]DefinitionStatus{"whatsapp 3": {Status: DefinitionOutdated}, "whatsapp 6": {Status: DefinitionCurrent}}
	statuses, err := s.store.ConnectorDefinitions.Statuses(s.ctx, "acme-app", pinned)
	s.Require().NoError(err)
	s.Require().Equal(want, statuses)
	seven, err := fs.ReadFile(providers.FS, "whatsapp.yaml")
	s.Require().NoError(err)

	s.Require().NoError(s.store.ConnectorDefinitions.Seed(s.ctx, fstest.MapFS{"whatsapp.yaml": {Data: seven}}))

	latest, err := s.store.ConnectorDefinitions.LatestBuiltin(s.ctx, "whatsapp")
	s.Require().NoError(err)
	s.Equal(12, latest.Revision)
	s.Equal("Phone number ID", latest.Manifest.Inputs[0].Label)
	statuses, err = s.store.ConnectorDefinitions.Statuses(s.ctx, "acme-app", pinned)
	s.Require().NoError(err)
	s.Equal(map[string]DefinitionStatus{"whatsapp 3": {Status: DefinitionOutdated}, "whatsapp 6": {Status: DefinitionOutdated}}, statuses)
}

// slack.yaml revision 11 adds only the provider app's text to revision 10, so a connection on 10
// stays current. One on 8, whose tools differ, is outdated before and after.
func (s *StoreSuite) TestSlackRevisionElevenLeavesAConnectionOnRevisionTenCurrent() {
	s.seedSlackRevisions(8, 10)
	pinned := []ConnectorConnection{pinnedTo("slack 8", "slack", 8), pinnedTo("slack 10", "slack", 10)}
	want := map[string]DefinitionStatus{"slack 8": {Status: DefinitionOutdated}, "slack 10": {Status: DefinitionCurrent}}
	statuses, err := s.store.ConnectorDefinitions.Statuses(s.ctx, "acme-app", pinned)
	s.Require().NoError(err)
	s.Require().Equal(want, statuses)

	s.seedSlackRevisions(11)

	latest, err := s.store.ConnectorDefinitions.LatestBuiltin(s.ctx, "slack")
	s.Require().NoError(err)
	s.Equal(11, latest.Revision)
	s.Equal("Slack App ID", latest.Manifest.ProviderApp.IDLabel)
	statuses, err = s.store.ConnectorDefinitions.Statuses(s.ctx, "acme-app", pinned)
	s.Require().NoError(err)
	s.Equal(want, statuses)
}

// slack.yaml revision 12 adds only owners to revision 11, which a connection does not read, so
// connections on 10 and 11 stay current. Defect caught: every slack connection shown as outdated.
func (s *StoreSuite) TestSlackRevisionTwelveLeavesConnectionsOnRevisionsTenAndElevenCurrent() {
	s.seedSlackRevisions(8, 10, 11)
	pinned := []ConnectorConnection{pinnedTo("slack 8", "slack", 8), pinnedTo("slack 10", "slack", 10), pinnedTo("slack 11", "slack", 11)}
	want := map[string]DefinitionStatus{
		"slack 8":  {Status: DefinitionOutdated},
		"slack 10": {Status: DefinitionCurrent},
		"slack 11": {Status: DefinitionCurrent},
	}
	statuses, err := s.store.ConnectorDefinitions.Statuses(s.ctx, "acme-app", pinned)
	s.Require().NoError(err)
	s.Require().Equal(want, statuses)

	s.seedSlackRevisions(12)

	latest, err := s.store.ConnectorDefinitions.LatestBuiltin(s.ctx, "slack")
	s.Require().NoError(err)
	s.Equal(12, latest.Revision)
	s.Equal([]string{"user"}, latest.Manifest.Owners)
	s.Equal("Slack App ID", latest.Manifest.ProviderApp.IDLabel)
	statuses, err = s.store.ConnectorDefinitions.Statuses(s.ctx, "acme-app", pinned)
	s.Require().NoError(err)
	s.Equal(want, statuses)
}

// slack.yaml revision 13 only marks slack sensitive, which a connection does not read, so
// connections on 10 to 12 stay current and no one has to log in again.
func (s *StoreSuite) TestSlackRevisionThirteenLeavesConnectionsOnRevisionsTenToTwelveCurrent() {
	s.seedSlackRevisions(8, 10, 11, 12)
	pinned := []ConnectorConnection{
		pinnedTo("slack 8", "slack", 8), pinnedTo("slack 10", "slack", 10),
		pinnedTo("slack 11", "slack", 11), pinnedTo("slack 12", "slack", 12),
	}
	want := map[string]DefinitionStatus{
		"slack 8":  {Status: DefinitionOutdated},
		"slack 10": {Status: DefinitionCurrent},
		"slack 11": {Status: DefinitionCurrent},
		"slack 12": {Status: DefinitionCurrent},
	}
	statuses, err := s.store.ConnectorDefinitions.Statuses(s.ctx, "acme-app", pinned)
	s.Require().NoError(err)
	s.Require().Equal(want, statuses)

	s.seedSlackRevisions(13)

	latest, err := s.store.ConnectorDefinitions.LatestBuiltin(s.ctx, "slack")
	s.Require().NoError(err)
	s.Equal(13, latest.Revision)
	s.True(latest.Manifest.Sensitive)
	statuses, err = s.store.ConnectorDefinitions.Statuses(s.ctx, "acme-app", pinned)
	s.Require().NoError(err)
	s.Equal(want, statuses)
}

// slack.yaml revision 14 marks 5 to 7 broken, so a connection on 7 shows as broken
// with the reason, a connection on 8 stays outdated, and connections on 10 to 13 stay current.
// Defects caught: the marks not stored, or a revision from 8 on marked too.
func (s *StoreSuite) TestSlackRevisionFourteenMarksAConnectionOnRevisionSevenBroken() {
	seven, err := os.ReadFile("testdata/slack-revision-7.yaml")
	s.Require().NoError(err)
	s.Require().NoError(s.store.ConnectorDefinitions.Seed(s.ctx, fstest.MapFS{"slack.yaml": {Data: seven}}))
	s.seedSlackRevisions(8, 10, 11, 12, 13)
	pinned := []ConnectorConnection{
		pinnedTo("slack 7", "slack", 7), pinnedTo("slack 8", "slack", 8),
		pinnedTo("slack 10", "slack", 10), pinnedTo("slack 11", "slack", 11),
		pinnedTo("slack 12", "slack", 12), pinnedTo("slack 13", "slack", 13),
	}
	want := map[string]DefinitionStatus{
		"slack 7":  {Status: DefinitionOutdated},
		"slack 8":  {Status: DefinitionOutdated},
		"slack 10": {Status: DefinitionCurrent},
		"slack 11": {Status: DefinitionCurrent},
		"slack 12": {Status: DefinitionCurrent},
		"slack 13": {Status: DefinitionCurrent},
	}
	statuses, err := s.store.ConnectorDefinitions.Statuses(s.ctx, "acme-app", pinned)
	s.Require().NoError(err)
	s.Require().Equal(want, statuses)

	s.seedSlackRevisions(14)

	latest, err := s.store.ConnectorDefinitions.LatestBuiltin(s.ctx, "slack")
	s.Require().NoError(err)
	s.Equal(14, latest.Revision)
	want["slack 7"] = DefinitionStatus{Status: DefinitionBroken, Reason: streamsSlackAppReason}
	statuses, err = s.store.ConnectorDefinitions.Statuses(s.ctx, "acme-app", pinned)
	s.Require().NoError(err)
	s.Equal(want, statuses)
}

// slack.yaml revision 15 turns on revoke_on_delete and revoke_token: access without marking
// revisions 10 to 14 broken, so those connections become outdated and stay readable.
func (s *StoreSuite) TestSlackRevisionFifteenMarksRevisionsTenToFourteenOutdatedAndUnbroken() {
	seven, err := os.ReadFile("testdata/slack-revision-7.yaml")
	s.Require().NoError(err)
	s.Require().NoError(s.store.ConnectorDefinitions.Seed(s.ctx, fstest.MapFS{"slack.yaml": {Data: seven}}))
	s.seedSlackRevisions(8, 10, 11, 12, 13, 14)
	pinned := []ConnectorConnection{
		pinnedTo("slack 7", "slack", 7), pinnedTo("slack 8", "slack", 8),
		pinnedTo("slack 10", "slack", 10), pinnedTo("slack 11", "slack", 11),
		pinnedTo("slack 12", "slack", 12), pinnedTo("slack 13", "slack", 13),
		pinnedTo("slack 14", "slack", 14),
	}

	s.seedSlackRevisions(15)

	latest, err := s.store.ConnectorDefinitions.LatestBuiltin(s.ctx, "slack")
	s.Require().NoError(err)
	s.Equal(15, latest.Revision)
	s.True(latest.Manifest.RevokeOnDelete)
	s.Equal(core.RevokeTokenAccess, latest.Manifest.RevokeToken)
	statuses, err := s.store.ConnectorDefinitions.Statuses(s.ctx, "acme-app", pinned)
	s.Require().NoError(err)
	s.Equal(map[string]DefinitionStatus{
		"slack 7":  {Status: DefinitionBroken, Reason: streamsSlackAppReason},
		"slack 8":  {Status: DefinitionOutdated},
		"slack 10": {Status: DefinitionOutdated},
		"slack 11": {Status: DefinitionOutdated},
		"slack 12": {Status: DefinitionOutdated},
		"slack 13": {Status: DefinitionOutdated},
		"slack 14": {Status: DefinitionOutdated},
	}, statuses)
	fourteen, err := s.store.ConnectorDefinitions.Get(s.ctx, "acme-app", "slack", 14)
	s.Require().NoError(err)
	s.False(fourteen.Manifest.RevokeOnDelete)
	s.Empty(fourteen.Manifest.RevokeToken)
}

// slack.yaml revision 16 gives ten more tools their scopes without marking a revision
// broken, so a connection on 15 becomes outdated and keeps reading the tool rules of 15 until its
// next consent. Defects caught: a revision marked broken, or revision 15 stored with the new rules.
func (s *StoreSuite) TestSlackRevisionSixteenMarksRevisionsTenToFifteenOutdatedAndUnbroken() {
	seven, err := os.ReadFile("testdata/slack-revision-7.yaml")
	s.Require().NoError(err)
	s.Require().NoError(s.store.ConnectorDefinitions.Seed(s.ctx, fstest.MapFS{"slack.yaml": {Data: seven}}))
	s.seedSlackRevisions(8, 10, 11, 12, 13, 14, 15)
	pinned := []ConnectorConnection{pinnedTo("slack 7", "slack", 7), pinnedTo("slack 8", "slack", 8)}
	want := map[string]DefinitionStatus{
		"slack 7": {Status: DefinitionBroken, Reason: streamsSlackAppReason},
		"slack 8": {Status: DefinitionOutdated},
	}
	for revision := 10; revision <= 15; revision++ {
		name := fmt.Sprintf("slack %d", revision)
		pinned = append(pinned, pinnedTo(name, "slack", revision))
		want[name] = DefinitionStatus{Status: DefinitionOutdated}
	}
	want["slack 15"] = DefinitionStatus{Status: DefinitionCurrent}
	statuses, err := s.store.ConnectorDefinitions.Statuses(s.ctx, "acme-app", pinned)
	s.Require().NoError(err)
	s.Require().Equal(want, statuses)

	s.seedSlackRevisions(16)

	latest, err := s.store.ConnectorDefinitions.LatestBuiltin(s.ctx, "slack")
	s.Require().NoError(err)
	s.Equal(16, latest.Revision)
	want["slack 15"] = DefinitionStatus{Status: DefinitionOutdated}
	statuses, err = s.store.ConnectorDefinitions.Statuses(s.ctx, "acme-app", pinned)
	s.Require().NoError(err)
	s.Equal(want, statuses)
	fifteen, err := s.store.ConnectorDefinitions.Get(s.ctx, "acme-app", "slack", 15)
	s.Require().NoError(err)
	s.Nil(core.MCPSource(fifteen.Manifest.ToolSources).UnaskedScopes(core.ScopePolicy{}, "slack_add_reaction"))
	s.Equal([]string{"reactions:write"}, core.MCPSource(latest.Manifest.ToolSources).UnaskedScopes(core.ScopePolicy{}, "slack_add_reaction"))
}

// slack.yaml revision 17 only masks user_id for the approved digests, which a session and a
// validate read from the latest revision, so a connection on 16 stays current. Defect caught:
// masked_captures read as a change to what a connection reads.
func (s *StoreSuite) TestSlackRevisionSeventeenLeavesAConnectionOnSixteenCurrent() {
	seven, err := os.ReadFile("testdata/slack-revision-7.yaml")
	s.Require().NoError(err)
	s.Require().NoError(s.store.ConnectorDefinitions.Seed(s.ctx, fstest.MapFS{"slack.yaml": {Data: seven}}))
	s.seedSlackRevisions(8, 10, 11, 12, 13, 14, 15, 16)
	pinned := []ConnectorConnection{pinnedTo("slack 15", "slack", 15), pinnedTo("slack 16", "slack", 16)}
	statuses, err := s.store.ConnectorDefinitions.Statuses(s.ctx, "acme-app", pinned)
	s.Require().NoError(err)
	s.Require().Equal(DefinitionStatus{Status: DefinitionCurrent}, statuses["slack 16"])

	s.seedSlackRevisions(17)

	latest, err := s.store.ConnectorDefinitions.LatestBuiltin(s.ctx, "slack")
	s.Require().NoError(err)
	s.Equal(17, latest.Revision)
	s.Equal([]string{"user_id"}, core.MCPSource(latest.Manifest.ToolSources).MaskedCaptures)
	statuses, err = s.store.ConnectorDefinitions.Statuses(s.ctx, "acme-app", pinned)
	s.Require().NoError(err)
	s.Equal(map[string]DefinitionStatus{"slack 15": {Status: DefinitionOutdated}, "slack 16": {Status: DefinitionCurrent}}, statuses)
	sixteen, err := s.store.ConnectorDefinitions.Get(s.ctx, "acme-app", "slack", 16)
	s.Require().NoError(err)
	s.Empty(core.MCPSource(sixteen.Manifest.ToolSources).MaskedCaptures)
}

// The shipped slack.yaml (revision 18) only rewords the provider app's ID description, which only
// the catalog shows, so a connection on 17 stays current. Defect caught: revision 18 stored as a
// change to what a connection reads.
func (s *StoreSuite) TestSlackRevisionEighteenLeavesAConnectionOnSeventeenCurrent() {
	seven, err := os.ReadFile("testdata/slack-revision-7.yaml")
	s.Require().NoError(err)
	s.Require().NoError(s.store.ConnectorDefinitions.Seed(s.ctx, fstest.MapFS{"slack.yaml": {Data: seven}}))
	s.seedSlackRevisions(8, 10, 11, 12, 13, 14, 15, 16, 17)
	pinned := []ConnectorConnection{pinnedTo("slack 17", "slack", 17)}
	shipped, err := fs.ReadFile(providers.FS, "slack.yaml")
	s.Require().NoError(err)

	s.Require().NoError(s.store.ConnectorDefinitions.Seed(s.ctx, fstest.MapFS{"slack.yaml": {Data: shipped}}))

	latest, err := s.store.ConnectorDefinitions.LatestBuiltin(s.ctx, "slack")
	s.Require().NoError(err)
	s.Equal(18, latest.Revision)
	statuses, err := s.store.ConnectorDefinitions.Statuses(s.ctx, "acme-app", pinned)
	s.Require().NoError(err)
	s.Equal(map[string]DefinitionStatus{"slack 17": {Status: DefinitionCurrent}}, statuses)
}

// seedSlackRevisions seeds slack.yaml at each revision from its stored copy in testdata.
func (s *StoreSuite) seedSlackRevisions(revisions ...int) {
	for _, revision := range revisions {
		file := fmt.Sprintf("testdata/slack-revision-%d.json", revision)
		raw, err := os.ReadFile(file)
		s.Require().NoError(err)
		s.Require().NoError(s.store.ConnectorDefinitions.Seed(s.ctx, fstest.MapFS{"slack.yaml": {Data: raw}}), file)
	}
}

func (s *StoreSuite) TestSeedingAnEmptyTableStoresEachShippedBuiltInAtTheRevisionItNames() {
	s.Require().NoError(s.store.ConnectorDefinitions.Seed(s.ctx, providers.FS))
	s.Require().NoError(s.store.ConnectorDefinitions.Seed(s.ctx, internaltest.FS))
	public, err := builtinManifests(providers.FS)
	s.Require().NoError(err)
	internal, err := builtinManifests(internaltest.FS)
	s.Require().NoError(err)
	shipped := slices.Concat(public, internal)
	slices.SortFunc(shipped, func(a, b core.Manifest) int { return strings.Compare(a.ID, b.ID) })
	on := true
	flagged := s.appWith(AppSettings{InternalConnectors: &on})

	// acme has no app row, so it sees no internal built-in (visibleTo).
	noRow, err := s.store.ConnectorDefinitions.Select(s.ctx, "acme", ConnectorDefinitionFilter{})
	s.Require().NoError(err)
	s.Require().Len(noRow, 23)
	s.Equal(manifestIDs(public), definitionIDs(noRow))

	// An app with the flag lists every shipped built-in, the internal one included.
	listed, err := s.store.ConnectorDefinitions.Select(s.ctx, flagged, ConnectorDefinitionFilter{})
	s.Require().NoError(err)
	s.Require().Len(listed, 24)
	s.Equal(manifestIDs(shipped), definitionIDs(listed))
	for i := range shipped {
		s.Equal(BuiltinCustomer, listed[i].CustomerID)
		s.Equal(shipped[i].Revision, listed[i].Revision, "stored at the revision its file names")
		s.Equal(shipped[i].Revision, listed[i].Manifest.Revision, "the stored manifest names the revision it is stored as")
		s.Equal(listed[i].Manifest.Name, listed[i].Name)
		s.NotEmpty(listed[i].Category, listed[i].ID)
		s.NotEmpty(listed[i].Description, listed[i].ID)
	}
}

func manifestIDs(manifests []core.Manifest) []string {
	ids := make([]string, len(manifests))
	for i, m := range manifests {
		ids[i] = m.ID
	}
	return ids
}

func (s *StoreSuite) TestSeedingAnUnchangedManifestAddsNoRevision() {
	s.seed(acmeManifest)
	s.seed(acmeManifest)
	s.seed(acmeReformatted)

	stored := s.revisions("acme")
	s.Require().Len(stored, 1, "neither a restart nor a reformatted file is a change")
	s.Equal(1, stored[0].Revision)
}

func (s *StoreSuite) TestAChangedManifestAtANewRevisionIsTheLatestAndTheLastOneStays() {
	s.seed(acmeManifest)
	s.seed(acmeChanged)

	latest, err := s.store.ConnectorDefinitions.Latest(s.ctx, "anyone", "acme")
	s.Require().NoError(err)
	s.Equal(2, latest.Revision)
	s.Equal(2, latest.Manifest.Revision)
	s.Equal([]string{"read"}, latest.Manifest.Scopes.List)

	first, err := s.store.ConnectorDefinitions.Get(s.ctx, "anyone", "acme", 1)
	s.Require().NoError(err)
	s.Equal([]string{"read", "write"}, first.Manifest.Scopes.List, "a connection pinned to revision 1 still reads what it was made from")
}

func (s *StoreSuite) TestTwoBuildsSeedingTheirOwnFilesDoNotFlipTheLatest() {
	// A rolling deploy, a rollback, or a branch build sharing staging's database with an
	// accelerate build: each build restarts with its own file, in any order.
	s.seed(acmeManifest)
	s.seed(acmeChanged)
	s.seed(acmeManifest)
	s.seed(acmeChanged)
	s.seed(acmeManifest)

	stored := s.revisions("acme")
	s.Require().Len(stored, 2, "each build finds its own revision stored")
	latest, err := s.store.ConnectorDefinitions.Latest(s.ctx, "anyone", "acme")
	s.Require().NoError(err)
	s.Equal(2, latest.Revision, "an older build starting last does not make its manifest latest")
	s.Equal([]string{"read"}, latest.Manifest.Scopes.List)
}

func (s *StoreSuite) TestAnOlderBuildStartingAfterANewerOneLeavesTheNewerLatest() {
	// A fresh database where the new build's pods start first.
	s.seed(acmeChanged)
	s.seed(acmeManifest)

	latest, err := s.store.ConnectorDefinitions.Latest(s.ctx, "anyone", "acme")
	s.Require().NoError(err)
	s.Equal(2, latest.Revision)
	first, err := s.store.ConnectorDefinitions.Get(s.ctx, "anyone", "acme", 1)
	s.Require().NoError(err, "the older build's revision is stored for the connections it makes")
	s.Equal([]string{"read", "write"}, first.Manifest.Scopes.List)
}

func (s *StoreSuite) TestAnEditWithoutANewRevisionIsRefused() {
	s.seed(acmeManifest)

	err := s.store.ConnectorDefinitions.Seed(s.ctx, fstest.MapFS{"acme.yaml": {Data: []byte(acmeEditedInPlace)}})

	s.ErrorContains(err, "acme.yaml says revision 1, which is already stored with other content")
	stored := s.revisions("acme")
	s.Require().Len(stored, 1)
	s.Equal([]string{"read", "write"}, stored[0].Manifest.Scopes.List, "a connection pinned to revision 1 keeps reading what it was made from")
}

func (s *StoreSuite) TestRevertingAManifestIsANewRevision() {
	s.seed(acmeManifest)
	s.seed(acmeChanged)
	s.seed(acmeReverted)

	latest, err := s.store.ConnectorDefinitions.Latest(s.ctx, "anyone", "acme")
	s.Require().NoError(err)
	s.Equal(3, latest.Revision)
	s.Equal([]string{"read", "write"}, latest.Manifest.Scopes.List)
	s.Len(s.revisions("acme"), 3)
}

func (s *StoreSuite) TestTwoRoutersSeedingAChangeAtOnceStoreOneRevision() {
	s.seed(acmeManifest)

	// Each router has a pool of its own, connected before they all start at once, so the
	// seeders overlap rather than queue behind each other's dial.
	const routers = 8
	stores := make([]*Store, routers)
	for i := range stores {
		router, err := s.openRouter()
		s.Require().NoError(err)
		s.T().Cleanup(func() { router.Close() })
		s.Require().NoError(router.Ping(s.ctx))
		stores[i] = router
	}
	errs := make([]error, routers)
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i, router := range stores {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			errs[i] = router.ConnectorDefinitions.Seed(s.ctx, fstest.MapFS{"acme.yaml": {Data: []byte(acmeChanged)}})
		}()
	}
	close(start)
	wg.Wait()

	for _, err := range errs {
		s.NoError(err, "a router that loses the race waits and finds the change already stored")
	}
	stored := s.revisions("acme")
	s.Require().Len(stored, 2)
	s.Equal(2, stored[1].Revision)
}

func (s *StoreSuite) TestAnInvalidBuiltInStoresNoneOfTheBuiltIns() {
	broken := strings.Replace(acmeManifest, "id: acme", "id: broken", 1)
	broken = strings.Replace(broken, "schemes: [oauth2_code, test_key, test_mtls]", "schemes: []", 1)

	err := s.store.ConnectorDefinitions.Seed(s.ctx, fstest.MapFS{
		"acme.yaml":   {Data: []byte(acmeManifest)},
		"broken.yaml": {Data: []byte(broken)},
	})

	s.ErrorContains(err, "broken.yaml")
	s.ErrorContains(err, "schemes: is empty")
	s.Empty(s.revisions("acme"), "a valid file beside an invalid one is not stored either")
}

func (s *StoreSuite) TestACustomDefinitionIdStartsWithTheCustomPrefix() {
	_, err := s.store.ConnectorDefinitions.Revise(s.ctx, "acme", parsed(s.T(), acmeManifest))

	var invalid *ValidationError
	s.Require().ErrorAs(err, &invalid)
	s.Equal("id", invalid.Field)
	s.Empty(s.revisions("acme"), "nothing was stored")
}

func (s *StoreSuite) TestACustomDefinitionCannotShadowABuiltIn() {
	s.Require().NoError(s.store.ConnectorDefinitions.Seed(s.ctx, providers.FS))
	shadow := parsed(s.T(), strings.Replace(acmeManifest, "id: acme", "id: slack", 1))

	_, err := s.store.ConnectorDefinitions.Revise(s.ctx, "acme", shadow)
	s.Error(err)

	latest, err := s.store.ConnectorDefinitions.Latest(s.ctx, "acme", "slack")
	s.Require().NoError(err)
	s.Equal(BuiltinCustomer, latest.CustomerID, "slack is still the built-in for this customer")
	s.Equal("Slack", latest.Name)
}

func (s *StoreSuite) TestNoCustomerCanCreateABuiltIn() {
	custom := parsed(s.T(), strings.Replace(acmeManifest, "id: acme", "id: custom_crm", 1))

	_, err := s.store.ConnectorDefinitions.Revise(s.ctx, BuiltinCustomer, custom)

	s.ErrorContains(err, "customer id is required")
}

func (s *StoreSuite) TestCreatingACustomDefinitionAgainIsTheNextRevisionOnlyWhenItChanged() {
	custom := strings.Replace(acmeManifest, "id: acme", "id: custom_crm", 1)

	created, err := s.store.ConnectorDefinitions.Revise(s.ctx, "acme", parsed(s.T(), custom))
	s.Require().NoError(err)
	s.Equal(1, created.Revision)
	s.Equal("acme", created.CustomerID)

	again, err := s.store.ConnectorDefinitions.Revise(s.ctx, "acme", parsed(s.T(), custom))
	s.Require().NoError(err)
	s.Equal(1, again.Revision, "the same manifest again is the revision already stored")

	changed, err := s.store.ConnectorDefinitions.Revise(s.ctx, "acme",
		parsed(s.T(), strings.Replace(acmeChanged, "id: acme", "id: custom_crm", 1)))

	s.Require().NoError(err)
	s.Equal(2, changed.Revision)
}

// AI-3663: a sync's hash is recorded on the revision it stores, or on the latest when that
// already says the same, and a write that is no sync leaves the latest with none.
func (s *StoreSuite) TestASyncedDefinitionCarriesItsHashUntilAWriteThatIsNoSync() {
	custom := parsed(s.T(), strings.Replace(acmeManifest, "id: acme", "id: custom_crm", 1))
	changed := parsed(s.T(), strings.Replace(acmeChanged, "id: acme", "id: custom_crm", 1))

	synced, err := s.store.ConnectorDefinitions.ReviseSynced(s.ctx, "acme", custom, "hash-one", false, KeptRevision{})
	s.Require().NoError(err)
	s.Equal(1, synced.Revision)
	s.Equal("hash-one", synced.SyncHash)
	s.Equal("hash-one", s.latestCustom("custom_crm").SyncHash, "the hash is stored, not only answered")

	before := s.definitionVersion("custom_crm", 1)
	again, err := s.store.ConnectorDefinitions.ReviseSynced(s.ctx, "acme", custom, "hash-one", false, KeptRevision{})
	s.Require().NoError(err)
	s.Equal(1, again.Revision)
	s.Equal("hash-one", again.SyncHash)
	s.Equal(before, s.definitionVersion("custom_crm", 1), "the same file synced again writes nothing")

	rehashed, err := s.store.ConnectorDefinitions.ReviseSynced(s.ctx, "acme", custom, "hash-two", false, KeptRevision{})
	s.Require().NoError(err)
	s.Equal(1, rehashed.Revision, "the same manifest under another hash is no new revision")
	s.Equal("hash-two", s.latestCustom("custom_crm").SyncHash)

	edited, err := s.store.ConnectorDefinitions.Revise(s.ctx, "acme", custom)
	s.Require().NoError(err)
	s.Equal(1, edited.Revision)
	s.Empty(edited.SyncHash)
	s.Empty(s.latestCustom("custom_crm").SyncHash, "a write that is no sync clears the hash")

	next, err := s.store.ConnectorDefinitions.ReviseSynced(s.ctx, "acme", changed, "hash-three", false, KeptRevision{})
	s.Require().NoError(err)
	s.Equal(2, next.Revision)
	s.Equal("hash-three", s.latestCustom("custom_crm").SyncHash, "a new revision carries the sync's hash")

	unsynced, err := s.store.ConnectorDefinitions.Revise(s.ctx, "acme", custom)
	s.Require().NoError(err)
	s.Equal(3, unsynced.Revision)
	s.Empty(s.latestCustom("custom_crm").SyncHash, "a new revision no sync wrote carries none")
	first, err := s.store.ConnectorDefinitions.Get(s.ctx, "acme", "custom_crm", 1)
	s.Require().NoError(err)
	s.Empty(first.SyncHash, "an older revision keeps what it had")
}

// latestCustom is acme's latest revision of its own definition id, read from the table.
func (s *StoreSuite) latestCustom(id string) ConnectorDefinition {
	definition, err := s.store.ConnectorDefinitions.Latest(s.ctx, "acme", id)
	s.Require().NoError(err)
	return definition
}

// definitionVersion is the xmin of one of acme's revisions, which changes with every write to it.
func (s *StoreSuite) definitionVersion(id string, revision int) string {
	var xmin string
	s.Require().NoError(s.store.global.QueryRowContext(s.ctx,
		"SELECT xmin::text FROM connector_definitions WHERE customer_id = ? AND id = ? AND revision = ?",
		"acme", id, revision).Scan(&xmin))
	return xmin
}

func (s *StoreSuite) TestACustomDefinitionIsOnlyItsOwnCustomers() {
	s.Require().NoError(s.store.ConnectorDefinitions.Seed(s.ctx, providers.FS))
	_, err := s.store.ConnectorDefinitions.Revise(s.ctx, "acme",
		parsed(s.T(), strings.Replace(acmeManifest, "id: acme", "id: custom_crm", 1)))

	s.Require().NoError(err)

	_, err = s.store.ConnectorDefinitions.Get(s.ctx, "globex", "custom_crm", 1)
	s.True(errors.Is(err, ErrNoConnectorDefinition), "fetched by id and revision: %v", err)
	_, err = s.store.ConnectorDefinitions.Latest(s.ctx, "globex", "custom_crm")
	s.True(errors.Is(err, ErrNoConnectorDefinition), "fetched as the latest: %v", err)

	theirs, err := s.store.ConnectorDefinitions.Select(s.ctx, "globex", ConnectorDefinitionFilter{})
	s.Require().NoError(err)
	s.Equal([]string{"bigquery", "calcom", "calendly", "github", "gmail", "gong", "google_calendar", "google_docs", "google_drive", "hubspot", "instacart", "linear", "linear_app", "linq", "metabase", "notion", "salesforce", "sentry", "shopify", "slack", "slack_bot", "telnyx", "whatsapp"}, definitionIDs(theirs), "another customer sees the built-ins alone")

	ours, err := s.store.ConnectorDefinitions.Select(s.ctx, "acme", ConnectorDefinitionFilter{})
	s.Require().NoError(err)
	s.Equal([]string{"bigquery", "calcom", "calendly", "github", "gmail", "gong", "google_calendar", "google_docs", "google_drive", "hubspot", "instacart", "linear", "linear_app", "linq", "metabase", "notion", "salesforce", "sentry", "shopify", "slack", "slack_bot", "telnyx", "whatsapp", "custom_crm"}, definitionIDs(ours), "built-ins first, then the customer's own")
}

func (s *StoreSuite) TestAnUnknownRevisionIsNoDefinition() {
	s.seed(acmeManifest)

	_, err := s.store.ConnectorDefinitions.Get(s.ctx, "acme", "acme", 2)

	s.True(errors.Is(err, ErrNoConnectorDefinition), "got %v", err)
}

func definitionIDs(definitions []ConnectorDefinition) []string {
	ids := make([]string, 0, len(definitions))
	for _, definition := range definitions {
		ids = append(ids, definition.ID)
	}
	return ids
}

// streamsSlackAppReason is why slack revision 14 marks revisions 5 to 7 broken.
const streamsSlackAppReason = "logged in through Stream's own Slack app, which installs only in Stream's Slack workspace"

// customCRM is a custom definition that takes the customer's own OAuth client and the
// test_key scheme testSchemes registers.
const customCRM = `
id: custom_crm
revision: 1
name: CRM
endpoints:
  mcp: https://mcp.crm.example/mcp
schemes: [oauth2_code, test_key]
client:
  registration: [customer]
tool_sources:
  - kind: mcp
    endpoint: mcp
`

// crm stores custom_crm as the customer's own and returns its id.
func (s *StoreSuite) crm(customerID string) string {
	_, err := s.store.ConnectorDefinitions.Revise(s.ctx, customerID, parsed(s.T(), customCRM))
	s.Require().NoError(err)
	return "custom_crm"
}

// crmConnection is an app-owned connection of the customer's to custom_crm.
func (s *StoreSuite) crmConnection(customerID string) ConnectorConnection {
	return s.crmConnectionAt(customerID, 1)
}

// crmConnectionAt is crmConnection made from revision.
func (s *StoreSuite) crmConnectionAt(customerID string, revision int) ConnectorConnection {
	connection := &ConnectorConnection{CustomerID: customerID, ConnectorID: "custom_crm", DefinitionRevision: revision,
		OwnerType: OwnerApp, AuthScheme: testKey}
	s.Require().NoError(s.store.ConnectorConnections.Insert(s.ctx, testSchemes, connection))
	return *connection
}

// crmBinding is a binding of custom_crm under alias, fixed to connectionID or, when it is
// empty, chosen per session.
func crmBinding(alias, connectionID string) ConnectorBinding {
	binding := ConnectorBinding{Name: alias, ConnectorID: "custom_crm", Connection: ConnectionBinding{Type: "session"}, Tools: []ToolGrant{}}
	if connectionID != "" {
		binding.Connection = ConnectionBinding{Type: "fixed", ConnectionID: connectionID}
	}
	return binding
}

// secretsOf counts the customer's rows naming the connector in each table that holds a sealed
// secret for it.
func (s *StoreSuite) secretsOf(customerID, connectorID string) map[string]int {
	counts := map[string]int{}
	for _, table := range []string{"connector_oauth_clients", "connector_config_tokens", "connector_event_destinations"} {
		var count int
		s.Require().NoError(s.store.GlobalDB().QueryRowContext(s.ctx,
			"SELECT count(*) FROM "+table+" WHERE customer_id = ? AND connector_id = ?", customerID, connectorID).Scan(&count))
		counts[table] = count
	}
	return counts
}

func (s *StoreSuite) TestAnUnusedCustomDefinitionGoesWithEveryRevisionAndMayBeMadeAgain() {
	id := s.crm("acme-app")
	_, err := s.store.ConnectorDefinitions.Revise(s.ctx, "acme-app",
		parsed(s.T(), strings.Replace(customCRM, "name: CRM", "name: Our CRM", 1)))

	s.Require().NoError(err)

	deleted, err := s.store.ConnectorDefinitions.Delete(s.ctx, "acme-app", id, false)

	s.Require().NoError(err)
	s.Empty(deleted.Connections)
	for _, revision := range []int{1, 2} {
		_, err = s.store.ConnectorDefinitions.Get(s.ctx, "acme-app", id, revision)
		s.ErrorIs(err, ErrNoConnectorDefinition, "revision %d", revision)
	}
	again, err := s.store.ConnectorDefinitions.Revise(s.ctx, "acme-app", parsed(s.T(), customCRM))
	s.Require().NoError(err)
	s.Equal(1, again.Revision, "a new connector, numbered from the start")
}

func (s *StoreSuite) TestABuiltInOrAnotherCustomersDefinitionIsNotDeleted() {
	s.seed(acmeManifest)
	s.crm("other-app")

	_, builtin := s.store.ConnectorDefinitions.Delete(s.ctx, "acme-app", "acme", true)
	_, others := s.store.ConnectorDefinitions.Delete(s.ctx, "acme-app", "custom_crm", true)

	s.ErrorIs(builtin, ErrNoConnectorDefinition)
	s.ErrorIs(others, ErrNoConnectorDefinition)
	s.Len(s.revisions("acme"), 1)
	_, err := s.store.ConnectorDefinitions.Latest(s.ctx, "other-app", "custom_crm")
	s.NoError(err, "the other customer's is still there")
}

func (s *StoreSuite) TestAnUnforcedDeleteOfAUsedDefinitionNamesItsUsersAndChangesNothing() {
	id := s.crm("acme-app")
	connection := s.crmConnection("acme-app")
	user := s.crmConnection("acme-app")
	_, err := s.store.GlobalDB().ExecContext(s.ctx, "UPDATE connector_connections SET owner_type = 'user', owner_id = 'u1' WHERE id = ?", user.ID)
	s.Require().NoError(err)
	config := s.boundConfig("acme-app", crmBinding("inbox", ""), crmBinding("crm", connection.ID))

	deleted, err := s.store.ConnectorDefinitions.Delete(s.ctx, "acme-app", id, false)

	s.ErrorIs(err, ErrConnectorDefinitionInUse)
	s.Equal([]string{connection.ID, user.ID}, deleted.Uses.Connections, "the oldest first")
	s.Equal([]ConnectorBindingUse{
		{ConfigID: config.ID, ConfigName: config.Name, Binding: "crm"},
		{ConfigID: config.ID, ConfigName: config.Name, Binding: "inbox"},
	}, deleted.Uses.Bindings)
	s.Empty(deleted.Connections)
	_, err = s.store.ConnectorDefinitions.Latest(s.ctx, "acme-app", id)
	s.NoError(err)
	_, err = s.store.ConnectorConnections.Get(s.ctx, "acme-app", connection.ID)
	s.NoError(err)
}

func (s *StoreSuite) TestADeleteOfOneAppsConnectorLeavesAnotherAppsOfTheSameIdAlone() {
	id := s.crm("acme-app")
	s.crm("other-app")
	theirs := s.crmConnection("other-app")
	their := s.boundConfig("other-app", crmBinding("inbox", ""))

	unforced, err := s.store.ConnectorDefinitions.Delete(s.ctx, "acme-app", id, false)
	s.Require().NoError(err, "the other app's uses do not block it")
	s.Empty(unforced.Uses.Connections)
	s.Empty(unforced.Uses.Bindings)
	s.crm("acme-app")
	mine := s.crmConnection("acme-app")
	forced, err := s.store.ConnectorDefinitions.Delete(s.ctx, "acme-app", id, true)

	s.Require().NoError(err)
	s.Equal([]string{mine.ID}, forced.Uses.Connections)
	s.Empty(forced.Uses.Bindings)
	s.Equal([]DeletedConnection{{ID: mine.ID, ConnectorID: id, OwnerType: OwnerApp}}, forced.Connections)
	_, err = s.store.ConnectorDefinitions.Latest(s.ctx, "other-app", id)
	s.NoError(err, "the other app's definition is still there")
	_, err = s.store.ConnectorConnections.Get(s.ctx, "other-app", theirs.ID)
	s.NoError(err, "and its connection")
	read, err := s.store.AgentConfigs.Get(s.ctx, "other-app", their.ID)
	s.Require().NoError(err)
	s.Equal([]ConnectorBinding{crmBinding("inbox", "")}, read.Connectors, "and its binding")
}

func (s *StoreSuite) TestAGoneConnectionOrConfigDoesNotKeepAnUnforcedDeleteOff() {
	id := s.crm("acme-app")
	connection := s.crmConnection("acme-app")
	s.Require().NoError(s.store.ConnectorConnections.Delete(s.ctx, "acme-app", connection.ID))
	config := s.boundConfig("acme-app", crmBinding("inbox", ""))
	s.Require().NoError(s.store.AgentConfigs.Delete(s.ctx, "acme-app", config.ID))

	deleted, err := s.store.ConnectorDefinitions.Delete(s.ctx, "acme-app", id, false)

	s.Require().NoError(err)
	s.Empty(deleted.Uses.Connections)
	s.Empty(deleted.Uses.Bindings)
}

func (s *StoreSuite) TestABindingAloneKeepsAnUnforcedDeleteOff() {
	id := s.crm("acme-app")
	s.boundConfig("acme-app", crmBinding("inbox", ""))

	_, err := s.store.ConnectorDefinitions.Delete(s.ctx, "acme-app", id, false)

	s.ErrorIs(err, ErrConnectorDefinitionInUse)
}

func (s *StoreSuite) TestAConnectorWithALiveConnectionAloneIsInUse() {
	id := s.crm("acme-app")
	s.crmConnection("acme-app")

	inUse, err := s.store.ConnectorDefinitions.InUse(s.ctx, "acme-app", id)

	s.Require().NoError(err)
	s.True(inUse)
}

func (s *StoreSuite) TestAConnectorWithABindingAloneIsInUse() {
	id := s.crm("acme-app")
	s.boundConfig("acme-app", crmBinding("inbox", ""))

	inUse, err := s.store.ConnectorDefinitions.InUse(s.ctx, "acme-app", id)

	s.Require().NoError(err)
	s.True(inUse)
}

func (s *StoreSuite) TestAConnectorWithOnlyAGoneConnectionOrAnotherAppsOrConnectorsUsesIsNotInUse() {
	id := s.crm("acme-app")
	s.crm("other-app")
	s.seed(acmeManifest)
	s.Require().NoError(s.store.ConnectorConnections.Insert(s.ctx, testSchemes, &ConnectorConnection{CustomerID: "acme-app",
		ConnectorID: "acme", DefinitionRevision: 1, OwnerType: OwnerApp, AuthScheme: testKey}))
	gone := s.crmConnection("acme-app")
	s.Require().NoError(s.store.ConnectorConnections.Delete(s.ctx, "acme-app", gone.ID))
	s.crmConnection("other-app")
	s.boundConfig("other-app", crmBinding("inbox", ""))

	inUse, err := s.store.ConnectorDefinitions.InUse(s.ctx, "acme-app", id)

	s.Require().NoError(err)
	s.False(inUse)
}

func (s *StoreSuite) TestAForcedDeleteDeletesItsConnectionsAndLeavesTheBindings() {
	id := s.crm("acme-app")
	granted := s.crmConnection("acme-app")
	_, err := s.store.GlobalDB().ExecContext(s.ctx,
		"UPDATE connector_connections SET credentials_sealed = 'sealed', credentials_kek_version = 1, status = 'connected' WHERE id = ?", granted.ID)
	s.Require().NoError(err)
	pending := s.crmConnection("acme-app")
	user := s.crmConnection("acme-app")
	_, err = s.store.GlobalDB().ExecContext(s.ctx, "UPDATE connector_connections SET owner_type = 'user', owner_id = 'u1' WHERE id = ?", user.ID)
	s.Require().NoError(err)
	config := s.boundConfig("acme-app", crmBinding("crm", granted.ID))

	deleted, err := s.store.ConnectorDefinitions.Delete(s.ctx, "acme-app", id, true)

	s.Require().NoError(err)
	s.Equal([]DeletedConnection{
		{ID: granted.ID, ConnectorID: id, OwnerType: OwnerApp, HadGrant: true},
		{ID: pending.ID, ConnectorID: id, OwnerType: OwnerApp, HadGrant: false},
		{ID: user.ID, ConnectorID: id, OwnerType: OwnerUser, HadGrant: false},
	}, deleted.Connections)
	for _, gone := range []string{granted.ID, pending.ID, user.ID} {
		_, err = s.store.ConnectorConnections.Get(s.ctx, "acme-app", gone)
		s.ErrorIs(err, ErrNoConnectorConnection)
	}
	var sealed []byte
	s.Require().NoError(s.store.GlobalDB().QueryRowContext(s.ctx,
		"SELECT credentials_sealed FROM connector_connections WHERE id = ?", granted.ID).Scan(&sealed))
	s.Empty(sealed, "the credentials went with the connection")
	read, err := s.store.AgentConfigs.Get(s.ctx, "acme-app", config.ID)
	s.Require().NoError(err)
	s.Equal([]ConnectorBinding{crmBinding("crm", granted.ID)}, read.Connectors, "left in place, as a forced connection delete leaves it")
}

func (s *StoreSuite) TestADeleteLeavesNoSecretOfTheConnectorBehind() {
	for _, customer := range []string{"acme-app", "other-app"} {
		s.crm(customer)
		_, err := s.store.ConnectorOAuthClients.Upsert(s.ctx, &ConnectorOAuthClient{CustomerID: customer, ConnectorID: "custom_crm",
			Registration: core.ClientCustomer, ClientID: "client", SecretSealed: []byte("sealed secret"), KEKVersion: 1})

		s.Require().NoError(err)
		s.configToken(customer, "custom_crm", "sealed", s.base)
		s.eventDestination(customer, "custom_crm", newID(), "all")
	}

	_, err := s.store.ConnectorDefinitions.Delete(s.ctx, "acme-app", "custom_crm", false)

	s.Require().NoError(err)
	none := map[string]int{"connector_oauth_clients": 0, "connector_config_tokens": 0, "connector_event_destinations": 0}
	s.Equal(none, s.secretsOf("acme-app", "custom_crm"))
	s.Equal(map[string]int{"connector_oauth_clients": 1, "connector_config_tokens": 1, "connector_event_destinations": 1},
		s.secretsOf("other-app", "custom_crm"), "another customer's are its own")
}

// The connection's create has locked the definition and is held at its INSERT by a SHARE lock
// on connector_connections (table 13.2,
// https://www.postgresql.org/docs/current/explicit-locking.html). The delete waits for it,
// then sees the connection.
func (s *StoreSuite) TestADeleteWaitsForAConnectionInProgressAndIsRefused() {
	id := s.crm("acme-app")
	held := s.begin()
	_, err := held.ExecContext(s.ctx, "LOCK TABLE connector_connections IN SHARE MODE")
	s.Require().NoError(err)

	creator := s.router()
	created := make(chan error, 1)
	connection := &ConnectorConnection{CustomerID: "acme-app", ConnectorID: id, DefinitionRevision: 1, OwnerType: OwnerApp, AuthScheme: testKey}
	go func() { created <- creator.ConnectorConnections.Insert(s.ctx, testSchemes, connection) }()
	// The two seconds and the ten milliseconds are assertTheWaitEnded's (credential_lock_test.go).
	s.Require().Eventually(func() bool { return s.waitingForTable("connector_connections") == 1 },
		2*time.Second, 10*time.Millisecond, "the create waits at its INSERT")
	deleter := s.router()
	deleted := make(chan error, 1)
	go func() {
		_, err := deleter.ConnectorDefinitions.Delete(s.ctx, "acme-app", id, false)
		deleted <- err
	}()
	s.Eventually(func() bool { return s.waitingForALock() == 2 },
		2*time.Second, 10*time.Millisecond, "the delete waits for the create's lock on the definition")
	s.Require().NoError(held.Commit())

	s.Require().NoError(<-created)
	s.ErrorIs(<-deleted, ErrConnectorDefinitionInUse)
	_, err = s.store.ConnectorConnections.Get(s.ctx, "acme-app", connection.ID)
	s.NoError(err)
}

// deleteHeld starts an unforced delete of the customer's custom_crm and holds it, past its lock
// on the definition, at its DELETE of the OAuth clients, by a SHARE lock on that table. held
// lets it go once committed.
func (s *StoreSuite) deleteHeld(customerID string) (held bun.Tx, deleted chan error) {
	held = s.begin()
	_, err := held.ExecContext(s.ctx, "LOCK TABLE connector_oauth_clients IN SHARE MODE")
	s.Require().NoError(err)
	deleter := s.router()
	deleted = make(chan error, 1)
	go func() {
		_, err := deleter.ConnectorDefinitions.Delete(s.ctx, customerID, "custom_crm", false)
		deleted <- err
	}()
	s.Require().Eventually(func() bool { return s.waitingForTable("connector_oauth_clients") == 1 },
		2*time.Second, 10*time.Millisecond, "the delete waits at its DELETE")
	return held, deleted
}

func (s *StoreSuite) TestAConnectionWaitsForADeleteInProgressAndIsRefused() {
	id := s.crm("acme-app")
	held, deleted := s.deleteHeld("acme-app")

	creator := s.router()
	created := make(chan error, 1)
	go func() {
		created <- creator.ConnectorConnections.Insert(s.ctx, testSchemes, &ConnectorConnection{
			CustomerID: "acme-app", ConnectorID: id, DefinitionRevision: 1, OwnerType: OwnerApp, AuthScheme: testKey})

	}()
	s.Eventually(func() bool { return s.waitingForALock() == 2 },
		2*time.Second, 10*time.Millisecond, "the create waits for the delete's lock on the definition")
	s.Require().NoError(held.Commit())

	s.NoError(<-deleted)
	s.ErrorIs(<-created, ErrNoConnectorDefinition)
	connections, err := s.store.ConnectorConnections.Select(s.ctx, "acme-app", ConnectionFilter{OwnerType: OwnerApp})
	s.Require().NoError(err)
	s.Empty(connections, "no connection to a deleted connector is stored")
}

// The config save has locked the definition and is held at its INSERT by a SHARE lock on
// agent_configs, which lets the delete's read of the table through (table 13.2).
func (s *StoreSuite) TestADeleteWaitsForABindingInProgressAndIsRefused() {
	id := s.crm("acme-app")
	held := s.begin()
	_, err := held.ExecContext(s.ctx, "LOCK TABLE agent_configs IN SHARE MODE")
	s.Require().NoError(err)

	saver := s.router()
	saved := make(chan error, 1)
	go func() {
		saved <- saver.AgentConfigs.Insert(s.ctx, &AgentConfig{CustomerID: "acme-app", Name: "bound",
			Connectors: []ConnectorBinding{crmBinding("crm", "")}})
	}()
	s.Require().Eventually(func() bool { return s.waitingForTable("agent_configs") == 1 },
		2*time.Second, 10*time.Millisecond, "the save waits at its INSERT")
	deleter := s.router()
	deleted := make(chan error, 1)
	go func() {
		_, err := deleter.ConnectorDefinitions.Delete(s.ctx, "acme-app", id, false)
		deleted <- err
	}()
	s.Eventually(func() bool { return s.waitingForALock() == 2 },
		2*time.Second, 10*time.Millisecond, "the delete waits for the save's lock on the definition")
	s.Require().NoError(held.Commit())

	s.Require().NoError(<-saved)
	s.ErrorIs(<-deleted, ErrConnectorDefinitionInUse)
}

func (s *StoreSuite) TestABindingWaitsForADeleteInProgressAndIsRefused() {
	s.crm("acme-app")
	held, deleted := s.deleteHeld("acme-app")

	saver := s.router()
	saved := make(chan error, 1)
	go func() {
		saved <- saver.AgentConfigs.Insert(s.ctx, &AgentConfig{CustomerID: "acme-app", Name: "bound",
			Connectors: []ConnectorBinding{crmBinding("crm", "")}})
	}()
	s.Eventually(func() bool { return s.waitingForALock() == 2 },
		2*time.Second, 10*time.Millisecond, "the save waits for the delete's lock on the definition")
	s.Require().NoError(held.Commit())

	s.NoError(<-deleted)
	s.ErrorIs(<-saved, ErrNoConnectorDefinition)
	configs, err := s.store.AgentConfigs.Select(s.ctx, "acme-app")
	s.Require().NoError(err)
	s.Empty(configs, "no binding to the deleted connector is stored")
}

// A forced delete leaves its bindings behind on purpose, and saving the config for anything
// else keeps the binding rather than failing until it is removed.
func (s *StoreSuite) TestAnUpdateKeepsABindingAForcedConnectorDeleteLeftBehind() {
	id := s.crm("acme-app")
	config := s.boundConfig("acme-app", crmBinding("inbox", ""))
	_, err := s.store.ConnectorDefinitions.Delete(s.ctx, "acme-app", id, true)
	s.Require().NoError(err)

	config.Instructions = "be brief"
	s.Require().NoError(s.store.AgentConfigs.Update(s.ctx, &config))
	other := config
	other.Connectors = append(other.Connectors, ConnectorBinding{Name: "erp", ConnectorID: "custom_erp", Connection: ConnectionBinding{Type: "session"}, Tools: []ToolGrant{}})
	s.ErrorIs(s.store.AgentConfigs.Update(s.ctx, &other), ErrNoConnectorDefinition, "a binding to a connector the customer has none of is refused")

	read, err := s.store.AgentConfigs.Get(s.ctx, "acme-app", config.ID)
	s.Require().NoError(err)
	s.Equal("be brief", read.Instructions)
	s.Equal([]ConnectorBinding{crmBinding("inbox", "")}, read.Connectors)
}

// The put has locked the definition and is held at its INSERT by the SHARE lock on
// connector_oauth_clients. The delete waits for it, then deletes the client it stored.
func (s *StoreSuite) TestAnOAuthClientPutInProgressGoesWithTheConnector() {
	id := s.crm("acme-app")
	held := s.begin()
	_, err := held.ExecContext(s.ctx, "LOCK TABLE connector_oauth_clients IN SHARE MODE")
	s.Require().NoError(err)

	putter := s.router()
	put := make(chan error, 1)
	go func() {
		_, err := putter.ConnectorOAuthClients.Upsert(s.ctx, &ConnectorOAuthClient{CustomerID: "acme-app", ConnectorID: id,
			Registration: core.ClientCustomer, ClientID: "client", SecretSealed: []byte("sealed secret"), KEKVersion: 1})

		put <- err
	}()
	s.Require().Eventually(func() bool { return s.waitingForTable("connector_oauth_clients") == 1 },
		2*time.Second, 10*time.Millisecond, "the put waits at its INSERT")
	deleter := s.router()
	deleted := make(chan error, 1)
	go func() {
		_, err := deleter.ConnectorDefinitions.Delete(s.ctx, "acme-app", id, false)
		deleted <- err
	}()
	s.Eventually(func() bool { return s.waitingForALock() == 2 },
		2*time.Second, 10*time.Millisecond, "the delete waits for the put's lock on the definition")
	s.Require().NoError(held.Commit())

	s.Require().NoError(<-put)
	s.Require().NoError(<-deleted)
	s.Equal(0, s.secretsOf("acme-app", id)["connector_oauth_clients"], "no client secret outlives its connector")
}

func (s *StoreSuite) TestAnOAuthClientPutWaitsForADeleteInProgressAndIsRefused() {
	id := s.crm("acme-app")
	held, deleted := s.deleteHeld("acme-app")

	putter := s.router()
	put := make(chan error, 1)
	go func() {
		_, err := putter.ConnectorOAuthClients.Upsert(s.ctx, &ConnectorOAuthClient{CustomerID: "acme-app", ConnectorID: id,
			Registration: core.ClientCustomer, ClientID: "client", SecretSealed: []byte("sealed secret"), KEKVersion: 1})

		put <- err
	}()
	s.Eventually(func() bool { return s.waitingForALock() == 2 },
		2*time.Second, 10*time.Millisecond, "the put waits for the delete's lock on the definition")
	s.Require().NoError(held.Commit())

	s.NoError(<-deleted)
	s.ErrorIs(<-put, ErrNoConnectorDefinition)
	s.Equal(0, s.secretsOf("acme-app", id)["connector_oauth_clients"])
}

// A config save binding a connection locks it FOR KEY SHARE before it locks the connector's
// definition, and a forced delete locks the definition before the connection. The delete
// takes the connection FOR NO KEY UPDATE, which does not wait for FOR KEY SHARE (table 13.3,
// https://www.postgresql.org/docs/current/explicit-locking.html#LOCKING-ROWS), so the two do
// not wait on each other in a cycle. Another transaction holds the connection FOR NO KEY
// UPDATE so the delete is caught between its two locks while the save takes the connection.
func (s *StoreSuite) TestAForcedDeleteAndASaveBindingItsConnectionDoNotDeadlock() {
	id := s.crm("acme-app")
	connection := s.crmConnection("acme-app")
	held := s.begin()
	_, err := held.ExecContext(s.ctx, "SELECT id FROM connector_connections WHERE id = ? FOR NO KEY UPDATE", connection.ID)
	s.Require().NoError(err)

	deleter := s.router()
	deleted := make(chan error, 1)
	go func() {
		_, err := deleter.ConnectorDefinitions.Delete(s.ctx, "acme-app", id, true)
		deleted <- err
	}()
	s.Require().Eventually(func() bool { return s.waitingForALock() == 1 },
		2*time.Second, 10*time.Millisecond, "the delete holds the definition and waits for the connection")
	saver := s.router()
	saved := make(chan error, 1)
	go func() {
		saved <- saver.AgentConfigs.Insert(s.ctx, &AgentConfig{CustomerID: "acme-app", Name: "bound",
			Connectors: []ConnectorBinding{crmBinding("crm", connection.ID)}})
	}()
	s.Eventually(func() bool { return s.waitingForALock() == 2 },
		2*time.Second, 10*time.Millisecond, "the save holds the connection and waits for the definition")
	s.Require().NoError(held.Commit())

	s.NoError(<-deleted)
	s.ErrorIs(<-saved, ErrNoConnectorDefinition, "the connector is gone")
}

// internalAcme is a built-in only an app marked internal sees, at revision 1, with a client
// the app registers.
const internalAcme = `
id: acme
revision: 1
name: Acme
internal: true
endpoints:
  mcp: https://mcp.acme.example/mcp
schemes: [oauth2_code, test_key]
client:
  registration: [customer]
tool_sources:
  - kind: mcp
    endpoint: mcp
`

// appWith stores an app with the settings given and returns its id, which is the customer id
// its connectors are read under.
func (s *StoreSuite) appWith(settings AppSettings) string {
	org := Organization{Name: "acme"}
	s.Require().NoError(s.store.Organizations.Insert(s.ctx, &org))
	app := App{OrganizationID: org.ID, Name: "production", Settings: settings}
	s.Require().NoError(s.store.Apps.Insert(s.ctx, &app))
	return app.ID
}

// acmeSeenBy is, for each read that hands an app a definition, whether it finds acme for the
// customer. Revision 2 changes what a connection reads, so a connection pinned to revision 1
// is outdated exactly when the statuses read sees acme.
func (s *StoreSuite) acmeSeenBy(customerID string) map[string]bool {
	seen := map[string]bool{}

	list, err := s.store.ConnectorDefinitions.Select(s.ctx, customerID, ConnectorDefinitionFilter{})
	s.Require().NoError(err)
	seen["list"] = slices.Contains(definitionIDs(list), "acme")

	_, err = s.store.ConnectorDefinitions.Latest(s.ctx, customerID, "acme")
	seen["latest"] = s.found(err)

	_, err = s.store.ConnectorDefinitions.Get(s.ctx, customerID, "acme", 1)
	seen["get"] = s.found(err)

	statuses, err := s.store.ConnectorDefinitions.Statuses(s.ctx, customerID,
		[]ConnectorConnection{{ID: "pinned", CustomerID: customerID, ConnectorID: "acme", DefinitionRevision: 1}})

	s.Require().NoError(err)
	seen["statuses"] = statuses["pinned"].Status == DefinitionOutdated

	err = s.store.ConnectorConnections.Insert(s.ctx, testSchemes, &ConnectorConnection{CustomerID: customerID,
		ConnectorID: "acme", DefinitionRevision: 1, OwnerType: OwnerApp, AuthScheme: testKey})

	seen["connection"] = s.found(err)

	_, err = s.store.ConnectorOAuthClients.Upsert(s.ctx, &ConnectorOAuthClient{CustomerID: customerID, ConnectorID: "acme",
		Registration: core.ClientCustomer, ClientID: "client", SecretSealed: []byte("sealed secret"), KEKVersion: 1})

	seen["oauth client"] = s.found(err)
	return seen
}

// found is whether a read found the definition: nil, or an error that is not
// ErrNoConnectorDefinition stops the test.
func (s *StoreSuite) found(err error) bool {
	if errors.Is(err, ErrNoConnectorDefinition) {
		return false
	}
	s.Require().NoError(err)
	return true
}

// seedInternalAcme stores internalAcme at revisions 1 and 2.
func (s *StoreSuite) seedInternalAcme() {
	s.seed(internalAcme)
	s.seed(strings.Replace(strings.Replace(internalAcme, "revision: 1", "revision: 2", 1), "name: Acme", "name: Acme Two", 1))
}

var acmeEverywhere = map[string]bool{"list": true, "latest": true, "get": true, "statuses": true, "connection": true, "oauth client": true}

var acmeNowhere = map[string]bool{"list": false, "latest": false, "get": false, "statuses": false, "connection": false, "oauth client": false}

func (s *StoreSuite) TestAnInternalBuiltInIsHiddenFromAnAppWithoutTheFlag() {
	s.seedInternalAcme()
	off := false

	s.Equal(acmeNowhere, s.acmeSeenBy(s.appWith(AppSettings{})), "an app whose settings say nothing")
	s.Equal(acmeNowhere, s.acmeSeenBy(s.appWith(AppSettings{InternalConnectors: &off})), "an app whose flag is false")
	s.Equal(acmeNowhere, s.acmeSeenBy("no-app-row"), "a customer with no app row")
}

func (s *StoreSuite) TestAnAppWithTheFlagSeesAnInternalBuiltIn() {
	s.seedInternalAcme()
	on := true

	s.Equal(acmeEverywhere, s.acmeSeenBy(s.appWith(AppSettings{InternalConnectors: &on})))
}

func (s *StoreSuite) TestOneAppsFlagDoesNotShowAnInternalBuiltInToAnother() {
	s.seedInternalAcme()
	on := true
	s.appWith(AppSettings{InternalConnectors: &on})

	s.Equal(acmeNowhere, s.acmeSeenBy(s.appWith(AppSettings{})))
}

// seedAcmeRevisions stores internalAcme at revisions 1 and 2, each internal or not as given,
// revision 2 under another name, which a connection reads.
func (s *StoreSuite) seedAcmeRevisions(firstInternal, secondInternal bool) {
	revision := func(n string, internal bool) string {
		raw := strings.Replace(internalAcme, "revision: 1", "revision: "+n, 1)
		if n == "2" {
			raw = strings.Replace(raw, "name: Acme", "name: Acme Two", 1)
		}
		if !internal {
			raw = strings.Replace(raw, "internal: true\n", "", 1)
		}
		return raw
	}
	s.seed(revision("1", firstInternal))
	s.seed(revision("2", secondInternal))
}

func (s *StoreSuite) TestABuiltInMadeInternalLaterIsHiddenAtEveryRevision() {
	s.seedAcmeRevisions(false, true)
	on := true

	s.Equal(acmeNowhere, s.acmeSeenBy(s.appWith(AppSettings{})), "revision 1 is public, but the latest says internal")
	s.Equal(acmeNowhere, s.acmeSeenBy("no-app-row"))
	flagged := s.appWith(AppSettings{InternalConnectors: &on})
	s.Equal(acmeEverywhere, s.acmeSeenBy(flagged))
	latest, err := s.store.ConnectorDefinitions.Latest(s.ctx, flagged, "acme")
	s.Require().NoError(err)
	s.Equal(2, latest.Revision)
}

func (s *StoreSuite) TestABuiltInMadePublicLaterIsSeenAtEveryRevision() {
	s.seedAcmeRevisions(true, false)

	s.Equal(acmeEverywhere, s.acmeSeenBy(s.appWith(AppSettings{})), "revision 1 is internal, but the latest says public")
}

// The expected value is what 2c083b25 answers, before internal was read from the latest
// revision.
func (s *StoreSuite) TestAPublicBuiltInIsSeenByEveryApp() {
	s.seedAcmeRevisions(false, false)

	s.Equal(acmeEverywhere, s.acmeSeenBy(s.appWith(AppSettings{})))
	s.Equal(acmeEverywhere, s.acmeSeenBy("no-app-row"))
}

// A custom definition is internal revision by revision, as on 2c083b25, where this test's
// expected values were read: only built-ins take internal from their latest revision.
func (s *StoreSuite) TestACustomDefinitionIsInternalRevisionByRevision() {
	app := s.appWith(AppSettings{})
	public := strings.Replace(acmeManifest, "id: acme", "id: custom_crm", 1)
	_, err := s.store.ConnectorDefinitions.Revise(s.ctx, app, parsed(s.T(), public))
	s.Require().NoError(err)
	_, err = s.store.ConnectorDefinitions.Revise(s.ctx, app, parsed(s.T(), strings.Replace(public, "name: Acme", "name: Acme Two\ninternal: true", 1)))
	s.Require().NoError(err)

	list, err := s.store.ConnectorDefinitions.Select(s.ctx, app, ConnectorDefinitionFilter{})
	s.Require().NoError(err)
	s.Equal([]string{"custom_crm"}, definitionIDs(list))
	s.Equal(1, list[0].Revision, "the list shows the public revision")
	latest, err := s.store.ConnectorDefinitions.Latest(s.ctx, app, "custom_crm")
	s.Require().NoError(err)
	s.Equal(1, latest.Revision)
	_, err = s.store.ConnectorDefinitions.Get(s.ctx, app, "custom_crm", 1)
	s.True(s.found(err), "revision 1 is public")
	_, err = s.store.ConnectorDefinitions.Get(s.ctx, app, "custom_crm", 2)
	s.False(s.found(err), "revision 2 is internal")
}

// An app without the flag, or a customer with no app row, sees the catalog it saw before the flag
// existed: every embedded built-in that is not internal, each found by ConnectorDefinitions.Latest
// and ConnectorDefinitions.Get at its latest revision. An app with the flag sees the internal ones too.
func (s *StoreSuite) TestWithoutTheFlagEveryAppSeesTheCatalogItSawBefore() {
	var before, all []string
	for _, fsys := range []fs.FS{providers.FS, internaltest.FS} {
		s.Require().NoError(s.store.ConnectorDefinitions.Seed(s.ctx, fsys))
		files, err := fs.ReadDir(fsys, ".")
		s.Require().NoError(err)
		for _, file := range files {
			if !strings.HasSuffix(file.Name(), ".yaml") {
				continue
			}
			raw, err := fs.ReadFile(fsys, file.Name())
			s.Require().NoError(err)
			manifest, err := core.ParseManifest(raw)
			s.Require().NoError(err)
			all = append(all, manifest.ID)
			if !manifest.Internal {
				before = append(before, manifest.ID)
			}
		}
	}
	slices.Sort(before)
	slices.Sort(all)
	on := true

	for customer, want := range map[string][]string{s.appWith(AppSettings{}): before, "no-app-row": before, s.appWith(AppSettings{InternalConnectors: &on}): all} {
		list, err := s.store.ConnectorDefinitions.Select(s.ctx, customer, ConnectorDefinitionFilter{Limit: 200})
		s.Require().NoError(err)
		s.Equal(want, definitionIDs(list))
		for _, definition := range list {
			latest, err := s.store.ConnectorDefinitions.Latest(s.ctx, customer, definition.ID)
			s.Require().NoError(err)
			_, err = s.store.ConnectorDefinitions.Get(s.ctx, customer, definition.ID, latest.Revision)
			s.Require().NoError(err)
		}
	}
}

// TestAClientsGrantedConnectionsAreTheLiveOnesItIssuedAGrantTo: what removing the app's client
// revokes is the connector's live connections with a grant from that client, not one from an
// earlier client or another registration, another connector's, another customer's, a pending
// one or a deleted one.
func (s *StoreSuite) TestAClientsGrantedConnectionsAreTheLiveOnesItIssuedAGrantTo() {
	issued := func(connection ConnectorConnection, registration core.ClientRegistrationMethod, clientID string, grant bool) {
		s.Require().NoError(s.store.ConnectorConnections.SetClient(s.ctx, connection.CustomerID, connection.ID, ConnectorConnectionClient{
			Registration: registration, ClientID: clientID,
		}))
		if grant {
			s.granted(connection)
		}
	}
	first := s.connection("acme-app", nil)
	issued(first, core.ClientCustomer, "client-1", true)
	second := s.connection("acme-app", nil)
	issued(second, core.ClientCustomer, "client-1", true)
	issued(s.connection("acme-app", nil), core.ClientCustomer, "client-1", false)
	gone := s.connection("acme-app", nil)
	issued(gone, core.ClientCustomer, "client-1", true)
	s.deletedKeepingCredentials(gone)
	issued(s.connection("acme-app", nil), core.ClientCustomer, "client-0", true)
	issued(s.connection("acme-app", nil), core.ClientOperator, "client-1", true)
	issued(s.connection("other-app", nil), core.ClientCustomer, "client-1", true)
	issued(s.lineConnection("acme-app", lineManifest), core.ClientCustomer, "client-1", true)

	found, err := s.store.ConnectorConnections.SelectGrantedOfClient(s.ctx, "acme-app", "acme", core.ClientCustomer, "client-1")

	s.Require().NoError(err)
	s.Equal([]string{first.ID, second.ID}, connectionIDs(found))
}

// TestACustomConnectorsGrantedConnectionsAreItsLiveOnesWithAGrantToRevoke: what a forced delete
// of a custom connector revokes first is its live connections with a grant, made from a revision
// that sets revoke_on_delete, in one query. A pending one, a deleted one, one made from a revision
// that does not opt in, another customer's and a built-in's are not among them. The other
// customer's revision 1 opts in where this customer's does not, so the revision read is this
// customer's own.
func (s *StoreSuite) TestACustomConnectorsGrantedConnectionsAreItsLiveOnesWithAGrantToRevoke() {
	connector := s.crm("acme-app")
	notOptedIn := s.crmConnection("acme-app")
	s.granted(notOptedIn)
	s.revokingCRM("acme-app")
	first := s.crmConnectionAt("acme-app", 2)
	s.granted(first)
	second := s.crmConnectionAt("acme-app", 2)
	s.granted(second)
	s.crmConnectionAt("acme-app", 2)
	gone := s.crmConnectionAt("acme-app", 2)
	s.granted(gone)
	s.deletedKeepingCredentials(gone)
	s.revokingCRM("other-app")
	s.granted(s.crmConnection("other-app"))
	builtin := s.connection("acme-app", nil)
	s.granted(builtin)

	var found []ConnectorConnection
	queries := s.countQueries(func() {
		var err error
		found, err = s.store.ConnectorConnections.SelectGrantedOfCustomConnector(s.ctx, "acme-app", connector)
		s.Require().NoError(err)
	})

	s.Equal(1, queries)
	s.Equal([]string{first.ID, second.ID}, connectionIDs(found))
	ofBuiltin, err := s.store.ConnectorConnections.SelectGrantedOfCustomConnector(s.ctx, "acme-app", builtin.ConnectorID)
	s.Require().NoError(err)
	s.Empty(ofBuiltin, "a built-in's connection is never revoked by a connector delete, which refuses its id")
}

// A custom connector none of whose revisions sets revoke_on_delete has no grant for a forced
// delete to revoke, however many connections hold one.
func (s *StoreSuite) TestACustomConnectorThatNeverOptedInHasNoGrantToRevoke() {
	connector := s.crm("acme-app")
	s.granted(s.crmConnection("acme-app"))
	s.granted(s.crmConnection("acme-app"))
	// Another connector of the customer opts in at the same revision number, so only the connector id in the select keeps custom_crm's grant out.
	_, err := s.store.ConnectorDefinitions.Revise(s.ctx, "acme-app",
		parsed(s.T(), strings.Replace(customCRM, "id: custom_crm", "id: custom_ticketing", 1)+"revoke_on_delete: true\n"))
	s.Require().NoError(err)

	found, err := s.store.ConnectorConnections.SelectGrantedOfCustomConnector(s.ctx, "acme-app", connector)

	s.Require().NoError(err)
	s.Empty(found)
}

// revokingCRM stores custom_crm with revoke_on_delete as the customer's next revision of it.
func (s *StoreSuite) revokingCRM(customerID string) {
	_, err := s.store.ConnectorDefinitions.Revise(s.ctx, customerID, parsed(s.T(), customCRM+"revoke_on_delete: true\n"))
	s.Require().NoError(err)
}

func (s *StoreSuite) TestConnectorDefinitionQueryBudgets() {
	s.Require().NoError(s.store.ConnectorDefinitions.Seed(s.ctx, providers.FS))
	for i := range 30 {
		_, err := s.store.ConnectorDefinitions.Revise(s.ctx, "acme-app",
			parsed(s.T(), strings.Replace(customCRM, "id: custom_crm", "id: custom_crm"+strconv.Itoa(i), 1)))
		s.Require().NoError(err)
	}
	connection := s.connection("acme-app", nil)
	s.crm("acme-app")
	crmConnection := s.crmConnection("acme-app")
	builtins, err := builtinManifests(providers.FS)
	s.Require().NoError(err)

	// Seed takes one transaction per built-in.
	s.Equal(4*len(builtins)+2, s.countQueries(func() { s.Require().NoError(s.store.ConnectorDefinitions.Seed(s.ctx, providers.FS)) }), "Seed, unchanged")
	s.Equal(5, s.countQueries(func() {
		_, err := s.store.ConnectorDefinitions.Revise(s.ctx, "acme-app", parsed(s.T(), strings.Replace(customCRM, "name: CRM", "name: Sales", 1)))
		s.Require().NoError(err)
	}), "Revise")
	s.Equal(1, s.countQueries(func() {
		_, err := s.store.ConnectorDefinitions.Get(s.ctx, "acme-app", "custom_crm", 1)
		s.Require().NoError(err)
	}), "Get")
	s.Equal(1, s.countQueries(func() {
		_, err := s.store.ConnectorDefinitions.Latest(s.ctx, "acme-app", "custom_crm")
		s.Require().NoError(err)
	}), "Latest")
	s.Equal(1, s.countQueries(func() {
		_, err := s.store.ConnectorDefinitions.LatestBuiltin(s.ctx, "slack")
		s.Require().NoError(err)
	}), "LatestBuiltin")
	s.Equal(1, s.countQueries(func() {
		listed, err := s.store.ConnectorDefinitions.Select(s.ctx, "acme-app", ConnectorDefinitionFilter{Limit: 10})
		s.Require().NoError(err)
		s.Len(listed, 11)
	}), "Select")
	s.Equal(3, s.countQueries(func() {
		_, err := s.store.ConnectorDefinitions.Statuses(s.ctx, "acme-app", []ConnectorConnection{connection, crmConnection})
		s.Require().NoError(err)
	}), "Statuses")
	s.Equal(10, s.countQueries(func() {
		_, err := s.store.ConnectorDefinitions.Delete(s.ctx, "acme-app", "custom_crm0", false)
		s.Require().NoError(err)
	}), "Delete")
	s.crmConnection("acme-app")
	s.crmConnection("acme-app")
	// Delete's, every connection of the three in one statement, and their event subscriptions in
	// one more.
	s.Equal(12, s.countQueries(func() {
		deleted, err := s.store.ConnectorDefinitions.Delete(s.ctx, "acme-app", "custom_crm", true)
		s.Require().NoError(err)
		s.Len(deleted.Connections, 3)
	}), "Delete, forced")
	s.Equal(1, s.countQueries(func() {
		_, _, err := s.store.ConnectorBrokenRevisions.Get(s.ctx, "slack", 1)
		s.Require().NoError(err)
	}), "ConnectorBrokenRevisions.Get")
}
