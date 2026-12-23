package main

import (
	"context"
	"log/slog"
	"time"

	"github.com/lib/pq"
	"github.com/nazifbara/feature-flag-platform/api/internal/envbroadcaster"
)

// dbListener bridges PostgreSQL LISTEN/NOTIFY messages from pq.Listener into
// an in-memory EnvBroadcaster.
type dbListener struct {
	listener    *pq.Listener
	logger      *slog.Logger
	broadcaster *envbroadcaster.EnvBroadcaster
}

// start subscribes to channel and forwards notifications to broadcaster until
// ctx is canceled or the listener channel closes, pinging periodically to
// detect dead connections.
func (l dbListener) start(ctx context.Context, channel string) error {
	if err := l.listener.Listen(channel); err != nil {
		return err
	}
	l.logger.Info("listening for notifications...")
	pingTicker := time.NewTicker(90 * time.Second)
	defer pingTicker.Stop()

	for {
		select {
		case <-ctx.Done():
			return l.listener.Close()
		case n, ok := <-l.listener.Notify:
			if !ok {
				return nil
			}
			if n == nil || n.Extra == "all" {
				l.broadcaster.NotifyAll()
				continue
			}
			l.broadcaster.Notify(n.Extra)
		case <-pingTicker.C:
			go func() {
				if err := l.listener.Ping(); err != nil {
					l.logger.Error("db listener ping failed", slog.Any("error", err))
				}
			}()
		}
	}
}

// newDBListener builds a dbListener backed by a reconnecting pq.Listener for
// connStr.
func newDBListener(connStr string, broadcaster *envbroadcaster.EnvBroadcaster, logger *slog.Logger) *dbListener {
	listener := pq.NewListener(
		connStr,
		10*time.Second, time.Minute,
		func(event pq.ListenerEventType, err error) {
			if err != nil {
				logger.Error(err.Error())
			}
			switch event {
			case pq.ListenerEventConnected:
				logger.Info("connected to PostgreSQL")
			case pq.ListenerEventDisconnected:
				logger.Info("disconnected from PostgreSQL, will retry...")
			case pq.ListenerEventReconnected:
				logger.Info("reconnected to PostgreSQL")
			case pq.ListenerEventConnectionAttemptFailed:
				logger.Info("connection attempt failed")
			}
		})
	return &dbListener{
		listener:    listener,
		logger:      logger,
		broadcaster: broadcaster,
	}
}
