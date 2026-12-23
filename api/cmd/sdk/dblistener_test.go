package main

import (
	"context"
	"io"
	"log/slog"
	"os"
	"testing"
	"time"
	"uuid"

	"github.com/nazifbara/feature-flag-platform/api/internal/envbroadcaster"
	"github.com/nazifbara/feature-flag-platform/api/internal/testutil"
)

// TestMain runs the tests while holding testutil.DBLock.
func TestMain(m *testing.M) { testutil.Main(m) }

func expectSignal(t *testing.T, ch <-chan struct{}) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for broadcaster wakeup")
	}
}

func expectNoSignal(t *testing.T, ch <-chan struct{}) {
	t.Helper()
	select {
	case <-ch:
		t.Fatal("got unexpected broadcaster wakeup")
	case <-time.After(150 * time.Millisecond):
	}
}

// dbListener forwards per-environment notifications only to matching
// subscribers, fans out "all" to every subscriber, and exits promptly on
// context cancellation.
func TestDBListener(t *testing.T) {
	db := testutil.OpenDB(t)
	testutil.ResetDB(t, db)

	broadcaster := envbroadcaster.New()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	dbl := newDBListener(os.Getenv("TEST_DB_URL"), broadcaster, logger)

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- dbl.start(ctx, "change_logs")
	}()

	// Wait until pq.Listener finishes its initial connect and LISTEN.
	deadline := time.Now().Add(2 * time.Second)
	for {
		if err := dbl.listener.Ping(); err == nil {
			break
		} else if time.Now().After(deadline) {
			t.Fatalf("listener.Ping(): %v", err)
		}
		time.Sleep(10 * time.Millisecond)
	}

	envA := uuid.New().String()
	envB := uuid.New().String()
	chA := make(chan struct{}, 1)
	chB := make(chan struct{}, 1)
	broadcaster.Subscribe(envA, chA)
	broadcaster.Subscribe(envB, chB)

	t.Run("routes per-environment notification", func(t *testing.T) {
		if _, err := db.Exec("SELECT pg_notify('change_logs', $1)", envA); err != nil {
			t.Fatalf("pg_notify(%s): %v", envA, err)
		}
		expectSignal(t, chA)
		expectNoSignal(t, chB)
	})

	t.Run("fans out all notification to every subscriber", func(t *testing.T) {
		if _, err := db.Exec("SELECT pg_notify('change_logs', 'all')"); err != nil {
			t.Fatalf("pg_notify(all): %v", err)
		}
		expectSignal(t, chA)
		expectSignal(t, chB)
	})

	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("start() returned %v on cancel, want nil", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("start() did not exit after context cancellation")
	}
}
