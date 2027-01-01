package sdk

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"uuid"

	"connectrpc.com/connect/v2"
	"connectrpc.com/connect/v2/connecthttp"
	"github.com/nazifbara/feature-flag-platform/evaluator"
	sdkv1 "github.com/nazifbara/feature-flag-platform/gen/go/ffp/sdk/v1"
	"github.com/nazifbara/feature-flag-platform/gen/go/ffp/sdk/v1/sdkv1connect"
)

type fakeSDKServer struct {
	subscribe func(context.Context, *sdkv1.SubscribeRequest, sdkv1connect.SdkServiceSubscribeServerStream) error
}

func (f fakeSDKServer) Subscribe(ctx context.Context, req *sdkv1.SubscribeRequest, stream sdkv1connect.SdkServiceSubscribeServerStream) error {
	return f.subscribe(ctx, req, stream)
}

type failingServiceClient struct {
	err   error
	calls atomic.Int32
	onSub func(ctx context.Context, req *sdkv1.SubscribeRequest)
}

func (f *failingServiceClient) Subscribe(ctx context.Context, req *sdkv1.SubscribeRequest) (sdkv1connect.SdkServiceSubscribeClientStream, error) {
	f.calls.Add(1)
	if f.onSub != nil {
		f.onSub(ctx, req)
	}
	return sdkv1connect.SdkServiceSubscribeClientStream{}, f.err
}

func newFakeConnectServer(fn func(context.Context, *sdkv1.SubscribeRequest, sdkv1connect.SdkServiceSubscribeServerStream) error) (*http.Server, context.CancelFunc) {
	server := connect.NewServer()
	sdkv1connect.RegisterSdkServiceHandler(server, fakeSDKServer{subscribe: fn})
	mux := http.NewServeMux()
	connecthttp.Mount(mux, server)

	serverCtx, serverCancel := context.WithCancel(context.Background())
	p := new(http.Protocols)
	p.SetHTTP1(true)
	p.SetUnencryptedHTTP2(true)
	srv := &http.Server{
		Handler:     mux,
		Protocols:   p,
		BaseContext: func(net.Listener) context.Context { return serverCtx },
	}
	return srv, serverCancel
}

func startFakeServer(t *testing.T, fn func(context.Context, *sdkv1.SubscribeRequest, sdkv1connect.SdkServiceSubscribeServerStream) error) string {
	t.Helper()
	server := connect.NewServer()
	sdkv1connect.RegisterSdkServiceHandler(server, fakeSDKServer{subscribe: fn})
	mux := http.NewServeMux()
	connecthttp.Mount(mux, server)

	serverCtx, serverCancel := context.WithCancel(context.Background())
	ts := httptest.NewUnstartedServer(mux)
	p := new(http.Protocols)
	p.SetHTTP1(true)
	p.SetUnencryptedHTTP2(true)
	ts.Config.Protocols = p
	ts.Config.BaseContext = func(net.Listener) context.Context { return serverCtx }
	ts.Start()
	t.Cleanup(func() {
		serverCancel()
		ts.Close()
	})
	return ts.URL
}

// Initial sync and live update against a fake server: Ready unblocks on the
// first snapshot, live ChangeLogs update Evaluate, and Close stops cleanly
// without reporting a canceled error.
func TestClientInitialSyncAndLiveUpdate(t *testing.T) {
	envID := uuid.New().String()
	flagID, ruleID := uuid.New(), uuid.New()
	sendUpdate := make(chan struct{})
	var gotReq atomic.Pointer[sdkv1.SubscribeRequest]

	url := startFakeServer(t, func(ctx context.Context, req *sdkv1.SubscribeRequest, stream sdkv1connect.SdkServiceSubscribeServerStream) error {
		gotReq.Store(req)
		if err := stream.Send(&sdkv1.SubscribeResponse{
			Data: &sdkv1.SubscribeResponse_Snapshot{
				Snapshot: sampleSnapshot(3, "prod", "checkout", flagID, ruleID, true),
			},
		}); err != nil {
			return err
		}
		select {
		case <-sendUpdate:
		case <-ctx.Done():
			return nil
		}
		if err := stream.Send(&sdkv1.SubscribeResponse{
			Data: &sdkv1.SubscribeResponse_ChangeLogs{
				ChangeLogs: batch(entry(4, &sdkv1.SettingUpdated{FlagKey: "checkout", Enabled: false})),
			},
		}); err != nil {
			return err
		}
		<-ctx.Done()
		return nil
	})

	c, err := New(url, envID)
	if err != nil {
		t.Fatalf("New(): %v", err)
	}

	var errCount atomic.Int32
	c.Start(context.Background(), func(err error) {
		errCount.Add(1)
	})
	defer c.Close()

	select {
	case <-c.Ready():
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for Ready()")
	}

	req := gotReq.Load()
	if req == nil || req.EnvironmentId != envID || req.SinceVersion != 0 {
		t.Fatalf("server got req %+v, want %s / 0", req, envID)
	}

	attrs := map[string][]any{"user_key": {"user-1"}, "country": {"FR"}, "beta": {true}, "age": {float64(21)}}
	on, reason, err := c.Evaluate("checkout", attrs, false)
	if err != nil || !on || reason != evaluator.RuleMatchReason+ruleID.String() {
		t.Fatalf("Evaluate(initial) = (%v, %q, %v), want (true, rule_match, nil)", on, reason, err)
	}

	// Trigger live ChangeLog update and wait for Evaluate to reflect it.
	close(sendUpdate)
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		on, reason, err = c.Evaluate("checkout", attrs, true)
		if err == nil && !on && reason == evaluator.MasterSwitchReason {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if err != nil || on || reason != evaluator.MasterSwitchReason {
		t.Fatalf("Evaluate(after live update) = (%v, %q, %v), want (false, %q, nil)", on, reason, err, evaluator.MasterSwitchReason)
	}

	c.Close()
	if got := errCount.Load(); got != 0 {
		t.Fatalf("onError called %d times on clean shutdown, want 0", got)
	}
}

// Permanent server errors (CodeNotFound, ErrEnvironmentDeleted) are reported via
// onError and stop the reconnect loop instead of retrying forever.
func TestClientStopsOnPermanentErrors(t *testing.T) {
	t.Run("CodeNotFound", func(t *testing.T) {
		var attempts atomic.Int32
		url := startFakeServer(t, func(ctx context.Context, req *sdkv1.SubscribeRequest, stream sdkv1connect.SdkServiceSubscribeServerStream) error {
			attempts.Add(1)
			return connect.NewError(connect.CodeNotFound, "environment not found")
		})

		c, err := New(url, uuid.New().String())
		if err != nil {
			t.Fatalf("New(): %v", err)
		}
		c.sleep = func(context.Context, time.Duration) {}

		gotErr := make(chan error, 1)
		c.Start(context.Background(), func(err error) {
			select {
			case gotErr <- err:
			default:
			}
		})
		defer c.Close()

		select {
		case err := <-gotErr:
			var ce *connect.Error
			if !errors.As(err, &ce) || ce.Code() != connect.CodeNotFound {
				t.Fatalf("onError = %v, want connect.CodeNotFound", err)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("timed out waiting for CodeNotFound")
		}
		// Wait briefly and verify it didn't keep retrying.
		time.Sleep(30 * time.Millisecond)
		if got := attempts.Load(); got != 1 {
			t.Fatalf("Subscribe attempts = %d, want 1 (no retries on CodeNotFound)", got)
		}
	})

	t.Run("ErrEnvironmentDeleted", func(t *testing.T) {
		var attempts atomic.Int32
		url := startFakeServer(t, func(ctx context.Context, req *sdkv1.SubscribeRequest, stream sdkv1connect.SdkServiceSubscribeServerStream) error {
			attempts.Add(1)
			if err := stream.Send(&sdkv1.SubscribeResponse{
				Data: &sdkv1.SubscribeResponse_Snapshot{
					Snapshot: &sdkv1.Snapshot{Version: 3, EnvironmentName: "prod"},
				},
			}); err != nil {
				return err
			}
			return stream.Send(&sdkv1.SubscribeResponse{
				Data: &sdkv1.SubscribeResponse_ChangeLogs{
					ChangeLogs: batch(entry(4, &sdkv1.EnvironmentDeleted{})),
				},
			})
		})

		c, err := New(url, uuid.New().String())
		if err != nil {
			t.Fatalf("New(): %v", err)
		}
		c.sleep = func(context.Context, time.Duration) {}

		gotErr := make(chan error, 1)
		c.Start(context.Background(), func(err error) {
			select {
			case gotErr <- err:
			default:
			}
		})
		defer c.Close()

		select {
		case err := <-gotErr:
			if !errors.Is(err, ErrEnvironmentDeleted) {
				t.Fatalf("onError = %v, want ErrEnvironmentDeleted", err)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("timed out waiting for ErrEnvironmentDeleted")
		}
		time.Sleep(30 * time.Millisecond)
		if got := attempts.Load(); got != 1 {
			t.Fatalf("Subscribe attempts = %d, want 1 (no retries on ErrEnvironmentDeleted)", got)
		}
	})
}

// Killing the server mid-stream does not interrupt local evaluation, and
// restarting the server on the same address makes the client reconnect from
// its synced version and catch up on missed changes.
func TestClientSurvivesServerRestartAndCatchesUp(t *testing.T) {
	envID := uuid.New().String()
	flagID, ruleID := uuid.New(), uuid.New()
	attrs := map[string][]any{"user_key": {"user-1"}, "country": {"FR"}, "beta": {true}, "age": {float64(21)}}

	ln1, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("Listen(): %v", err)
	}
	addr := ln1.Addr().String()

	srv1, cancel1 := newFakeConnectServer(func(ctx context.Context, req *sdkv1.SubscribeRequest, stream sdkv1connect.SdkServiceSubscribeServerStream) error {
		if err := stream.Send(&sdkv1.SubscribeResponse{
			Data: &sdkv1.SubscribeResponse_Snapshot{
				Snapshot: sampleSnapshot(3, "prod", "checkout", flagID, ruleID, true),
			},
		}); err != nil {
			return err
		}
		<-ctx.Done()
		return nil
	})
	go func() { _ = srv1.Serve(ln1) }()

	c, err := New("http://"+addr, envID)
	if err != nil {
		t.Fatalf("New(): %v", err)
	}
	// Fast backoff so the test reconnects quickly without real 100ms+ waits.
	c.sleep = func(ctx context.Context, _ time.Duration) {
		timer := time.NewTimer(5 * time.Millisecond)
		defer timer.Stop()
		select {
		case <-ctx.Done():
		case <-timer.C:
		}
	}

	var errSeen atomic.Int32
	c.Start(context.Background(), func(error) {
		errSeen.Add(1)
	})
	defer c.Close()

	select {
	case <-c.Ready():
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for initial Ready()")
	}

	// Kill server #1 mid-stream.
	cancel1()
	_ = srv1.Close()

	// Wait for the client to observe the disconnect/reconnect failure.
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) && errSeen.Load() == 0 {
		time.Sleep(5 * time.Millisecond)
	}

	// Evaluation must remain uninterrupted while the server is down.
	on, reason, err := c.Evaluate("checkout", attrs, false)
	if err != nil || !on || reason != evaluator.RuleMatchReason+ruleID.String() {
		t.Fatalf("Evaluate(while server down) = (%v, %q, %v), want (true, rule_match, nil)", on, reason, err)
	}

	// Restart server #2 on the exact same address.
	ln2, err := net.Listen("tcp", addr)
	if err != nil {
		t.Fatalf("re-Listen(%s): %v", addr, err)
	}
	var gotSinceVersion atomic.Int64
	srv2, cancel2 := newFakeConnectServer(func(ctx context.Context, req *sdkv1.SubscribeRequest, stream sdkv1connect.SdkServiceSubscribeServerStream) error {
		gotSinceVersion.Store(req.SinceVersion)
		if err := stream.Send(&sdkv1.SubscribeResponse{
			Data: &sdkv1.SubscribeResponse_ChangeLogs{
				ChangeLogs: batch(entry(4, &sdkv1.SettingUpdated{FlagKey: "checkout", Enabled: false})),
			},
		}); err != nil {
			return err
		}
		<-ctx.Done()
		return nil
	})
	go func() { _ = srv2.Serve(ln2) }()
	t.Cleanup(func() {
		cancel2()
		_ = srv2.Close()
	})

	// Client should reconnect with SinceVersion=3 and catch up to version 4.
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		on, reason, err = c.Evaluate("checkout", attrs, true)
		if err == nil && !on && reason == evaluator.MasterSwitchReason {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if err != nil || on || reason != evaluator.MasterSwitchReason {
		t.Fatalf("Evaluate(after server restart) = (%v, %q, %v), want (false, %q, nil)", on, reason, err, evaluator.MasterSwitchReason)
	}
	if got := gotSinceVersion.Load(); got != 3 {
		t.Fatalf("reconnected SinceVersion = %d, want 3", got)
	}
}

// Backoff doubles from baseDelay up to maxDelay with injected jitter and never
// overflows even after many consecutive failures.
func TestClientBackoffDeterministic(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	var delays []time.Duration
	reached := make(chan struct{})
	svc := &failingServiceClient{err: errors.New("unavailable")}
	c := &Client{
		service:   svc,
		envID:     uuid.New().String(),
		store:     newStore(),
		randFloat: func() float64 { return 0.5 },
		sleep: func(_ context.Context, d time.Duration) {
			delays = append(delays, d)
			if len(delays) == 42 {
				close(reached)
				cancel()
			}
		},
	}

	c.Start(ctx, nil)
	select {
	case <-reached:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for backoff samples")
	}
	c.Close()

	// With baseDelay=100ms, maxDelay=30s, randFloat=0.5:
	// attempt 0 -> 50ms, 1 -> 100ms, 2 -> 200ms, ..., 8 -> 12.8s, 9+ -> 15s (capped).
	wantPrefix := []time.Duration{
		50 * time.Millisecond,
		100 * time.Millisecond,
		200 * time.Millisecond,
		400 * time.Millisecond,
		800 * time.Millisecond,
		1600 * time.Millisecond,
		3200 * time.Millisecond,
		6400 * time.Millisecond,
		12800 * time.Millisecond,
		15 * time.Second,
		15 * time.Second,
	}
	if len(delays) < len(wantPrefix) {
		t.Fatalf("got %d backoff sleeps, want at least %d", len(delays), len(wantPrefix))
	}
	for i, want := range wantPrefix {
		if delays[i] != want {
			t.Errorf("delay[%d] = %v, want %v", i, delays[i], want)
		}
	}
	for i := len(wantPrefix); i < len(delays); i++ {
		if delays[i] != 15*time.Second {
			t.Errorf("delay[%d] = %v, want capped 15s (possible overflow)", i, delays[i])
		}
	}
}

// Close is safe before Start, idempotent, cancels mid-reconnect sleeps
// promptly without extra Subscribe calls, and leaves no goroutines behind.
func TestClientCloseNoGoroutineLeak(t *testing.T) {
	t.Run("before Start and idempotent", func(t *testing.T) {
		c := &Client{store: newStore()}
		c.Close()
		c.Close()
	})

	t.Run("mid-reconnect leaves no goroutines behind", func(t *testing.T) {
		runtime.GC()
		time.Sleep(10 * time.Millisecond)
		before := runtime.NumGoroutine()

		inSleep := make(chan struct{})
		svc := &failingServiceClient{err: errors.New("unavailable")}
		c := &Client{
			service:   svc,
			envID:     uuid.New().String(),
			store:     newStore(),
			randFloat: func() float64 { return 1.0 },
			sleep: func(ctx context.Context, _ time.Duration) {
				select {
				case inSleep <- struct{}{}:
				default:
				}
				<-ctx.Done()
			},
		}

		c.Start(context.Background(), nil)
		select {
		case <-inSleep:
		case <-time.After(2 * time.Second):
			t.Fatal("timed out waiting for client to enter backoff sleep")
		}

		done := make(chan struct{})
		go func() {
			c.Close()
			close(done)
		}()
		select {
		case <-done:
		case <-time.After(2 * time.Second):
			t.Fatal("Close() hung when called mid-reconnect")
		}

		if got := svc.calls.Load(); got != 1 {
			t.Errorf("Subscribe called %d times after Close mid-reconnect, want 1", got)
		}

		deadline := time.Now().Add(time.Second)
		for time.Now().Before(deadline) && runtime.NumGoroutine() > before {
			runtime.Gosched()
			time.Sleep(5 * time.Millisecond)
		}
		if after := runtime.NumGoroutine(); after > before {
			t.Errorf("goroutine leak: before=%d, after=%d", before, after)
		}
	})
}

// New rejects an invalid environment ID UUID.
func TestNewRejectsInvalidEnvID(t *testing.T) {
	if _, err := New("http://localhost:8080", "not-a-uuid"); err == nil {
		t.Fatal("New(invalid envID) = nil error, want error")
	}
}

func TestClientEvaluate(t *testing.T) {
	attrs := map[string][]any{
		"user_key": {"user-1"},
		"country":  {"FR"},
		"beta":     {true},
		"age":      {float64(21)},
	}

	t.Run("before sync returns defaultVal and ErrNotReady", func(t *testing.T) {
		c := &Client{store: newStore()}
		for _, def := range []bool{false, true} {
			on, reason, err := c.Evaluate("checkout", attrs, def)
			if on != def || reason != "" || !errors.Is(err, ErrNotReady) {
				t.Errorf("Evaluate(def=%v) = (%v, %q, %v), want (%v, \"\", ErrNotReady)", def, on, reason, err, def)
			}
		}
	})

	t.Run("missing flag returns defaultVal and ErrFlagNotFound", func(t *testing.T) {
		c := &Client{store: newStore()}
		if err := c.store.applySnapshot(sampleSnapshot(1, "prod", "checkout", uuid.New(), uuid.New(), true)); err != nil {
			t.Fatalf("applySnapshot(): %v", err)
		}
		for _, def := range []bool{false, true} {
			on, reason, err := c.Evaluate("unknown", attrs, def)
			if on != def || reason != "" || !errors.Is(err, ErrFlagNotFound) {
				t.Errorf("Evaluate(def=%v) = (%v, %q, %v), want (%v, \"\", ErrFlagNotFound)", def, on, reason, err, def)
			}
		}
	})

	t.Run("evaluation error returns defaultVal and error", func(t *testing.T) {
		c := &Client{store: newStore()}
		if err := c.store.applySnapshot(sampleSnapshot(1, "prod", "checkout", uuid.New(), uuid.New(), true)); err != nil {
			t.Fatalf("applySnapshot(): %v", err)
		}
		// Missing user_key triggers an evaluator error.
		on, reason, err := c.Evaluate("checkout", map[string][]any{"country": {"FR"}}, true)
		if !on || reason != "" || err == nil {
			t.Errorf("Evaluate(missing user_key) = (%v, %q, %v), want (true, \"\", non-nil err)", on, reason, err)
		}
	})

	t.Run("evaluates matching rule, disabled, and archived flags", func(t *testing.T) {
		c := &Client{store: newStore()}
		flagID, ruleID := uuid.New(), uuid.New()
		snap := sampleSnapshot(1, "prod", "checkout", flagID, ruleID, true)
		if err := c.store.applySnapshot(snap); err != nil {
			t.Fatalf("applySnapshot(): %v", err)
		}

		on, reason, err := c.Evaluate("checkout", attrs, false)
		if err != nil || !on || reason != evaluator.RuleMatchReason+ruleID.String() {
			t.Fatalf("Evaluate(enabled) = (%v, %q, %v), want (true, %q, nil)", on, reason, err, evaluator.RuleMatchReason+ruleID.String())
		}

		// Disabled flag returns false regardless of defaultVal=true.
		if err := c.store.applyChangeLogs(batch(entry(2, &sdkv1.SettingUpdated{FlagKey: "checkout", Enabled: false}))); err != nil {
			t.Fatalf("applyChangeLogs(disable): %v", err)
		}
		on, reason, err = c.Evaluate("checkout", attrs, true)
		if err != nil || on || reason != evaluator.MasterSwitchReason {
			t.Fatalf("Evaluate(disabled) = (%v, %q, %v), want (false, %q, nil)", on, reason, err, evaluator.MasterSwitchReason)
		}

		// Archived flag returns false with FlagArchived regardless of defaultVal=true.
		if err := c.store.applyChangeLogs(batch(entry(3, &sdkv1.FlagArchived{Key: "checkout"}))); err != nil {
			t.Fatalf("applyChangeLogs(archive): %v", err)
		}
		on, reason, err = c.Evaluate("checkout", attrs, true)
		if err != nil || on || reason != evaluator.FlagArchived {
			t.Fatalf("Evaluate(archived) = (%v, %q, %v), want (false, %q, nil)", on, reason, err, evaluator.FlagArchived)
		}
	})

	t.Run("concurrent Evaluate during updates is race-free", func(t *testing.T) {
		c := &Client{store: newStore()}
		flagID, ruleID := uuid.New(), uuid.New()
		if err := c.store.applySnapshot(sampleSnapshot(1, "prod", "checkout", flagID, ruleID, true)); err != nil {
			t.Fatalf("applySnapshot(): %v", err)
		}

		var wg sync.WaitGroup
		for range 8 {
			wg.Go(func() {
				for range 200 {
					_, _, err := c.Evaluate("checkout", attrs, false)
					if err != nil {
						t.Errorf("Evaluate(): %v", err)
						return
					}
				}
			})
		}
		for v := int64(2); v <= 40; v++ {
			if err := c.store.applyChangeLogs(batch(entry(v, &sdkv1.SettingUpdated{
				FlagKey: "checkout",
				Enabled: v%2 == 0,
			}))); err != nil {
				t.Fatalf("applyChangeLogs(%d): %v", v, err)
			}
		}
		wg.Wait()
	})
}
