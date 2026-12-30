package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/hibiken/asynq"
	"github.com/prometheus/client_golang/prometheus"

	"github.com/GetStream/Vision-Agents/acceleration/internal/api"
	"github.com/GetStream/Vision-Agents/acceleration/internal/channelbridge"
	"github.com/GetStream/Vision-Agents/acceleration/internal/channelbridge/tasks"
	"github.com/GetStream/Vision-Agents/acceleration/internal/channels"
	"github.com/GetStream/Vision-Agents/acceleration/internal/channels/tasks"
	"github.com/GetStream/Vision-Agents/acceleration/internal/chatbridge"
	"github.com/GetStream/Vision-Agents/acceleration/internal/chatbridge/tasks"
	"github.com/GetStream/Vision-Agents/acceleration/internal/chatinbound/tasks"
	"github.com/GetStream/Vision-Agents/acceleration/internal/config"
	"github.com/GetStream/Vision-Agents/acceleration/internal/dlc"
	"github.com/GetStream/Vision-Agents/acceleration/internal/eventforward"
	"github.com/GetStream/Vision-Agents/acceleration/internal/eventforward/tasks"
	"github.com/GetStream/Vision-Agents/acceleration/internal/imagejobs"
	"github.com/GetStream/Vision-Agents/acceleration/internal/imagejobs/tasks"
	"github.com/GetStream/Vision-Agents/acceleration/internal/knowledge/files"
	"github.com/GetStream/Vision-Agents/acceleration/internal/knowledge/files/tasks"
	"github.com/GetStream/Vision-Agents/acceleration/internal/knowledge/urls"
	"github.com/GetStream/Vision-Agents/acceleration/internal/knowledge/urls/tasks"
	"github.com/GetStream/Vision-Agents/acceleration/internal/limitnotice"
	"github.com/GetStream/Vision-Agents/acceleration/internal/limitnotice/tasks"
	"github.com/GetStream/Vision-Agents/acceleration/internal/live"
	"github.com/GetStream/Vision-Agents/acceleration/internal/maintenance/tasks"
	"github.com/GetStream/Vision-Agents/acceleration/internal/mcpevents"
	"github.com/GetStream/Vision-Agents/acceleration/internal/mcpevents/tasks"
	"github.com/GetStream/Vision-Agents/acceleration/internal/omnichannel"
	"github.com/GetStream/Vision-Agents/acceleration/internal/omnichannel/tasks"
	"github.com/GetStream/Vision-Agents/acceleration/internal/phone"
	"github.com/GetStream/Vision-Agents/acceleration/internal/sandbox/daytona"
	"github.com/GetStream/Vision-Agents/acceleration/internal/session"
	"github.com/GetStream/Vision-Agents/acceleration/internal/simulation"
	"github.com/GetStream/Vision-Agents/acceleration/internal/simulation/tasks"
	"github.com/GetStream/Vision-Agents/acceleration/internal/slowclient"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
	"github.com/GetStream/Vision-Agents/acceleration/internal/tasks"
	"github.com/GetStream/Vision-Agents/acceleration/internal/tasks/asynqbackend"
)

// asyncWorkerDefaultQueues are the queues a dedicated `router async-worker` serves when
// async.worker.queues is left at "all". QueueEvents is excluded because its handlers can
// open live sessions and `router async-worker` does not serve the peer listener.
var asyncWorkerDefaultQueues = []string{
	string(tasks.QueueWebhooks),
	string(tasks.QueueMedia),
	string(tasks.QueueMaintenance),
	string(tasks.QueueKnowledge),
	string(tasks.QueueKnowledgeFiles),
	string(tasks.QueueImageDraw),
	string(tasks.QueueSimulations),
}

// runAsyncWorker runs the router in dedicated background worker mode (`router async-worker`):
// it processes configured async queues (and periodic schedules when enabled) without serving
// the public API, peer gRPC, or live telephony/WebRTC surfaces.
func runAsyncWorker(args []string, settings config.Config, logger *slog.Logger) error {
	fs := flag.NewFlagSet("async-worker", flag.ContinueOnError)
	queuesFlag := fs.String("queues", "", "comma-separated queue names to process (overrides async.worker.queues)")
	concurrencyFlag := fs.Int("concurrency", 0, "worker concurrency (overrides async.worker.concurrency)")
	schedulerFlag := fs.String("scheduler", "", "enable periodic scheduler: true or false (overrides async.scheduler.enabled)")
	if err := fs.Parse(args); err != nil {
		return err
	}

	settings.Async.Worker.Enabled = true
	if *queuesFlag != "" {
		var qs []string
		for _, part := range strings.Split(*queuesFlag, ",") {
			if trimmed := strings.TrimSpace(part); trimmed != "" {
				qs = append(qs, trimmed)
			}
		}
		settings.Async.Worker.Queues = qs
	}
	if *concurrencyFlag > 0 {
		settings.Async.Worker.Concurrency = *concurrencyFlag
	}
	if *schedulerFlag != "" {
		switch strings.ToLower(strings.TrimSpace(*schedulerFlag)) {
		case "true", "1", "yes":
			settings.Async.Scheduler.Enabled = true
		case "false", "0", "no":
			settings.Async.Scheduler.Enabled = false
		default:
			return fmt.Errorf("async-worker: invalid --scheduler value %q (want true or false)", *schedulerFlag)
		}
	}

	if err := validateAsyncWorkerSettings(&settings); err != nil {
		return err
	}

	return runProcess(settings, logger, true)
}

// validateAsyncWorkerSettings refuses settings that cannot work in dedicated async-worker mode:
// in_process (private in-memory queue nobody writes to) and the events queue (which opens
// sessions requiring a peer listener).
func validateAsyncWorkerSettings(settings *config.Config) error {
	if settings.Async.Backend == config.AsyncBackendInProcess {
		return errors.New("async-worker: in_process backend is not supported (configure asynq with Redis)")
	}
	if len(settings.Async.Worker.Queues) == 0 || (len(settings.Async.Worker.Queues) == 1 && settings.Async.Worker.Queues[0] == "all") {
		settings.Async.Worker.Queues = append([]string(nil), asyncWorkerDefaultQueues...)
		return nil
	}
	for _, entry := range settings.Async.Worker.Queues {
		name, _, _ := strings.Cut(entry, ":")
		if name == "all" {
			return errors.New(`async-worker: cannot combine "all" with explicit queues`)
		}
		if name == string(tasks.QueueEvents) {
			return errors.New("async-worker: queue \"events\" hosts live sessions and must run on `router serve`")
		}
	}
	return nil
}

func buildAsyncRuntime(settings config.Config, liveClient *live.Client, reg *tasks.Registry, workerOnly bool, logger *slog.Logger) (*asynqbackend.Runtime, error) {
	cfg := settings.Async
	if workerOnly && cfg.Backend == config.AsyncBackendInProcess {
		return nil, errors.New("async-worker: in_process backend is not supported (configure asynq with Redis)")
	}
	var globalOpt, shardOpt asynq.RedisConnOpt
	if liveClient != nil {
		globalOpt = asynqbackend.QueueRedis(settings.Redis, liveClient.Redis())
		if settings.Redis.Shard.Addr != "" {
			shardOpt = asynqbackend.QueueRedis(asynqbackend.ShardRedis(settings.Redis), liveClient.ShardRedis())
		}
	} else if !workerOnly && cfg.Backend == config.AsyncBackendAsynq {
		logger.Warn("no redis configured, falling back to in-process async runtime", "setting", "async.backend")
		cfg.Backend = config.AsyncBackendInProcess
	}
	return asynqbackend.NewRuntime(asynqbackend.RuntimeOptions{
		Config:      cfg,
		Registry:    reg,
		GlobalRedis: globalOpt,
		ShardRedis:  shardOpt,
		Registerer:  prometheus.DefaultRegisterer,
		Logger:      logger,
	})
}

type asyncTaskDeps struct {
	pgStore        *store.Store
	retention      time.Duration
	server         *api.Server
	sessions       *session.Manager
	channels       *channels.Service
	pages          *urls.Service
	uploads        *files.Service
	bridge         *channelbridge.Bridge
	mcpEvents      *mcpevents.Service
	forwarder      *eventforward.Forwarder
	drawings       *imagejobs.Service
	sender         *limitnotice.Sender
	anomalies      *limitnotice.Anomalies
	closer         *omnichannel.Closer
	sweepEpisodes  bool
	cards          omnitasks.CardWriter
	simulations    *simulation.Runner
	telephony      *phone.Service
	registrations  *dlc.Service
	daytonaSweeper *daytona.Sweeper
	stopCtx        context.Context
	logger         *slog.Logger
}

func registerAsyncTasks(reg *tasks.Registry, deps asyncTaskDeps) {
	if deps.bridge != nil && deps.pgStore != nil {
		chatbridgetasks.Register(reg, chatbridgetasks.Deps{Handler: chatbridge.Worker{
			Threads: deps.pgStore.ChannelThreads, Seen: deps.pgStore.DeliveriesSeen, Outbox: deps.pgStore.ChatBridgeOutbox, Sender: deps.bridge, Forgetter: deps.pgStore,
			Logger: deps.logger,
		}})
	}
	if deps.server != nil {
		chatinboundtasks.Register(reg, chatinboundtasks.Deps{Dispatcher: deps.server})
		deps.server.RegisterCallSiteTasks(reg)
	}
	if deps.channels != nil {
		channelstasks.Register(reg, channelstasks.Deps{Processor: deps.channels})
	}
	if deps.pages != nil {
		_ = urlstasks.Register(reg, urlstasks.Deps{Indexer: deps.pages, Refresher: deps.pages})
	}
	if deps.uploads != nil {
		filestasks.Register(reg, filestasks.Deps{Reader: deps.uploads})
	}
	if deps.bridge != nil {
		bridgetasks.Register(reg, bridgetasks.Deps{Sender: deps.bridge, Statuses: deps.bridge, Windows: deps.bridge})
	}
	if deps.mcpEvents != nil {
		mcptasks.Register(reg, mcptasks.Deps{Runner: deps.mcpEvents})
	}
	if deps.forwarder != nil {
		eftasks.Register(reg, eftasks.Deps{Processor: deps.forwarder})
	}
	if deps.drawings != nil {
		imgtasks.Register(reg, imgtasks.Deps{Processor: deps.drawings})
	}
	if deps.sender != nil || deps.anomalies != nil {
		var sender lntasks.Sender
		if deps.sender != nil {
			sender = deps.sender
		}
		var checker lntasks.AnomalyChecker
		if deps.anomalies != nil {
			checker = deps.anomalies
		}
		lntasks.Register(reg, lntasks.Deps{Sender: sender, Checker: checker})
	}
	if deps.closer != nil || deps.cards != nil {
		var closer omnitasks.Closer
		if deps.closer != nil {
			closer = deps.closer
		}
		omnitasks.Register(reg, omnitasks.Deps{
			Closer:        closer,
			Cards:         deps.cards,
			SweepPeriodic: deps.sweepEpisodes,
		})
	}
	if deps.simulations != nil {
		simtasks.Register(reg, simtasks.Deps{Executor: deps.simulations})
	}
	var maint mainttasks.Deps
	if deps.pgStore != nil {
		maint.PruneDataChanges = func(ctx context.Context) error {
			return pruneDataChangesOnce(ctx, deps.pgStore, deps.server, deps.retention, deps.logger)
		}
		maint.PruneScheduledTasks = func(ctx context.Context) error {
			return pruneScheduledTasksOnce(ctx, deps.pgStore, deps.logger)
		}
		maint.PruneConversationsShard = func(ctx context.Context) error {
			return pruneConversationsShardOnce(ctx, deps.pgStore, deps.logger)
		}
		maint.PruneConversationsGlobal = func(ctx context.Context) error {
			return pruneConversationsGlobalOnce(ctx, deps.pgStore, deps.logger)
		}
		if deps.sessions != nil {
			sessions := deps.sessions
			logger := deps.logger
			maint.PrunePlaygroundSessions = func(ctx context.Context) error {
				pruned, err := sessions.PrunePlaygroundSessions(ctx, time.Now().UTC())
				if pruned > 0 {
					logger.Info("pruned expired playground sessions", "sessions", pruned)
				}
				return err
			}
		}
		maint.RedactToolOutput = func(ctx context.Context) error {
			return redactToolOutputOnce(ctx, deps.pgStore, deps.logger)
		}
		if deps.server != nil {
			srv := deps.server
			maint.SyncChatRetention = func(ctx context.Context) error {
				return srv.SyncAllChatRetention(ctx)
			}
			maint.DrainLegacyChatInbound = func(ctx context.Context) error {
				return srv.DrainLegacyChatInbound(ctx)
			}
		}
	}
	if deps.pgStore != nil && deps.telephony != nil {
		telephony := deps.telephony
		pgStore := deps.pgStore
		logger := deps.logger
		maint.SweepPhone = func(ctx context.Context) error {
			return sweepPhoneShardOnce(ctx, telephony, logger)
		}
		maint.SweepPhoneOrders = func(ctx context.Context) error {
			return sweepPhoneOrdersOnce(ctx, telephony, logger)
		}
		maint.SweepPhoneEvery = phoneSweepEvery
		maint.SweepCallLegs = func(ctx context.Context) error {
			_, err := telephony.SweepLegs(ctx)
			return err
		}
		maint.SweepCallLegsEvery = legSweepEvery
		maint.HealOpenLegs = func(ctx context.Context) error {
			return pgStore.OpenLegs.Heal(ctx, time.Now().Add(-dlc.RingWindow))
		}
		maint.HealOpenLegsEvery = store.HealOpenLegsEvery
	}
	if deps.registrations != nil {
		registrations := deps.registrations
		maint.PollDLC = func(ctx context.Context) error {
			registrations.Poll(ctx)
			return nil
		}
		maint.PollDLCEvery = dlcPollEvery
	}
	if deps.daytonaSweeper != nil {
		sweeper := deps.daytonaSweeper
		stopCtx := deps.stopCtx
		maint.SweepDaytona = func(ctx context.Context) error {
			if stopCtx != nil {
				var cancel context.CancelFunc
				ctx, cancel = context.WithCancel(ctx)
				stop := context.AfterFunc(stopCtx, cancel)
				defer stop()
				defer cancel()
			}
			return sweeper.Sweep(ctx)
		}
	}
	mainttasks.Register(reg, maint)
}

func serveWorkerHealth(addr string, rt *asynqbackend.Runtime, settings config.Config, logger *slog.Logger) (*http.Server, chan error, error) {
	mux := http.NewServeMux()
	healthHandler := func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
		defer cancel()
		err := rt.Healthy(ctx)
		w.Header().Set("Content-Type", "application/json")
		if err != nil {
			logger.Warn("async-worker health check failed", "error", err)
			w.WriteHeader(http.StatusServiceUnavailable)
			_ = json.NewEncoder(w).Encode(map[string]string{"status": "unhealthy"})
			return
		}
		w.WriteHeader(http.StatusOK)
		_ = json.NewEncoder(w).Encode(map[string]string{"status": "ok"})
	}
	mux.HandleFunc("/health", healthHandler)
	mux.HandleFunc("/healthz", healthHandler)
	mux.HandleFunc("/readyz", healthHandler)

	listener, err := listen(addr, settings.ListenFD, "listen_fd")
	if err != nil {
		return nil, nil, err
	}
	srv := &http.Server{Handler: slowclient.UnreadBodies(mux, bodyTimeout), ReadHeaderTimeout: readHeaderTimeout, IdleTimeout: idleTimeout}
	timed := slowclient.Listener(listener, sendTimeout)
	done := make(chan error, 1)
	go func() {
		if err := srv.Serve(timed); err != nil && !errors.Is(err, http.ErrServerClosed) {
			done <- err
			return
		}
		done <- nil
	}()
	logger.Info("async-worker health listener ready",
		"address", listener.Addr().String(),
		"backend", settings.Async.Backend,
		"queues", settings.Async.Worker.Queues,
		"concurrency", settings.Async.Worker.Concurrency,
		"scheduler", settings.Async.Scheduler.Enabled,
	)
	return srv, done, nil
}

func pruneDataChangesOnce(ctx context.Context, pgStore *store.Store, consents *api.Server, retention time.Duration, logger *slog.Logger) error {
	var firstErr error
	removed, err := pgStore.PruneDataChanges(ctx, retention)
	if err != nil {
		logger.Error("could not prune recorded changes", "error", err)
		firstErr = err
	} else if removed > 0 {
		logger.Debug("pruned recorded changes", "rows", removed)
	}
	if removed, err := pgStore.LimitGrantUses.Prune(ctx); err != nil {
		logger.Error("could not prune the uses of ended grants", "error", err)
		if firstErr == nil {
			firstErr = err
		}
	} else if removed > 0 {
		logger.Debug("pruned the uses of ended grants", "rows", removed)
	}
	if removed, err := consents.PruneExpiredConsents(ctx); err != nil {
		logger.Error("could not prune expired consents", "error", err)
		if firstErr == nil {
			firstErr = err
		}
	} else if removed > 0 {
		logger.Debug("pruned expired consents", "rows", removed)
	}
	return firstErr
}

func pruneScheduledTasksOnce(ctx context.Context, pgStore *store.Store, logger *slog.Logger) error {
	runs, tasks, err := pgStore.ScheduledTasks.Prune(ctx)
	if err != nil {
		logger.Error("could not prune scheduled tasks", "error", err)
		return err
	}
	if runs > 0 || tasks > 0 {
		logger.Info("pruned scheduled tasks", "runs", runs, "tasks", tasks)
	}
	return nil
}

func redactToolOutputOnce(ctx context.Context, pgStore *store.Store, logger *slog.Logger) error {
	var redacted int64
	for range redactBatches {
		rows, err := pgStore.ResponseItems.Redact(ctx, time.Now().UTC(), redactBatch)
		if err != nil {
			logger.Error("could not redact tool output", "error", err)
			return err
		}
		redacted += rows
		if rows < redactBatch {
			break
		}
	}
	if redacted > 0 {
		logger.Info("redacted tool output", "rows", redacted, "ceiling", redactBatch*redactBatches)
	}
	return nil
}

func pruneConversationsShardOnce(ctx context.Context, pgStore *store.Store, logger *slog.Logger) error {
	counts, err := pgStore.PruneShardConversations(ctx, time.Now().UTC(), store.ConversationPruneOptions{})
	if err != nil {
		logger.Error("could not prune expired shard conversations", "error", err)
		return err
	}
	if counts.Total() > 0 {
		logger.Info("pruned expired shard conversations",
			"sessions", counts.Sessions,
			"documents", counts.ConversationDocuments,
			"calls", counts.Calls,
			"call_bridges", counts.CallBridges,
			"call_legs", counts.CallLegs,
			"call_participants", counts.CallParticipants,
			"recordings", counts.Recordings,
			"requests", counts.Requests,
		)
	}
	return nil
}

func pruneConversationsGlobalOnce(ctx context.Context, pgStore *store.Store, logger *slog.Logger) error {
	counts, err := pgStore.PruneGlobalConversations(ctx, time.Now().UTC(), store.ConversationPruneOptions{})
	if err != nil {
		logger.Error("could not prune expired global conversations", "error", err)
		return err
	}
	if counts.Total() > 0 {
		logger.Info("pruned expired global conversations",
			"episodes", counts.Episodes,
			"channel_threads", counts.ChannelThreads,
			"channel_thread_messages", counts.ChannelThreadMessages,
			"channel_turns", counts.ChannelTurns,
		)
	}
	return nil
}
