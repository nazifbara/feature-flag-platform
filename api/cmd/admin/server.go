package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"time"

	"github.com/nazifbara/feature-flag-platform/api/internal/auditservice"
	"github.com/nazifbara/feature-flag-platform/api/internal/authservice"
	"github.com/nazifbara/feature-flag-platform/api/internal/envservice"
	"github.com/nazifbara/feature-flag-platform/api/internal/flagservice"
	"github.com/nazifbara/feature-flag-platform/api/internal/flagsetting"
	"github.com/nazifbara/feature-flag-platform/api/internal/interceptor"
	"github.com/nazifbara/feature-flag-platform/api/internal/pingservice"
	"github.com/nazifbara/feature-flag-platform/api/internal/store"
	"github.com/nazifbara/feature-flag-platform/gen/go/ffp/audit/v1/auditv1connect"
	"github.com/nazifbara/feature-flag-platform/gen/go/ffp/auth/v1/authv1connect"
	"github.com/nazifbara/feature-flag-platform/gen/go/ffp/environment/v1/environmentv1connect"
	"github.com/nazifbara/feature-flag-platform/gen/go/ffp/flag/v1/flagv1connect"
	"github.com/nazifbara/feature-flag-platform/gen/go/ffp/flagsetting/v1/flagsettingv1connect"
	"github.com/nazifbara/feature-flag-platform/gen/go/ffp/ping/v1/pingv1connect"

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

// newServer builds a server with the auth, ping and flag services registered,
// without starting it.
func newServer(port int, store *store.Store, logger *slog.Logger, cancel context.CancelFunc) *server {
	connectServer := connect.NewServer(
		interceptor.NewActorInterceptor(),
		interceptor.NewRequestIDInterceptor(),
		interceptor.NewLoggingInterceptor(logger),
		validate.NewServerInterceptor(),
	)

	auditv1connect.RegisterAuditServiceHandler(
		connectServer,
		auditservice.New(store),
	)
	authv1connect.RegisterAuthServiceHandler(
		connectServer,
		authservice.New(store),
	)
	pingv1connect.RegisterPingServiceHandler(
		connectServer,
		pingservice.PingService{},
	)
	flagv1connect.RegisterFlagServiceHandler(connectServer, flagservice.New(store))
	environmentv1connect.RegisterEnvironmentServiceHandler(connectServer, envservice.New(store))
	flagsettingv1connect.RegisterFlagSettingServiceHandler(connectServer, flagsetting.New(store))

	mux := http.NewServeMux()
	connecthttp.Mount(mux, connectServer)
	p := new(http.Protocols)
	p.SetHTTP1(true)
	p.SetUnencryptedHTTP2(true)
	srv := &http.Server{
		Addr:              fmt.Sprintf(":%d", port),
		Handler:           withCORS(mux),
		ReadHeaderTimeout: 5 * time.Second,
		Protocols:         p,
	}

	return &server{
		httpServer: srv,
		logger:     logger,
		cancel:     cancel,
	}
}

// withCORS lets the local frontend call h, and answers preflight requests itself.
func withCORS(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Access-Control-Allow-Origin", "http://localhost:5173")
		w.Header().Set("Access-Control-Allow-Methods", "GET, POST, OPTIONS")
		w.Header().Set("Access-Control-Allow-Headers", "Content-Type, Connect-Protocol-Version, Connect-Timeout-Ms")
		w.Header().Set("Access-Control-Expose-Headers", "Grpc-Status, Grpc-Message")
		if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		h.ServeHTTP(w, r)
	})
}
