// Package sdk provides a Go client for subscribing to feature flag updates
// from the SDK server.
package sdk

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math/rand"
	"net/http"
	"sync"
	"time"
	"uuid"

	"connectrpc.com/connect/v2"
	"connectrpc.com/connect/v2/connecthttp"
	"github.com/nazifbara/feature-flag-platform/evaluator"
	sdkv1 "github.com/nazifbara/feature-flag-platform/gen/go/ffp/sdk/v1"
	"github.com/nazifbara/feature-flag-platform/gen/go/ffp/sdk/v1/sdkv1connect"
)

var (
	// ErrEnvironmentDeleted is returned when the subscribed environment has been
	// deleted on the server.
	ErrEnvironmentDeleted error = errors.New("environment deleted")

	// ErrFlagNotFound is returned by Evaluate when no flag with the requested
	// key exists in the synced environment.
	ErrFlagNotFound = errors.New("flag key not found")

	// ErrNotReady is returned by Evaluate before the client has applied its
	// first snapshot or change log from the server.
	ErrNotReady = errors.New("not ready")

	baseDelay time.Duration = 100 * time.Millisecond

	maxDelay time.Duration = 30 * time.Second
)

// SleepFunc pauses for delay or returns early if ctx is canceled.
type SleepFunc = func(context.Context, time.Duration)

// RandFloatFunc returns a float in [0, 1) used to jitter backoff delays.
type RandFloatFunc = func() float64

// Client connects to the SDK server and consumes flag state updates over a
// Connect stream.
type Client struct {
	service   sdkv1connect.SdkServiceClient
	envID     string
	store     *store
	cancel    context.CancelFunc
	group     sync.WaitGroup
	mux       sync.Mutex
	sleep     SleepFunc
	randFloat RandFloatFunc
}

func defaultSleep(ctx context.Context, delay time.Duration) {
	timeout := time.NewTimer(delay)
	select {
	case <-ctx.Done():
		timeout.Stop()
	case <-timeout.C:
	}
}

func defaultRandFloat() float64 {
	// #nosec G404 -- backoff jitter does not need cryptographic randomness
	return rand.Float64()
}

// New returns a Client configured to subscribe to envID on the SDK server at
// baseURL over HTTP/1.1 or HTTP/2 with keepalive pings. It returns an error if
// envID is not a valid UUID.
func New(baseURL string, envID string) (*Client, error) {
	if _, err := uuid.Parse(envID); err != nil {
		return nil, err
	}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	p := new(http.Protocols)
	p.SetHTTP1(true)
	p.SetHTTP2(true)
	p.SetUnencryptedHTTP2(true)
	transport.Protocols = p
	transport.HTTP2 = &http.HTTP2Config{
		SendPingTimeout:  30 * time.Second,
		PingTimeout:      15 * time.Second,
		WriteByteTimeout: 15 * time.Second,
	}
	httpClient := &http.Client{
		Transport: transport,
	}
	connectTransport := connecthttp.NewTransport(httpClient, baseURL)
	connectClient := connect.NewClient(connectTransport)
	service := sdkv1connect.NewSdkServiceClient(connectClient)

	return &Client{
		service:   service,
		envID:     envID,
		store:     newStore(),
		group:     sync.WaitGroup{},
		sleep:     defaultSleep,
		randFloat: defaultRandFloat,
	}, nil
}

// Start launches a background goroutine that subscribes to the client's
// environment and reconnects with exponential backoff on transient failures.
// Calling Start more than once is a no-op. If non-nil, onError is invoked for
// stream and apply errors. Permanent errors (ErrEnvironmentDeleted,
// CodeNotFound, CodeInvalidArgument) stop reconnection.
func (c *Client) Start(ctx context.Context, onError func(error)) {
	c.mux.Lock()
	defer c.mux.Unlock()
	if c.cancel != nil {
		return
	}
	runCtx, cancel := context.WithCancel(ctx)
	c.cancel = cancel
	c.group.Go(func() {
		attempt := -1
		canReconnect := true
		for canReconnect {
			canReconnect = c.connect(runCtx, &attempt, onError)
		}
	})
}

// connect runs a single Subscribe stream session, returning true if the caller
// should reconnect after backing off or false to stop permanently.
func (c *Client) connect(ctx context.Context, attempt *int, onError func(error)) bool {
	if ctx.Err() != nil {
		return false
	}
	if attempt == nil || *attempt < -1 {
		panic("Client.connect: attempt must be non-nil and >= -1")
	}
	*attempt++
	stream, err := c.service.Subscribe(ctx, &sdkv1.SubscribeRequest{
		EnvironmentId: c.envID,
		SinceVersion:  c.store.currentVersion(),
	})
	oe := func(err error) {
		if onError != nil {
			onError(err)
		}
	}
	if err != nil {
		oe(err)
		c.backOff(ctx, *attempt)
		return true
	}
	defer func() { _ = stream.Close() }()
	exit := false
	for !exit {
		select {
		case <-ctx.Done():
			return false
		default:
			synced, err := c.syncOnce(ctx, stream)
			if err != nil {
				oe(err)
				if errors.Is(err, ErrEnvironmentDeleted) {
					return false
				}
				if ce, ok := errors.AsType[*connect.Error](err); ok {
					switch ce.Code() {
					case connect.CodeInvalidArgument, connect.CodeNotFound:
						return false
					}
				}
			}
			if !synced {
				c.backOff(ctx, *attempt)
				exit = true
			} else {
				*attempt = 0
			}
		}
	}
	return true
}

// backOff sleeps for an exponentially growing, jittered duration derived from
// attempt, capped at maxDelay.
func (c *Client) backOff(ctx context.Context, attempt int) {
	if attempt < 0 {
		attempt = 0
	}
	delay := maxDelay
	if attempt <= 30 {
		if d := time.Duration(1<<attempt) * baseDelay; d > 0 && d < maxDelay {
			delay = d
		}
	}
	jittered := time.Duration(float64(delay) * c.randFloat())
	c.sleep(ctx, jittered)
}

// syncOnce reads and applies a single message from stream, reporting whether
// the stream remains healthy.
func (c *Client) syncOnce(
	ctx context.Context,
	stream sdkv1connect.SdkServiceSubscribeClientStream,
) (bool, error) {
	msg, err := stream.Receive()
	if ctx.Err() != nil {
		return false, nil
	}
	if err == nil {
		if err := c.handleMessage(msg); err != nil {
			return false, err
		}
		return true, nil
	} else if errors.Is(err, io.EOF) {
		return false, nil
	}
	return false, err
}

// Close cancels the background stream goroutine and waits for it to exit. It
// is safe to call multiple times or before Start.
func (c *Client) Close() {
	c.mux.Lock()
	defer c.mux.Unlock()
	if c.cancel != nil {
		c.cancel()
		c.group.Wait()
	}
}

// Ready returns a channel that is closed once the client has applied its first
// snapshot or change log and is ready to evaluate flags.
func (c *Client) Ready() <-chan struct{} {
	return c.store.readyCh
}

// Evaluate evaluates flagKey against attributes using the locally synced flag
// configuration. When the client is not ready, flagKey does not exist, or
// evaluation fails, it returns defaultVal with the corresponding error.
func (c *Client) Evaluate(flagKey string, attributes map[string][]any, defaultVal bool) (on bool, reason string, err error) {
	config, err := c.store.get(flagKey)
	if err != nil {
		return defaultVal, "", err
	}
	on, reason, err = evaluator.Evaluate(config, attributes)
	if err != nil {
		return defaultVal, "", err
	}
	return on, reason, nil
}

func (c *Client) handleMessage(msg *sdkv1.SubscribeResponse) error {
	if _, ok := msg.Data.(*sdkv1.SubscribeResponse_Snapshot); ok {
		return c.store.applySnapshot(msg.GetSnapshot())
	} else if _, ok := msg.Data.(*sdkv1.SubscribeResponse_ChangeLogs); ok {
		return c.store.applyChangeLogs(msg.GetChangeLogs())
	}
	return fmt.Errorf("unknown message %T", msg)
}
