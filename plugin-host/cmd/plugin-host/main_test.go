package main

import (
	"context"
	"io"
	"log/slog"
	"path/filepath"
	"testing"
	"time"

	"sub2api-plugin-host/internal/scoring"
	"sub2api-plugin-host/internal/telemetry"
)

func TestWaitForScheduler_ExitsBeforePoolCloseAndHandlesTimeout(t *testing.T) {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))

	// 1. Nil channel returns immediately.
	if !waitForScheduler(nil, 50*time.Millisecond, logger) {
		t.Fatal("expected nil done channel to return true")
	}

	// 2. Real scoring.Scheduler exits cleanly after ctx cancellation.
	cfgStore, err := telemetry.NewConfigStore(filepath.Join(t.TempDir(), "aq.json"))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	sched := scoring.NewScheduler(nil, cfgStore, logger)
	sched.Start(ctx)

	cancel()
	if !waitForScheduler(sched.Done(), time.Second, logger) {
		t.Fatal("expected scheduler to exit before shutdown timeout")
	}

	// 3. Unclosed channel times out cleanly without hanging shutdown.
	never := make(chan struct{})
	if waitForScheduler(never, 20*time.Millisecond, logger) {
		t.Fatal("expected waitForScheduler to return false on timeout")
	}
}
