// Package files reads the files a business uploads to a knowledge base, a PDF manual or a
// Word handbook, into the passages a lookup finds.
//
// A file is read in the background rather than in the request that sent it. A 50 MB manual
// takes seconds to read, and minutes when its pages are scans that are read from their
// pictures, so the upload is kept in the knowledge bucket, its document recorded as pending,
// and a task queued on asynq. The worker reads the file into Markdown with extract, has each
// scanned page, each page with charts or diagrams on it and each picture in it read by the
// OCR router, so what a figure shows is in the passages too, writes the passages as a posted
// document's are written, and deletes the file: the bucket only ever holds what is still
// to be read.
package files

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/hibiken/asynq"

	"github.com/GetStream/Vision-Agents/acceleration/internal/blob"
	"github.com/GetStream/Vision-Agents/acceleration/internal/config"
	"github.com/GetStream/Vision-Agents/acceleration/internal/errcode"
	"github.com/GetStream/Vision-Agents/acceleration/internal/knowledge"
	"github.com/GetStream/Vision-Agents/acceleration/internal/knowledge/extract"
	"github.com/GetStream/Vision-Agents/acceleration/internal/knowledge/files/tasks"
	"github.com/GetStream/Vision-Agents/acceleration/internal/knowledge/ingest"
	"github.com/GetStream/Vision-Agents/acceleration/internal/metered"
	"github.com/GetStream/Vision-Agents/acceleration/internal/ocrrouter"
	"github.com/GetStream/Vision-Agents/acceleration/internal/policy"
	"github.com/GetStream/Vision-Agents/acceleration/internal/routing"
	"github.com/GetStream/Vision-Agents/acceleration/internal/session"
	"github.com/GetStream/Vision-Agents/acceleration/internal/stack"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
	"github.com/GetStream/Vision-Agents/acceleration/internal/tasks"
	"github.com/GetStream/Vision-Agents/acceleration/internal/tasks/asynqbackend"
)

// TaskRead is the task that reads one uploaded file into its knowledge base.
const TaskRead = filestasks.TypeReadFile

// MaxBytes is the largest file one upload takes: a manual of a few hundred pages with its
// pictures in it.
const MaxBytes = 50 << 20

// MaxScannedPages is the most pages of one file read from their pictures. Each costs a
// fraction of a cent and a few seconds, and a file of more scans than this is better split
// than read for most of an hour.
const MaxScannedPages = 500

// MaxPictureReads is the most pictures of one file a model reads: its scanned pages first,
// then its pages with figures on them, then the pictures it holds. A file with more is
// read with the rest of its figures left out, rather than refused.
const MaxPictureReads = 500

// FiguresTarget is the shortcut a file's pictures are read through: models that can say
// what a chart or a diagram shows, and Mistral OCR for a scan's text when none answers.
const FiguresTarget = "ocr-figures"

const (
	// defaultQueue is a queue of its own: an asynq worker given a task it has no handler for
	// fails it, so the files and the urls are not read from one queue.
	defaultQueue = "knowledge-files"
	// overtakenTimeout bounds what a read does with passages of a document that was removed.
	overtakenTimeout = 30 * time.Second
	// writeAttempts bounds a read whose passages are met by removals or by older reads.
	writeAttempts = 3
	// concurrency is how many files are read at once. A PDF is read in an engine of its own
	// with up to 512 MiB, so few.
	concurrency = 2
)

// Reader reads a page from its picture. *ocrrouter.Router is one.
type Reader interface {
	Read(ctx context.Context, request ocrrouter.Request) (ocrrouter.Reading, error)
}

// Options configures a Service. Either Tasks (preferred, shared internal/tasks runtime)
// or Redis (standalone test setup) must be set. Everything else but OCR is required.
type Options struct {
	Store *store.Store
	// Tasks is the shared task manager (preferred). When set, Service owns no private
	// asynq.Server; the caller registers filestasks.Register on the shared Registry.
	Tasks tasks.Manager
	// Redis is the broker used only when Tasks is nil (standalone test setup).
	Redis asynq.RedisConnOpt
	// Bucket keeps a file until it is read.
	Bucket *blob.Bucket
	// Extractor reads the files. The service owns it, and Close releases it.
	Extractor *extract.Extractor
	// Knowledge is where the passages are written, each call recorded under the key that
	// uploaded the file.
	Knowledge *metered.Knowledge
	// OCR reads scanned pages and figures. Without it, a file with no text but its scans
	// is refused, and figures are left out.
	OCR Reader
	// ChunkSize is how much of a file goes in one passage. Zero is the ingest default.
	ChunkSize int
	// Limits bound how much larger a file's passages can be than the file.
	Limits ingest.Limits
	// CheckInterval overrides polling/retry intervals in standalone test mode.
	CheckInterval time.Duration
	// Queue overrides the queue prefix in standalone test mode.
	Queue  string
	Logger *slog.Logger
}

// Service takes uploads and processes ReadFile tasks.
type Service struct {
	store     *store.Store
	tasks     tasks.Manager
	owned     *asynqbackend.Backend
	bucket    *blob.Bucket
	extractor *extract.Extractor
	knowledge *metered.Knowledge
	ocr       Reader
	chunkSize int
	limits    ingest.Limits
	logger    *slog.Logger
}

// New validates the options and returns a Service.
func New(options Options) (*Service, error) {
	switch {
	case options.Store == nil:
		return nil, errors.New("files: a store is required")
	case options.Tasks == nil && options.Redis == nil:
		return nil, errors.New("files: a task manager or redis to queue the reads on is required")
	case options.Bucket == nil:
		return nil, errors.New("files: a bucket to keep the files in is required")
	case options.Extractor == nil:
		return nil, errors.New("files: something has to read the files")
	case options.Knowledge == nil:
		return nil, errors.New("files: a knowledge base is required")
	}
	if options.ChunkSize <= 0 {
		options.ChunkSize = ingest.DefaultChunk
	}
	if options.Logger == nil {
		options.Logger = slog.Default()
	}

	s := &Service{
		store:     options.Store,
		tasks:     options.Tasks,
		bucket:    options.Bucket,
		extractor: options.Extractor,
		knowledge: options.Knowledge,
		ocr:       options.OCR,
		chunkSize: options.ChunkSize,
		limits:    options.Limits,
		logger:    options.Logger,
	}

	if s.tasks == nil {
		reg := tasks.NewRegistry()
		filestasks.Register(reg, filestasks.Deps{Reader: s})
		cfg := config.Defaults().Async
		cfg.Backend = config.AsyncBackendAsynq
		cfg.Scope = config.AsyncScopeShard
		cfg.Worker.Enabled = true
		cfg.Worker.Queues = []string{string(tasks.QueueKnowledgeFiles)}
		cfg.Worker.Concurrency = concurrency
		cfg.Worker.QueueConcurrency = map[string]int{string(tasks.QueueKnowledgeFiles): concurrency}
		cfg.Scheduler.Enabled = false
		prefix := ""
		if options.Queue != "" && options.Queue != defaultQueue {
			prefix = options.Queue + ":"
		}
		backend, err := asynqbackend.New(asynqbackend.Options{
			Config:        cfg,
			Registry:      reg,
			ShardRedis:    options.Redis,
			QueuePrefix:   prefix,
			CheckInterval: options.CheckInterval,
			Metrics:       tasks.NewMetrics(nil),
			Logger:        options.Logger,
		})
		if err != nil {
			return nil, err
		}
		s.owned = backend
		s.tasks = tasks.NewManager(backend)
	}
	return s, nil
}

// Start begins reading queued files when Service owns a standalone worker (test mode).
// When wired via Options.Tasks, the shared asynqbackend.Runtime owns worker lifecycle.
func (s *Service) Start() error {
	if s.owned == nil {
		return nil
	}
	return s.owned.Start(context.Background())
}

// Close releases the extractor and any standalone worker owned by Service.
func (s *Service) Close() error {
	var err error
	if s.owned != nil {
		err = s.owned.Close()
	}
	return errors.Join(err, s.extractor.Close())
}

// Upload is a file sent to a knowledge base.
type Upload struct {
	CustomerID string
	Namespace  string
	// Source is what the passages are keyed by, the file's name unless the sender named it.
	Source string
	// ContentType is the file's type as the sender named it. The file is read by its bytes.
	ContentType string
	// Body is the file, which the caller caps at MaxBytes.
	Body io.Reader
}

// ErrEmpty is a file with nothing in it.
var ErrEmpty = errors.New("files: the file is empty")

// Upload keeps the file, records its document as pending and queues it to be read, for
// whoever ctx says sent it. A file whose first bytes are no format that can be read is
// refused with an *extract.Error before anything is kept. The document comes back with the
// passages it still has from before, which a lookup finds until the file's replace them.
func (s *Service) Upload(ctx context.Context, upload Upload) (store.KnowledgeDocument, error) {
	body := bufio.NewReaderSize(upload.Body, extract.SniffBytes)
	head, err := body.Peek(extract.SniffBytes)
	if err != nil && !errors.Is(err, io.EOF) {
		return store.KnowledgeDocument{}, err
	}
	if len(head) == 0 {
		return store.KnowledgeDocument{}, stack.Wrap(ErrEmpty)
	}
	if err := extract.Sniff(head); err != nil {
		s.logger.InfoContext(ctx, "refused a file for a knowledge base", "source", upload.Source, "error", err)
		return store.KnowledgeDocument{}, err
	}

	key := objectKey(upload.CustomerID, upload.Source)
	// The digest is taken as the file is kept, so a sync can tell the file in its folder from
	// another one of the same name without the file being sent again.
	digest := sha256.New()
	written, err := s.bucket.Write(ctx, key, upload.ContentType, io.TeeReader(body, digest))
	if err != nil {
		return store.KnowledgeDocument{}, err
	}
	document := store.KnowledgeDocument{
		CustomerID:  upload.CustomerID,
		Namespace:   upload.Namespace,
		Source:      upload.Source,
		ContentType: upload.ContentType,
		Bytes:       written,
		Sha256:      hex.EncodeToString(digest.Sum(nil)),
		ObjectKey:   key,
	}
	if err := s.store.KnowledgeDocuments.Pend(ctx, &document); err != nil {
		return store.KnowledgeDocument{}, errors.Join(err, s.bucket.Delete(context.WithoutCancel(ctx), key))
	}
	if err := s.enqueue(ctx, document); err != nil {
		_, failErr := s.store.KnowledgeDocuments.Fail(context.WithoutCancel(ctx), document.CustomerID, document.ID, key,
			"the router could not start to read the file: upload it again", errcode.InternalError, true)
		return store.KnowledgeDocument{}, errors.Join(err, failErr, s.bucket.Delete(context.WithoutCancel(ctx), key))
	}
	return document, nil
}

// Forget deletes the file of a document removed before it was read. The read finds the
// document gone and stops; this frees the bucket sooner.
func (s *Service) Forget(ctx context.Context, document store.KnowledgeDocument) error {
	if !document.WaitsForFile() {
		return nil
	}
	return s.bucket.Delete(ctx, document.ObjectKey)
}

// objectKey is where an upload is kept: under its customer, so a bucket listing reads as
// whose files are waiting, and under an id of its own, so a second upload of one source
// is a second file and the read of the first can tell it was overtaken.
func objectKey(customerID, source string) string {
	name := path.Base(strings.ReplaceAll(source, "\\", "/"))
	if name == "." || name == ".." || name == "/" || name == "" {
		name = "file"
	}
	return customerID + "/" + uuid.NewString() + "/" + name
}

// uploadOrigin is whose work a read is when no key was carried in the task.
var uploadOrigin = routing.JobOrigin("upload")

func ownerOf(p filestasks.ReadFile) routing.Owner {
	owner := routing.Owner{CustomerID: p.CustomerID}
	if p.Attribution != nil {
		owner.Attribution = *p.Attribution
	}
	if owner.APIKey == "" {
		owner.APIKey = uploadOrigin
	}
	return owner
}

func (s *Service) enqueue(ctx context.Context, document store.KnowledgeDocument) error {
	queued := filestasks.ReadFile{CustomerID: document.CustomerID, ID: document.ID, ObjectKey: document.ObjectKey}
	if asked := routing.AttributionFrom(ctx); asked.APIKey != "" {
		queued.Attribution = &asked
	}
	if _, err := s.tasks.Publish(ctx, queued, tasks.WithTaskID(document.ObjectKey)); err != nil {
		return stack.Wrap(fmt.Errorf("files: queue a read of %s: %w", document.Source, err))
	}
	return nil
}

// errOvertaken ends a read of a file whose document was removed, or uploaded or posted
// again, while it waited or was read.
var errOvertaken = errors.New("files: the document no longer waits for this file")

// unreadable is a file that no attempt can read. It has the reason for its sender and the code.
type unreadable struct{ reason, code string }

func (u *unreadable) Error() string { return u.reason }

// unpaid is a read refused because the customer may not spend money now: no credit, a
// spend limit reached, a suspended organization. Unlike other errors its reason is the
// customer's to read, and it may pass, so it is tried again.
type unpaid struct{ err error }

func (u *unpaid) Error() string { return u.err.Error() }

func (u *unpaid) Unwrap() error { return u.err }

// why is the refusal as the customer reads it, without the package that made it, as the API
// answers it.
func (u *unpaid) why() string { return u.err.Error() }

// spendRefusals are the refusals of an admission that are the customer's own to read and to
// fix. A spend check that could not be shared is the router's, and reads as any other error.
var spendRefusals = []error{
	policy.ErrSuspended, policy.ErrNoCredits, policy.ErrSystemLimit, policy.ErrBudgetSpent, policy.ErrUserLimit,
}

// ProcessRead is the worker's half of an upload: it reads the file, writes its passages,
// records what happened and deletes the file. Implements filestasks.FileReader.
func (s *Service) ProcessRead(ctx context.Context, payload filestasks.ReadFile) error {
	forget := func() {
		if err := s.bucket.Delete(context.WithoutCancel(ctx), payload.ObjectKey); err != nil {
			s.logger.Warn("could not delete an uploaded file", "key", payload.ObjectKey, "error", err)
		}
	}

	document, err := s.waiting(ctx, payload)
	if errors.Is(err, errOvertaken) {
		forget()
		return nil
	}
	if err != nil {
		return err
	}

	owner := ownerOf(payload)
	if !owner.HIPAA && s.store != nil {
		hipaa, err := s.store.AgentConfigs.NamespaceHIPAA(ctx, payload.CustomerID, document.Namespace)
		if err != nil {
			return err
		}
		owner.HIPAA = hipaa
	}
	if owner.Region == "" {
		place, kept, err := s.knowledge.Place(ctx, payload.CustomerID, document.Namespace)
		if err != nil {
			return err
		}
		if kept {
			owner.Region = place.Region
		}
	}
	owned := s.knowledge.For(owner)
	ctx = routing.WithAttribution(ctx, owner.Attribution)
	err = s.read(ctx, owned, owner, payload, &document)
	if errors.Is(err, errOvertaken) {
		forget()
		return nil
	}
	if err == nil {
		forget()
		s.logger.Info("read a file into a knowledge base",
			"source", document.Source, "namespace", document.Namespace,
			"pages", document.Pages, "passages", document.Passages)
		tasks.RecordResult(ctx, document)
		return nil
	}

	retried, _ := tasks.RetryCount(ctx)
	limit, _ := tasks.MaxRetry(ctx)
	var cannot *unreadable
	var refused *unpaid
	last := errors.As(err, &cannot) || retried >= limit
	// Only the reasons that are the customer's own are written for them: the rest, a
	// bucket path or a vendor's answer, stay in the log.
	reason, code := "the router tries again to read the file", errcode.Unavailable
	switch {
	case cannot != nil:
		reason, code = cannot.reason, cannot.code
	case errors.As(err, &refused):
		reason, code = refused.why(), policy.Code(refused.err)
	case last:
		reason, code = "the router could not read the file: upload it again", session.FailureCode(err)
	}
	s.logger.Warn("could not read a file into a knowledge base",
		"source", document.Source, "namespace", document.Namespace, "attempt", retried+1, "last", last, "error", err)
	if _, failErr := s.store.KnowledgeDocuments.Fail(ctx, payload.CustomerID, payload.ID, payload.ObjectKey, reason, code, last); failErr != nil {
		return errors.Join(err, failErr)
	}
	if !last {
		return err
	}
	forget()
	return nil
}

// waiting is the document, with errOvertaken when it no longer waits for the payload's file.
func (s *Service) waiting(ctx context.Context, payload filestasks.ReadFile) (store.KnowledgeDocument, error) {
	document, err := s.store.KnowledgeDocuments.Get(ctx, payload.CustomerID, payload.ID)
	if errors.Is(err, store.ErrNoKnowledgeDocument) {
		return store.KnowledgeDocument{}, errOvertaken
	}
	if err != nil {
		return store.KnowledgeDocument{}, err
	}
	if document.ObjectKey != payload.ObjectKey {
		return document, errOvertaken
	}
	return document, nil
}

// read reads the file, writes its passages, and removes what the document's last version
// left past the end of this one. Writing first means a lookup landing mid-update reads
// the new passages or the old ones rather than a gap.
func (s *Service) read(ctx context.Context, owned metered.OwnedKnowledge, owner routing.Owner, payload filestasks.ReadFile, document *store.KnowledgeDocument) error {
	// Reading scans and writing passages are paid for, so a customer whose write would be
	// refused is not read for.
	if err := owned.Covered(ctx, document.Namespace); err != nil {
		if errors.Is(err, metered.ErrNoBAA) {
			return &unreadable{reason: err.Error(), code: errcode.InvalidRequest}
		}
		return err
	}
	if err := owned.Admit(ctx); err != nil {
		if slices.ContainsFunc(spendRefusals, func(refusal error) bool { return errors.Is(err, refusal) }) {
			return &unpaid{err: err}
		}
		return err
	}
	data, err := s.bucket.Read(ctx, payload.ObjectKey)
	if err != nil {
		return err
	}
	read, err := s.extractor.Extract(ctx, document.Source, data)
	if err != nil {
		if reason, ok := extract.ReasonOf(err); ok {
			code := errcode.DocumentUnreadable
			if reason == extract.TooLarge {
				code = errcode.DocumentTooLarge
			}
			return fmt.Errorf("%w: %w", &unreadable{reason: refusal(reason, err), code: code}, err)
		}
		return err
	}
	if err := s.readPictures(ctx, owner, &read); err != nil {
		return err
	}

	markdown := read.Markdown()
	passages := ingest.Split(document.Source, markdown, s.chunkSize, s.limits)
	if len(passages) == 0 {
		return &unreadable{reason: "the file has no text", code: errcode.DocumentUnreadable}
	}

	document.Text = markdown
	document.Pages = pagesOf(read)
	for range writeAttempts {
		finished, err := s.write(ctx, owned, payload, document, passages)
		if err != nil || finished {
			return err
		}
	}
	return errWrittenOver
}

// errWrittenOver ends a read whose passages were met each time it wrote them.
var errWrittenOver = errors.New("files: the passages were met by other writes each time they were written")

// write writes a document's passages, and is false when the row no longer took them: they are to
// be written again, unless the next look finds it overtaken.
func (s *Service) write(
	ctx context.Context, owned metered.OwnedKnowledge, payload filestasks.ReadFile, document *store.KnowledgeDocument, passages []knowledge.Document,
) (bool, error) {
	// A read takes long enough for the document to be removed or replaced meanwhile, and
	// passages written for it then would bring it back. It is looked for again once
	// written, since it can go between the look and the write. The look also counts the
	// passages about to be written, so a write that stops part way is still deleted whole.
	covered, err := s.store.KnowledgeDocuments.Cover(ctx, payload.CustomerID, payload.ID, payload.ObjectKey, len(passages))
	if err != nil {
		return false, err
	}
	if !covered {
		return false, errOvertaken
	}
	// A write that failed may have written some of them.
	failed := owned.Upsert(ctx, document.Namespace, passages)
	// Looked at whatever ended the write, the read's time running out included: a retry no
	// longer knows what was written.
	after, cancel := context.WithTimeout(context.WithoutCancel(ctx), overtakenTimeout)
	defer cancel()
	current, err := s.waiting(after, payload)
	if errors.Is(err, errOvertaken) {
		return false, s.overtaken(after, owned, payload, current, document, len(passages))
	}
	if failed != nil {
		return false, failed
	}
	if err != nil {
		return false, err
	}
	// A file that got shorter would otherwise leave its old tail behind, still findable
	// and no longer in the file it claims to come from.
	tail := ingest.IDs(document.Source, len(passages), current.Passages)
	failed = owned.Delete(ctx, document.Namespace, tail)
	if failed == nil {
		document.Passages = len(passages)
		finished, err := s.store.KnowledgeDocuments.Finish(ctx, document, payload.ObjectKey)
		if finished {
			return true, nil
		}
		failed = err
	}
	// Whoever took the document since the look meets what was written. It does not know what was
	// deleted, also by a delete that failed.
	if len(tail) == 0 {
		return false, failed
	}
	last, stop := context.WithTimeout(context.WithoutCancel(ctx), overtakenTimeout)
	defer stop()
	if now, err := s.waiting(last, payload); errors.Is(err, errOvertaken) {
		return false, s.overtaken(last, owned, payload, now, document, len(passages))
	}
	return false, failed
}

// overtaken ends a read that wrote passages and then found the row, seen as now, no longer
// waits for its file. A removal still holding the row may have deleted the passages before they
// were written, so it is made to delete them again. With the row gone, or a removal that could
// not be told, they are taken back here. A newer write of the document, or of one made of its
// source since, keeps the row, which counts them too, and is written again if it has not finished,
// also when it began while they were taken back.
func (s *Service) overtaken(
	ctx context.Context, owned metered.OwnedKnowledge, payload filestasks.ReadFile, now store.KnowledgeDocument, read *store.KnowledgeDocument, passages int,
) error {
	kept, err := s.store.KnowledgeDocuments.Interrupt(ctx, payload.CustomerID, payload.ID, read.Namespace, read.Source, passages)
	if kept {
		return errOvertaken
	}
	// A base's delete holds documents that are found until the base is dropped.
	if err != nil && (!now.BeingRemoved() || now.State == store.KnowledgeDocumentIndexed) {
		return err
	}
	if err := owned.Delete(ctx, read.Namespace, ingest.IDs(read.Source, 0, passages)); err != nil {
		return fmt.Errorf("files: take back what was read for a document removed meanwhile: %w", err)
	}
	if _, err := s.store.KnowledgeDocuments.Interrupt(ctx, payload.CustomerID, payload.ID, read.Namespace, read.Source, passages); err != nil {
		return err
	}
	return errOvertaken
}

// readPictures has every scanned page read for its text and figures, every page with
// figures on it read for them, and every picture in the file read for what it shows, a
// few at a time, through FiguresTarget (ReadPictures). A file with scans and nothing to
// read them is refused only when the scans are all it has: the pages with text are still
// worth looking up.
//
// A scan that cannot be read fails the read, to be tried again, since the page's text is
// missing without it. A figure that cannot be read is left out: every model in
// FiguresTarget failed it, which is more likely the picture than an outage, and reading
// the file again would only pay for its scans twice.
func (s *Service) readPictures(ctx context.Context, owner routing.Owner, read *extract.Document) error {
	scanned := read.Scanned()
	if s.ocr == nil {
		if len(scanned) > 0 && len(scanned) == len(read.Pages) {
			return &unreadable{reason: "this deployment cannot read the scanned pages of the file: upload a copy with a text layer",
				code: errcode.DocumentUnreadable}
		}
		return nil
	}
	refusedSpend := func(err error) bool {
		return slices.ContainsFunc(spendRefusals, func(refusal error) bool { return errors.Is(err, refusal) })
	}
	err := ReadPictures(ctx, s.ocr, ocrrouter.Request{
		CustomerID: owner.CustomerID,
		Region:     owner.Region,
		Target:     FiguresTarget,
	}, read,
		PictureLimits{Scanned: MaxScannedPages, Reads: MaxPictureReads}, refusedSpend,
		s.logger.With("customer_id", owner.CustomerID))
	var tooMany *TooManyScansError
	switch {
	case errors.As(err, &tooMany):
		return &unreadable{reason: fmt.Sprintf("the file has %d scanned pages, more than the limit of %d: "+
			"split the file, or upload a copy with a text layer", tooMany.Scanned, tooMany.Limit),
			code: errcode.DocumentUnreadable}
	case refusedSpend(err):
		return &unpaid{err: spentOf(err)}
	}
	return err
}

// spentOf is the spend refusal err holds, which is what its customer is told.
func spentOf(err error) error {
	for _, refusal := range spendRefusals {
		if errors.Is(err, refusal) {
			return refusal
		}
	}
	return err
}

// pagesOf is how many pages the file had, 0 for one without pages.
func pagesOf(read extract.Document) int {
	pages := 0
	for _, page := range read.Pages {
		pages = max(pages, page.Number)
	}
	return pages
}

// refusal is what the sender of a file extract could not read is told.
func refusal(reason extract.Reason, err error) string {
	var pages extract.PageLimit
	switch {
	case reason == extract.Encrypted:
		return "the file has a password: upload a copy without the password"
	case reason == extract.Corrupt:
		return "the file is damaged: export it again and upload the new copy"
	case reason == extract.TooLarge && errors.As(err, &pages):
		return fmt.Sprintf("the file has more than %d pages: split it into smaller files", pages.Limit)
	case reason == extract.TooLarge:
		// Use the text of the error without the package name and without the reason that Error puts in front.
		var failed *extract.Error
		errors.As(err, &failed)
		return fmt.Sprintf("the file is too large: %v", failed.Err)
	default:
		return "the router cannot read the format of the file: upload a PDF, DOCX, DOC, XLSX, ODT, RTF, Markdown or text file"
	}
}

// Refusal is what the sender of a file refused at upload is told, for an error Upload
// returned, and false for an error that is not about the file.
func Refusal(err error) (string, bool) {
	if errors.Is(err, ErrEmpty) {
		return "the file is empty", true
	}
	if reason, ok := extract.ReasonOf(err); ok {
		return refusal(reason, err), true
	}
	return "", false
}
