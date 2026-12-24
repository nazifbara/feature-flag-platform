package main

import (
	"context"
	"database/sql"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"sync"
	"testing"
	"time"
	"uuid"

	connect "connectrpc.com/connect/v2"
	"connectrpc.com/connect/v2/connecthttp"
	"github.com/nazifbara/feature-flag-platform/api/internal/database"
	"github.com/nazifbara/feature-flag-platform/api/internal/envbroadcaster"
	"github.com/nazifbara/feature-flag-platform/api/internal/sdkservice"
	"github.com/nazifbara/feature-flag-platform/api/internal/store"
	"github.com/nazifbara/feature-flag-platform/api/internal/testutil"
	sdkv1 "github.com/nazifbara/feature-flag-platform/gen/go/ffp/sdk/v1"
	"github.com/nazifbara/feature-flag-platform/gen/go/ffp/sdk/v1/sdkv1connect"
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

// BenchmarkSubscribeEndToEnd measures real end-to-end propagation latency from
// a DB write (UpdateFlagSetting -> Postgres NOTIFY -> dbListener ->
// EnvBroadcaster -> sdkservice.Subscribe -> Connect client stream.Receive)
// across 1 and 10 concurrent SDK clients.
func BenchmarkSubscribeEndToEnd(b *testing.B) {
	dbURL := os.Getenv("TEST_DB_URL")
	db, err := sql.Open("postgres", dbURL)
	if err != nil {
		b.Fatalf("sql.Open(): %v", err)
	}
	b.Cleanup(func() { _ = db.Close() })
	resetBenchDB := func(b *testing.B) {
		b.Helper()
		_, err := db.Exec(`
			DO $$ DECLARE r record; BEGIN
				FOR r IN SELECT tablename FROM pg_tables
					WHERE schemaname = 'public' AND tablename <> 'goose_db_version'
				LOOP
					EXECUTE 'TRUNCATE TABLE ' || quote_ident(r.tablename) || ' RESTART IDENTITY CASCADE';
				END LOOP;
			END $$;`)
		if err != nil {
			b.Fatalf("resetBenchDB: %v", err)
		}
	}

	st, err := store.New(dbURL)
	if err != nil {
		b.Fatalf("store.New(): %v", err)
	}
	actor := &store.Actor{Type: "user", ID: uuid.New()}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))

	for _, numClients := range []int{1, 10, 100, 1000} {
		b.Run(fmt.Sprintf("clients=%d", numClients), func(b *testing.B) {
			resetBenchDB(b)
			ctx := context.Background()

			env, err := st.CreateEnv(ctx, "prod", uuid.NewV7(), actor)
			if err != nil {
				b.Fatalf("CreateEnv(): %v", err)
			}
			flag, err := st.CreateFlag(ctx, "checkout", uuid.NewV7(), actor)
			if err != nil {
				b.Fatalf("CreateFlag(): %v", err)
			}
			setting, err := st.GetFlagSetting(ctx, database.GetFlagSettingParams{
				FlagID:        flag.ID,
				EnvironmentID: env.ID,
			})
			if err != nil {
				b.Fatalf("GetFlagSetting(): %v", err)
			}

			broadcaster := envbroadcaster.New()
			dbl := newDBListener(dbURL, broadcaster, logger)
			runCtx, runCancel := context.WithCancel(ctx)
			dblDone := make(chan error, 1)
			go func() {
				dblDone <- dbl.start(runCtx, "change_logs")
			}()

			deadline := time.Now().Add(2 * time.Second)
			for {
				if err := dbl.listener.Ping(); err == nil {
					break
				} else if time.Now().After(deadline) {
					b.Fatalf("listener.Ping(): %v", err)
				}
				time.Sleep(10 * time.Millisecond)
			}

			connectServer := connect.NewServer()
			sdkv1connect.RegisterSdkServiceHandler(connectServer, sdkservice.New(st, broadcaster))
			mux := http.NewServeMux()
			connecthttp.Mount(mux, connectServer)

			ts := httptest.NewUnstartedServer(mux)
			p := new(http.Protocols)
			p.SetHTTP1(true)
			p.SetUnencryptedHTTP2(true)
			ts.Config.Protocols = p
			ts.Config.HTTP2 = &http.HTTP2Config{
				MaxConcurrentStreams: max(250, numClients+10),
			}
			ts.Config.BaseContext = func(net.Listener) context.Context { return runCtx }
			ts.Start()
			defer func() {
				runCancel()
				ts.Close()
				<-dblDone
			}()

			h2p := new(http.Protocols)
			h2p.SetUnencryptedHTTP2(true)
			httpClient := &http.Client{
				Transport: &http.Transport{
					Protocols: h2p,
				},
			}
			client := sdkv1connect.NewSdkServiceClient(
				connect.NewClient(connecthttp.NewTransport(httpClient, ts.URL)),
			)

			// Connect all SDK clients and consume their initial snapshot.
			streams := make([]sdkv1connect.SdkServiceSubscribeClientStream, numClients)
			for i := range numClients {
				stream, err := client.Subscribe(runCtx, &sdkv1.SubscribeRequest{
					EnvironmentId: env.ID.String(),
					SinceVersion:  0,
				})
				if err != nil {
					b.Fatalf("Subscribe(%d): %v", i, err)
				}
				defer stream.Close()
				if _, err := stream.Receive(); err != nil {
					b.Fatalf("initial Receive(%d): %v", i, err)
				}
				streams[i] = stream
			}

			var totalSamples, notifySamples []time.Duration
			enabled := setting.Enabled

			b.ResetTimer()
			for b.Loop() {
				enabled = !enabled
				writeStart := time.Now()
				if _, err := st.UpdateFlagSetting(ctx, uuid.NewV7(), actor, store.FlagSettingUpdate{
					ID:      setting.ID,
					Enabled: &enabled,
				}); err != nil {
					b.Fatalf("UpdateFlagSetting(): %v", err)
				}
				commitDone := time.Now()

				var wg sync.WaitGroup
				for i, stream := range streams {
					wg.Go(func() {
						if _, err := stream.Receive(); err != nil {
							b.Errorf("Receive(%d): %v", i, err)
						}
					})
				}
				wg.Wait()
				receivedAt := time.Now()

				totalSamples = append(totalSamples, receivedAt.Sub(writeStart))
				notifySamples = append(notifySamples, receivedAt.Sub(commitDone))
			}
			b.StopTimer()

			reportPct := func(samples []time.Duration, prefix string) {
				if len(samples) == 0 {
					return
				}
				slices.Sort(samples)
				pct := func(p float64) float64 {
					idx := min(int(float64(len(samples))*p), len(samples)-1)
					return float64(samples[idx].Microseconds()) / 1000.0
				}
				b.ReportMetric(pct(0.50), prefix+"-p50-ms")
				b.ReportMetric(pct(0.95), prefix+"-p95-ms")
				b.ReportMetric(pct(0.99), prefix+"-p99-ms")
			}
			reportPct(notifySamples, "notify")
			reportPct(totalSamples, "total")
		})
	}
}
