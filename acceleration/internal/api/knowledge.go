package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	apirouting "github.com/GetStream/Vision-Agents/acceleration/internal/api/routing"
	"github.com/GetStream/Vision-Agents/acceleration/internal/errcode"
	"github.com/GetStream/Vision-Agents/acceleration/internal/knowledge"
	"github.com/GetStream/Vision-Agents/acceleration/internal/knowledge/ingest"
	"github.com/GetStream/Vision-Agents/acceleration/internal/metered"
	"github.com/GetStream/Vision-Agents/acceleration/internal/quote"
	"github.com/GetStream/Vision-Agents/acceleration/internal/routing"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
	"github.com/danielgtaylor/huma/v2"
)

// errNoKnowledge is what the paths say when the deployment has no knowledge provider. Filling
// a base that nothing can read is not worth pretending to do.
// MaxKnowledgeBody is the most an ingest reads. Documents ride whole in the body as text, so
// a 5 MB file is more than Huma's 1 MB default would take; the rest is room for JSON
// escaping.
const MaxKnowledgeBody = 8 << 20

// uploadReadTimeout is how long a large upload has to arrive. Huma gives a body 5 seconds,
// which a document or recording near its limit outlasts on an ordinary connection.
const uploadReadTimeout = 2 * time.Minute

var errNoKnowledge = notConfigured("knowledge", "this deployment has no knowledge provider")

// errNoKnowledgeDocuments is what the document paths say on a deployment that cannot list
// them: it takes a database to remember one and a knowledge base to remove it from.
var errNoKnowledgeDocuments = notConfigured("knowledge_documents", "this deployment cannot store knowledge documents")

// knowledgeDocumentNotFound is the error for a document that the caller does not own. A
// document that never existed gets the same error.
func knowledgeDocumentNotFound(id string) APIError {
	return notFound(fmt.Sprintf("the knowledge document with ID %q does not exist", quote.Value(id)))
}

// knowledgeBaseNotFound is the error for a knowledge base that contains nothing of the
// caller. A knowledge base of another customer with that name gets the same error.
func knowledgeBaseNotFound(namespace string) APIError {
	return notFound(fmt.Sprintf("the knowledge base with namespace %q does not exist", quote.Value(namespace)))
}

// ingestKnowledge fills a knowledge base with what the business wrote down.
//
// The documents are cut into passages here rather than by the caller, so a file read off
// disk by cmd/knowledge and one posted by an SDK are cut the same way and can replace each
// other.
func (s *Server) ingestKnowledge(ctx context.Context, request *ingestKnowledgeRequest) (*ingestKnowledgeResponse, error) {
	customerID, ok := CustomerFrom(ctx)
	if !ok {
		return nil, errMissingCustomer
	}
	if s.knowledge == nil {
		return nil, errNoKnowledge
	}
	namespace := strings.TrimSpace(request.Body.Namespace)
	if namespace == "" {
		return nil, invalidRequest("namespace must not be empty")
	}

	read, passages, _, err := s.fillKnowledge(ctx, customerID, "", namespace, request.Body.Documents, request.Body.ChunkSize)
	if err != nil {
		return nil, err
	}

	s.logger.Info("filled a knowledge base",
		"namespace", namespace, "documents", read, "passages", passages)
	return &ingestKnowledgeResponse{Body: IngestedKnowledge{Namespace: namespace,
		Documents: read,
		Passages:  passages}}, nil
}

// listKnowledgeDocuments returns the documents the calling customer's knowledge bases were
// filled with, most recently written first.
func (s *Server) listKnowledgeDocuments(ctx context.Context, request *listKnowledgeDocumentsRequest) (*listKnowledgeDocumentsResponse, error) {
	customerID, ok := CustomerFrom(ctx)
	if !ok {
		return nil, errMissingCustomer
	}
	if s.store == nil || s.knowledge == nil {
		return nil, errNoKnowledgeDocuments
	}

	namespace := ""
	if request.Namespace.ptr() != nil {
		namespace = strings.TrimSpace(*request.Namespace.ptr())
	}

	stored, err := s.store.KnowledgeDocuments.Select(ctx, customerID, store.KnowledgeDocumentFilter{Namespace: namespace})
	if err != nil {
		return nil, err
	}

	listed := make([]IndexedKnowledgeDocument, 0, len(stored))
	for _, document := range stored {
		listed = append(listed, toIndexedKnowledgeDocument(document))
	}
	return &listKnowledgeDocumentsResponse{Body: listed}, nil
}

// getKnowledgeDocument returns one document with the text it was posted as.
func (s *Server) getKnowledgeDocument(ctx context.Context, request *getKnowledgeDocumentRequest) (*getKnowledgeDocumentResponse, error) {
	customerID, ok := CustomerFrom(ctx)
	if !ok {
		return nil, errMissingCustomer
	}
	if s.store == nil || s.knowledge == nil {
		return nil, errNoKnowledgeDocuments
	}

	document, err := s.store.KnowledgeDocuments.Get(ctx, customerID, request.Id)
	if err != nil {
		return nil, unknownOr(err, store.ErrNoKnowledgeDocument, knowledgeDocumentNotFound(request.Id))
	}
	read := toIndexedKnowledgeDocument(document)
	read.Text = &document.Text
	return &getKnowledgeDocumentResponse{Body: read}, nil
}

// deleteKnowledgeDocument takes a document out of its knowledge base, passages and all.
func (s *Server) deleteKnowledgeDocument(ctx context.Context, request *deleteKnowledgeDocumentRequest) (*struct{}, error) {
	customerID, ok := CustomerFrom(ctx)
	if !ok {
		return nil, errMissingCustomer
	}
	if s.store == nil || s.knowledge == nil {
		return nil, errNoKnowledgeDocuments
	}

	document, err := s.store.KnowledgeDocuments.Get(ctx, customerID, request.Id)
	if err != nil {
		return nil, unknownOr(err, store.ErrNoKnowledgeDocument, knowledgeDocumentNotFound(request.Id))
	}
	if err := s.removeKnowledgeDocument(ctx, document); err != nil {
		return nil, err
	}
	return nil, nil
}

// baseDeleteTimeout bounds a knowledge base's delete, which outlives its request.
const baseDeleteTimeout = 2 * time.Minute

// deleteKnowledge deletes one of the calling customer's knowledge bases: everything the
// provider holds of it, then the documents and pages it was filled from. One an agent reads is
// kept, since the agent would go on looking things up in nothing.
func (s *Server) deleteKnowledge(ctx context.Context, request *deleteKnowledgeRequest) (*struct{}, error) {
	customerID, ok := CustomerFrom(ctx)
	if !ok {
		return nil, errMissingCustomer
	}
	if s.store == nil || s.knowledge == nil {
		return nil, errNoKnowledgeDocuments
	}
	namespace := strings.TrimSpace(request.Namespace)
	if namespace == "" {
		return nil, invalidRequest("namespace must not be empty")
	}

	configs, err := s.store.AgentConfigs.Select(ctx, customerID)
	if err != nil {
		return nil, err
	}
	var readers []string
	for _, config := range configs {
		if config.KnowledgeNamespace == namespace {
			readers = append(readers, strconv.Quote(config.Name))
		}
	}
	if len(readers) > 0 {
		return nil, APIError{
			Type: ErrorTypeConflict, Code: codeKnowledgeBaseInUse,
			Message: fmt.Sprintf("the knowledge base with namespace %q is in use: change knowledge_namespace "+
				"in the agent configs %s first", quote.Value(namespace), strings.Join(readers, ", ")),
		}
	}

	// The provider's copy goes first: a delete that failed there leaves the documents and pages
	// listed as they were, so the base can be deleted again. A page read whose write lands after
	// the drop finds its page gone once the rows are, and takes the write back. A document
	// finished meanwhile may have lost its passages to the drop, so it is deleted too.
	// Once it is dropped a caller that hung up must not leave its documents listed as found.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), baseDeleteTimeout)
	defer cancel()
	owned := s.knowledgeFor(ctx, customerID, "")
	existed, left := false, true
	var documents, pages int64
	var refused error
	for attempt := 0; left; attempt++ {
		if attempt == removeAttempts {
			refused = conflict(fmt.Sprintf("the knowledge base with namespace %q changed while the router deleted it: delete it again", quote.Value(namespace)))
			break
		}
		keys, err := s.store.KnowledgeDocuments.TakeBase(ctx, customerID, namespace)
		if err != nil {
			return nil, err
		}
		dropped, err := owned.Drop(ctx, namespace)
		if err != nil {
			return nil, err
		}
		existed = existed || dropped
		marked, err := s.store.KnowledgeURLs.DeleteBase(ctx, customerID, namespace)
		if err != nil {
			return nil, err
		}
		pages += marked
		var deleted int64
		if deleted, left, err = s.store.KnowledgeDocuments.DeleteBase(ctx, customerID, namespace, keys); err != nil {
			return nil, err
		}
		documents += deleted
	}
	if !existed && documents == 0 && pages == 0 {
		return nil, knowledgeBaseNotFound(namespace)
	}

	s.audit(ctx, auditRecord{
		ResourceType: store.AuditKnowledge, ResourceID: namespace, ResourceName: namespace,
		AgentID: s.agentOfKnowledge(ctx, customerID, namespace),
		Action:  store.AuditDeleted,
		Changes: auditDiff(map[string]any{"namespace": namespace, "documents": documents, "urls": pages}, nil),
	})
	return nil, refused
}

// listKnowledgeDocumentPassages reads back what a document was cut into.
func (s *Server) listKnowledgeDocumentPassages(ctx context.Context, request *listKnowledgeDocumentPassagesRequest) (*listKnowledgeDocumentPassagesResponse, error) {
	customerID, ok := CustomerFrom(ctx)
	if !ok {
		return nil, errMissingCustomer
	}
	if s.store == nil || s.knowledge == nil {
		return nil, errNoKnowledgeDocuments
	}

	document, err := s.store.KnowledgeDocuments.Get(ctx, customerID, request.Id)
	if err != nil {
		return nil, unknownOr(err, store.ErrNoKnowledgeDocument, knowledgeDocumentNotFound(request.Id))
	}
	passages, err := s.knowledgePassages(ctx, customerID, document.Namespace, document.Source, document.Passages)
	if err != nil {
		return nil, err
	}
	return &listKnowledgeDocumentPassagesResponse{Body: passages}, nil
}

// knowledgePassages reads a source's passages back in the order it was cut into them.
func (s *Server) knowledgePassages(
	ctx context.Context, customerID, namespace, source string, count int,
) ([]KnowledgePassage, error) {
	found, err := s.knowledgeFor(ctx, customerID, "").Fetch(ctx, namespace, ingest.IDs(source, 0, count))
	if err != nil {
		return nil, err
	}
	passages := make([]KnowledgePassage, 0, len(found))
	for _, document := range found {
		passages = append(passages, KnowledgePassage{Id: document.ID, Source: document.Source, Text: document.Text})
	}
	return passages, nil
}

// fillKnowledge cuts documents into passages and writes them, as work done in region: an
// agent's, which a base kept in another refuses, or none, which writes where the base is
// kept. The count of documents actually read can be less than what was sent: a file of only
// whitespace is skipped.
//
// With a database, each document is recorded with how many passages it became, and what
// a shorter version no longer covers is removed, so an edit does not leave its old tail
// behind to be found. A document stored with the same text, cut into as many passages, is
// already in the base and is not written again: writing is what knowledge costs, so a sync
// that changed nothing in knowledge/ writes nothing and is not refused for money.
func (s *Server) fillKnowledge(
	ctx context.Context, customerID, region, namespace string, documents []KnowledgeDocument, chunkSize *int,
) (_ int, _ int, _ []SyncChange, err error) {
	size := ingest.DefaultChunk
	if chunkSize != nil && *chunkSize > 0 {
		size = *chunkSize
	}

	// With their text, because that is what tells an unchanged document from an edited one,
	// and what the entry below reports as having moved.
	before := map[string]store.KnowledgeDocument{}
	if s.store != nil {
		stored, err := s.store.KnowledgeDocuments.Select(ctx, customerID, store.KnowledgeDocumentFilter{Namespace: namespace, WithText: true})
		if err != nil {
			return 0, 0, nil, err
		}
		for _, document := range stored {
			before[document.Source] = document
		}
	}

	read, cut := 0, 0
	var written []postedDocument
	var changes []SyncChange
	for _, document := range documents {
		source := strings.TrimSpace(document.Source)
		if source == "" {
			return 0, 0, nil, invalidRequest("the source of each document must not be empty")
		}
		// A document that is only whitespace is skipped rather than refused: a directory
		// posted whole often has one in it, and failing the lot over it helps nobody.
		if strings.TrimSpace(document.Text) == "" {
			continue
		}
		split := ingest.Split(source, document.Text, size, s.knowledgeLimits)
		read++
		cut += len(split)
		if was, had := before[source]; had && was.State == store.KnowledgeDocumentIndexed && was.Text == document.Text && was.Passages == len(split) {
			continue
		}
		action := SyncChangeAction(syncAdded)
		if _, had := before[source]; had {
			action = syncChanged
		}
		changes = append(changes, SyncChange{Kind: changedKnowledge, Name: source, Action: action})
		written = append(written, postedDocument{passages: split, KnowledgeDocument: store.KnowledgeDocument{
			CustomerID:  customerID,
			Namespace:   namespace,
			Source:      source,
			Passages:    len(split),
			Text:        document.Text,
			ContentType: "text/markdown",
			Bytes:       int64(len(document.Text)),
		}})
	}

	if cut == 0 {
		return 0, 0, nil, invalidRequest("the documents have no text")
	}
	if len(written) == 0 {
		return read, cut, changes, nil
	}
	owner, err := s.knowledgeOwner(ctx, customerID, region, namespace)
	if err != nil {
		return 0, 0, nil, err
	}
	writer := s.knowledge.For(owner)
	if err := knowledgeCovered(ctx, writer, namespace); err != nil {
		return 0, 0, nil, err
	}
	if s.store == nil {
		if err := writer.Upsert(ctx, namespace, toKnowledgeDocuments(written)); err != nil {
			return 0, 0, nil, knowledgeRefusal(err)
		}
		return read, cut, changes, nil
	}
	// Refused before any row is written, so a refused ingest leaves nothing listed.
	if err := writer.Admit(ctx); err != nil {
		return 0, 0, nil, knowledgeRefusal(err)
	}
	if err := writer.Keep(ctx, namespace); err != nil {
		return 0, 0, nil, knowledgeRefusal(err)
	}

	agentID := s.agentOfKnowledge(ctx, customerID, namespace)
	unfinished := written
	defer func() {
		if err != nil {
			s.failKnowledge(ctx, unfinished)
		}
	}()
	for range postAttempts {
		unfinished, err = s.writeKnowledge(ctx, writer, agentID, namespace, unfinished, before)
		if err != nil {
			return 0, 0, nil, knowledgeRefusal(err)
		}
		if len(unfinished) == 0 {
			return read, cut, changes, nil
		}
	}
	err = conflict("a document was deleted during the write: send the request again")
	return 0, 0, nil, err
}

// knowledgeCovered refuses a write into a knowledge base whose vendor has no business associate
// agreement, when the app's policy asks for one.
func knowledgeCovered(ctx context.Context, writer metered.OwnedKnowledge, namespace string) error {
	return knowledgeRefusal(writer.Covered(ctx, namespace))
}

func knowledgeRefusal(err error) error {
	if errors.Is(err, metered.ErrNoBAA) {
		return invalidRequest(err.Error())
	}
	return err
}

// postedDocument is a document and the passages it was cut into.
type postedDocument struct {
	store.KnowledgeDocument
	passages []knowledge.Document
}

func toKnowledgeDocuments(documents []postedDocument) []knowledge.Document {
	var passages []knowledge.Document
	for _, document := range documents {
		passages = append(passages, document.passages...)
	}
	return passages
}

// writeKnowledge writes documents and returns those to write again: a removal or an upload took
// their rows meanwhile, and may have met their passages. With an error it returns those not
// finished.
//
// Every row is saved before the passages, counting the old version's passages as well as the
// new one's, so a write that stops part way leaves a listed document whose delete removes every
// passage either version wrote.
func (s *Server) writeKnowledge(
	ctx context.Context, writer metered.OwnedKnowledge, agentID, namespace string, documents []postedDocument,
	before map[string]store.KnowledgeDocument,
) ([]postedDocument, error) {
	for i := range documents {
		document := &documents[i].KnowledgeDocument
		document.State = store.KnowledgeDocumentPending
		if err := s.store.KnowledgeDocuments.Upsert(ctx, document); err != nil {
			return documents, err
		}
	}
	if err := writer.Upsert(ctx, namespace, toKnowledgeDocuments(documents)); err != nil {
		return documents, err
	}

	var overtaken []postedDocument
	for i := range documents {
		document := &documents[i].KnowledgeDocument
		was, had := before[document.Source]
		// What the base had, and what others wrote since.
		key := document.ObjectKey
		stale := ingest.IDs(document.Source, document.Passages, document.Covered)
		if document.Covered > document.Passages {
			// A post it shares the row with may have written some of them.
			document.ObjectKey = store.NewPost()
		}
		if err := writer.Delete(ctx, namespace, stale); err != nil {
			return append(overtaken, documents[i:]...), err
		}
		finished, err := s.store.KnowledgeDocuments.Finish(ctx, document, key)
		if err != nil {
			return append(overtaken, documents[i:]...), err
		}
		if !finished {
			overtaken = append(overtaken, documents[i])
			continue
		}
		action := store.AuditCreated
		var previous any
		if had {
			action = store.AuditUpdated
			previous = toAuditedKnowledge(was)
		}
		s.audit(ctx, auditRecord{
			ResourceType: store.AuditKnowledge, ResourceID: document.ID, ResourceName: document.Source,
			AgentID: agentID, Action: action,
			Changes: auditDiff(previous, toAuditedKnowledge(*document)),
		})
	}
	return overtaken, nil
}

// knowledgeWriteFailed is why a failed document failed, as its row tells the customer. The
// provider's own error names the internal namespace, so it is logged with the request instead.
const knowledgeWriteFailed = "the router could not write all passages: send the document again or delete it"

// failKnowledge marks documents whose write stopped part way as failed, still counting every
// passage either version may have written. One removed meanwhile is listed again, as its
// passages may be written. It outlives the request, since a caller that hung up is one way a
// write stops.
func (s *Server) failKnowledge(ctx context.Context, documents []postedDocument) {
	ctx, cancel := detachedWrite(ctx)
	defer cancel()
	for _, document := range documents {
		document.State, document.Error, document.ErrorCode = store.KnowledgeDocumentFailed, knowledgeWriteFailed, errcode.InternalError
		if err := s.store.KnowledgeDocuments.Upsert(ctx, &document.KnowledgeDocument); err != nil {
			s.logger.Warn("could not mark a knowledge document failed", "source", document.Source, "error", err)
			return
		}
	}
}

// toAuditedKnowledge is a document as a change records it: the text, because that is what
// somebody edited, and the namespace it was filed under. The passage count is left out,
// since it is the router's arithmetic rather than anybody's edit.
func toAuditedKnowledge(document store.KnowledgeDocument) map[string]any {
	return map[string]any{
		"namespace": document.Namespace,
		"source":    document.Source,
		"text":      document.Text,
	}
}

// agentOfKnowledge is the agent a knowledge base belongs to, so a change to what an agent
// reads is on that agent's own history. A directory sync names the base after the agent, so
// the name is the link; a base filled under a name no agent goes by belongs to none, and
// the change is recorded against the app instead.
func (s *Server) agentOfKnowledge(ctx context.Context, customerID, namespace string) string {
	if s.store == nil || namespace == "" {
		return ""
	}
	config, err := s.store.AgentConfigs.GetByName(ctx, customerID, namespace)
	if err != nil {
		return ""
	}
	return config.ID
}

// forgetKnowledge removes every document in a knowledge base that is not among these,
// which is what a synced directory losing a file means. With files nil the directory did not
// say which files it holds, so every uploaded file is kept: a client that does not upload
// them, such as an SDK syncing at launch, would otherwise remove what another uploaded.
func (s *Server) forgetKnowledge(
	ctx context.Context, customerID, namespace string, documents []KnowledgeDocument, files *[]KnowledgeFileDigest,
) ([]SyncChange, error) {
	kept := make(map[string]struct{}, len(documents))
	for _, document := range documents {
		if strings.TrimSpace(document.Text) != "" {
			kept[strings.TrimSpace(document.Source)] = struct{}{}
		}
	}
	for _, file := range derefKnowledgeFiles(files) {
		kept[strings.TrimSpace(file.Source)] = struct{}{}
	}

	var removed []SyncChange
	stored, err := s.store.KnowledgeDocuments.Select(ctx, customerID, store.KnowledgeDocumentFilter{Namespace: namespace})
	if err != nil {
		return nil, err
	}
	for _, document := range stored {
		if _, ok := kept[document.Source]; ok {
			continue
		}
		if files == nil && uploadedDocument(document) {
			continue
		}
		if err := s.removeKnowledgeDocument(ctx, document); err != nil {
			return nil, err
		}
		removed = append(removed, SyncChange{Kind: changedKnowledge, Name: document.Source, Action: syncRemoved})
	}
	return removed, nil
}

// declaredFiles is how a knowledge base stands against the files a sync declared.
type declaredFiles struct {
	// missing are the sources to upload: never uploaded, uploaded with other content, posted
	// as text, or failed for a reason that may pass.
	missing []string
	// unreadable are warnings for the files held with the declared content that failed for a
	// reason of their own, such as a password or no text: uploaded again they fail again, so
	// they are not asked for until their content changes.
	unreadable []string
	// stray is whether an uploaded file is there that no declared file names.
	stray bool
}

// drifted reports whether the base no longer matches what was declared.
func (d declaredFiles) drifted() bool { return len(d.missing) > 0 || d.stray }

// compareDeclaredFiles compares the files a sync declared with its knowledge base.
func (s *Server) compareDeclaredFiles(
	ctx context.Context, customerID, namespace string, files []KnowledgeFileDigest,
) (declaredFiles, error) {
	result := declaredFiles{missing: []string{}}
	stored, err := s.store.KnowledgeDocuments.Select(ctx, customerID, store.KnowledgeDocumentFilter{Namespace: namespace})
	if err != nil {
		return result, err
	}
	held := make(map[string]store.KnowledgeDocument, len(stored))
	for _, document := range stored {
		held[document.Source] = document
	}
	declared := make(map[string]struct{}, len(files))
	for _, file := range files {
		source := strings.TrimSpace(file.Source)
		if _, seen := declared[source]; seen {
			continue
		}
		declared[source] = struct{}{}
		document, ok := held[source]
		switch {
		case !ok || document.Sha256 != file.Sha256:
			result.missing = append(result.missing, source)
		case document.State != store.KnowledgeDocumentFailed:
		case unreadableFile(document):
			result.unreadable = append(result.unreadable, "knowledge file "+source+" cannot be read: "+document.Error)
		default:
			result.missing = append(result.missing, source)
		}
	}
	for _, document := range stored {
		if _, ok := declared[document.Source]; !ok && uploadedDocument(document) {
			result.stray = true
		}
	}
	slices.Sort(result.missing)
	slices.Sort(result.unreadable)
	return result, nil
}

// unreadableFile reports whether a document failed for a reason of its file's own, which the
// same file uploaded again meets again.
func unreadableFile(document store.KnowledgeDocument) bool {
	return document.ErrorCode == errcode.DocumentUnreadable || document.ErrorCode == errcode.DocumentTooLarge
}

// uploadedDocument reports whether a document came from an uploaded file rather than posted
// text. Posted text is always stored as text/markdown, so a file uploaded before digests were
// kept is told by its type; one uploaded as Markdown then is not, and reads as posted text.
func uploadedDocument(document store.KnowledgeDocument) bool {
	return document.Sha256 != "" || (document.ContentType != "" && document.ContentType != "text/markdown")
}

// removeAttempts bounds a removal whose source an upload, a post or a read keeps writing.
const removeAttempts = 5

// postAttempts bounds a post whose documents removals keep taking. It is more than one removal
// can take a document: once an attempt, and once more when the last one fails.
const postAttempts = removeAttempts + 2

// removeKnowledgeDocument deletes a document's passages and then its row. The passages go
// first: a document we have forgotten but are still answering out of is the failure worth
// avoiding.
//
// A read of its file can write passages while they are deleted, and the file can be uploaded or
// its text posted again. Each changes the key the removal holds the row under, so the row is
// deleted only if it still holds it, and otherwise the passages are deleted again.
func (s *Server) removeKnowledgeDocument(ctx context.Context, document store.KnowledgeDocument) (err error) {
	owned := s.knowledgeFor(ctx, document.CustomerID, "")
	taken, rewritten := false, false
	defer func() {
		if err == nil || !taken {
			return
		}
		// The document is marked failed for a caller that hung up as well. On the first
		// attempt a file uploaded meanwhile is left to its read. A later attempt may have
		// deleted what a read not yet finished wrote, so its file is let go of too.
		held, cancel := detachedWrite(ctx)
		defer cancel()
		var markErr error
		if rewritten {
			_, _, markErr = s.store.KnowledgeDocuments.Take(held, document.CustomerID, document.ID)
		} else {
			markErr = s.store.KnowledgeDocuments.FailRemoval(held, document.CustomerID, document.ID)
		}
		if markErr != nil && !errors.Is(markErr, store.ErrNoKnowledgeDocument) {
			s.logger.Warn("could not mark a knowledge document whose removal failed", "id", document.ID, "error", markErr)
		}
	}()
	for range removeAttempts {
		key, passages, err := s.store.KnowledgeDocuments.Take(ctx, document.CustomerID, document.ID)
		if errors.Is(err, store.ErrNoKnowledgeDocument) {
			// Another removal of it finished first.
			return nil
		}
		if err != nil {
			return err
		}
		taken = true
		if err := owned.Delete(ctx, document.Namespace, ingest.IDs(document.Source, 0, passages)); err != nil {
			return err
		}
		removed, err := s.forgetKnowledgeDocument(ctx, document, key)
		if err != nil || removed {
			return err
		}
		rewritten = true
	}
	return conflict(fmt.Sprintf("the knowledge document with ID %q changed while the router deleted it: delete it again", document.ID))
}

// forgetKnowledgeDocument deletes the row of a document whose passages are gone, its file and
// records the removal, and reports whether the removal still held the row. It outlives the
// request: past the passages, a caller that hung up must not leave the rest undone.
func (s *Server) forgetKnowledgeDocument(ctx context.Context, document store.KnowledgeDocument, key string) (bool, error) {
	ctx, cancel := detachedWrite(ctx)
	defer cancel()
	removed, err := s.store.KnowledgeDocuments.Delete(ctx, document.CustomerID, document.ID, key)
	if err != nil || !removed {
		return false, err
	}
	if s.knowledgeFiles != nil {
		if err := s.knowledgeFiles.Forget(ctx, document); err != nil {
			s.logger.Warn("could not delete the file of a removed knowledge document", "id", document.ID, "error", err)
		}
	}
	s.audit(ctx, auditRecord{
		ResourceType: store.AuditKnowledge, ResourceID: document.ID, ResourceName: document.Source,
		AgentID: s.agentOfKnowledge(ctx, document.CustomerID, document.Namespace),
		Action:  store.AuditDeleted,
		Changes: auditDiff(toAuditedKnowledge(document), nil),
	})
	return true, nil
}

// knowledgeFor is the knowledge base as the request reads and writes it: every call is a
// knowledge row of the customer's, under the key and user that asked, done in region. The
// knowledge API's name none, and go where the base is kept; a sync's are its agent's.
func (s *Server) knowledgeFor(ctx context.Context, customerID, region string) metered.OwnedKnowledge {
	return s.knowledge.For(routing.Owner{CustomerID: customerID, Attribution: routing.AttributionFrom(ctx), Region: region})
}

// knowledgeOwner is the owner for work on namespace, inheriting HIPAA whenever a live agent
// bound to namespace has hipaa set so uploads, text ingests and web page crawls respect agent-
// level HIPAA even when the app policy does not set it.
func (s *Server) knowledgeOwner(ctx context.Context, customerID, region, namespace string) (routing.Owner, error) {
	owner := routing.Owner{CustomerID: customerID, Attribution: routing.AttributionFrom(ctx), Region: region}
	if !owner.HIPAA && s.store != nil && namespace != "" {
		hipaa, err := s.store.AgentConfigs.NamespaceHIPAA(ctx, customerID, namespace)
		if err != nil {
			return routing.Owner{}, err
		}
		owner.HIPAA = hipaa
	}
	return owner, nil
}

// toIndexedKnowledgeDocument is the stored row as the API describes it.
func toIndexedKnowledgeDocument(document store.KnowledgeDocument) IndexedKnowledgeDocument {
	state := KnowledgeDocumentState(document.State)
	if state == "" {
		state = KnowledgeDocumentStateIndexed
	}
	return IndexedKnowledgeDocument{
		Id:          document.ID,
		Namespace:   document.Namespace,
		Source:      document.Source,
		Passages:    document.Passages,
		State:       state,
		Error:       optional(document.Error),
		ErrorCode:   optional(document.ErrorCode),
		Pages:       document.Pages,
		ContentType: document.ContentType,
		Bytes:       document.Bytes,
		CreatedAt:   document.CreatedAt,
		UpdatedAt:   document.UpdatedAt,
	}
}

// registerKnowledge declares the operations served in knowledge.go.
func (s *Server) registerKnowledge(route *apirouting.Router) {
	route.Post("/agents/knowledge", apirouting.LegacyHumaController(huma.Operation{
		OperationID:     "ingestKnowledge",
		MaxBodyBytes:    MaxKnowledgeBody,
		BodyReadTimeout: uploadReadTimeout,
		Summary:         "Add documents to a knowledge base",
		Description: "Adds documents to a knowledge base. An agent that has this namespace in knowledge_namespace " +
			"of its config can look up the passages. The router splits each document into passages. If you add a document with the " +
			"same source again, its new passages replace its old passages. The router skips a document that has " +
			"only whitespace. If a document is deleted during the write, the response is a 409: send the request " +
			"again. A client device cannot call it.",
		Responses: map[string]*huma.Response{
			"200": {Description: "The router wrote the passages"},
		},
		Errors: []int{http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden, http.StatusConflict},
	}, s.ingestKnowledge))
	route.Delete("/agents/knowledge", apirouting.LegacyHumaController(huma.Operation{
		OperationID: "deleteKnowledge",
		Summary:     "Delete a knowledge base",
		Description: "Deletes a knowledge base with its passages, documents and web pages. You cannot undo the delete. " +
			"If an agent config uses the knowledge base, the response is a 409 with the names of the agent configs. " +
			"If the knowledge base changes while the router deletes it, the response is a 409: delete it again. " +
			"If the knowledge base does not exist, the response is a 404. A client device cannot call it.",
		DefaultStatus: http.StatusNoContent,
		Responses: map[string]*huma.Response{
			"204": {Description: "The knowledge base is deleted"},
		},
		Errors: []int{http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound,
			http.StatusConflict},
	}, s.deleteKnowledge))
	route.Get("/agents/knowledge/documents", apirouting.LegacyHumaController(huma.Operation{
		OperationID: "listKnowledgeDocuments",
		Summary:     "List knowledge documents",
		Description: "Lists the knowledge documents of the app, with one item for each source. The list includes " +
			"documents from /v1/agents/knowledge, uploaded files and documents from the knowledge folder of an agent " +
			"directory. To list web pages, use /v1/agents/knowledge/urls. A client device cannot call it.",
		Responses: map[string]*huma.Response{
			"200": {Description: "The documents, most recently updated first"},
		},
		Errors: []int{http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden},
	}, s.listKnowledgeDocuments))
	route.Get("/agents/knowledge/documents/{id}", apirouting.LegacyHumaController(huma.Operation{
		OperationID: "getKnowledgeDocument",
		Summary:     "Get a knowledge document",
		Description: "Returns a knowledge document with its text. To change the document, add it again with the same " +
			"source. A client device cannot call it.",
		Responses: map[string]*huma.Response{
			"200": {Description: "The document"},
		},
		Errors: []int{http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound},
	}, s.getKnowledgeDocument))
	route.Delete("/agents/knowledge/documents/{id}", apirouting.LegacyHumaController(huma.Operation{
		OperationID: "deleteKnowledgeDocument",
		Summary:     "Delete a knowledge document",
		Description: "Deletes a knowledge document and its passages. The agent then cannot find the passages. " +
			"If the document changes while the router deletes it, the response is a 409 and the document gets the " +
			"state failed. Delete the document again. A client device cannot call it.",
		DefaultStatus: http.StatusNoContent,
		Responses: map[string]*huma.Response{
			"204": {Description: "The document and its passages are deleted"},
		},
		Errors: []int{http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound,
			http.StatusConflict},
	}, s.deleteKnowledgeDocument))
	route.Get("/agents/knowledge/documents/{id}/passages", apirouting.LegacyHumaController(huma.Operation{
		OperationID: "listKnowledgeDocumentPassages",
		Summary:     "List the passages of a knowledge document",
		Description: "Lists the passages of a knowledge document in order. These are the passages that the agent finds in a lookup. " +
			"A client device cannot call it.",
		Responses: map[string]*huma.Response{
			"200": {Description: "The passages"},
		},
		Errors: []int{http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound},
	}, s.listKnowledgeDocumentPassages))
}

type ingestKnowledgeRequest struct {
	Body IngestKnowledgeRequest
}

type ingestKnowledgeResponse struct {
	Body IngestedKnowledge
}

type deleteKnowledgeRequest struct {
	Namespace string `query:"namespace" required:"true" doc:"The namespace of the knowledge base."`
}

type listKnowledgeDocumentsRequest struct {
	Namespace optionalParam[string] `query:"namespace" doc:"The namespace of a knowledge base. By default, the list has the documents of all knowledge bases."`
}

type listKnowledgeDocumentsResponse struct {
	Body []IndexedKnowledgeDocument `nullable:"false"`
}

type getKnowledgeDocumentRequest struct {
	Id string `path:"id" doc:"The ID of the knowledge document."`
}

type getKnowledgeDocumentResponse struct {
	Body IndexedKnowledgeDocument
}

type deleteKnowledgeDocumentRequest struct {
	Id string `path:"id" doc:"The ID of the knowledge document."`
}

type listKnowledgeDocumentPassagesRequest struct {
	Id string `path:"id" doc:"The ID of the knowledge document."`
}

type listKnowledgeDocumentPassagesResponse struct {
	Body []KnowledgePassage `nullable:"false"`
}

// IndexedKnowledgeDocument is the IndexedKnowledgeDocument schema.
type IndexedKnowledgeDocument struct {
	Bytes       int64                  `json:"bytes" doc:"The size of the uploaded file or of the added text, in bytes. It is 0 for old documents."`
	ContentType string                 `json:"content_type" doc:"The content type of the uploaded file, or text/markdown for added text. It is empty for old documents." example:"application/pdf"`
	CreatedAt   time.Time              `json:"created_at"`
	Error       *string                `json:"error,omitempty" doc:"The reason why the document failed. It is for the person who added the document. The router could not read the file, write all passages or finish a delete, or an older version of the document wrote over some passages. The router sets it during the retries and after the last attempt."`
	ErrorCode   *string                `json:"error_code,omitempty" doc:"The code of the error, so that a caller can select an action. It is a code of the error envelope, for example document_unreadable, document_too_large, insufficient_credits or unavailable. With unavailable, the router could not read the document and reads it again. It is absent when error is absent. An older document can have error and no error_code."`
	Id          string                 `json:"id"`
	Namespace   string                 `json:"namespace"`
	Pages       int                    `json:"pages" doc:"The number of pages in the uploaded file. It is 0 for text and for a file with no pages, for example a spreadsheet."`
	Passages    int                    `json:"passages" doc:"The number of passages from the last split. While the router reads a new upload of the file, the agent can still find the old passages. For a pending or failed document, it can include the passages of the previous version. A delete removes all of them. If newer text or a newer file replaced the document during a read, it can be too high until the next write."`
	Source      string                 `json:"source" doc:"The source of the document. The router uses it to identify the passages of the document." example:"pricing.md"`
	State       KnowledgeDocumentState `json:"state"`
	Text        *string                `json:"text,omitempty" doc:"The text of the document in Markdown, from the last request that added it or the last read of its file. Each page of a file starts with a <!-- page N --> comment. Only getKnowledgeDocument returns it. It is absent for old documents."`
	UpdatedAt   time.Time              `json:"updated_at" doc:"The time of the last write."`
}

func (*IndexedKnowledgeDocument) TransformSchema(_ huma.Registry, schema *huma.Schema) *huma.Schema {
	schema.Properties["passages"].Format = ""
	schema.Properties["pages"].Format = ""
	return schema
}

// KnowledgeDocumentState Where the document has got to. Pending is an uploaded file waiting to be read or being read, or posted text whose passages are being written; text that stays pending was cut off and is fixed by posting it again. Failed is a file that could not be read, posted text whose write stopped part way, a document whose removal did not finish, or one whose passages a read of a removed document of its source may have written over, and error says why: the passages still stored can be looked up, and posting or uploading the document again or deleting it fixes it.
type KnowledgeDocumentState string

// Defines values for KnowledgeDocumentState.
const (
	KnowledgeDocumentStateFailed  KnowledgeDocumentState = "failed"
	KnowledgeDocumentStateIndexed KnowledgeDocumentState = "indexed"
	KnowledgeDocumentStatePending KnowledgeDocumentState = "pending"
)

// Valid indicates whether the value is a known member of the KnowledgeDocumentState enum.
func (e KnowledgeDocumentState) Valid() bool {
	switch e {
	case KnowledgeDocumentStateFailed, KnowledgeDocumentStateIndexed, KnowledgeDocumentStatePending:
		return true
	default:
		return false
	}
}

func (KnowledgeDocumentState) Schema(registry huma.Registry) *huma.Schema {
	return namedEnum(registry, "KnowledgeDocumentState", "The state of a knowledge document. With pending, the router "+
		"waits to read the uploaded file, reads it, or writes the passages of added text. If added text does not leave pending, "+
		"the write stopped: add the text again. With indexed, the agent can find the passages of the document. With "+
		"failed, error has the reason. The agent can still find the stored passages. To fix a failed document, add or "+
		"upload it again, or delete it.", "pending", "indexed", "failed")
}

// IngestKnowledgeRequest is the IngestKnowledgeRequest schema.
type IngestKnowledgeRequest struct {
	ChunkSize *int                `json:"chunk_size,omitempty" doc:"The maximum size of a passage, in bytes. A longer code block or line stays in one passage. Defaults to 1200. The value 0 means 1200. A value lower than the minimum of the router (500 by default) becomes the minimum."`
	Documents []KnowledgeDocument `json:"documents" minItems:"1" nullable:"false"`
	Namespace string              `json:"namespace" doc:"The namespace of the knowledge base. To use the knowledge base, set this value in knowledge_namespace of an agent config." example:"docs"`
}

func (*IngestKnowledgeRequest) TransformSchema(_ huma.Registry, schema *huma.Schema) *huma.Schema {
	schema.Properties["chunk_size"].Format = ""
	return schema
}

// IngestedKnowledge is the IngestedKnowledge schema.
type IngestedKnowledge struct {
	Documents int    `json:"documents" doc:"The number of documents that the router read."`
	Namespace string `json:"namespace"`
	Passages  int    `json:"passages" doc:"The number of passages from the documents."`
}

func (*IngestedKnowledge) TransformSchema(_ huma.Registry, schema *huma.Schema) *huma.Schema {
	schema.Properties["documents"].Format = ""
	schema.Properties["passages"].Format = ""
	return schema
}
