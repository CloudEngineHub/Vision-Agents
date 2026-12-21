//go:build integration

package api

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"

	"github.com/GetStream/Vision-Agents/acceleration/internal/errcode"
)

// The tests below sync an agent named after the suite's namespace, so its knowledge base is
// the one the suite uploads to and lists.

func (s *KnowledgeFilesSuite) TestASyncListsTheDeclaredFilesTheBaseDoesNotHold() {
	manual := extractFixture(s.T(), "manual.pdf")

	synced := s.syncFiles("v1", s.declared("manual.pdf", manual))

	s.Require().NotNil(synced.KnowledgeFilesToUpload)
	s.Equal([]string{"manual.pdf"}, *synced.KnowledgeFilesToUpload)
	again := s.syncFiles("v1", s.declared("manual.pdf", manual))
	s.False(again.Unchanged, "a sync whose files are not uploaded yet is not done")
	s.Equal([]string{"manual.pdf"}, *again.KnowledgeFilesToUpload)
}

func (s *KnowledgeFilesSuite) TestAFileUploadedWithTheDeclaredContentIsNotListed() {
	manual := extractFixture(s.T(), "manual.pdf")
	s.syncFiles("v1", s.declared("manual.pdf", manual))
	_, sent, _ := s.upload("manual.pdf", manual, "")
	s.settled(sent.Id)

	synced := s.syncFiles("v1", s.declared("manual.pdf", manual))

	s.Require().NotNil(synced.KnowledgeFilesToUpload)
	s.Empty(*synced.KnowledgeFilesToUpload)
	unchanged := s.syncFiles("v1", s.declared("manual.pdf", manual))
	s.True(unchanged.Unchanged)
	s.Require().NotNil(unchanged.KnowledgeFilesToUpload, "a client tells this from a router that does not read knowledge_files")
	s.Empty(*unchanged.KnowledgeFilesToUpload)
	s.Len(s.listed(), 1)
}

func (s *KnowledgeFilesSuite) TestAFileWhoseContentChangedIsListedAgain() {
	manual := extractFixture(s.T(), "manual.pdf")
	_, sent, _ := s.upload("manual.pdf", manual, "")
	s.settled(sent.Id)

	synced := s.syncFiles("v2", s.declared("manual.pdf", extractFixture(s.T(), "scanned.pdf")))

	s.Equal([]string{"manual.pdf"}, *synced.KnowledgeFilesToUpload)
}

func (s *KnowledgeFilesSuite) TestASyncThatNoLongerDeclaresAFileRemovesIt() {
	manual := extractFixture(s.T(), "manual.pdf")
	s.syncFiles("v1", s.declared("manual.pdf", manual))
	_, sent, _ := s.upload("manual.pdf", manual, "")
	s.settled(sent.Id)

	synced := s.syncFiles("v2")

	s.Contains(synced.Changes, SyncChange{Kind: changedKnowledge, Name: "manual.pdf", Action: syncRemoved})
	s.Empty(s.listed())
	s.Zero(s.passagesOf("manual.pdf"))
}

func (s *KnowledgeFilesSuite) TestASyncThatDoesNotSayWhichFilesItHoldsKeepsTheUploadedOnes() {
	_, sent, _ := s.upload("manual.pdf", extractFixture(s.T(), "manual.pdf"), "")
	s.settled(sent.Id)

	synced := s.syncFloor(s.namespace, "v1", map[string]any{
		"knowledge": []map[string]string{{"source": "faq.md", "text": "Open at nine."}},
	})

	s.Nil(synced.KnowledgeFilesToUpload)
	sources := []string{}
	for _, document := range s.listed() {
		sources = append(sources, document.Source)
	}
	s.ElementsMatch([]string{"faq.md", "manual.pdf"}, sources)
}

func (s *KnowledgeFilesSuite) TestTheDeclaredFileUploadedSinceTheLastSyncDoesNotRefuseACheckedSync() {
	manual := extractFixture(s.T(), "manual.pdf")
	s.syncFiles("v1", s.declared("manual.pdf", manual))
	_, sent, _ := s.upload("manual.pdf", manual, "")
	s.settled(sent.Id)

	status, answer := s.serverClient.call(http.MethodPost, "/v1/agents/sync", map[string]any{
		"name": s.namespace, "hash": "v2", "check_changes": true, "instructions": "Be brief.",
		"knowledge_files": []KnowledgeFileDigest{s.declared("manual.pdf", manual)},
	})

	s.Equal(http.StatusOK, status, string(answer))
}

func (s *KnowledgeFilesSuite) TestAnUploadedFileDeletedSinceTheLastSyncDoesNotRefuseACheckedSyncThatDropsIt() {
	manual := extractFixture(s.T(), "manual.pdf")
	s.syncFiles("v1", s.declared("manual.pdf", manual))
	_, sent, _ := s.upload("manual.pdf", manual, "")
	s.settled(sent.Id)
	s.checkedSyncFiles("v1", s.declared("manual.pdf", manual))
	s.Require().Equal(http.StatusNoContent,
		s.serverClient.do(http.MethodDelete, "/v1/agents/knowledge/documents/"+sent.Id, nil, nil))

	status, answer := s.serverClient.call(http.MethodPost, "/v1/agents/sync", map[string]any{
		"name": s.namespace, "hash": "v2", "check_changes": true, "instructions": "Be brief.",
		"knowledge_files": []KnowledgeFileDigest{},
	})

	s.Equal(http.StatusOK, status, string(answer))
}

func (s *KnowledgeFilesSuite) TestAnotherFileUploadedUnderADeclaredSourceRefusesACheckedSync() {
	manual := extractFixture(s.T(), "manual.pdf")
	s.syncFiles("v1", s.declared("manual.pdf", manual))
	_, sent, _ := s.upload("manual.pdf", extractFixture(s.T(), "scanned.pdf"), "")
	s.settled(sent.Id)

	status, failure := s.serverClient.failure(http.MethodPost, "/v1/agents/sync", map[string]any{
		"name": s.namespace, "hash": "v2", "check_changes": true,
		"knowledge_files": []KnowledgeFileDigest{s.declared("manual.pdf", manual)},
	})

	s.Equal(http.StatusConflict, status)
	s.Contains(failure, "knowledge manual.pdf")
}

// TestAFileEditedAfterItWasUploadedSyncsAsTheCLISyncsIt is the CLI's sequence: a checked
// sync, the uploads it asks for, the same sync again to mark them synced, then an edit of
// the file in the directory and a checked sync of it.
func (s *KnowledgeFilesSuite) TestAFileEditedAfterItWasUploadedSyncsAsTheCLISyncsIt() {
	manual, scanned := extractFixture(s.T(), "manual.pdf"), extractFixture(s.T(), "scanned.pdf")
	s.Equal([]string{"manual.pdf"}, *s.checkedSyncFiles("v1", s.declared("manual.pdf", manual)).KnowledgeFilesToUpload)
	_, sent, _ := s.upload("manual.pdf", manual, "")
	s.settled(sent.Id)
	s.Empty(*s.checkedSyncFiles("v1", s.declared("manual.pdf", manual)).KnowledgeFilesToUpload)

	edited := s.checkedSyncFiles("v2", s.declared("manual.pdf", scanned))

	s.Equal([]string{"manual.pdf"}, *edited.KnowledgeFilesToUpload)
	_, sent, _ = s.upload("manual.pdf", scanned, "")
	s.settled(sent.Id)
	s.Empty(*s.checkedSyncFiles("v2", s.declared("manual.pdf", scanned)).KnowledgeFilesToUpload)
	s.True(s.checkedSyncFiles("v2", s.declared("manual.pdf", scanned)).Unchanged)
}

// A folder synced by a router that ignored knowledge_files has its hash stored, the files
// left out of it; the first sync this router reads them on still asks for them.
func (s *KnowledgeFilesSuite) TestAnUnchangedHashStillAsksForTheDeclaredFilesTheBaseLacks() {
	manual := extractFixture(s.T(), "manual.pdf")
	s.syncFloor(s.namespace, "v1", map[string]any{"knowledge": []map[string]string{{"source": "faq.md", "text": "Open at nine."}}})

	synced := s.syncFloor(s.namespace, "v1", map[string]any{
		"knowledge":       []map[string]string{{"source": "faq.md", "text": "Open at nine."}},
		"knowledge_files": []KnowledgeFileDigest{s.declared("manual.pdf", manual)},
	})

	s.False(synced.Unchanged)
	s.Equal([]string{"manual.pdf"}, *synced.KnowledgeFilesToUpload)
}

func (s *KnowledgeFilesSuite) TestAnUnchangedHashStillRemovesAFileNoLongerDeclared() {
	manual := extractFixture(s.T(), "manual.pdf")
	s.syncFiles("v1", s.declared("manual.pdf", manual))
	_, sent, _ := s.upload("manual.pdf", manual, "")
	s.settled(sent.Id)
	s.syncFiles("v1", s.declared("manual.pdf", manual))

	synced := s.syncFiles("v1")

	s.False(synced.Unchanged)
	s.Empty(s.listed())
}

// A file that cannot be read, such as a damaged one, fails the same way whenever it is uploaded,
// so it is not asked for again until its content changes; each sync says it cannot be read.
func (s *KnowledgeFilesSuite) TestAnUnreadableFileIsNotAskedForAgainAndIsWarnedOf() {
	broken := extractFixture(s.T(), "corrupt.pdf")
	s.syncFiles("v1", s.declared("manual.pdf", broken))
	_, sent, _ := s.upload("corrupt.pdf", broken, "manual.pdf")
	s.Equal(KnowledgeDocumentStateFailed, s.settled(sent.Id).State)

	synced := s.syncFiles("v1", s.declared("manual.pdf", broken))

	s.Empty(*synced.KnowledgeFilesToUpload)
	s.Require().Len(synced.Warnings, 1)
	s.Contains(synced.Warnings[0], "knowledge file manual.pdf cannot be read: ")
	again := s.syncFiles("v1", s.declared("manual.pdf", broken))
	s.True(again.Unchanged, "no upload left, so the sync is done")
	s.Equal(synced.Warnings, again.Warnings)
	s.Equal([]string{"manual.pdf"}, *s.syncFiles("v2", s.declared("manual.pdf", extractFixture(s.T(), "manual.pdf"))).KnowledgeFilesToUpload)
}

func (s *KnowledgeFilesSuite) TestAFileThatFailedForAPassingReasonIsAskedForAgain() {
	broken := extractFixture(s.T(), "corrupt.pdf")
	s.syncFiles("v1", s.declared("manual.pdf", broken))
	_, sent, _ := s.upload("corrupt.pdf", broken, "manual.pdf")
	s.settled(sent.Id)
	// As a read that ran out of tries on an outage leaves it.
	_, err := s.store.GlobalDB().NewRaw(`UPDATE knowledge_documents SET error_code = ? WHERE id = ?`, errcode.Unavailable, sent.Id).Exec(s.T().Context())
	s.Require().NoError(err)

	synced := s.syncFiles("v1", s.declared("manual.pdf", broken))

	s.False(synced.Unchanged)
	s.Equal([]string{"manual.pdf"}, *synced.KnowledgeFilesToUpload)
	s.Empty(synced.Warnings)
}

// A folder whose knowledge is only a file uploaded by hand, synced by a client that declares
// no files: the upload stays, and the agent still looks things up in it.
func (s *KnowledgeFilesSuite) TestASyncWithNoKnowledgeKeepsAHandUploadAndItsBase() {
	manual := extractFixture(s.T(), "manual.pdf")
	s.syncFiles("v1", s.declared("manual.pdf", manual))
	// Uploaded after the sync: an unsynced change the checked sync below must not refuse.
	_, sent, _ := s.upload("manual.pdf", manual, "")
	s.settled(sent.Id)

	status, answer := s.serverClient.call(http.MethodPost, "/v1/agents/sync", map[string]any{
		"name": s.namespace, "hash": "v2", "check_changes": true, "instructions": "Be brief.",
	})

	s.Require().Equal(http.StatusOK, status, string(answer))
	var synced SyncAgentResult
	s.Require().NoError(json.Unmarshal(answer, &synced))
	s.Require().NotNil(synced.Config.KnowledgeNamespace)
	s.Equal(s.namespace, *synced.Config.KnowledgeNamespace)
	s.Len(s.listed(), 1)
}

// A file uploaded before the digest was kept is still an upload to a sync that declares no
// files: its type is not the text/markdown posted text is stored as.
func (s *KnowledgeFilesSuite) TestAFileUploadedBeforeDigestsWereKeptIsKept() {
	s.syncFloor(s.namespace, "v1", map[string]any{"knowledge": []map[string]string{{"source": "faq.md", "text": "Open at nine."}}})
	_, sent, _ := s.upload("manual.pdf", extractFixture(s.T(), "manual.pdf"), "")
	s.settled(sent.Id)
	_, err := s.store.GlobalDB().NewRaw(`UPDATE knowledge_documents SET sha256 = NULL WHERE id = ?`, sent.Id).Exec(s.T().Context())
	s.Require().NoError(err)

	s.syncFloor(s.namespace, "v2", map[string]any{"knowledge": []map[string]string{{"source": "faq.md", "text": "Open at ten."}}})

	sources := []string{}
	for _, document := range s.listed() {
		sources = append(sources, document.Source)
	}
	s.ElementsMatch([]string{"faq.md", "manual.pdf"}, sources)
}

func (s *KnowledgeFilesSuite) checkedSyncFiles(hash string, files ...KnowledgeFileDigest) SyncAgentResult {
	return s.syncFloor(s.namespace, hash, map[string]any{"check_changes": true, "knowledge_files": append([]KnowledgeFileDigest{}, files...)})
}

func (s *KnowledgeFilesSuite) syncFiles(hash string, files ...KnowledgeFileDigest) SyncAgentResult {
	return s.syncFloor(s.namespace, hash, map[string]any{"knowledge_files": append([]KnowledgeFileDigest{}, files...)})
}

func (s *KnowledgeFilesSuite) declared(source string, data []byte) KnowledgeFileDigest {
	digest := sha256.Sum256(data)
	return KnowledgeFileDigest{Source: source, Sha256: hex.EncodeToString(digest[:])}
}
