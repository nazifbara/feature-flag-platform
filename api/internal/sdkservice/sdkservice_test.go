package sdkservice

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
	"time"
	"uuid"

	connect "connectrpc.com/connect/v2"
	"connectrpc.com/connect/v2/connecthttp"
	"connectrpc.com/validate"
	"github.com/google/go-cmp/cmp"
	"github.com/nazifbara/feature-flag-platform/api/internal/database"
	"github.com/nazifbara/feature-flag-platform/api/internal/envbroadcaster"
	"github.com/nazifbara/feature-flag-platform/api/internal/store"
	"github.com/nazifbara/feature-flag-platform/api/internal/testutil"
	"github.com/nazifbara/feature-flag-platform/evaluator"
	flagsettingv1 "github.com/nazifbara/feature-flag-platform/gen/go/ffp/flagsetting/v1"
	sdkv1 "github.com/nazifbara/feature-flag-platform/gen/go/ffp/sdk/v1"
	"github.com/nazifbara/feature-flag-platform/gen/go/ffp/sdk/v1/sdkv1connect"
	"google.golang.org/protobuf/testing/protocmp"
)

// TestMain runs the tests while holding testutil.DBLock.
func TestMain(m *testing.M) { testutil.Main(m) }

var testActor = &store.Actor{Type: "user", ID: uuid.New()}

// newClient serves a Service backed by the store at dbURL and broadcaster
// through a real connect server with the validation interceptor in front.
func newClient(t *testing.T, dbURL string, broadcaster *envbroadcaster.EnvBroadcaster) sdkv1connect.SdkServiceClient {
	t.Helper()
	return newClientWith(t, dbURL, broadcaster, validate.NewServerInterceptor())
}

// newClientWith is newClient with interceptors in front of the Service instead
// of the server's.
func newClientWith(t *testing.T, dbURL string, broadcaster *envbroadcaster.EnvBroadcaster, interceptors ...connect.ServerInterceptor) sdkv1connect.SdkServiceClient {
	t.Helper()
	st, err := store.New(dbURL)
	if err != nil {
		t.Fatalf("store.New(): %v", err)
	}
	server := connect.NewServer(interceptors...)
	sdkv1connect.RegisterSdkServiceHandler(server, New(st, broadcaster))
	mux := http.NewServeMux()
	connecthttp.Mount(mux, server)

	serverCtx, serverCancel := context.WithCancel(context.Background())
	ts := httptest.NewUnstartedServer(mux)
	p := new(http.Protocols)
	p.SetHTTP1(true)
	p.SetUnencryptedHTTP2(true)
	ts.Config.Protocols = p
	ts.Config.BaseContext = func(net.Listener) context.Context { return serverCtx }
	ts.Start()
	t.Cleanup(func() {
		serverCancel()
		ts.Close()
	})

	httpClient := ts.Client()
	return sdkv1connect.NewSdkServiceClient(
		connect.NewClient(connecthttp.NewTransport(httpClient, ts.URL)),
	)
}

func wantConnectCode(t *testing.T, err error, want connect.Code) {
	t.Helper()
	if err == nil {
		t.Fatalf("got nil error, want %v", want)
	}
	var ce *connect.Error
	if !errors.As(err, &ce) {
		t.Fatalf("got non-connect error %T (%v), want %v", err, err, want)
	}
	if ce.Code() != want {
		t.Fatalf("got code %v (%q), want %v", ce.Code(), ce.Message(), want)
	}
}

// receiveWithTimeout reads one response from stream or fails if timeout elapses.
func receiveWithTimeout(t *testing.T, stream sdkv1connect.SdkServiceSubscribeClientStream, timeout time.Duration) *sdkv1.SubscribeResponse {
	t.Helper()
	type result struct {
		res *sdkv1.SubscribeResponse
		err error
	}
	ch := make(chan result, 1)
	go func() {
		res, err := stream.Receive()
		ch <- result{res, err}
	}()
	select {
	case r := <-ch:
		if r.err != nil {
			t.Fatalf("stream.Receive(): %v", r.err)
		}
		return r.res
	case <-time.After(timeout):
		t.Fatal("timed out waiting for stream.Receive()")
		return nil
	}
}

// Every change_logs action converts into its exact protobuf oneof variant with
// all fields preserved.
func TestChangeLogsToProto(t *testing.T) {
	id := uuid.New()
	envID := uuid.New()
	flagID := uuid.New()
	ruleID := uuid.New()
	rawClauses := json.RawMessage(`[{"attribute":"country","operator":"eq","kind":"string","values":["FR"]}]`)
	wantClauses := []*flagsettingv1.Clause{{
		Attribute: "country",
		Operator:  flagsettingv1.Operator_OPERATOR_EQ,
		Values:    &flagsettingv1.Clause_StringValues{StringValues: &flagsettingv1.StringValues{Values: []string{"FR"}}},
	}}

	base := database.ChangeLog{
		ID:            id,
		TargetVersion: 7,
		EnvironmentID: envID,
	}
	wantItem := func(set func(*sdkv1.ChangeLog)) *sdkv1.ChangeLogs {
		item := &sdkv1.ChangeLog{
			Id:            id.String(),
			TargetVersion: 7,
		}
		set(item)
		return &sdkv1.ChangeLogs{Items: []*sdkv1.ChangeLog{item}}
	}

	tests := map[string]struct {
		in   func(database.ChangeLog) database.ChangeLog
		want *sdkv1.ChangeLogs
	}{
		"environment-deleted": {
			in: func(c database.ChangeLog) database.ChangeLog {
				c.Action = "environment-deleted"
				return c
			},
			want: wantItem(func(c *sdkv1.ChangeLog) {
				c.Action = &sdkv1.ChangeLog_EnvironmentDeleted{EnvironmentDeleted: &sdkv1.EnvironmentDeleted{}}
			}),
		},
		"flag-created": {
			in: func(c database.ChangeLog) database.ChangeLog {
				c.Action = "flag-created"
				c.FlagID = &flagID
				c.FlagNewKey = sql.NullString{String: "checkout", Valid: true}
				c.FlagSalt = sql.NullString{String: "salty", Valid: true}
				c.Enabled = sql.NullBool{Bool: true, Valid: true}
				c.Fallthrough = sql.NullFloat64{Float64: 0.25, Valid: true}
				return c
			},
			want: wantItem(func(c *sdkv1.ChangeLog) {
				c.Action = &sdkv1.ChangeLog_FlagCreated{
					FlagCreated: &sdkv1.FlagCreated{
						Id: flagID.String(), Key: "checkout", Salt: "salty",
						Enabled: true, Fallthrough: 0.25,
					},
				}
			}),
		},
		"flag-updated": {
			in: func(c database.ChangeLog) database.ChangeLog {
				c.Action = "flag-updated"
				c.FlagOldKey = sql.NullString{String: "old", Valid: true}
				c.FlagNewKey = sql.NullString{String: "new", Valid: true}
				return c
			},
			want: wantItem(func(c *sdkv1.ChangeLog) {
				c.Action = &sdkv1.ChangeLog_FlagUpdated{
					FlagUpdated: &sdkv1.FlagUpdated{OldKey: "old", NewKey: "new"},
				}
			}),
		},
		"flag-deleted": {
			in: func(c database.ChangeLog) database.ChangeLog {
				c.Action = "flag-deleted"
				c.FlagNewKey = sql.NullString{String: "checkout", Valid: true}
				return c
			},
			want: wantItem(func(c *sdkv1.ChangeLog) {
				c.Action = &sdkv1.ChangeLog_FlagDeleted{FlagDeleted: &sdkv1.FlagDeleted{Key: "checkout"}}
			}),
		},
		"flag-archived": {
			in: func(c database.ChangeLog) database.ChangeLog {
				c.Action = "flag-archived"
				c.FlagNewKey = sql.NullString{String: "checkout", Valid: true}
				return c
			},
			want: wantItem(func(c *sdkv1.ChangeLog) {
				c.Action = &sdkv1.ChangeLog_FlagArchived{FlagArchived: &sdkv1.FlagArchived{Key: "checkout"}}
			}),
		},
		"flag-unarchived": {
			in: func(c database.ChangeLog) database.ChangeLog {
				c.Action = "flag-unarchived"
				c.FlagNewKey = sql.NullString{String: "checkout", Valid: true}
				return c
			},
			want: wantItem(func(c *sdkv1.ChangeLog) {
				c.Action = &sdkv1.ChangeLog_FlagUnarchived{FlagUnarchived: &sdkv1.FlagUnarchived{Key: "checkout"}}
			}),
		},
		"setting-updated": {
			in: func(c database.ChangeLog) database.ChangeLog {
				c.Action = "setting-updated"
				c.FlagNewKey = sql.NullString{String: "checkout", Valid: true}
				c.Enabled = sql.NullBool{Bool: true, Valid: true}
				c.Fallthrough = sql.NullFloat64{Float64: 0.5, Valid: true}
				return c
			},
			want: wantItem(func(c *sdkv1.ChangeLog) {
				c.Action = &sdkv1.ChangeLog_SettingUpdated{
					SettingUpdated: &sdkv1.SettingUpdated{FlagKey: "checkout", Enabled: true, Fallthrough: 0.5},
				}
			}),
		},
		"rule-created": {
			in: func(c database.ChangeLog) database.ChangeLog {
				c.Action = "rule-created"
				c.RuleID = &ruleID
				c.FlagNewKey = sql.NullString{String: "checkout", Valid: true}
				c.RuleServe = sql.NullFloat64{Float64: 0.75, Valid: true}
				c.RuleClauses = &rawClauses
				c.RuleNewPosition = sql.NullInt32{Int32: 0, Valid: true}
				return c
			},
			want: wantItem(func(c *sdkv1.ChangeLog) {
				c.Action = &sdkv1.ChangeLog_RuleCreated{
					RuleCreated: &sdkv1.RuleCreated{
						Id: ruleID.String(), FlagKey: "checkout", Serve: 0.75,
						Clauses: wantClauses, NewPosition: 0,
					},
				}
			}),
		},
		"rule-updated": {
			in: func(c database.ChangeLog) database.ChangeLog {
				c.Action = "rule-updated"
				c.FlagNewKey = sql.NullString{String: "checkout", Valid: true}
				c.RuleServe = sql.NullFloat64{Float64: 0.5, Valid: true}
				c.RuleClauses = &rawClauses
				c.RuleNewPosition = sql.NullInt32{Int32: 1, Valid: true}
				return c
			},
			want: wantItem(func(c *sdkv1.ChangeLog) {
				c.Action = &sdkv1.ChangeLog_RuleUpdated{
					RuleUpdated: &sdkv1.RuleUpdated{
						FlagKey: "checkout", Serve: 0.5,
						Clauses: wantClauses, NewPosition: 1,
					},
				}
			}),
		},
		"rule-deleted": {
			in: func(c database.ChangeLog) database.ChangeLog {
				c.Action = "rule-deleted"
				c.FlagNewKey = sql.NullString{String: "checkout", Valid: true}
				c.RuleNewPosition = sql.NullInt32{Int32: 2, Valid: true}
				return c
			},
			want: wantItem(func(c *sdkv1.ChangeLog) {
				c.Action = &sdkv1.ChangeLog_RuleDeleted{
					RuleDeleted: &sdkv1.RuleDeleted{FlagKey: "checkout", NewPosition: 2},
				}
			}),
		},
		"rule-position-changed": {
			in: func(c database.ChangeLog) database.ChangeLog {
				c.Action = "rule-position-changed"
				c.FlagNewKey = sql.NullString{String: "checkout", Valid: true}
				c.RuleOldPosition = sql.NullInt32{Int32: 0, Valid: true}
				c.RuleNewPosition = sql.NullInt32{Int32: 2, Valid: true}
				return c
			},
			want: wantItem(func(c *sdkv1.ChangeLog) {
				c.Action = &sdkv1.ChangeLog_RulePositionChanged{
					RulePositionChanged: &sdkv1.RulePositionChanged{
						FlagKey: "checkout", OldPosition: 0, NewPosition: 2,
					},
				}
			}),
		},
	}

	for name, test := range tests {
		t.Run(name, func(t *testing.T) {
			got, err := changeLogsToProto([]database.ChangeLog{test.in(base)})
			if err != nil {
				t.Fatalf("changeLogsToProto(): %v", err)
			}
			if diff := cmp.Diff(test.want, got, protocmp.Transform()); diff != "" {
				t.Errorf("changeLogsToProto() mismatch (-want +got):\n%s", diff)
			}
		})
	}
}

// Corrupt or unrecognized change_logs rows return an error instead of panicking.
func TestChangeLogsToProtoErrors(t *testing.T) {
	ruleID := uuid.New()
	badJSON := json.RawMessage(`not json`)

	tests := map[string]database.ChangeLog{
		"unknown action":       {ID: uuid.New(), Action: "flag-exploded"},
		"missing flag_id":      {ID: uuid.New(), Action: "flag-created"},
		"missing rule_id":      {ID: uuid.New(), Action: "rule-created"},
		"missing rule_clauses": {ID: uuid.New(), Action: "rule-created", RuleID: &ruleID},
		"corrupt rule_clauses": {ID: uuid.New(), Action: "rule-updated", RuleClauses: &badJSON},
	}

	for name, row := range tests {
		t.Run(name, func(t *testing.T) {
			got, err := changeLogsToProto([]database.ChangeLog{row})
			if err == nil {
				t.Fatalf("changeLogsToProto() = %v, want error", got)
			}
			if got != nil {
				t.Errorf("changeLogsToProto() = %v on error, want nil", got)
			}
		})
	}
}

// dbToProtoSnapshot converts a full EnvSnapshot with flags and rules cleanly,
// and surfaces corrupt stored clauses as an error instead of swallowing them.
func TestDBToProtoSnapshot(t *testing.T) {
	flagID := uuid.New()
	ruleID := uuid.New()

	t.Run("converts flags and rules", func(t *testing.T) {
		in := store.EnvSnapshot{
			Version: 5,
			Name:    "prod",
			FlagSettings: map[string]struct {
				ID          uuid.UUID `json:"id"`
				Salt        string    `json:"salt"`
				Archived    bool      `json:"archived"`
				Enabled     bool      `json:"enabled"`
				Fallthrough float32   `json:"fallthrough"`
				Rules       []struct {
					ID            uuid.UUID            `json:"id"`
					Serve         float32              `json:"serve"`
					StoredClauses []store.StoredClause `json:"stored_clauses"`
				}
			}{
				"checkout": {
					ID:          flagID,
					Salt:        "salt-1",
					Archived:    true,
					Enabled:     true,
					Fallthrough: 0.5,
					Rules: []struct {
						ID            uuid.UUID            `json:"id"`
						Serve         float32              `json:"serve"`
						StoredClauses []store.StoredClause `json:"stored_clauses"`
					}{
						{
							ID:    ruleID,
							Serve: 0.25,
							StoredClauses: []store.StoredClause{
								{Attribute: "country", Operator: evaluator.EqOp, Kind: evaluator.StringKind, Values: []any{"FR"}},
							},
						},
					},
				},
			},
		}

		want := &sdkv1.Snapshot{
			Version:         5,
			EnvironmentName: "prod",
			Data: map[string]*sdkv1.FlagSetting{
				"checkout": {
					Id:          flagID.String(),
					Salt:        "salt-1",
					Archived:    true,
					Enabled:     true,
					Fallthrough: 0.5,
					Rules: []*sdkv1.Rule{
						{
							Id:    ruleID.String(),
							Serve: 0.25,
							Clauses: []*flagsettingv1.Clause{
								{
									Attribute: "country",
									Operator:  flagsettingv1.Operator_OPERATOR_EQ,
									Values:    &flagsettingv1.Clause_StringValues{StringValues: &flagsettingv1.StringValues{Values: []string{"FR"}}},
								},
							},
						},
					},
				},
			},
		}

		got, err := dbToProtoSnapshot(in)
		if err != nil {
			t.Fatalf("dbToProtoSnapshot(): %v", err)
		}
		if diff := cmp.Diff(want, got, protocmp.Transform()); diff != "" {
			t.Errorf("dbToProtoSnapshot() mismatch (-want +got):\n%s", diff)
		}
	})

	t.Run("returns error on corrupt stored clauses", func(t *testing.T) {
		in := store.EnvSnapshot{
			Version: 1,
			Name:    "prod",
			FlagSettings: map[string]struct {
				ID          uuid.UUID `json:"id"`
				Salt        string    `json:"salt"`
				Archived    bool      `json:"archived"`
				Enabled     bool      `json:"enabled"`
				Fallthrough float32   `json:"fallthrough"`
				Rules       []struct {
					ID            uuid.UUID            `json:"id"`
					Serve         float32              `json:"serve"`
					StoredClauses []store.StoredClause `json:"stored_clauses"`
				}
			}{
				"checkout": {
					ID: flagID,
					Rules: []struct {
						ID            uuid.UUID            `json:"id"`
						Serve         float32              `json:"serve"`
						StoredClauses []store.StoredClause `json:"stored_clauses"`
					}{
						{
							ID: ruleID,
							StoredClauses: []store.StoredClause{
								{Attribute: "country", Operator: "bogus-op", Kind: evaluator.StringKind, Values: []any{"FR"}},
							},
						},
					},
				},
			},
		}

		got, err := dbToProtoSnapshot(in)
		if err == nil {
			t.Fatalf("dbToProtoSnapshot() = %v, want error on bogus operator", got)
		}
	})
}

// Subscribe delivers an initial snapshot or incremental catch-up changes,
// streams live updates as broadcaster wakeups arrive, ignores no-op wakeups,
// and closes cleanly when the client cancels.
func TestSubscribe(t *testing.T) {
	db := testutil.OpenDB(t)
	dbURL := os.Getenv("TEST_DB_URL")
	st, err := store.New(dbURL)
	if err != nil {
		t.Fatalf("store.New(): %v", err)
	}

	t.Run("since_version 0 sends snapshot then live change logs", func(t *testing.T) {
		testutil.ResetDB(t, db)
		ctx := context.Background()
		env, err := st.CreateEnv(ctx, "prod", uuid.NewV7(), testActor)
		if err != nil {
			t.Fatalf("CreateEnv(): %v", err)
		}
		if _, err := st.CreateFlag(ctx, "checkout", uuid.NewV7(), testActor); err != nil {
			t.Fatalf("CreateFlag(): %v", err)
		}

		broadcaster := envbroadcaster.New()
		client := newClient(t, dbURL, broadcaster)

		streamCtx, cancel := context.WithCancel(ctx)
		defer cancel()
		stream, err := client.Subscribe(streamCtx, &sdkv1.SubscribeRequest{
			EnvironmentId: env.ID.String(),
			SinceVersion:  0,
		})
		if err != nil {
			t.Fatalf("Subscribe(): %v", err)
		}
		defer stream.Close()

		first := receiveWithTimeout(t, stream, 2*time.Second)
		snap := first.GetSnapshot()
		if snap == nil {
			t.Fatalf("first message = %+v, want Snapshot", first)
		}
		if snap.EnvironmentName != "prod" {
			t.Errorf("snapshot env name = %q, want prod", snap.EnvironmentName)
		}
		if _, ok := snap.Data["checkout"]; !ok {
			t.Errorf("snapshot missing flag checkout: %+v", snap.Data)
		}

		// Trigger a live write and wake the broadcaster.
		if _, err := st.CreateFlag(ctx, "search", uuid.NewV7(), testActor); err != nil {
			t.Fatalf("CreateFlag(search): %v", err)
		}
		broadcaster.Notify(env.ID.String())

		second := receiveWithTimeout(t, stream, 2*time.Second)
		changes := second.GetChangeLogs()
		if changes == nil {
			t.Fatalf("second message = %+v, want ChangeLogs", second)
		}
		if len(changes.Items) != 1 || changes.Items[0].GetFlagCreated() == nil || changes.Items[0].GetFlagCreated().Key != "search" {
			t.Fatalf("second message items = %+v, want single flag-created for search", changes.Items)
		}
		if changes.Items[0].TargetVersion != snap.Version+1 {
			t.Errorf("change target_version = %d, want %d", changes.Items[0].TargetVersion, snap.Version+1)
		}
	})

	t.Run("since_version within window catches up with change logs", func(t *testing.T) {
		testutil.ResetDB(t, db)
		ctx := context.Background()
		env, err := st.CreateEnv(ctx, "prod", uuid.NewV7(), testActor)
		if err != nil {
			t.Fatalf("CreateEnv(): %v", err)
		}
		if _, err := st.CreateFlag(ctx, "first-flag", uuid.NewV7(), testActor); err != nil {
			t.Fatalf("CreateFlag(first-flag): %v", err)
		}
		envAfterFirst, err := st.GetEnv(ctx, env.ID)
		if err != nil {
			t.Fatalf("GetEnv(): %v", err)
		}
		if _, err := st.CreateFlag(ctx, "second-flag", uuid.NewV7(), testActor); err != nil {
			t.Fatalf("CreateFlag(second-flag): %v", err)
		}

		broadcaster := envbroadcaster.New()
		client := newClient(t, dbURL, broadcaster)

		streamCtx, cancel := context.WithCancel(ctx)
		defer cancel()
		stream, err := client.Subscribe(streamCtx, &sdkv1.SubscribeRequest{
			EnvironmentId: env.ID.String(),
			SinceVersion:  envAfterFirst.Version,
		})
		if err != nil {
			t.Fatalf("Subscribe(): %v", err)
		}
		defer stream.Close()

		msg := receiveWithTimeout(t, stream, 2*time.Second)
		changes := msg.GetChangeLogs()
		if changes == nil {
			t.Fatalf("first message = %+v, want ChangeLogs", msg)
		}
		if len(changes.Items) != 1 || changes.Items[0].GetFlagCreated().GetKey() != "second-flag" {
			t.Fatalf("items = %+v, want single flag-created for second-flag", changes.Items)
		}
	})

	t.Run("too far behind falls back to full snapshot", func(t *testing.T) {
		testutil.ResetDB(t, db)
		ctx := context.Background()
		env, err := st.CreateEnv(ctx, "prod", uuid.NewV7(), testActor)
		if err != nil {
			t.Fatalf("CreateEnv(): %v", err)
		}
		if _, err := st.CreateFlag(ctx, "flag-0", uuid.NewV7(), testActor); err != nil {
			t.Fatalf("CreateFlag(flag-0): %v", err)
		}
		startVersion := int64(1)
		for i := 1; i <= store.MaxChangesBehind+1; i++ {
			if _, err := st.CreateFlag(ctx, fmt.Sprintf("flag-%d", i), uuid.NewV7(), testActor); err != nil {
				t.Fatalf("CreateFlag(%d): %v", i, err)
			}
		}

		broadcaster := envbroadcaster.New()
		client := newClient(t, dbURL, broadcaster)

		streamCtx, cancel := context.WithCancel(ctx)
		defer cancel()
		stream, err := client.Subscribe(streamCtx, &sdkv1.SubscribeRequest{
			EnvironmentId: env.ID.String(),
			SinceVersion:  startVersion,
		})
		if err != nil {
			t.Fatalf("Subscribe(): %v", err)
		}
		defer stream.Close()

		msg := receiveWithTimeout(t, stream, 2*time.Second)
		snap := msg.GetSnapshot()
		if snap == nil {
			t.Fatalf("message = %+v, want Snapshot when more than MaxChangesBehind behind", msg)
		}
		if len(snap.Data) != store.MaxChangesBehind+2 {
			t.Errorf("snapshot has %d flags, want %d", len(snap.Data), store.MaxChangesBehind+2)
		}
	})

	t.Run("no-op wakeup does not send empty change logs", func(t *testing.T) {
		testutil.ResetDB(t, db)
		ctx := context.Background()
		env, err := st.CreateEnv(ctx, "prod", uuid.NewV7(), testActor)
		if err != nil {
			t.Fatalf("CreateEnv(): %v", err)
		}
		if _, err := st.CreateFlag(ctx, "checkout", uuid.NewV7(), testActor); err != nil {
			t.Fatalf("CreateFlag(): %v", err)
		}

		broadcaster := envbroadcaster.New()
		client := newClient(t, dbURL, broadcaster)

		streamCtx, cancel := context.WithCancel(ctx)
		defer cancel()
		stream, err := client.Subscribe(streamCtx, &sdkv1.SubscribeRequest{
			EnvironmentId: env.ID.String(),
			SinceVersion:  0,
		})
		if err != nil {
			t.Fatalf("Subscribe(): %v", err)
		}
		defer stream.Close()

		// Consume initial snapshot.
		_ = receiveWithTimeout(t, stream, 2*time.Second)

		// Wake the stream with no new DB changes, then make a real change.
		broadcaster.NotifyAll()
		time.Sleep(50 * time.Millisecond)

		if _, err := st.CreateFlag(ctx, "real-change", uuid.NewV7(), testActor); err != nil {
			t.Fatalf("CreateFlag(real-change): %v", err)
		}
		broadcaster.Notify(env.ID.String())

		next := receiveWithTimeout(t, stream, 2*time.Second)
		changes := next.GetChangeLogs()
		if changes == nil || len(changes.Items) == 0 {
			t.Fatalf("received empty or non-ChangeLogs message %+v after no-op wakeup", next)
		}
		if changes.Items[0].GetFlagCreated().GetKey() != "real-change" {
			t.Errorf("got flag %q, want real-change", changes.Items[0].GetFlagCreated().GetKey())
		}
	})

	t.Run("empty env does not resend snapshot on no-op wakeup", func(t *testing.T) {
		testutil.ResetDB(t, db)
		ctx := context.Background()
		env, err := st.CreateEnv(ctx, "prod", uuid.NewV7(), testActor)
		if err != nil {
			t.Fatalf("CreateEnv(): %v", err)
		}

		broadcaster := envbroadcaster.New()
		client := newClient(t, dbURL, broadcaster)

		streamCtx, cancel := context.WithCancel(ctx)
		defer cancel()
		stream, err := client.Subscribe(streamCtx, &sdkv1.SubscribeRequest{
			EnvironmentId: env.ID.String(),
			SinceVersion:  0,
		})
		if err != nil {
			t.Fatalf("Subscribe(): %v", err)
		}
		defer stream.Close()

		first := receiveWithTimeout(t, stream, 2*time.Second)
		if first.GetSnapshot() == nil || first.GetSnapshot().Version != env.Version {
			t.Fatalf("first message = %+v, want Snapshot at version %d", first, env.Version)
		}

		// No-op wakeup while still at version 0 must not trigger a second snapshot.
		broadcaster.NotifyAll()
		time.Sleep(50 * time.Millisecond)

		if _, err := st.CreateFlag(ctx, "first-flag", uuid.NewV7(), testActor); err != nil {
			t.Fatalf("CreateFlag(): %v", err)
		}
		broadcaster.Notify(env.ID.String())

		next := receiveWithTimeout(t, stream, 2*time.Second)
		if next.GetChangeLogs() == nil {
			t.Fatalf("second message = %+v, want ChangeLogs (not a duplicate Snapshot)", next)
		}
	})

	t.Run("synced stream that falls too far behind falls back to snapshot", func(t *testing.T) {
		testutil.ResetDB(t, db)
		ctx := context.Background()
		env, err := st.CreateEnv(ctx, "prod", uuid.NewV7(), testActor)
		if err != nil {
			t.Fatalf("CreateEnv(): %v", err)
		}
		if _, err := st.CreateFlag(ctx, "flag-0", uuid.NewV7(), testActor); err != nil {
			t.Fatalf("CreateFlag(flag-0): %v", err)
		}

		broadcaster := envbroadcaster.New()
		client := newClient(t, dbURL, broadcaster)

		streamCtx, cancel := context.WithCancel(ctx)
		defer cancel()
		stream, err := client.Subscribe(streamCtx, &sdkv1.SubscribeRequest{
			EnvironmentId: env.ID.String(),
			SinceVersion:  0,
		})
		if err != nil {
			t.Fatalf("Subscribe(): %v", err)
		}
		defer stream.Close()

		// Initial snapshot sets synced = true.
		_ = receiveWithTimeout(t, stream, 2*time.Second)

		// Advance more than MaxChangesBehind before notifying the stream.
		for i := 1; i <= store.MaxChangesBehind+1; i++ {
			if _, err := st.CreateFlag(ctx, fmt.Sprintf("burst-%d", i), uuid.NewV7(), testActor); err != nil {
				t.Fatalf("CreateFlag(burst-%d): %v", i, err)
			}
		}
		broadcaster.Notify(env.ID.String())

		next := receiveWithTimeout(t, stream, 2*time.Second)
		snap := next.GetSnapshot()
		if snap == nil {
			t.Fatalf("next message = %+v, want fallback Snapshot", next)
		}
		if len(snap.Data) != store.MaxChangesBehind+2 {
			t.Errorf("fallback snapshot has %d flags, want %d", len(snap.Data), store.MaxChangesBehind+2)
		}
	})

	// Multiple streams waking up at the same version share one singleflight
	// call: followers don't execute the closure, so every stream must advance
	// its version from the shared result rather than closure-local state.
	t.Run("multiple concurrent streams share singleflight updates", func(t *testing.T) {
		testutil.ResetDB(t, db)
		ctx := context.Background()
		env, err := st.CreateEnv(ctx, "prod", uuid.NewV7(), testActor)
		if err != nil {
			t.Fatalf("CreateEnv(): %v", err)
		}
		if _, err := st.CreateFlag(ctx, "flag-0", uuid.NewV7(), testActor); err != nil {
			t.Fatalf("CreateFlag(flag-0): %v", err)
		}

		broadcaster := envbroadcaster.New()
		client := newClient(t, dbURL, broadcaster)

		const numStreams = 5
		streamCtx, cancel := context.WithCancel(ctx)
		defer cancel()

		streams := make([]sdkv1connect.SdkServiceSubscribeClientStream, numStreams)
		for i := range numStreams {
			stream, err := client.Subscribe(streamCtx, &sdkv1.SubscribeRequest{
				EnvironmentId: env.ID.String(),
				SinceVersion:  0,
			})
			if err != nil {
				t.Fatalf("Subscribe(%d): %v", i, err)
			}
			defer stream.Close()
			first := receiveWithTimeout(t, stream, 2*time.Second)
			if first.GetSnapshot() == nil {
				t.Fatalf("stream %d first message = %+v, want Snapshot", i, first)
			}
			streams[i] = stream
		}

		// Two consecutive live updates verify followers advance their
		// SinceVersion cleanly instead of panicking or re-receiving old changes.
		for _, key := range []string{"flag-1", "flag-2"} {
			if _, err := st.CreateFlag(ctx, key, uuid.NewV7(), testActor); err != nil {
				t.Fatalf("CreateFlag(%s): %v", key, err)
			}
			broadcaster.Notify(env.ID.String())

			for i, stream := range streams {
				msg := receiveWithTimeout(t, stream, 2*time.Second)
				changes := msg.GetChangeLogs()
				if changes == nil || len(changes.Items) != 1 || changes.Items[0].GetFlagCreated().GetKey() != key {
					t.Fatalf("stream %d got %+v, want single flag-created for %s", i, msg, key)
				}
			}
		}
	})
}

// Invalid requests and missing environments fail with the expected Connect
// error codes, with or without the validation interceptor.
func TestSubscribeErrors(t *testing.T) {
	db := testutil.OpenDB(t)
	dbURL := os.Getenv("TEST_DB_URL")
	testutil.ResetDB(t, db)
	ctx := context.Background()

	st, err := store.New(dbURL)
	if err != nil {
		t.Fatalf("store.New(): %v", err)
	}
	env, err := st.CreateEnv(ctx, "prod", uuid.NewV7(), testActor)
	if err != nil {
		t.Fatalf("CreateEnv(): %v", err)
	}

	broadcaster := envbroadcaster.New()
	client := newClient(t, dbURL, broadcaster)
	rawClient := newClientWith(t, dbURL, broadcaster)

	subscribeErr := func(t *testing.T, c sdkv1connect.SdkServiceClient, req *sdkv1.SubscribeRequest) error {
		t.Helper()
		stream, err := c.Subscribe(ctx, req)
		if err != nil {
			return err
		}
		defer stream.Close()
		_, err = stream.Receive()
		return err
	}

	tests := map[string]struct {
		client sdkv1connect.SdkServiceClient
		req    *sdkv1.SubscribeRequest
		want   connect.Code
	}{
		"invalid env uuid (validated)": {
			client: client,
			req:    &sdkv1.SubscribeRequest{EnvironmentId: "not-a-uuid"},
			want:   connect.CodeInvalidArgument,
		},
		"invalid env uuid (unvalidated)": {
			client: rawClient,
			req:    &sdkv1.SubscribeRequest{EnvironmentId: "not-a-uuid"},
			want:   connect.CodeInvalidArgument,
		},
		"negative since_version (validated)": {
			client: client,
			req:    &sdkv1.SubscribeRequest{EnvironmentId: env.ID.String(), SinceVersion: -1},
			want:   connect.CodeInvalidArgument,
		},
		"negative since_version (unvalidated)": {
			client: rawClient,
			req:    &sdkv1.SubscribeRequest{EnvironmentId: env.ID.String(), SinceVersion: -1},
			want:   connect.CodeInvalidArgument,
		},
		"unknown environment": {
			client: client,
			req:    &sdkv1.SubscribeRequest{EnvironmentId: uuid.New().String(), SinceVersion: 0},
			want:   connect.CodeNotFound,
		},
		"since_version ahead of environment": {
			client: client,
			req:    &sdkv1.SubscribeRequest{EnvironmentId: env.ID.String(), SinceVersion: env.Version + 10},
			want:   connect.CodeInvalidArgument,
		},
	}

	for name, test := range tests {
		t.Run(name, func(t *testing.T) {
			err := subscribeErr(t, test.client, test.req)
			wantConnectCode(t, err, test.want)
		})
	}
}
