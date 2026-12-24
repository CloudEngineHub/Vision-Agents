package main

import (
	"context"
	"log/slog"
	"time"

	"github.com/GetStream/Vision-Agents/acceleration/internal/goroutine"
	"github.com/GetStream/Vision-Agents/acceleration/internal/session"
)

// startHeartbeats says, every session.HeartbeatEvery until ctx is done, that this router still
// runs each of its sessions, so a stop on another router does not take one whose claim in the
// directory lapsed for a while for a session nobody runs (Manager.CloseRow).
func startHeartbeats(ctx context.Context, sessions *session.Manager, logger *slog.Logger) {
	beat := func() {
		// Why: a shard connection that hangs would otherwise stall every later beat with it.
		beatCtx, cancel := context.WithTimeout(ctx, heartbeatWithin)
		defer cancel()
		if err := sessions.Beat(beatCtx); err != nil && ctx.Err() == nil {
			logger.Warn("could not say which sessions this router runs", "error", err)
		}
	}
	goroutine.Go(ctx, func() {
		// Once at start too, so the beats a router that went away left behind are pruned without
		// waiting a whole interval.
		beat()
		ticker := time.NewTicker(session.HeartbeatEvery)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				beat()
			}
		}
	})
}

// heartbeatWithin bounds one beat and its prune, well inside session.HeartbeatEvery.
const heartbeatWithin = 30 * time.Second
