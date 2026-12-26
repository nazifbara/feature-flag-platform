package sdk

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"connectrpc.com/connect/v2"
	"connectrpc.com/connect/v2/connecthttp"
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

// Start sends envID and sinceVersion, reads messages until the server closes
// cleanly, and returns nil on EOF.
func TestClientStartCleanEOF(t *testing.T) {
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

	c := New(url)
	if err := c.Start(context.Background(), "env-123", 4); err != nil {
		t.Fatalf("Start() = %v, want nil on EOF", err)
	}
	if gotReq == nil || gotReq.EnvironmentId != "env-123" || gotReq.SinceVersion != 4 {
		t.Fatalf("server got req %+v, want env-123 / 4", gotReq)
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
	c := New(url)
	done := make(chan error, 1)
	go func() {
		done <- c.Start(ctx, "env-123", 0)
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

	c := New(url)
	err := c.Start(context.Background(), "env-missing", 0)
	var ce *connect.Error
	if !errors.As(err, &ce) || ce.Code() != connect.CodeNotFound {
		t.Fatalf("Start() error = %v, want connect.CodeNotFound", err)
	}
}

// If Subscribe itself fails before returning a live stream, Start returns the
// error cleanly instead of panicking in a deferred stream.Close().
func TestClientStartSubscribeErrorDoesNotPanic(t *testing.T) {
	want := errors.New("dial failed")
	c := &Client{service: failingServiceClient{err: want}}
	if err := c.Start(context.Background(), "env-123", 0); !errors.Is(err, want) {
		t.Fatalf("Start() = %v, want %v", err, want)
	}
}
