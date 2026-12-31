// Package sdkservice serves the SDK API for streaming flag state and updates.
package sdkservice

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"
	"uuid"

	"connectrpc.com/connect/v2"
	"github.com/nazifbara/feature-flag-platform/api/internal/database"
	"github.com/nazifbara/feature-flag-platform/api/internal/envbroadcaster"
	"github.com/nazifbara/feature-flag-platform/api/internal/flagsetting"
	"github.com/nazifbara/feature-flag-platform/api/internal/store"
	"github.com/nazifbara/feature-flag-platform/api/internal/utils"
	sdkv1 "github.com/nazifbara/feature-flag-platform/gen/go/ffp/sdk/v1"
	"github.com/nazifbara/feature-flag-platform/gen/go/ffp/sdk/v1/sdkv1connect"
	"golang.org/x/sync/singleflight"
)

// Service implements the SdkService RPCs on top of the store.
type Service struct {
	store          *store.Store
	envBroadcaster *envbroadcaster.EnvBroadcaster
	group          singleflight.Group
}

// New returns a Service that reads flag state and changes from store.
func New(store *store.Store, envBroadcaster *envbroadcaster.EnvBroadcaster) *Service {
	return &Service{store: store, envBroadcaster: envBroadcaster, group: singleflight.Group{}}
}

// Subscribe streams an environment's flag state and subsequent changes to an
// SDK client.
func (s *Service) Subscribe(ctx context.Context, req *sdkv1.SubscribeRequest, stream sdkv1connect.SdkServiceSubscribeServerStream) error {
	envID, err := utils.ParseID(req.EnvironmentId, "environment")
	if err != nil {
		return err
	}

	channel := make(chan struct{}, 1)
	channel <- struct{}{}

	s.envBroadcaster.Subscribe(envID.String(), channel)
	defer s.envBroadcaster.Unsubscribe(envID.String(), channel)
	if req.SinceVersion < 0 {
		return connect.NewError(connect.CodeInvalidArgument, fmt.Sprintf("invalid since_version value: %d", req.SinceVersion))
	}
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-channel:
			if err := s.syncOnce(ctx, req, stream, envID); err != nil {
				return err
			}
		}
	}
}

// syncOnce fetches either a full snapshot or incremental changes since
// req.SinceVersion and streams them to the client, advancing req.SinceVersion.
func (s *Service) syncOnce(ctx context.Context, req *sdkv1.SubscribeRequest, stream sdkv1connect.SdkServiceSubscribeServerStream, envID uuid.UUID) error {
	var resChn <-chan singleflight.Result
	if req.SinceVersion == 0 {
		resChn = s.group.DoChan("snapshot:"+envID.String(), func() (any, error) {
			dbCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
			defer cancel()
			return s.snapshotProto(dbCtx, envID)
		})
	} else {
		resChn = s.group.DoChan(fmt.Sprintf("changes:%s:%d", envID, req.SinceVersion), func() (any, error) {
			dbCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
			defer cancel()
			changeLogs, groupErr := s.store.ChangeSince(dbCtx, database.ChangeSinceParams{
				EnvironmentID: envID,
				Version:       req.SinceVersion,
			})
			if groupErr != nil {
				var ce *connect.Error
				if ok := errors.As(groupErr, &ce); ok && ce.Code() == connect.CodeFailedPrecondition {
					return s.snapshotProto(dbCtx, envID)
				}
				return nil, groupErr
			}
			if len(changeLogs) == 0 {
				return nil, nil
			}
			changeLogsProto, err := changeLogsToProto(changeLogs)
			if err != nil {
				return nil, connect.NewError(connect.CodeInternal, connect.CodeInternal.String()).WithCause(err)
			}
			return changeLogsProto, nil
		})
	}

	select {
	case <-ctx.Done():
		return nil
	case res := <-resChn:
		if res.Err != nil {
			return res.Err
		}
		if snapshot, ok := res.Val.(*sdkv1.Snapshot); ok {
			if err := stream.Send(&sdkv1.SubscribeResponse{
				Data: &sdkv1.SubscribeResponse_Snapshot{
					Snapshot: snapshot,
				},
			}); err != nil {
				return err
			}
			req.SinceVersion = snapshot.Version
		}
		if changeLogsProto, ok := res.Val.(*sdkv1.ChangeLogs); ok {
			if err := stream.Send(&sdkv1.SubscribeResponse{
				Data: &sdkv1.SubscribeResponse_ChangeLogs{
					ChangeLogs: changeLogsProto,
				},
			}); err != nil {
				return err
			}
			req.SinceVersion = changeLogsProto.Items[len(changeLogsProto.Items)-1].TargetVersion
		}
	}
	return nil
}

// snapshotProto fetches an environment snapshot from the store and converts it
// into the API's Snapshot message.
func (s *Service) snapshotProto(ctx context.Context, envID uuid.UUID) (*sdkv1.Snapshot, error) {
	snapshotDB, err := s.store.SnapshotEnv(ctx, envID)
	if err != nil {
		return nil, err
	}
	snapshot, err := dbToProtoSnapshot(snapshotDB)
	if err != nil {
		return nil, connect.NewError(connect.CodeInternal, connect.CodeInternal.String()).WithCause(err)
	}

	return snapshot, nil
}

// changeLogsToProto converts stored change_logs rows into the API's ChangeLogs
// batch, in the same order. Errors mean corrupt or unrecognized stored data
// and are for the caller to report as Internal without their text.
func changeLogsToProto(changeLogsDB []database.ChangeLog) (*sdkv1.ChangeLogs, error) {
	items := make([]*sdkv1.ChangeLog, len(changeLogsDB))
	for i, l := range changeLogsDB {
		item := &sdkv1.ChangeLog{
			Id:            l.ID.String(),
			TargetVersion: l.TargetVersion,
		}
		switch l.Action {
		case "environment-deleted":
			item.Action = &sdkv1.ChangeLog_EnvironmentDeleted{
				EnvironmentDeleted: &sdkv1.EnvironmentDeleted{},
			}
		case "flag-created":
			if l.FlagID == nil {
				return nil, fmt.Errorf("change log %s (%s): missing flag_id", l.ID, l.Action)
			}
			item.Action = &sdkv1.ChangeLog_FlagCreated{
				FlagCreated: &sdkv1.FlagCreated{
					Id:          l.FlagID.String(),
					Key:         l.FlagNewKey.String,
					Salt:        l.FlagSalt.String,
					Enabled:     l.Enabled.Bool,
					Fallthrough: float32(l.Fallthrough.Float64),
				},
			}
		case "flag-updated":
			item.Action = &sdkv1.ChangeLog_FlagUpdated{
				FlagUpdated: &sdkv1.FlagUpdated{
					OldKey: l.FlagOldKey.String,
					NewKey: l.FlagNewKey.String,
				},
			}
		case "flag-deleted":
			item.Action = &sdkv1.ChangeLog_FlagDeleted{
				FlagDeleted: &sdkv1.FlagDeleted{
					Key: l.FlagNewKey.String,
				},
			}
		case "flag-archived":
			item.Action = &sdkv1.ChangeLog_FlagArchived{
				FlagArchived: &sdkv1.FlagArchived{
					Key: l.FlagNewKey.String,
				},
			}
		case "flag-unarchived":
			item.Action = &sdkv1.ChangeLog_FlagUnarchived{
				FlagUnarchived: &sdkv1.FlagUnarchived{
					Key: l.FlagNewKey.String,
				},
			}
		case "setting-updated":
			item.Action = &sdkv1.ChangeLog_SettingUpdated{
				SettingUpdated: &sdkv1.SettingUpdated{
					FlagKey:     l.FlagNewKey.String,
					Enabled:     l.Enabled.Bool,
					Fallthrough: float32(l.Fallthrough.Float64),
				},
			}
		case "rule-created":
			if l.RuleID == nil {
				return nil, fmt.Errorf("change log %s (%s): missing rule_id", l.ID, l.Action)
			}
			if l.RuleClauses == nil {
				return nil, fmt.Errorf("change log %s (%s): missing rule_clauses", l.ID, l.Action)
			}
			clauses, err := flagsetting.ClausesFromJSON(*l.RuleClauses)
			if err != nil {
				return nil, fmt.Errorf("change log %s (%s): %w", l.ID, l.Action, err)
			}
			item.Action = &sdkv1.ChangeLog_RuleCreated{
				RuleCreated: &sdkv1.RuleCreated{
					Id:          l.RuleID.String(),
					FlagKey:     l.FlagNewKey.String,
					Serve:       float32(l.RuleServe.Float64),
					Clauses:     clauses,
					NewPosition: l.RuleNewPosition.Int32,
				},
			}
		case "rule-updated":
			if l.RuleClauses == nil {
				return nil, fmt.Errorf("change log %s (%s): missing rule_clauses", l.ID, l.Action)
			}
			clauses, err := flagsetting.ClausesFromJSON(*l.RuleClauses)
			if err != nil {
				return nil, fmt.Errorf("change log %s (%s): %w", l.ID, l.Action, err)
			}
			item.Action = &sdkv1.ChangeLog_RuleUpdated{
				RuleUpdated: &sdkv1.RuleUpdated{
					FlagKey:     l.FlagNewKey.String,
					Serve:       float32(l.RuleServe.Float64),
					Clauses:     clauses,
					NewPosition: l.RuleNewPosition.Int32,
				},
			}
		case "rule-deleted":
			item.Action = &sdkv1.ChangeLog_RuleDeleted{
				RuleDeleted: &sdkv1.RuleDeleted{
					FlagKey:     l.FlagNewKey.String,
					NewPosition: l.RuleNewPosition.Int32,
				},
			}
		case "rule-position-changed":
			item.Action = &sdkv1.ChangeLog_RulePositionChanged{
				RulePositionChanged: &sdkv1.RulePositionChanged{
					FlagKey:     l.FlagNewKey.String,
					OldPosition: l.RuleOldPosition.Int32,
					NewPosition: l.RuleNewPosition.Int32,
				},
			}
		default:
			return nil, fmt.Errorf("change log %s: unknown action %q", l.ID, l.Action)
		}
		items[i] = item
	}
	return &sdkv1.ChangeLogs{Items: items}, nil
}

// dbToProtoSnapshot converts a store.EnvSnapshot into the API's Snapshot,
// decoding each rule's stored clauses. Errors mean corrupt stored data and are
// for the caller to report as Internal without their text.
func dbToProtoSnapshot(snapshotDB store.EnvSnapshot) (*sdkv1.Snapshot, error) {
	result := sdkv1.Snapshot{
		Version:         snapshotDB.Version,
		EnvironmentName: snapshotDB.Name,
		Data:            make(map[string]*sdkv1.FlagSetting),
	}
	for key, value := range snapshotDB.FlagSettings {
		rules := make([]*sdkv1.Rule, len(value.Rules))
		for i, r := range value.Rules {
			rawClauses, err := json.Marshal(r.StoredClauses)
			if err != nil {
				return nil, err
			}
			clauses, err := flagsetting.ClausesFromJSON(rawClauses)
			if err != nil {
				return nil, err
			}
			rules[i] = &sdkv1.Rule{
				Id:      r.ID.String(),
				Serve:   r.Serve,
				Clauses: clauses,
			}
		}
		result.Data[key] = &sdkv1.FlagSetting{
			Id:          value.ID.String(),
			Salt:        value.Salt,
			Archived:    value.Archived,
			Fallthrough: value.Fallthrough,
			Enabled:     value.Enabled,
			Rules:       rules,
		}
	}
	return &result, nil
}
