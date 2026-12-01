// Package envservice serves the admin API for environments.
package envservice

import (
	"context"

	"connectrpc.com/connect/v2"
	"github.com/nazifbara/feature-flag-platform/api/internal/database"
	"github.com/nazifbara/feature-flag-platform/api/internal/interceptor"
	"github.com/nazifbara/feature-flag-platform/api/internal/store"
	"github.com/nazifbara/feature-flag-platform/api/internal/utils"
	environmentv1 "github.com/nazifbara/feature-flag-platform/gen/go/ffp/environment/v1"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// Service implements the EnvironmentService RPCs on top of the store.
type Service struct {
	store *store.Store
}

// New returns a Service that keeps its data in store.
func New(store *store.Store) *Service {
	return &Service{
		store: store,
	}
}

// envToProto converts a stored environment into the API's Environment,
// which every RPC returning environments wraps in its own response.
func envToProto(storedEnv database.Environment) *environmentv1.Environment {
	return &environmentv1.Environment{
		Id:        storedEnv.ID.String(),
		Name:      storedEnv.Name,
		Version:   storedEnv.Version,
		CreatedAt: timestamppb.New(storedEnv.CreatedAt),
		UpdatedAt: timestamppb.New(storedEnv.UpdatedAt),
	}
}

// Create adds an environment with the requested name, normalized and checked
// by the store, which also gives every existing flag a disabled setting in it
// and logs both in the audit log, as made by the call's actor in the call.
// Without the actor or request ID it fails as internal. It returns the
// environment as stored, with its new id. Store errors reach the client as
// they are, since they're already connect errors meant for it.
func (s *Service) Create(ctx context.Context, req *environmentv1.CreateRequest) (*environmentv1.CreateResponse, error) {
	actor, err := interceptor.GetActor(ctx)
	if err != nil {
		return nil, connect.NewError(connect.CodeInternal, connect.CodeInternal.String()).WithCause(err)
	}
	requestID, err := interceptor.GetRequestID(ctx)
	if err != nil {
		return nil, connect.NewError(connect.CodeInternal, connect.CodeInternal.String()).WithCause(err)
	}
	env, err := s.store.CreateEnv(ctx, req.Name, requestID, actor)
	if err != nil {
		return nil, err
	}
	return &environmentv1.CreateResponse{Environment: envToProto(env)}, nil
}

// Get returns the environment with the requested id, at its current version.
// The proto's rules reject an id that isn't a UUID; parsing it again here only
// guards against a caller without them. An id no environment has gives
// NotFound.
func (s *Service) Get(ctx context.Context, req *environmentv1.GetRequest) (*environmentv1.GetResponse, error) {
	envID, err := utils.ParseID(req.Id, "environment")
	if err != nil {
		return nil, err
	}
	env, err := s.store.GetEnv(ctx, envID)
	if err != nil {
		return nil, err
	}
	return &environmentv1.GetResponse{Environment: envToProto(env)}, nil
}

// Update gives the environment with the requested id the requested name,
// normalized and checked by the store as in Create, which also logs the rename
// in the audit log, as made by the call's actor in the call, and returns the
// environment as stored. Without the actor or request ID it fails as internal.
// As in Get, the proto's rules reject an id that isn't a UUID, and parsing it
// again guards against a caller without them. An id no environment has gives
// NotFound.
func (s *Service) Update(ctx context.Context, req *environmentv1.UpdateRequest) (*environmentv1.UpdateResponse, error) {
	actor, err := interceptor.GetActor(ctx)
	if err != nil {
		return nil, connect.NewError(connect.CodeInternal, connect.CodeInternal.String()).WithCause(err)
	}
	requestID, err := interceptor.GetRequestID(ctx)
	if err != nil {
		return nil, connect.NewError(connect.CodeInternal, connect.CodeInternal.String()).WithCause(err)
	}

	envID, err := utils.ParseID(req.Id, "environment")
	if err != nil {
		return nil, err
	}
	env, err := s.store.UpdateEnv(ctx, envID, requestID, actor, req.Name)
	if err != nil {
		return nil, err
	}
	return &environmentv1.UpdateResponse{Environment: envToProto(env)}, nil
}

// Delete removes the environment with the requested id, which the store does
// with its settings and their rules, logging the deletion for SDKs syncing it
// and in the audit log, as made by the call's actor in the call, and returns
// the environment as it was. Without the actor or request ID it fails as
// internal. As in Get, the proto's rules reject an id that isn't a UUID, and
// parsing it again guards against a caller without them. An id no environment
// has gives NotFound.
func (s *Service) Delete(ctx context.Context, req *environmentv1.DeleteRequest) (*environmentv1.DeleteResponse, error) {
	actor, err := interceptor.GetActor(ctx)
	if err != nil {
		return nil, connect.NewError(connect.CodeInternal, connect.CodeInternal.String()).WithCause(err)
	}
	requestID, err := interceptor.GetRequestID(ctx)
	if err != nil {
		return nil, connect.NewError(connect.CodeInternal, connect.CodeInternal.String()).WithCause(err)
	}

	envID, err := utils.ParseID(req.Id, "environment")
	if err != nil {
		return nil, err
	}
	env, err := s.store.DeleteEnv(ctx, envID, requestID, actor)
	if err != nil {
		return nil, err
	}
	return &environmentv1.DeleteResponse{Environment: envToProto(env)}, nil
}

// List returns a page of environments, oldest first: the first page without a
// page token, or the page after the one that gave the token. Its next page
// token is unset on the last page. A token that doesn't decode gives
// InvalidArgument.
func (s *Service) List(ctx context.Context, req *environmentv1.ListRequest) (*environmentv1.ListResponse, error) {
	var cursor *store.EnvsCursor
	if req.PageToken != nil {
		c, err := utils.DecodePageCursor[store.EnvsCursor](*req.PageToken)
		if err != nil {
			return nil, connect.NewError(connect.CodeInvalidArgument, "invalid page cursor").WithCause(err)
		}
		cursor = c
	}
	envs, nextCursor, err := s.store.ListEnvs(ctx, cursor)
	if err != nil {
		return nil, err
	}
	var envMessages []*environmentv1.Environment
	for _, e := range envs {
		envMessages = append(envMessages, envToProto(e))
	}
	var nextPageToken *string
	if nextCursor != nil {
		token, err := utils.EncodePageCursor(nextCursor)
		if err != nil {
			return nil, connect.NewError(connect.CodeInternal, "can't list environments").WithCause(err)
		}
		nextPageToken = &token
	}
	return &environmentv1.ListResponse{Environments: envMessages, NextPageToken: nextPageToken}, nil
}
