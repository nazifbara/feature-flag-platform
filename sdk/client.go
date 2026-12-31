// Package sdk provides a Go client for subscribing to feature flag updates
// from the SDK server.
package sdk

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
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
)

// Client connects to the SDK server and consumes flag state updates over a
// Connect stream.
type Client struct {
	service sdkv1connect.SdkServiceClient
	envID   string
	store   *store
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

	return &Client{service, envID, newStore()}, nil
}

// Start subscribes to the client's environment from its last synced version
// and applies updates until ctx is canceled, the server closes the stream
// cleanly, or an error occurs.
func (c *Client) Start(ctx context.Context) error {
	stream, err := c.service.Subscribe(ctx, &sdkv1.SubscribeRequest{
		EnvironmentId: c.envID,
		SinceVersion:  c.store.currentVersion(),
	})
	if err != nil {
		return err
	}

	defer func() { _ = stream.Close() }()

	for {
		select {
		case <-ctx.Done():
			return nil
		default:
			msg, err := stream.Receive()
			if ctx.Err() != nil {
				return nil
			}
			if err == nil {
				if err := c.handleMessage(msg); err != nil {
					return err
				}
				continue
			} else if errors.Is(err, io.EOF) {
				return nil
			}
			return err
		}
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
