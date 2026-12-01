// Package flagservice serves the admin API for flags.
package flagservice

import (
	"context"

	"connectrpc.com/connect/v2"
	"github.com/nazifbara/feature-flag-platform/api/internal/database"
	"github.com/nazifbara/feature-flag-platform/api/internal/interceptor"
	"github.com/nazifbara/feature-flag-platform/api/internal/store"
	"github.com/nazifbara/feature-flag-platform/api/internal/utils"
	flagv1 "github.com/nazifbara/feature-flag-platform/gen/go/ffp/flag/v1"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// Service implements the FlagService RPCs on top of the store.
type Service struct {
	store *store.Store
}

// New returns a Service that keeps its data in store.
func New(store *store.Store) *Service {
	return &Service{
		store: store,
	}
}

// flagToProto converts a stored flag into the API's Flag, which every RPC
// returning flags wraps in its own response.
func flagToProto(storedFlag database.Flag) *flagv1.Flag {
	return &flagv1.Flag{
		Id:        storedFlag.ID.String(),
		Key:       storedFlag.Key,
		Salt:      storedFlag.Salt,
		Archived:  storedFlag.Archived,
		CreatedAt: timestamppb.New(storedFlag.CreatedAt),
		UpdatedAt: timestamppb.New(storedFlag.UpdatedAt),
	}
}

// Create adds a flag with the requested key, normalized and checked by the
// store, which also gives it a disabled setting in every environment. It
// returns the flag as stored, with its new id and salt. Store errors reach the
// client as they are, since they're already connect errors meant for it.
func (s *Service) Create(ctx context.Context, req *flagv1.CreateRequest) (*flagv1.CreateResponse, error) {
	actor, err := interceptor.GetActor(ctx)
	if err != nil {
		return nil, connect.NewError(connect.CodeInternal, connect.CodeInternal.String()).WithCause(err)
	}
	requestID, err := interceptor.GetRequestID(ctx)
	if err != nil {
		return nil, connect.NewError(connect.CodeInternal, connect.CodeInternal.String()).WithCause(err)
	}
	storedFlag, err := s.store.CreateFlag(ctx, req.Key, requestID, actor)
	if err != nil {
		return nil, err
	}
	return &flagv1.CreateResponse{Flag: flagToProto(storedFlag)}, nil
}

// Update gives the flag with the requested id the requested key, normalized and
// checked by the store, which also logs the rename in every environment and
// in the audit log, as made by the call's actor in the call. Without the
// actor or request ID it fails as internal. It returns the flag as stored. The proto's rules reject an id that isn't a UUID;
// parsing it again here only guards against a caller without them. An id no
// flag has gives NotFound.
func (s *Service) Update(ctx context.Context, req *flagv1.UpdateRequest) (*flagv1.UpdateResponse, error) {
	actor, err := interceptor.GetActor(ctx)
	if err != nil {
		return nil, connect.NewError(connect.CodeInternal, connect.CodeInternal.String()).WithCause(err)
	}
	requestID, err := interceptor.GetRequestID(ctx)
	if err != nil {
		return nil, connect.NewError(connect.CodeInternal, connect.CodeInternal.String()).WithCause(err)
	}

	flagID, err := utils.ParseID(req.Id, "flag")
	if err != nil {
		return nil, err
	}
	updatedFlag, err := s.store.UpdateFlag(ctx, flagID, req.Key, requestID, actor)
	if err != nil {
		return nil, err
	}
	return &flagv1.UpdateResponse{Flag: flagToProto(updatedFlag)}, nil
}

// Get returns the flag with the requested id. As in Update, the proto's rules
// reject an id that isn't a UUID, and parsing it again guards against a caller
// without them. An id no flag has gives NotFound.
func (s *Service) Get(ctx context.Context, req *flagv1.GetRequest) (*flagv1.GetResponse, error) {
	flagID, err := utils.ParseID(req.Id, "flag")
	if err != nil {
		return nil, err
	}
	storedFlag, err := s.store.GetFlag(ctx, flagID)
	if err != nil {
		return nil, err
	}
	return &flagv1.GetResponse{Flag: flagToProto(storedFlag)}, nil
}

// Delete removes the flag with the requested id, which the store does with its
// settings in every environment, logging the deletion there and in the audit
// log, as made by the call's actor in the call, and returns the flag as it
// was. Without the actor or request ID it fails as internal. As in Update, the
// proto's rules reject an id that isn't a UUID, and parsing it again guards
// against a caller without them. An id no flag has gives NotFound.
func (s *Service) Delete(ctx context.Context, req *flagv1.DeleteRequest) (*flagv1.DeleteResponse, error) {
	actor, err := interceptor.GetActor(ctx)
	if err != nil {
		return nil, connect.NewError(connect.CodeInternal, connect.CodeInternal.String()).WithCause(err)
	}
	requestID, err := interceptor.GetRequestID(ctx)
	if err != nil {
		return nil, connect.NewError(connect.CodeInternal, connect.CodeInternal.String()).WithCause(err)
	}
	flagID, err := utils.ParseID(req.Id, "flag")
	if err != nil {
		return nil, err
	}
	deletedFlag, err := s.store.DeleteFlag(ctx, flagID, requestID, actor)
	if err != nil {
		return nil, err
	}
	return &flagv1.DeleteResponse{Flag: flagToProto(deletedFlag)}, nil
}

// List returns a page of flags ordered by key: the first page without a page
// token, or the page after the one that gave the token. Its next page token is
// unset on the last page. A token that doesn't decode gives InvalidArgument.
func (s *Service) List(ctx context.Context, req *flagv1.ListRequest) (*flagv1.ListResponse, error) {
	var cursor *store.FlagsCursor
	if req.PageToken != nil {
		c, err := utils.DecodePageCursor[store.FlagsCursor](*req.PageToken)
		if err != nil {
			return nil, connect.NewError(connect.CodeInvalidArgument, "invalid page cursor").WithCause(err)
		}
		cursor = c
	}
	flags, nextCursor, err := s.store.ListFlags(ctx, cursor)
	if err != nil {
		return nil, err
	}
	var flagMessages []*flagv1.Flag
	for _, f := range flags {
		flagMessages = append(flagMessages, flagToProto(f))
	}
	var nextPageToken *string
	if nextCursor != nil {
		token, err := utils.EncodePageCursor(nextCursor)
		if err != nil {
			return nil, connect.NewError(connect.CodeInternal, "can't list flags").WithCause(err)
		}
		nextPageToken = &token
	}

	return &flagv1.ListResponse{Flags: flagMessages, NextPageToken: nextPageToken}, nil
}

// Archive archives the flag with the requested id, which freezes its settings
// and rules in every environment, and logs it there and in the audit log, as
// made by the call's actor in the call. Archiving an archived flag changes
// nothing. Without the actor or request ID it fails as internal. As in Update,
// the proto's rules reject an id that isn't a UUID, and parsing it again guards
// against a caller without them. An id no flag has gives NotFound.
func (s *Service) Archive(ctx context.Context, req *flagv1.ArchiveRequest) (*flagv1.ArchiveResponse, error) {
	actor, err := interceptor.GetActor(ctx)
	if err != nil {
		return nil, connect.NewError(connect.CodeInternal, connect.CodeInternal.String()).WithCause(err)
	}
	requestID, err := interceptor.GetRequestID(ctx)
	if err != nil {
		return nil, connect.NewError(connect.CodeInternal, connect.CodeInternal.String()).WithCause(err)
	}

	flagID, err := utils.ParseID(req.Id, "flag")
	if err != nil {
		return nil, err
	}
	f, err := s.store.ArchiveFlag(ctx, flagID, requestID, actor)
	if err != nil {
		return nil, err
	}
	return &flagv1.ArchiveResponse{Flag: flagToProto(f)}, nil
}

// Unarchive unarchives the flag with the requested id, so its settings and
// rules can change again, and logs it in every environment and in the audit
// log, as made by the call's actor in the call. Unarchiving a flag that isn't
// archived changes nothing. Without the actor or request ID it fails as
// internal. As in Update, the proto's rules reject an id that isn't a UUID, and
// parsing it again guards against a caller without them. An id no flag has
// gives NotFound.
func (s *Service) Unarchive(ctx context.Context, req *flagv1.UnarchiveRequest) (*flagv1.UnarchiveResponse, error) {
	actor, err := interceptor.GetActor(ctx)
	if err != nil {
		return nil, connect.NewError(connect.CodeInternal, connect.CodeInternal.String()).WithCause(err)
	}
	requestID, err := interceptor.GetRequestID(ctx)
	if err != nil {
		return nil, connect.NewError(connect.CodeInternal, connect.CodeInternal.String()).WithCause(err)
	}

	flagID, err := utils.ParseID(req.Id, "flag")
	if err != nil {
		return nil, err
	}
	f, err := s.store.UnarchiveFlag(ctx, flagID, requestID, actor)
	if err != nil {
		return nil, err
	}
	return &flagv1.UnarchiveResponse{Flag: flagToProto(f)}, nil
}
