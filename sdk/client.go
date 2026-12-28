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
	sdkv1 "github.com/nazifbara/feature-flag-platform/gen/go/ffp/sdk/v1"
	"github.com/nazifbara/feature-flag-platform/gen/go/ffp/sdk/v1/sdkv1connect"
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

func (c *Client) handleMessage(msg *sdkv1.SubscribeResponse) error {
	if _, ok := msg.Data.(*sdkv1.SubscribeResponse_Snapshot); ok {
		return c.store.applySnapshot(msg.GetSnapshot())
	} else if _, ok := msg.Data.(*sdkv1.SubscribeResponse_ChangeLogs); ok {
		return c.store.applyChangeLogs(msg.GetChangeLogs())
	}
	return fmt.Errorf("unknown message %T", msg)
}
