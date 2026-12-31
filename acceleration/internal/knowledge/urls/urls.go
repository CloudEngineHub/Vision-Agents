// Package urls keeps a knowledge base filled from pages published elsewhere.
//
// Ingesting a document is a thing that happens once: somebody posts a handbook and it is
// cut into passages. A URL is a subscription instead, because the page behind it changes
// and nobody re-posts it. So this holds a row per url, remembers when each was last read
// and what it became, and can take one away again along with everything it wrote.
//
// Reading the page is the search provider's job rather than this one's: a crawler that
// renders JavaScript, handles PDFs and strips the navigation out is not worth writing
// twice, and Exa already returns a page as the markdown a knowledge base wants.
//
// A read is a task on an asynq queue in Redis rather than part of the request that asked
// for it. A live crawl takes seconds and sometimes fails for reasons that pass, so the
// caller gets the row back straight away and the worker retries what did not work.
package urls

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"strings"
	"time"

	"github.com/hibiken/asynq"

	"github.com/GetStream/Vision-Agents/acceleration/internal/config"
	"github.com/GetStream/Vision-Agents/acceleration/internal/egress"
	"github.com/GetStream/Vision-Agents/acceleration/internal/errcode"
	"github.com/GetStream/Vision-Agents/acceleration/internal/knowledge"
	"github.com/GetStream/Vision-Agents/acceleration/internal/knowledge/ingest"
	"github.com/GetStream/Vision-Agents/acceleration/internal/knowledge/urls/tasks"
	"github.com/GetStream/Vision-Agents/acceleration/internal/metered"
	"github.com/GetStream/Vision-Agents/acceleration/internal/policy"
	"github.com/GetStream/Vision-Agents/acceleration/internal/quote"
	"github.com/GetStream/Vision-Agents/acceleration/internal/routing"
	"github.com/GetStream/Vision-Agents/acceleration/internal/search"
	"github.com/GetStream/Vision-Agents/acceleration/internal/stack"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
	"github.com/GetStream/Vision-Agents/acceleration/internal/tasks"
	"github.com/GetStream/Vision-Agents/acceleration/internal/tasks/asynqbackend"
)

// TaskIndex is the task that reads one page into its knowledge base.
const TaskIndex = urlstasks.TypeIndexURL

const (
	// defaultQueue keeps crawls off whatever else shares the broker.
	defaultQueue = "knowledge"
	// againSuffix names the one read queued behind a read already under way, which may have
	// fetched the page before the read was asked for again.
	againSuffix = ":again"
	// concurrency is how many pages are read at once.
	concurrency = 4
	// sweep is how often pages are looked over for one due a refresh, unless
	// RefreshInterval says otherwise. A refresh is counted in hours, so a minute late is on
	// time.
	sweep = time.Minute
	// sweepBatch is how many due pages one sweep queues. The rest are queued by the next.
	sweepBatch = 100
)

// Options configures a Service. Either Tasks (preferred, shared internal/tasks runtime)
// or Redis (standalone asynq backend for legacy integration tests) must be provided.
type Options struct {
	Store *store.Store
	// Tasks is the shared task manager (preferred). When set, Service registers no private
	// worker or ticker; the caller wires urlstasks.Register onto the shared tasks.Registry.
	Tasks tasks.Manager
	// Redis is the broker used only when Tasks is nil (legacy standalone test setup).
	Redis  asynq.RedisConnOpt
	Reader search.Reader
	// PublicURL checks a page's url when it is added and before each read. Nil is
	// egress.ValidatePublicPageURL.
	PublicURL func(ctx context.Context, raw string) error
	// Knowledge is where what was read is written, each call recorded for the customer: under
	// the key that asked for a read, or as the crawler's own work for a refresh.
	Knowledge *metered.Knowledge
	// ChunkSize is how much of a page goes in one passage. Zero is the ingest default.
	ChunkSize int
	// Limits bound how much larger a page's passages can be than the page, as the router's
	// settings name them.
	Limits ingest.Limits
	// CheckInterval is how often a standalone test worker looks for reads that are due.
	CheckInterval time.Duration
	// RefreshInterval is how often a standalone test worker looks for due refreshes.
	RefreshInterval time.Duration
	// Queue overrides the queue prefix in standalone tests.
	Queue  string
	Logger *slog.Logger
}

// Service is the control plane for the pages a knowledge base is kept filled from.
type Service struct {
	store     *store.Store
	tasks     tasks.Manager
	owned     *asynqbackend.Backend
	reader    search.Reader
	publicURL func(ctx context.Context, raw string) error
	knowledge *metered.Knowledge
	chunkSize int
	limits    ingest.Limits
	sweep     time.Duration
	logger    *slog.Logger
	// stop ends the standalone refresh ticker when owned != nil.
	stop  chan struct{}
	swept chan struct{}
}

// New validates the options and returns a Service.
func New(options Options) (*Service, error) {
	if options.Store == nil {
		return nil, errors.New("urls: a store is required")
	}
	if options.Tasks == nil && options.Redis == nil {
		return nil, errors.New("urls: a task manager or redis to queue the reads on is required")
	}
	if options.Reader == nil {
		return nil, errors.New("urls: something has to read the pages")
	}
	if options.Knowledge == nil {
		return nil, errors.New("urls: a knowledge base is required")
	}
	if options.ChunkSize <= 0 {
		options.ChunkSize = ingest.DefaultChunk
	}
	if options.Logger == nil {
		options.Logger = slog.Default()
	}
	if options.PublicURL == nil {
		options.PublicURL = egress.ValidatePublicPageURL
	}

	every := sweep
	if options.RefreshInterval > 0 {
		every = options.RefreshInterval
	}

	s := &Service{
		store:     options.Store,
		tasks:     options.Tasks,
		reader:    options.Reader,
		publicURL: options.PublicURL,
		knowledge: options.Knowledge,
		chunkSize: options.ChunkSize,
		limits:    options.Limits,
		sweep:     every,
		logger:    options.Logger,
	}

	if s.tasks == nil {
		reg := tasks.NewRegistry()
		_ = urlstasks.Register(reg, urlstasks.Deps{Indexer: s})
		cfg := config.Defaults().Async
		cfg.Backend = config.AsyncBackendAsynq
		cfg.Scope = config.AsyncScopeGlobal
		cfg.Worker.Enabled = true
		cfg.Worker.Queues = []string{string(tasks.QueueKnowledge)}
		cfg.Worker.Concurrency = concurrency
		cfg.Scheduler.Enabled = false
		prefix := ""
		if options.Queue != "" && options.Queue != defaultQueue {
			prefix = options.Queue + ":"
		}
		backend, err := asynqbackend.New(asynqbackend.Options{
			Config:        cfg,
			Registry:      reg,
			GlobalRedis:   options.Redis,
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

// Start starts the standalone worker if Service owns one. When wired onto the shared
// asynqbackend.Runtime via Options.Tasks, Start is a no-op because the shared runtime owns
// worker startup and periodic refresh scheduling.
func (s *Service) Start() error {
	if s.owned == nil {
		return nil
	}
	if err := s.owned.Start(context.Background()); err != nil {
		return err
	}
	s.stop, s.swept = make(chan struct{}), make(chan struct{})
	go s.refresh()
	return nil
}

// Close stops any standalone worker owned by Service.
func (s *Service) Close() error {
	if s.stop != nil {
		close(s.stop)
		<-s.swept
	}
	if s.owned != nil {
		return s.owned.Close()
	}
	return nil
}

// Subscription is a page a knowledge base is to be kept filled from: the url, and what the
// caller says it is. Title and Description are optional, and are theirs to write rather
// than anything the page claims about itself.
type Subscription struct {
	Namespace   string
	URL         string
	Title       string
	Description string
	// RefreshHours is how often the page is read again on its own. Zero is never.
	RefreshHours int
}

// Add subscribes a knowledge base to a page and queues its first read.
//
// The row is written before anything is queued, so a read that never happens still leaves
// something saying it was asked for. A page that could not be read is still a row, in the
// failed state with the reason on it: the caller asked for this url to be part of the
// knowledge base, and telling them why it is not is more use than refusing and forgetting.
//
// A page the base already has is re-read rather than subscribed to twice, since the
// subscription is the url and both would write the same passages anyway. That is what lets
// a declaration of what an agent reads be applied again as it stands, without the caller
// first working out which pages are new.
//
// A subscription the caller has to correct is refused with ErrRefused; any other error is
// the store's or the queue's.
func (s *Service) Add(ctx context.Context, customerID string, wanted Subscription) (store.KnowledgeURL, error) {
	namespace := strings.TrimSpace(wanted.Namespace)
	if namespace == "" {
		return store.KnowledgeURL{}, stack.Wrap(refused{errors.New("namespace must not be empty")})
	}
	address, err := clean(wanted.URL)
	if err != nil {
		return store.KnowledgeURL{}, refused{err}
	}
	// Why the check failed is not told: it would say what a name resolves to inside the router.
	if s.publicURL(ctx, address) != nil {
		return store.KnowledgeURL{}, stack.Wrap(refused{errors.New("url must be a public page")})
	}
	if wanted.RefreshHours < 0 {
		return store.KnowledgeURL{}, stack.Wrap(refused{errors.New("refresh_hours must be 0 or higher")})
	}

	page, err := s.store.KnowledgeURLs.GetByURL(ctx, customerID, namespace, address)
	subscribed := err == nil
	if err != nil && !errors.Is(err, store.ErrNoKnowledgeURL) {
		return store.KnowledgeURL{}, err
	}
	page.DeclaredTitle = wanted.Title
	page.Description = wanted.Description
	page.RefreshHours = wanted.RefreshHours
	if subscribed {
		if err := s.store.KnowledgeURLs.Update(ctx, &page); err != nil {
			return store.KnowledgeURL{}, err
		}
	} else {
		page.CustomerID = customerID
		page.Namespace = namespace
		page.URL = address
		page.State = store.KnowledgeURLPending
		if err := s.store.KnowledgeURLs.Insert(ctx, &page); err != nil {
			return store.KnowledgeURL{}, err
		}
	}
	return page, s.readAgain(ctx, page)
}

// List returns the pages a knowledge base is filled from, newest first. An empty namespace
// lists every one the customer has.
func (s *Service) List(ctx context.Context, customerID, namespace string) ([]store.KnowledgeURL, error) {
	return s.store.KnowledgeURLs.Select(ctx, customerID, store.KnowledgeURLFilter{Namespace: strings.TrimSpace(namespace)})
}

// Get returns one page.
func (s *Service) Get(ctx context.Context, customerID, id string) (store.KnowledgeURL, error) {
	return s.store.KnowledgeURLs.Get(ctx, customerID, id)
}

// Remove takes a page out of the knowledge base, passages and all.
//
// The passages go first, for the same reason a voice is unregistered from its providers
// before its row is deleted: a page we have forgotten we subscribe to but are still
// answering out of is the failure worth avoiding.
func (s *Service) Remove(ctx context.Context, customerID, id string) error {
	page, err := s.store.KnowledgeURLs.Get(ctx, customerID, id)
	if err != nil {
		return err
	}

	owner := routing.Owner{CustomerID: page.CustomerID, Attribution: routing.AttributionFrom(ctx)}
	if err := s.knowledge.For(owner).Delete(ctx, page.Namespace, ingest.IDs(page.URL, 0, page.Passages)); err != nil {
		return err
	}
	return s.store.KnowledgeURLs.Delete(ctx, customerID, page.ID)
}

// Reindex queues a page to be read again, replacing what it wrote last time. The row comes
// back as it is now; the read lands on it when the worker gets to it.
func (s *Service) Reindex(ctx context.Context, customerID, id string) (store.KnowledgeURL, error) {
	page, err := s.store.KnowledgeURLs.Get(ctx, customerID, id)
	if err != nil {
		return store.KnowledgeURL{}, err
	}
	return page, s.readAgain(ctx, page)
}

// SweepDue queues a read of every page due for a periodic refresh. Invoked by
// urlstasks.RefreshDue on the shared async scheduler.
func (s *Service) SweepDue(ctx context.Context) error {
	due, err := s.store.KnowledgeURLs.SelectDue(ctx, time.Now().UTC(), sweepBatch)
	if err != nil {
		s.logger.Warn("could not look for pages due a refresh", "error", err)
		return err
	}
	for _, page := range due {
		if err := s.enqueue(ctx, page); err != nil {
			s.logger.Warn("could not queue a refresh", "url", page.URL, "error", err)
		}
	}
	return nil
}

// refresh queues a read of every page due one, each sweep, until Close (standalone test mode).
func (s *Service) refresh() {
	defer close(s.swept)
	ticker := time.NewTicker(s.sweep)
	defer ticker.Stop()
	for {
		select {
		case <-s.stop:
			return
		case <-ticker.C:
		}
		ctx, cancel := context.WithTimeout(context.Background(), s.sweep)
		_ = s.SweepDue(ctx)
		cancel()
	}
}

// crawlerOrigin is the key a read nobody asked for is recorded under: a refresh, or a task
// queued before the asker was kept on it.
var crawlerOrigin = routing.JobOrigin("crawler")

// ownerOf is who the read's writes are recorded for.
func ownerOf(task urlstasks.IndexURL) routing.Owner {
	owner := routing.Owner{CustomerID: task.CustomerID}
	if task.Attribution != nil {
		owner.Attribution = *task.Attribution
	}
	if owner.APIKey == "" {
		owner.APIKey = crawlerOrigin
	}
	return owner
}

// enqueue queues a read of the page, for whoever ctx says asked. A read of it already waiting
// or under way is enough: the task id is the page, so asking twice before the worker gets to
// it reads it once. That is what a scheduled refresh wants: the page read, by any read.
func (s *Service) enqueue(ctx context.Context, page store.KnowledgeURL) error {
	if err := s.enqueueAs(ctx, page, page.ID); err != nil && !errors.Is(err, tasks.ErrTaskIDConflict) {
		return err
	}
	return nil
}

// readAgain queues a read someone asked for, by adding the page or adding it again, or by
// reindexing it, after whatever the page last showed. A read of it still waiting is enough.
// A read already under way is not: one more read is queued behind it under :again.
func (s *Service) readAgain(ctx context.Context, page store.KnowledgeURL) error {
	err := s.enqueueAs(ctx, page, page.ID)
	if !errors.Is(err, tasks.ErrTaskIDConflict) {
		return err
	}
	state, inspectErr := s.tasks.State(ctx, urlstasks.TypeIndexURL, page.ID)
	if inspectErr != nil || state != tasks.StateActive {
		return nil
	}
	if err := s.enqueueAs(ctx, page, page.ID+againSuffix); err != nil && !errors.Is(err, tasks.ErrTaskIDConflict) {
		return err
	}
	return nil
}

// enqueueAs queues a read of the page under id, and returns tasks.ErrTaskIDConflict when a
// task holds that id already.
func (s *Service) enqueueAs(ctx context.Context, page store.KnowledgeURL, id string) error {
	queued := urlstasks.IndexURL{CustomerID: page.CustomerID, ID: page.ID}
	if asked := routing.AttributionFrom(ctx); asked.APIKey != "" {
		queued.Attribution = &asked
	}
	_, err := s.tasks.Publish(ctx, queued, tasks.WithTaskID(id))
	if errors.Is(err, tasks.ErrTaskIDConflict) {
		return err
	}
	if err != nil {
		return stack.Wrap(fmt.Errorf("urls: queue a read of %s: %w", page.URL, err))
	}
	return nil
}

type namedReader interface{ Provider() string }

func readerProvider(reader search.Reader) string {
	if named, ok := reader.(namedReader); ok && named.Provider() != "" {
		return named.Provider()
	}
	return "exa"
}

// Covered refuses reading a web page into namespace when owner's work (or a live agent bound to
// namespace) requires a business associate agreement that either the knowledge store or the page
// reader does not have.
func (s *Service) Covered(ctx context.Context, owner routing.Owner, namespace string) error {
	if !owner.HIPAA && s.store != nil && namespace != "" {
		hipaa, err := s.store.AgentConfigs.NamespaceHIPAA(ctx, owner.CustomerID, namespace)
		if err != nil {
			return err
		}
		owner.HIPAA = hipaa
	}
	owned := s.knowledge.For(owner)
	if err := owned.Covered(ctx, namespace); err != nil {
		return err
	}
	return owned.CoveredFeature(ctx, "reading web pages into a knowledge base", readerProvider(s.reader))
}

// ProcessIndex is the worker's half of a read: it reads the page, writes its passages and
// records what happened. Implements urlstasks.Indexer.
func (s *Service) ProcessIndex(ctx context.Context, payload urlstasks.IndexURL) error {
	page, err := s.store.KnowledgeURLs.Get(ctx, payload.CustomerID, payload.ID)
	if errors.Is(err, store.ErrNoKnowledgeURL) {
		return nil
	}
	if err != nil {
		return err
	}

	written := page.Passages
	owner := ownerOf(payload)
	if !owner.HIPAA && s.store != nil {
		hipaa, err := s.store.AgentConfigs.NamespaceHIPAA(ctx, payload.CustomerID, page.Namespace)
		if err != nil {
			return err
		}
		owner.HIPAA = hipaa
	}
	owned := s.knowledge.For(owner)
	// A read is paid for, so a customer whose write would be refused is not read for.
	var read search.Page
	// Checked again at each read: a name public when the page was added can resolve to a
	// private address since, and a row stored before the check existed never passed it.
	err = s.publicURL(ctx, page.URL)
	if err != nil {
		err = fmt.Errorf("%w: %w", errUnreachable, err)
	}
	if err == nil {
		err = s.Covered(ctx, owner, page.Namespace)
	}
	if err == nil {
		err = owned.Admit(ctx)
	}
	if err == nil {
		read, err = s.reader.Read(ctx, page.URL)
	}
	if err == nil {
		err = s.write(ctx, owned, &page, read)
	}
	if errors.Is(err, errRemoved) {
		return nil
	}
	last := false
	if err != nil {
		retried, _ := tasks.RetryCount(ctx)
		limit, _ := tasks.MaxRetry(ctx)
		last = retried >= limit
		s.logger.Warn("could not read a page into a knowledge base",
			"url", page.URL, "namespace", page.Namespace, "attempt", retried+1, "error", err)
		page.Error, page.ErrorCode = reason(err)
		if last {
			page.State = store.KnowledgeURLFailed
		}
	}

	if saveErr := s.store.KnowledgeURLs.Update(ctx, &page); saveErr != nil {
		return errors.Join(err, saveErr)
	}
	// The last failure is on the row, so the task ends there rather than being archived:
	// an archived task keeps its id, and the page could not be queued to be read again.
	if err != nil {
		if last {
			return nil
		}
		return err
	}
	s.logger.Info("read a page into a knowledge base",
		"url", page.URL, "namespace", page.Namespace,
		"passages", page.Passages, "replaced", written)
	tasks.RecordResult(ctx, page)
	return nil
}

// write cuts the page into passages, writes them, and removes whatever the last read left
// past the end of this one. Writing first means a lookup landing mid-update reads the new
// passages or the old ones rather than a gap.
func (s *Service) write(ctx context.Context, writer knowledge.Writer, page *store.KnowledgeURL, read search.Page) error {
	passages := ingest.Split(page.URL, read.Text, s.chunkSize, s.limits)
	if len(passages) == 0 {
		return stack.Wrap(errEmpty)
	}
	// A read takes long enough for the page, or its whole knowledge base, to be removed
	// meanwhile, and passages written for it then would bring both back. The page is looked
	// for again once written, since it can go between the look and the write.
	if err := s.kept(ctx, page); err != nil {
		return err
	}
	if err := writer.Upsert(ctx, page.Namespace, passages); err != nil {
		return err
	}
	if err := s.kept(ctx, page); errors.Is(err, errRemoved) {
		if taken := writer.Delete(ctx, page.Namespace, ingest.IDs(page.URL, 0, len(passages))); taken != nil {
			return fmt.Errorf("urls: take back what was read for a page removed meanwhile: %w", taken)
		}
		return err
	} else if err != nil {
		return err
	}
	// A page that got shorter would otherwise leave its old tail behind, still findable
	// and no longer on the page it claims to come from.
	stale := ingest.IDs(page.URL, len(passages), page.Passages)
	if err := writer.Delete(ctx, page.Namespace, stale); err != nil {
		return err
	}

	indexed := time.Now().UTC()
	page.Title = read.Title
	page.State = store.KnowledgeURLIndexed
	page.Error, page.ErrorCode = "", ""
	page.Passages = len(passages)
	page.LastIndexedAt = &indexed
	return nil
}

// errRemoved ends a read of a page removed while it was read: there is no row left to
// record it on.
var errRemoved = errors.New("urls: the page was removed while it was read")

// ErrRefused marks a subscription Add refused for the caller to correct: its text is theirs
// to read.
var ErrRefused = errors.New("urls: the subscription was refused")

// refused marks err as ErrRefused without changing what it says.
type refused struct{ err error }

func (r refused) Error() string   { return r.err.Error() }
func (r refused) Unwrap() []error { return []error{r.err, ErrRefused} }

// errEmpty is a page read whole with no text on it.
var errEmpty = errors.New("the page has no text")

// errUnreachable is a page whose URL the check refused when the router read it. The text does
// not tell the address or the reason, because these tell what a name resolves to in the router.
var errUnreachable = errors.New("the router could not reach the page")

// spendRefusals are the refusals of an admission that are the customer's own to read and to
// fix. A spend check that could not be made is the router's, and reads as any other error.
var spendRefusals = []error{
	policy.ErrSuspended, policy.ErrNoCredits, policy.ErrSystemLimit, policy.ErrBudgetSpent, policy.ErrUserLimit,
}

// reason returns the text and the code of a failed read for the row. An answer of a crawler or
// a store contains hosts and bodies, so reason returns only the texts that this package or a
// spend refusal wrote. After any other failure, the router tries again. After the last try, it
// reads the page again at the next refresh. When refresh_hours is 0, it does not read the page
// again.
func reason(err error) (text, code string) {
	if errors.Is(err, errEmpty) {
		return errEmpty.Error(), errcode.DocumentUnreadable
	}
	if errors.Is(err, errUnreachable) {
		return errUnreachable.Error(), errcode.InvalidRequest
	}
	if errors.Is(err, metered.ErrNoBAA) {
		return err.Error(), errcode.InvalidRequest
	}
	for _, refusal := range spendRefusals {
		if errors.Is(err, refusal) {
			return refusal.Error(), policy.Code(refusal)
		}
	}
	return "the router could not read the page", errcode.Unavailable
}

// kept is errRemoved once the page is no longer subscribed to.
func (s *Service) kept(ctx context.Context, page *store.KnowledgeURL) error {
	_, err := s.store.KnowledgeURLs.Get(ctx, page.CustomerID, page.ID)
	if errors.Is(err, store.ErrNoKnowledgeURL) {
		return errRemoved
	}
	return err
}

// clean reports the url as it will be stored, or why it is not one.
//
// It is strict about the scheme because the rest of this hands the address to a crawler
// and then keys passages by it: a file path or a mailto would be recorded, fetched, and
// fail, which is a slower way of saying no.
func clean(address string) (string, error) {
	address = strings.TrimSpace(address)
	if address == "" {
		return "", stack.Wrap(errors.New("url must not be empty"))
	}
	parsed, err := url.Parse(address)
	if err != nil {
		return "", stack.Wrap(fmt.Errorf("the url %q is not a valid URL", quote.Value(address)))
	}
	if parsed.Scheme != "http" && parsed.Scheme != "https" {
		return "", stack.Wrap(fmt.Errorf("the url %q must start with http:// or https://", quote.Value(address)))
	}
	if parsed.Host == "" {
		return "", stack.Wrap(fmt.Errorf("the url %q has no host", quote.Value(address)))
	}
	return address, nil
}
