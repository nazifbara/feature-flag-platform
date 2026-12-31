package sdk

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"sync"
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
	err error
}

func (f failingServiceClient) Subscribe(context.Context, *sdkv1.SubscribeRequest) (sdkv1connect.SdkServiceSubscribeClientStream, error) {
	return sdkv1connect.SdkServiceSubscribeClientStream{}, f.err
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

// Start sends the client's envID and synced version (0 initially), reads
// messages until the server closes cleanly, and returns nil on EOF.
func TestClientStartCleanEOF(t *testing.T) {
	envID := uuid.New().String()
	var gotReq *sdkv1.SubscribeRequest
	url := startFakeServer(t, func(ctx context.Context, req *sdkv1.SubscribeRequest, stream sdkv1connect.SdkServiceSubscribeServerStream) error {
		gotReq = req
		if err := stream.Send(&sdkv1.SubscribeResponse{
			Data: &sdkv1.SubscribeResponse_Snapshot{
				Snapshot: &sdkv1.Snapshot{Version: 1, EnvironmentName: "prod"},
			},
		}); err != nil {
			return err
		}
		return nil
	})

	c, err := New(url, envID)
	if err != nil {
		t.Fatalf("New(): %v", err)
	}
	if err := c.Start(context.Background()); err != nil {
		t.Fatalf("Start() = %v, want nil on EOF", err)
	}
	if gotReq == nil || gotReq.EnvironmentId != envID || gotReq.SinceVersion != 0 {
		t.Fatalf("server got req %+v, want %s / 0", gotReq, envID)
	}
}

// Canceling ctx while Start is blocked waiting in stream.Receive returns nil
// cleanly instead of surfacing a canceled error.
func TestClientStartCancelWhileWaiting(t *testing.T) {
	sent := make(chan struct{})
	url := startFakeServer(t, func(ctx context.Context, req *sdkv1.SubscribeRequest, stream sdkv1connect.SdkServiceSubscribeServerStream) error {
		if err := stream.Send(&sdkv1.SubscribeResponse{
			Data: &sdkv1.SubscribeResponse_Snapshot{
				Snapshot: &sdkv1.Snapshot{Version: 1, EnvironmentName: "prod"},
			},
		}); err != nil {
			return err
		}
		close(sent)
		<-ctx.Done()
		return nil
	})

	ctx, cancel := context.WithCancel(context.Background())
	c, err := New(url, uuid.New().String())
	if err != nil {
		t.Fatalf("New(): %v", err)
	}
	done := make(chan error, 1)
	go func() {
		done <- c.Start(ctx)
	}()

	select {
	case <-sent:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for initial message")
	}
	// Give Start a moment to block inside stream.Receive() for the next message.
	time.Sleep(20 * time.Millisecond)
	cancel()

	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Start() = %v after ctx cancel, want nil", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Start() did not exit after ctx cancel")
	}
}

// Server errors are returned directly to the caller so the library user decides
// how to handle them.
func TestClientStartServerError(t *testing.T) {
	url := startFakeServer(t, func(ctx context.Context, req *sdkv1.SubscribeRequest, stream sdkv1connect.SdkServiceSubscribeServerStream) error {
		return connect.NewError(connect.CodeNotFound, "environment not found")
	})

	c, err := New(url, uuid.New().String())
	if err != nil {
		t.Fatalf("New(): %v", err)
	}
	err = c.Start(context.Background())
	var ce *connect.Error
	if !errors.As(err, &ce) || ce.Code() != connect.CodeNotFound {
		t.Fatalf("Start() error = %v, want connect.CodeNotFound", err)
	}
}

// If Subscribe itself fails before returning a live stream, Start returns the
// error cleanly instead of panicking in a deferred stream.Close().
func TestClientStartSubscribeErrorDoesNotPanic(t *testing.T) {
	want := errors.New("dial failed")
	c := &Client{service: failingServiceClient{err: want}, envID: uuid.New().String(), store: newStore()}
	if err := c.Start(context.Background()); !errors.Is(err, want) {
		t.Fatalf("Start() = %v, want %v", err, want)
	}
}

// New rejects an invalid environment ID UUID.
func TestNewRejectsInvalidEnvID(t *testing.T) {
	if _, err := New("http://localhost:8080", "not-a-uuid"); err == nil {
		t.Fatal("New(invalid envID) = nil error, want error")
	}
}

// Ready blocks until the first snapshot arrives, then unblocks all waiters, and
// a subsequent Start resumes from the last applied version.
func TestClientReadyAndResumeVersion(t *testing.T) {
	envID := uuid.New().String()
	flagID, ruleID := uuid.New(), uuid.New()
	var gotVersions []int64
	allowFirstSend := make(chan struct{})

	url := startFakeServer(t, func(ctx context.Context, req *sdkv1.SubscribeRequest, stream sdkv1connect.SdkServiceSubscribeServerStream) error {
		gotVersions = append(gotVersions, req.SinceVersion)
		if req.SinceVersion == 0 {
			<-allowFirstSend
			if err := stream.Send(&sdkv1.SubscribeResponse{
				Data: &sdkv1.SubscribeResponse_Snapshot{
					Snapshot: sampleSnapshot(3, "prod", "checkout", flagID, ruleID, true),
				},
			}); err != nil {
				return err
			}
			// Send a follow-up change log advancing to version 4, then close.
			return stream.Send(&sdkv1.SubscribeResponse{
				Data: &sdkv1.SubscribeResponse_ChangeLogs{
					ChangeLogs: batch(entry(4, &sdkv1.SettingUpdated{FlagKey: "checkout", Enabled: false})),
				},
			})
		}
		// Second Start (reconnect) receives an environment-deleted event.
		return stream.Send(&sdkv1.SubscribeResponse{
			Data: &sdkv1.SubscribeResponse_ChangeLogs{
				ChangeLogs: batch(entry(5, &sdkv1.EnvironmentDeleted{})),
			},
		})
	})

	c, err := New(url, envID)
	if err != nil {
		t.Fatalf("New(): %v", err)
	}

	// Ready must not be closed before the first snapshot.
	select {
	case <-c.Ready():
		t.Fatal("Ready() closed before first snapshot")
	default:
	}

	done := make(chan error, 1)
	go func() { done <- c.Start(context.Background()) }()

	close(allowFirstSend)

	select {
	case <-c.Ready():
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for Ready()")
	}

	if err := <-done; err != nil {
		t.Fatalf("first Start() = %v, want nil", err)
	}

	// Verify the live change log (version 4) took effect.
	on, reason, err := c.Evaluate("checkout", map[string][]any{"user_key": {"u1"}}, true)
	if err != nil || on || reason != evaluator.MasterSwitchReason {
		t.Fatalf("Evaluate() = (%v, %q, %v), want (false, %q, nil)", on, reason, err, evaluator.MasterSwitchReason)
	}

	// Second Start should automatically send SinceVersion=4 and surface ErrEnvironmentDeleted.
	if err := c.Start(context.Background()); !errors.Is(err, ErrEnvironmentDeleted) {
		t.Fatalf("second Start() = %v, want ErrEnvironmentDeleted", err)
	}
	if len(gotVersions) != 2 || gotVersions[0] != 0 || gotVersions[1] != 4 {
		t.Fatalf("SinceVersion sequence = %v, want [0 4]", gotVersions)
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
