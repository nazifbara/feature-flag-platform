// Package auditservice serves the admin API for reading the audit log.
package auditservice

import (
	"context"
	"encoding/json"
	"fmt"
	"uuid"

	"connectrpc.com/connect/v2"
	"github.com/nazifbara/feature-flag-platform/api/internal/database"
	"github.com/nazifbara/feature-flag-platform/api/internal/flagsetting"
	"github.com/nazifbara/feature-flag-platform/api/internal/store"
	"github.com/nazifbara/feature-flag-platform/api/internal/utils"
	auditv1 "github.com/nazifbara/feature-flag-platform/gen/go/ffp/audit/v1"
	flagsettingv1 "github.com/nazifbara/feature-flag-platform/gen/go/ffp/flagsetting/v1"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// Service implements the AuditService RPCs on top of the store.
type Service struct {
	store *store.Store
}

// New returns a Service that reads its audit log from store.
func New(store *store.Store) *Service {
	return &Service{store: store}
}

// actorTypeToProto maps the stored actor_type string to the API's ActorType.
func actorTypeToProto(stored string) (auditv1.ActorType, error) {
	switch stored {
	case "user":
		return auditv1.ActorType_ACTOR_TYPE_USER, nil
	default:
		return auditv1.ActorType_ACTOR_TYPE_UNSPECIFIED, fmt.Errorf("unknown actor type %q", stored)
	}
}

// requireUUID returns id as a string, or an error if it is unexpectedly nil.
func requireUUID(name string, id *uuid.UUID) (string, error) {
	if id == nil {
		return "", fmt.Errorf("missing %s", name)
	}
	return id.String(), nil
}

// requireClauses decodes a stored JSONB clause array, failing if it is nil or
// corrupt.
func requireClauses(name string, raw *json.RawMessage) ([]*flagsettingv1.Clause, error) {
	if raw == nil {
		return nil, fmt.Errorf("missing %s", name)
	}
	clauses, err := flagsetting.ClausesFromJSON(*raw)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", name, err)
	}
	return clauses, nil
}

// AuditLogToProto converts a stored audit log entry into the API's AuditLog.
// The database's check constraints keep every stored action well-formed, so an
// error here means corrupt or unrecognized stored data and is for the caller
// to report as Internal without its text.
func AuditLogToProto(stored database.AuditLog) (*auditv1.AuditLog, error) {
	actorType, err := actorTypeToProto(stored.ActorType)
	if err != nil {
		return nil, fmt.Errorf("audit log %s: %w", stored.ID, err)
	}

	out := &auditv1.AuditLog{
		Id:        stored.ID.String(),
		ActorType: actorType,
		ActorId:   stored.ActorID.String(),
		RequestId: stored.RequestID.String(),
		CreatedAt: timestamppb.New(stored.CreatedAt),
	}

	switch stored.Action {
	case "environment-created":
		envID, err := requireUUID("environment_id", stored.EnvironmentID)
		if err != nil {
			return nil, fmt.Errorf("audit log %s (%s): %w", stored.ID, stored.Action, err)
		}
		out.Action = &auditv1.AuditLog_EnvironmentCreated{
			EnvironmentCreated: &auditv1.EnvironmentCreated{
				EnvironmentId: envID,
				Name:          stored.EnvironmentName.String,
			},
		}
	case "environment-renamed":
		envID, err := requireUUID("environment_id", stored.EnvironmentID)
		if err != nil {
			return nil, fmt.Errorf("audit log %s (%s): %w", stored.ID, stored.Action, err)
		}
		out.Action = &auditv1.AuditLog_EnvironmentRenamed{
			EnvironmentRenamed: &auditv1.EnvironmentRenamed{
				EnvironmentId: envID,
				OldName:       stored.EnvironmentOldName.String,
				NewName:       stored.EnvironmentName.String,
			},
		}
	case "environment-deleted":
		envID, err := requireUUID("environment_id", stored.EnvironmentID)
		if err != nil {
			return nil, fmt.Errorf("audit log %s (%s): %w", stored.ID, stored.Action, err)
		}
		out.Action = &auditv1.AuditLog_EnvironmentDeleted{
			EnvironmentDeleted: &auditv1.EnvironmentDeleted{
				EnvironmentId: envID,
				Name:          stored.EnvironmentName.String,
			},
		}
	case "flag-created":
		flagID, err := requireUUID("flag_id", stored.FlagID)
		if err != nil {
			return nil, fmt.Errorf("audit log %s (%s): %w", stored.ID, stored.Action, err)
		}
		out.Action = &auditv1.AuditLog_FlagCreated{
			FlagCreated: &auditv1.FlagCreated{
				FlagId: flagID,
				Key:    stored.FlagKey.String,
			},
		}
	case "flag-updated":
		flagID, err := requireUUID("flag_id", stored.FlagID)
		if err != nil {
			return nil, fmt.Errorf("audit log %s (%s): %w", stored.ID, stored.Action, err)
		}
		out.Action = &auditv1.AuditLog_FlagUpdated{
			FlagUpdated: &auditv1.FlagUpdated{
				FlagId: flagID,
				OldKey: stored.FlagOldKey.String,
				NewKey: stored.FlagKey.String,
			},
		}
	case "flag-deleted":
		flagID, err := requireUUID("flag_id", stored.FlagID)
		if err != nil {
			return nil, fmt.Errorf("audit log %s (%s): %w", stored.ID, stored.Action, err)
		}
		out.Action = &auditv1.AuditLog_FlagDeleted{
			FlagDeleted: &auditv1.FlagDeleted{
				FlagId: flagID,
				Key:    stored.FlagKey.String,
			},
		}
	case "flag-archived":
		flagID, err := requireUUID("flag_id", stored.FlagID)
		if err != nil {
			return nil, fmt.Errorf("audit log %s (%s): %w", stored.ID, stored.Action, err)
		}
		out.Action = &auditv1.AuditLog_FlagArchived{
			FlagArchived: &auditv1.FlagArchived{
				FlagId: flagID,
				Key:    stored.FlagKey.String,
			},
		}
	case "flag-unarchived":
		flagID, err := requireUUID("flag_id", stored.FlagID)
		if err != nil {
			return nil, fmt.Errorf("audit log %s (%s): %w", stored.ID, stored.Action, err)
		}
		out.Action = &auditv1.AuditLog_FlagUnarchived{
			FlagUnarchived: &auditv1.FlagUnarchived{
				FlagId: flagID,
				Key:    stored.FlagKey.String,
			},
		}
	case "setting-created":
		envID, err := requireUUID("environment_id", stored.EnvironmentID)
		if err != nil {
			return nil, fmt.Errorf("audit log %s (%s): %w", stored.ID, stored.Action, err)
		}
		flagID, err := requireUUID("flag_id", stored.FlagID)
		if err != nil {
			return nil, fmt.Errorf("audit log %s (%s): %w", stored.ID, stored.Action, err)
		}
		out.Action = &auditv1.AuditLog_SettingCreated{
			SettingCreated: &auditv1.SettingCreated{
				EnvironmentId:   envID,
				EnvironmentName: stored.EnvironmentName.String,
				FlagId:          flagID,
				FlagKey:         stored.FlagKey.String,
				Enabled:         stored.SettingNewEnabled.Bool,
				Fallthrough:     float32(stored.SettingNewFallthrough.Float64),
			},
		}
	case "setting-updated":
		envID, err := requireUUID("environment_id", stored.EnvironmentID)
		if err != nil {
			return nil, fmt.Errorf("audit log %s (%s): %w", stored.ID, stored.Action, err)
		}
		flagID, err := requireUUID("flag_id", stored.FlagID)
		if err != nil {
			return nil, fmt.Errorf("audit log %s (%s): %w", stored.ID, stored.Action, err)
		}
		out.Action = &auditv1.AuditLog_SettingUpdated{
			SettingUpdated: &auditv1.SettingUpdated{
				EnvironmentId:   envID,
				EnvironmentName: stored.EnvironmentName.String,
				FlagId:          flagID,
				FlagKey:         stored.FlagKey.String,
				OldEnabled:      stored.SettingOldEnabled.Bool,
				NewEnabled:      stored.SettingNewEnabled.Bool,
				OldFallthrough:  float32(stored.SettingOldFallthrough.Float64),
				NewFallthrough:  float32(stored.SettingNewFallthrough.Float64),
			},
		}
	case "rule-created":
		envID, err := requireUUID("environment_id", stored.EnvironmentID)
		if err != nil {
			return nil, fmt.Errorf("audit log %s (%s): %w", stored.ID, stored.Action, err)
		}
		flagID, err := requireUUID("flag_id", stored.FlagID)
		if err != nil {
			return nil, fmt.Errorf("audit log %s (%s): %w", stored.ID, stored.Action, err)
		}
		ruleID, err := requireUUID("rule_id", stored.RuleID)
		if err != nil {
			return nil, fmt.Errorf("audit log %s (%s): %w", stored.ID, stored.Action, err)
		}
		clauses, err := requireClauses("rule_new_clauses", stored.RuleNewClauses)
		if err != nil {
			return nil, fmt.Errorf("audit log %s (%s): %w", stored.ID, stored.Action, err)
		}
		out.Action = &auditv1.AuditLog_RuleCreated{
			RuleCreated: &auditv1.RuleCreated{
				EnvironmentId:   envID,
				EnvironmentName: stored.EnvironmentName.String,
				FlagId:          flagID,
				FlagKey:         stored.FlagKey.String,
				RuleId:          ruleID,
				Name:            stored.RuleNewName.String,
				Serve:           float32(stored.RuleNewServe.Float64),
				Clauses:         clauses,
				Position:        stored.RuleNewPosition.Int32,
			},
		}
	case "rule-updated":
		envID, err := requireUUID("environment_id", stored.EnvironmentID)
		if err != nil {
			return nil, fmt.Errorf("audit log %s (%s): %w", stored.ID, stored.Action, err)
		}
		flagID, err := requireUUID("flag_id", stored.FlagID)
		if err != nil {
			return nil, fmt.Errorf("audit log %s (%s): %w", stored.ID, stored.Action, err)
		}
		ruleID, err := requireUUID("rule_id", stored.RuleID)
		if err != nil {
			return nil, fmt.Errorf("audit log %s (%s): %w", stored.ID, stored.Action, err)
		}
		oldClauses, err := requireClauses("rule_old_clauses", stored.RuleOldClauses)
		if err != nil {
			return nil, fmt.Errorf("audit log %s (%s): %w", stored.ID, stored.Action, err)
		}
		newClauses, err := requireClauses("rule_new_clauses", stored.RuleNewClauses)
		if err != nil {
			return nil, fmt.Errorf("audit log %s (%s): %w", stored.ID, stored.Action, err)
		}
		out.Action = &auditv1.AuditLog_RuleUpdated{
			RuleUpdated: &auditv1.RuleUpdated{
				EnvironmentId:   envID,
				EnvironmentName: stored.EnvironmentName.String,
				FlagId:          flagID,
				FlagKey:         stored.FlagKey.String,
				RuleId:          ruleID,
				OldName:         stored.RuleOldName.String,
				NewName:         stored.RuleNewName.String,
				OldServe:        float32(stored.RuleOldServe.Float64),
				NewServe:        float32(stored.RuleNewServe.Float64),
				OldClauses:      oldClauses,
				NewClauses:      newClauses,
			},
		}
	case "rule-deleted":
		envID, err := requireUUID("environment_id", stored.EnvironmentID)
		if err != nil {
			return nil, fmt.Errorf("audit log %s (%s): %w", stored.ID, stored.Action, err)
		}
		flagID, err := requireUUID("flag_id", stored.FlagID)
		if err != nil {
			return nil, fmt.Errorf("audit log %s (%s): %w", stored.ID, stored.Action, err)
		}
		ruleID, err := requireUUID("rule_id", stored.RuleID)
		if err != nil {
			return nil, fmt.Errorf("audit log %s (%s): %w", stored.ID, stored.Action, err)
		}
		clauses, err := requireClauses("rule_old_clauses", stored.RuleOldClauses)
		if err != nil {
			return nil, fmt.Errorf("audit log %s (%s): %w", stored.ID, stored.Action, err)
		}
		out.Action = &auditv1.AuditLog_RuleDeleted{
			RuleDeleted: &auditv1.RuleDeleted{
				EnvironmentId:   envID,
				EnvironmentName: stored.EnvironmentName.String,
				FlagId:          flagID,
				FlagKey:         stored.FlagKey.String,
				RuleId:          ruleID,
				Name:            stored.RuleOldName.String,
				Serve:           float32(stored.RuleOldServe.Float64),
				Clauses:         clauses,
				Position:        stored.RuleOldPosition.Int32,
			},
		}
	case "rule-position-changed":
		envID, err := requireUUID("environment_id", stored.EnvironmentID)
		if err != nil {
			return nil, fmt.Errorf("audit log %s (%s): %w", stored.ID, stored.Action, err)
		}
		flagID, err := requireUUID("flag_id", stored.FlagID)
		if err != nil {
			return nil, fmt.Errorf("audit log %s (%s): %w", stored.ID, stored.Action, err)
		}
		ruleID, err := requireUUID("rule_id", stored.RuleID)
		if err != nil {
			return nil, fmt.Errorf("audit log %s (%s): %w", stored.ID, stored.Action, err)
		}
		out.Action = &auditv1.AuditLog_RulePositionChanged{
			RulePositionChanged: &auditv1.RulePositionChanged{
				EnvironmentId:   envID,
				EnvironmentName: stored.EnvironmentName.String,
				FlagId:          flagID,
				FlagKey:         stored.FlagKey.String,
				RuleId:          ruleID,
				OldPosition:     stored.RuleOldPosition.Int32,
				NewPosition:     stored.RuleNewPosition.Int32,
			},
		}
	default:
		return nil, fmt.Errorf("audit log %s: unknown action %q", stored.ID, stored.Action)
	}

	return out, nil
}

// List returns a page of audit log entries matching req's filters, newest
// first: the first page without a page token, or the page after the one that
// gave the token. Its next page token is unset on the last page. A token that
// doesn't decode gives InvalidArgument.
func (s *Service) List(ctx context.Context, req *auditv1.ListRequest) (*auditv1.ListResponse, error) {
	var cursor *store.AuditLogsCursor
	if req.PageToken != nil {
		c, err := utils.DecodePageCursor[store.AuditLogsCursor](*req.PageToken)
		if err != nil {
			return nil, connect.NewError(connect.CodeInvalidArgument, "invalid page cursor").WithCause(err)
		}
		cursor = c
	}

	filter := store.ListAuditLogsFilter{
		EnvironmentName: req.EnvironmentName,
		FlagKey:         req.FlagKey,
	}

	if req.ActorId != nil {
		id, err := utils.ParseID(*req.ActorId, "actor_id")
		if err != nil {
			return nil, err
		}
		filter.ActorID = &id
	}
	if req.EnvironmentId != nil {
		id, err := utils.ParseID(*req.EnvironmentId, "environment_id")
		if err != nil {
			return nil, err
		}
		filter.EnvironmentID = &id
	}
	if req.FlagId != nil {
		id, err := utils.ParseID(*req.FlagId, "flag_id")
		if err != nil {
			return nil, err
		}
		filter.FlagID = &id
	}
	if req.From != nil {
		t := req.From.AsTime()
		filter.From = &t
	}
	if req.To != nil {
		t := req.To.AsTime()
		filter.To = &t
	}
	logs, next, err := s.store.ListAuditLogs(ctx, cursor, filter)
	if err != nil {
		return nil, err
	}
	response := &auditv1.ListResponse{}
	nextPageToken := ""
	if next != nil {
		nextPageToken, err = utils.EncodePageCursor(next)
		if err != nil {
			return nil, connect.NewError(connect.CodeInternal, connect.CodeInternal.String()).WithCause(err)
		}
		response.NextPageToken = &nextPageToken
	}
	logsProto := make([]*auditv1.AuditLog, len(logs))
	for i, l := range logs {
		lp, err := AuditLogToProto(l)
		if err != nil {
			return nil, connect.NewError(connect.CodeInternal, connect.CodeInternal.String()).WithCause(err)
		}
		logsProto[i] = lp
	}
	response.Logs = logsProto
	return response, nil
}
