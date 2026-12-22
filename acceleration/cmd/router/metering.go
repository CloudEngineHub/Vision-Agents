package main

import (
	"context"
	"log/slog"
	"time"

	"github.com/GetStream/Vision-Agents/acceleration/internal/alerts"
	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/toolchanges"
	"github.com/GetStream/Vision-Agents/acceleration/internal/routing"
)

// meteringAlertEvery is how often one item's metering alert is sent at most: each is an
// adapter or a price to fix, not an outage, and the rows are written meanwhile.
const meteringAlertEvery = time.Hour

// startMeteringAlerts sends an alert for each item whose rows this process recorded with no
// usage, on an estimate, with no price or with tokens that do not add up, until the returned
// function stops it, after one last check. It also sends one for each tool of a built-in
// connector that its provider changed, since that review can wait an hour too. It is a loop of
// its own because each item is held back for an hour, where the usage alerts hold one back for
// a minute. A refused provider key and a mem0 refusal send no alert: Datadog alerts on their
// counters.
func startMeteringAlerts(ctx context.Context, source, shard string, logger *slog.Logger) (stop func()) {
	return startAlerts(ctx, alerts.New(alerts.Options{
		Logger: logger, Source: source, Tags: map[string]string{"shard": shard}, Every: usageAlertEvery, Limit: meteringAlertEvery,
	}, meteringConditions()...))
}

// meteringConditions are the alerts startMeteringAlerts runs, each sending one item at most once
// per meteringAlertEvery.
func meteringConditions() []alerts.Condition {
	return append(routing.MeteringAlerts(meteringAlertEvery), toolchanges.Alert(meteringAlertEvery))
}

// startAlerts runs the loop until the returned function stops it, which waits for its last
// check. Shutdown does not end it: what the rows recorded while the writer drains still alerts.
func startAlerts(ctx context.Context, loop *alerts.Loop) (stop func()) {
	background, cancel := context.WithCancel(context.WithoutCancel(ctx))
	done := make(chan struct{})
	go func() {
		defer close(done)
		loop.Run(background)
	}()
	return func() {
		cancel()
		<-done
	}
}
