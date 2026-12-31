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
	store   *store
}

// New returns a Client configured to connect to the SDK server at baseURL over
// HTTP/1.1 or HTTP/2 with keepalive pings.
func New(baseURL string) *Client {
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

	return &Client{service, newStore()}
}

// Start subscribes to envID starting from sinceVersion and reads updates until
// ctx is canceled, the server closes the stream cleanly, or an error occurs.
func (c *Client) Start(ctx context.Context, envID string, sinceVersion int64) error {
	stream, err := c.service.Subscribe(ctx, &sdkv1.SubscribeRequest{
		EnvironmentId: envID,
		SinceVersion:  sinceVersion,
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
