package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"time"

	"github.com/nazifbara/feature-flag-platform/api/internal/envbroadcaster"
	"github.com/nazifbara/feature-flag-platform/api/internal/interceptor"
	"github.com/nazifbara/feature-flag-platform/api/internal/pingservice"
	"github.com/nazifbara/feature-flag-platform/api/internal/sdkservice"
	"github.com/nazifbara/feature-flag-platform/api/internal/store"
	"github.com/nazifbara/feature-flag-platform/gen/go/ffp/ping/v1/pingv1connect"
	"github.com/nazifbara/feature-flag-platform/gen/go/ffp/sdk/v1/sdkv1connect"

	connect "connectrpc.com/connect/v2"
	"connectrpc.com/connect/v2/connecthttp"
	"connectrpc.com/validate"
)

type server struct {
	httpServer *http.Server
	logger     *slog.Logger
	cancel     context.CancelFunc
}

// start listens on the server's address and serves until the server is shut
// down, which isn't reported as an error.
func (s *server) start() error {
	ln, err := net.Listen("tcp", s.httpServer.Addr)
	if err != nil {
		return err
	}

	s.logger.Info("server running http://localhost", slog.Int("port", ln.Addr().(*net.TCPAddr).Port))
	if err := s.httpServer.Serve(ln); !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

// shutdown stops the server gracefully, waiting for open requests until ctx is
// done.
func (s *server) shutdown(ctx context.Context) error {
	return s.httpServer.Shutdown(ctx)
}

// newServer builds the SDK server with the sdk and ping services registered,
// without starting it.
func newServer(ctx context.Context, cancel context.CancelFunc, port int, store *store.Store, envBroadcaster *envbroadcaster.EnvBroadcaster, logger *slog.Logger) *server {
	connectServer := connect.NewServer(
		interceptor.NewRequestIDInterceptor(),
		interceptor.NewLoggingInterceptor(logger),
		validate.NewServerInterceptor(),
	)

	sdkv1connect.RegisterSdkServiceHandler(connectServer, sdkservice.New(store, envBroadcaster))
	pingv1connect.RegisterPingServiceHandler(connectServer, pingservice.PingService{})

	mux := http.NewServeMux()
	connecthttp.Mount(mux, connectServer)
	p := new(http.Protocols)
	p.SetHTTP1(true)
	p.SetUnencryptedHTTP2(true)
	srv := &http.Server{
		Addr:              fmt.Sprintf(":%d", port),
		Handler:           mux,
		ReadHeaderTimeout: 5 * time.Second,
		IdleTimeout:       120 * time.Second,
		Protocols:         p,
		HTTP2: &http.HTTP2Config{
			SendPingTimeout:  30 * time.Second,
			PingTimeout:      15 * time.Second,
			WriteByteTimeout: 15 * time.Second,
		},
		BaseContext: func(l net.Listener) context.Context { return ctx },
	}

	return &server{
		httpServer: srv,
		logger:     logger,
		cancel:     cancel,
	}
}
