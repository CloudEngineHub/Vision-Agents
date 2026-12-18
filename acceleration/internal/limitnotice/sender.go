package limitnotice

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/GetStream/Vision-Agents/acceleration/internal/limitnotice/tasks"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
	"github.com/GetStream/Vision-Agents/acceleration/internal/tasks"
)

// Store is where the notices are kept: *store.Notices.
type Store interface {
	Insert(ctx context.Context, notice *store.Notice) (bool, error)
	Claim(ctx context.Context, stale time.Duration, limit int) ([]store.Notice, error)
	MarkPosted(ctx context.Context, notice store.Notice) error
}

// Organizations is where a notice's organization is read from: *store.Organizations.
type Organizations interface {
	Get(ctx context.Context, id string) (store.Organization, error)
}

// Apps is where a notice's app is read from: *store.Apps.
type Apps interface {
	Get(ctx context.Context, id string) (store.App, error)
}

// Sender posts the notices of every kind the channel is told of, money limits and cost
// anomalies, and is the one loop that posts those whose post failed or whose router stopped
// before it posted.
type Sender struct {
	store         Store
	organizations Organizations
	apps          Apps
	poster        Poster
	environment   string
	links         Links
	tasks         tasks.Manager
	logger        *slog.Logger
	every         time.Duration

	stop context.CancelFunc
	done chan struct{}
}

// SenderOptions configure a Sender. Store and Poster are required.
type SenderOptions struct {
	Store  Store
	Poster Poster
	// Organizations and Apps name a notice's organization and app. When nil, it names them
	// by id only.
	Organizations Organizations
	Apps          Apps
	// Environment is named in every message (EnvironmentTag).
	Environment string
	// Links are the pages a message links to.
	Links Links
	// Tasks enqueues notice posting onto the shared async runtime (QueueMaintenance).
	// When nil, Note posts synchronously and Start sweeps periodically.
	Tasks  tasks.Manager
	Logger *slog.Logger
}

// NewSender returns a Sender that keeps notices in the options' store and posts them to its
// poster. Start starts its loop.
func NewSender(options SenderOptions) *Sender {
	logger := options.Logger
	if logger == nil {
		logger = slog.Default()
	}
	return &Sender{
		store: options.Store, organizations: options.Organizations, apps: options.Apps,
		poster: options.Poster, environment: options.Environment, links: options.Links,
		tasks: options.Tasks, logger: logger, every: sweepEvery,
	}
}

// Start looks for the notices never posted every sweepEvery until Close.
func (s *Sender) Start() {
	ctx, stop := context.WithCancel(context.Background())
	s.stop, s.done = stop, make(chan struct{})
	go s.run(ctx)
}

// Close stops the loop, leaving what it had not posted to the next router's.
func (s *Sender) Close() {
	if s.stop == nil {
		return
	}
	s.stop()
	<-s.done
}

// Note writes the notice and, when this call wrote it, posts it (or enqueues a PostNotice
// task when Tasks is configured). written says it did.
func (s *Sender) Note(ctx context.Context, notice store.Notice) (written bool, err error) {
	written, err = s.store.Insert(ctx, &notice)
	if err != nil || !written {
		return written, err
	}
	if s.tasks != nil {
		if _, err := s.tasks.Publish(ctx, lntasks.PostNotice{
			OrganizationID: notice.OrganizationID,
			Kind:           notice.Kind,
			DedupeKey:      notice.DedupeKey,
			Payload:        notice.Payload,
		}, tasks.WithTaskID("limitnotice:"+notice.OrganizationID+":"+notice.Kind+":"+notice.DedupeKey)); err != nil &&
			!errors.Is(err, tasks.ErrTaskIDConflict) && !errors.Is(err, tasks.ErrDuplicateTask) {
			s.logger.Warn("could not enqueue notice task; periodic sweep will post it",
				"organization", notice.OrganizationID, "kind", notice.Kind, "error", err)
		}
		return true, nil
	}
	s.send(ctx, notice)
	return true, nil
}

type singleNoticeClaimer interface {
	ClaimOne(ctx context.Context, notice store.Notice) (bool, error)
}

// SendNotice claims and posts one unposted notice, then marks it posted. Returns an error on
// transient post failure so the async worker retries it.
func (s *Sender) SendNotice(ctx context.Context, notice store.Notice) error {
	if claimer, ok := s.store.(singleNoticeClaimer); ok {
		claimed, err := claimer.ClaimOne(ctx, notice)
		if err != nil {
			return err
		}
		if !claimed {
			return nil
		}
	}
	text, err := s.message(ctx, notice)
	if err != nil {
		return tasks.SkipRetry(err)
	}
	if err := s.poster.Post(ctx, text); err != nil {
		return err
	}
	if err := s.store.MarkPosted(ctx, notice); err != nil {
		s.logger.Error("posted a notice, and could not record it; it may be posted again",
			"organization", notice.OrganizationID, "kind", notice.Kind, "error", err)
		return nil
	}
	s.logger.Info("posted a notice", "organization", notice.OrganizationID, "kind", notice.Kind, "key", notice.DedupeKey)
	return nil
}

// SweepOnce claims and posts any unposted notices once.
func (s *Sender) SweepOnce(ctx context.Context) error {
	s.sweep(ctx)
	return nil
}

func (s *Sender) run(ctx context.Context) {
	defer close(s.done)
	ticker := time.NewTicker(s.every)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			s.sweep(ctx)
		}
	}
}

func (s *Sender) sweep(ctx context.Context) {
	ctx, cancel := context.WithTimeout(ctx, writeTimeout)
	defer cancel()
	notices, err := s.store.Claim(ctx, stale, sweepBatch)
	if err != nil {
		s.logger.Error("could not read the notices never posted", "error", err)
		return
	}
	for _, notice := range notices {
		s.send(ctx, notice)
	}
}

func (s *Sender) send(ctx context.Context, notice store.Notice) {
	text, err := s.message(ctx, notice)
	if err != nil {
		s.logger.Error("could not read a notice to post", "organization", notice.OrganizationID, "kind", notice.Kind, "error", err)
		return
	}
	if err := s.poster.Post(ctx, text); err != nil {
		s.logger.Error("could not post a notice; it is retried",
			"organization", notice.OrganizationID, "kind", notice.Kind, "error", err)
		return
	}
	if err := s.store.MarkPosted(ctx, notice); err != nil {
		s.logger.Error("posted a notice, and could not record it; it may be posted again",
			"organization", notice.OrganizationID, "kind", notice.Kind, "error", err)
		return
	}
	s.logger.Info("posted a notice", "organization", notice.OrganizationID, "kind", notice.Kind, "key", notice.DedupeKey)
}

// message is the notice as it is posted, by its kind.
func (s *Sender) message(ctx context.Context, notice store.Notice) (string, error) {
	switch notice.Kind {
	case store.LimitNoCredit, store.LimitSpendHardLimit, store.LimitSpendLimit:
		limit, err := notice.LimitNotice()
		if err != nil {
			return "", err
		}
		return Message(s.environment, s.links, limit, s.organization(ctx, limit.OrganizationID), s.app(ctx, limit.AppID)), nil
	case store.NoticeCostAnomaly:
		if notice.OrganizationID == store.PlatformOrganizationID {
			anomaly, err := notice.PlatformCostAnomaly()
			if err != nil {
				return "", err
			}
			return PlatformAnomalyMessage(s.environment, anomaly), nil
		}
		anomaly, err := notice.CostAnomaly()
		if err != nil {
			return "", err
		}
		return AnomalyMessage(s.environment, s.links, anomaly, s.organization(ctx, anomaly.OrganizationID)), nil
	}
	return "", fmt.Errorf("limitnotice: no message for a %s notice", notice.Kind)
}

// organization is the organization a message names, or one with only its id when it cannot
// be read: a notice is posted all the same.
func (s *Sender) organization(ctx context.Context, id string) store.Organization {
	if s.organizations == nil || id == "" {
		return store.Organization{ID: id}
	}
	org, err := s.organizations.Get(ctx, id)
	if err != nil {
		if !errors.Is(err, store.ErrNoOrganization) {
			s.logger.Warn("could not read a notice's organization; naming it by id", "organization", id, "error", err)
		}
		return store.Organization{ID: id}
	}
	return org
}

// app is the app a message names, as organization is.
func (s *Sender) app(ctx context.Context, id string) store.App {
	if s.apps == nil || id == "" {
		return store.App{ID: id}
	}
	app, err := s.apps.Get(ctx, id)
	if err != nil {
		if !errors.Is(err, store.ErrNoApp) {
			s.logger.Warn("could not read a notice's app; naming it by id", "app", id, "error", err)
		}
		return store.App{ID: id}
	}
	return app
}
