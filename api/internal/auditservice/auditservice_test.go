package auditservice

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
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
	"github.com/nazifbara/feature-flag-platform/api/internal/store"
	"github.com/nazifbara/feature-flag-platform/api/internal/testutil"
	auditv1 "github.com/nazifbara/feature-flag-platform/gen/go/ffp/audit/v1"
	"github.com/nazifbara/feature-flag-platform/gen/go/ffp/audit/v1/auditv1connect"
	flagsettingv1 "github.com/nazifbara/feature-flag-platform/gen/go/ffp/flagsetting/v1"
	"google.golang.org/protobuf/testing/protocmp"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// TestMain runs the tests while holding testutil.DBLock.
func TestMain(m *testing.M) { testutil.Main(m) }

// newClient serves a Service backed by the store at dbURL through a real
// connect server with the validation interceptor in front of it.
func newClient(t *testing.T, dbURL string) auditv1connect.AuditServiceClient {
	t.Helper()
	return newClientWith(t, dbURL, validate.NewServerInterceptor())
}

// newClientWith is newClient with interceptors in front of the Service instead
// of the server's.
func newClientWith(t *testing.T, dbURL string, interceptors ...connect.ServerInterceptor) auditv1connect.AuditServiceClient {
	t.Helper()
	st, err := store.New(dbURL)
	if err != nil {
		t.Fatalf("store.New(): %v", err)
	}
	server := connect.NewServer(interceptors...)
	auditv1connect.RegisterAuditServiceHandler(server, New(st))
	mux := http.NewServeMux()
	connecthttp.Mount(mux, server)
	ts := httptest.NewServer(mux)
	t.Cleanup(ts.Close)
	return auditv1connect.NewAuditServiceClient(
		connect.NewClient(connecthttp.NewTransport(ts.Client(), ts.URL)),
	)
}

func strPtr(s string) *string { return &s }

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

// Every action the audit_logs table can hold converts into its exact protobuf
// oneof variant with all fields preserved.
func TestAuditLogToProto(t *testing.T) {
	id := uuid.New()
	actorID := uuid.New()
	reqID := uuid.NewV7()
	envID := uuid.New()
	flagID := uuid.New()
	ruleID := uuid.New()
	at := time.Date(2026, 4, 1, 12, 0, 0, 0, time.UTC)

	oldRaw := json.RawMessage(`[{"attribute":"country","operator":"eq","kind":"string","values":["FR"]}]`)
	newRaw := json.RawMessage(`[{"attribute":"age","operator":"gte","kind":"number","values":[18]}]`)
	wantOldClauses := []*flagsettingv1.Clause{{
		Attribute: "country",
		Operator:  flagsettingv1.Operator_OPERATOR_EQ,
		Values:    &flagsettingv1.Clause_StringValues{StringValues: &flagsettingv1.StringValues{Values: []string{"FR"}}},
	}}
	wantNewClauses := []*flagsettingv1.Clause{{
		Attribute: "age",
		Operator:  flagsettingv1.Operator_OPERATOR_GTE,
		Values:    &flagsettingv1.Clause_NumberValues{NumberValues: &flagsettingv1.NumberValues{Values: []float64{18}}},
	}}

	base := database.AuditLog{
		ID:        id,
		ActorType: "user",
		ActorID:   actorID,
		RequestID: reqID,
		CreatedAt: at,
	}
	wantBase := func(setAction func(*auditv1.AuditLog)) *auditv1.AuditLog {
		out := &auditv1.AuditLog{
			Id:        id.String(),
			ActorType: auditv1.ActorType_ACTOR_TYPE_USER,
			ActorId:   actorID.String(),
			RequestId: reqID.String(),
			CreatedAt: timestamppb.New(at),
		}
		setAction(out)
		return out
	}

	tests := map[string]struct {
		in   func(database.AuditLog) database.AuditLog
		want *auditv1.AuditLog
	}{
		"environment-created": {
			in: func(a database.AuditLog) database.AuditLog {
				a.Action = "environment-created"
				a.EnvironmentID = &envID
				a.EnvironmentName = sql.NullString{String: "prod", Valid: true}
				return a
			},
			want: wantBase(func(a *auditv1.AuditLog) {
				a.Action = &auditv1.AuditLog_EnvironmentCreated{
					EnvironmentCreated: &auditv1.EnvironmentCreated{EnvironmentId: envID.String(), Name: "prod"},
				}
			}),
		},
		"environment-renamed": {
			in: func(a database.AuditLog) database.AuditLog {
				a.Action = "environment-renamed"
				a.EnvironmentID = &envID
				a.EnvironmentOldName = sql.NullString{String: "stage", Valid: true}
				a.EnvironmentName = sql.NullString{String: "staging", Valid: true}
				return a
			},
			want: wantBase(func(a *auditv1.AuditLog) {
				a.Action = &auditv1.AuditLog_EnvironmentRenamed{
					EnvironmentRenamed: &auditv1.EnvironmentRenamed{EnvironmentId: envID.String(), OldName: "stage", NewName: "staging"},
				}
			}),
		},
		"environment-deleted": {
			in: func(a database.AuditLog) database.AuditLog {
				a.Action = "environment-deleted"
				a.EnvironmentID = &envID
				a.EnvironmentName = sql.NullString{String: "prod", Valid: true}
				return a
			},
			want: wantBase(func(a *auditv1.AuditLog) {
				a.Action = &auditv1.AuditLog_EnvironmentDeleted{
					EnvironmentDeleted: &auditv1.EnvironmentDeleted{EnvironmentId: envID.String(), Name: "prod"},
				}
			}),
		},
		"flag-created": {
			in: func(a database.AuditLog) database.AuditLog {
				a.Action = "flag-created"
				a.FlagID = &flagID
				a.FlagKey = sql.NullString{String: "checkout", Valid: true}
				return a
			},
			want: wantBase(func(a *auditv1.AuditLog) {
				a.Action = &auditv1.AuditLog_FlagCreated{
					FlagCreated: &auditv1.FlagCreated{FlagId: flagID.String(), Key: "checkout"},
				}
			}),
		},
		"flag-updated": {
			in: func(a database.AuditLog) database.AuditLog {
				a.Action = "flag-updated"
				a.FlagID = &flagID
				a.FlagOldKey = sql.NullString{String: "old-key", Valid: true}
				a.FlagKey = sql.NullString{String: "new-key", Valid: true}
				return a
			},
			want: wantBase(func(a *auditv1.AuditLog) {
				a.Action = &auditv1.AuditLog_FlagUpdated{
					FlagUpdated: &auditv1.FlagUpdated{FlagId: flagID.String(), OldKey: "old-key", NewKey: "new-key"},
				}
			}),
		},
		"flag-deleted": {
			in: func(a database.AuditLog) database.AuditLog {
				a.Action = "flag-deleted"
				a.FlagID = &flagID
				a.FlagKey = sql.NullString{String: "checkout", Valid: true}
				return a
			},
			want: wantBase(func(a *auditv1.AuditLog) {
				a.Action = &auditv1.AuditLog_FlagDeleted{
					FlagDeleted: &auditv1.FlagDeleted{FlagId: flagID.String(), Key: "checkout"},
				}
			}),
		},
		"flag-archived": {
			in: func(a database.AuditLog) database.AuditLog {
				a.Action = "flag-archived"
				a.FlagID = &flagID
				a.FlagKey = sql.NullString{String: "checkout", Valid: true}
				return a
			},
			want: wantBase(func(a *auditv1.AuditLog) {
				a.Action = &auditv1.AuditLog_FlagArchived{
					FlagArchived: &auditv1.FlagArchived{FlagId: flagID.String(), Key: "checkout"},
				}
			}),
		},
		"flag-unarchived": {
			in: func(a database.AuditLog) database.AuditLog {
				a.Action = "flag-unarchived"
				a.FlagID = &flagID
				a.FlagKey = sql.NullString{String: "checkout", Valid: true}
				return a
			},
			want: wantBase(func(a *auditv1.AuditLog) {
				a.Action = &auditv1.AuditLog_FlagUnarchived{
					FlagUnarchived: &auditv1.FlagUnarchived{FlagId: flagID.String(), Key: "checkout"},
				}
			}),
		},
		"setting-created": {
			in: func(a database.AuditLog) database.AuditLog {
				a.Action = "setting-created"
				a.EnvironmentID = &envID
				a.EnvironmentName = sql.NullString{String: "prod", Valid: true}
				a.FlagID = &flagID
				a.FlagKey = sql.NullString{String: "checkout", Valid: true}
				a.SettingNewEnabled = sql.NullBool{Bool: false, Valid: true}
				a.SettingNewFallthrough = sql.NullFloat64{Float64: 0.25, Valid: true}
				return a
			},
			want: wantBase(func(a *auditv1.AuditLog) {
				a.Action = &auditv1.AuditLog_SettingCreated{
					SettingCreated: &auditv1.SettingCreated{
						EnvironmentId: envID.String(), EnvironmentName: "prod",
						FlagId: flagID.String(), FlagKey: "checkout",
						Enabled: false, Fallthrough: 0.25,
					},
				}
			}),
		},
		"setting-updated": {
			in: func(a database.AuditLog) database.AuditLog {
				a.Action = "setting-updated"
				a.EnvironmentID = &envID
				a.EnvironmentName = sql.NullString{String: "prod", Valid: true}
				a.FlagID = &flagID
				a.FlagKey = sql.NullString{String: "checkout", Valid: true}
				a.SettingOldEnabled = sql.NullBool{Bool: false, Valid: true}
				a.SettingNewEnabled = sql.NullBool{Bool: true, Valid: true}
				a.SettingOldFallthrough = sql.NullFloat64{Float64: 0.0, Valid: true}
				a.SettingNewFallthrough = sql.NullFloat64{Float64: 0.5, Valid: true}
				return a
			},
			want: wantBase(func(a *auditv1.AuditLog) {
				a.Action = &auditv1.AuditLog_SettingUpdated{
					SettingUpdated: &auditv1.SettingUpdated{
						EnvironmentId: envID.String(), EnvironmentName: "prod",
						FlagId: flagID.String(), FlagKey: "checkout",
						OldEnabled: false, NewEnabled: true,
						OldFallthrough: 0.0, NewFallthrough: 0.5,
					},
				}
			}),
		},
		"rule-created": {
			in: func(a database.AuditLog) database.AuditLog {
				a.Action = "rule-created"
				a.EnvironmentID = &envID
				a.EnvironmentName = sql.NullString{String: "prod", Valid: true}
				a.FlagID = &flagID
				a.FlagKey = sql.NullString{String: "checkout", Valid: true}
				a.RuleID = &ruleID
				a.RuleNewName = sql.NullString{String: "beta", Valid: true}
				a.RuleNewServe = sql.NullFloat64{Float64: 0.5, Valid: true}
				a.RuleNewClauses = &newRaw
				a.RuleNewPosition = sql.NullInt32{Int32: 0, Valid: true}
				return a
			},
			want: wantBase(func(a *auditv1.AuditLog) {
				a.Action = &auditv1.AuditLog_RuleCreated{
					RuleCreated: &auditv1.RuleCreated{
						EnvironmentId: envID.String(), EnvironmentName: "prod",
						FlagId: flagID.String(), FlagKey: "checkout",
						RuleId: ruleID.String(), Name: "beta", Serve: 0.5,
						Clauses: wantNewClauses, Position: 0,
					},
				}
			}),
		},
		"rule-updated": {
			in: func(a database.AuditLog) database.AuditLog {
				a.Action = "rule-updated"
				a.EnvironmentID = &envID
				a.EnvironmentName = sql.NullString{String: "prod", Valid: true}
				a.FlagID = &flagID
				a.FlagKey = sql.NullString{String: "checkout", Valid: true}
				a.RuleID = &ruleID
				a.RuleOldName = sql.NullString{String: "alpha", Valid: true}
				a.RuleNewName = sql.NullString{String: "beta", Valid: true}
				a.RuleOldServe = sql.NullFloat64{Float64: 0.25, Valid: true}
				a.RuleNewServe = sql.NullFloat64{Float64: 0.75, Valid: true}
				a.RuleOldClauses = &oldRaw
				a.RuleNewClauses = &newRaw
				return a
			},
			want: wantBase(func(a *auditv1.AuditLog) {
				a.Action = &auditv1.AuditLog_RuleUpdated{
					RuleUpdated: &auditv1.RuleUpdated{
						EnvironmentId: envID.String(), EnvironmentName: "prod",
						FlagId: flagID.String(), FlagKey: "checkout",
						RuleId:  ruleID.String(),
						OldName: "alpha", NewName: "beta",
						OldServe: 0.25, NewServe: 0.75,
						OldClauses: wantOldClauses, NewClauses: wantNewClauses,
					},
				}
			}),
		},
		"rule-deleted": {
			in: func(a database.AuditLog) database.AuditLog {
				a.Action = "rule-deleted"
				a.EnvironmentID = &envID
				a.EnvironmentName = sql.NullString{String: "prod", Valid: true}
				a.FlagID = &flagID
				a.FlagKey = sql.NullString{String: "checkout", Valid: true}
				a.RuleID = &ruleID
				a.RuleOldName = sql.NullString{String: "alpha", Valid: true}
				a.RuleOldServe = sql.NullFloat64{Float64: 0.25, Valid: true}
				a.RuleOldClauses = &oldRaw
				a.RuleOldPosition = sql.NullInt32{Int32: 2, Valid: true}
				return a
			},
			want: wantBase(func(a *auditv1.AuditLog) {
				a.Action = &auditv1.AuditLog_RuleDeleted{
					RuleDeleted: &auditv1.RuleDeleted{
						EnvironmentId: envID.String(), EnvironmentName: "prod",
						FlagId: flagID.String(), FlagKey: "checkout",
						RuleId: ruleID.String(), Name: "alpha", Serve: 0.25,
						Clauses: wantOldClauses, Position: 2,
					},
				}
			}),
		},
		"rule-position-changed": {
			in: func(a database.AuditLog) database.AuditLog {
				a.Action = "rule-position-changed"
				a.EnvironmentID = &envID
				a.EnvironmentName = sql.NullString{String: "prod", Valid: true}
				a.FlagID = &flagID
				a.FlagKey = sql.NullString{String: "checkout", Valid: true}
				a.RuleID = &ruleID
				a.RuleOldPosition = sql.NullInt32{Int32: 0, Valid: true}
				a.RuleNewPosition = sql.NullInt32{Int32: 3, Valid: true}
				return a
			},
			want: wantBase(func(a *auditv1.AuditLog) {
				a.Action = &auditv1.AuditLog_RulePositionChanged{
					RulePositionChanged: &auditv1.RulePositionChanged{
						EnvironmentId: envID.String(), EnvironmentName: "prod",
						FlagId: flagID.String(), FlagKey: "checkout",
						RuleId: ruleID.String(), OldPosition: 0, NewPosition: 3,
					},
				}
			}),
		},
	}

	for name, test := range tests {
		t.Run(name, func(t *testing.T) {
			got, err := AuditLogToProto(test.in(base))
			if err != nil {
				t.Fatalf("AuditLogToProto(): %v", err)
			}
			if diff := cmp.Diff(test.want, got, protocmp.Transform()); diff != "" {
				t.Errorf("AuditLogToProto() mismatch (-want +got):\n%s", diff)
			}
		})
	}
}

// Corrupt or unrecognized audit rows return an error instead of panicking.
func TestAuditLogToProtoErrors(t *testing.T) {
	envID, flagID, ruleID := uuid.New(), uuid.New(), uuid.New()
	badJSON := json.RawMessage(`not json`)

	base := database.AuditLog{
		ID:        uuid.New(),
		ActorType: "user",
		ActorID:   uuid.New(),
		RequestID: uuid.NewV7(),
		CreatedAt: time.Date(2026, 4, 1, 0, 0, 0, 0, time.UTC),
	}

	tests := map[string]func(database.AuditLog) database.AuditLog{
		"unknown actor type": func(a database.AuditLog) database.AuditLog {
			a.ActorType = "bot"
			a.Action = "flag-created"
			a.FlagID = &flagID
			return a
		},
		"unknown action": func(a database.AuditLog) database.AuditLog {
			a.Action = "flag-exploded"
			return a
		},
		"missing environment_id": func(a database.AuditLog) database.AuditLog {
			a.Action = "environment-created"
			return a
		},
		"missing flag_id": func(a database.AuditLog) database.AuditLog {
			a.Action = "flag-created"
			return a
		},
		"missing rule_id": func(a database.AuditLog) database.AuditLog {
			a.Action = "rule-position-changed"
			a.EnvironmentID = &envID
			a.FlagID = &flagID
			return a
		},
		"missing rule_new_clauses": func(a database.AuditLog) database.AuditLog {
			a.Action = "rule-created"
			a.EnvironmentID = &envID
			a.FlagID = &flagID
			a.RuleID = &ruleID
			return a
		},
		"corrupt rule_old_clauses": func(a database.AuditLog) database.AuditLog {
			a.Action = "rule-deleted"
			a.EnvironmentID = &envID
			a.FlagID = &flagID
			a.RuleID = &ruleID
			a.RuleOldClauses = &badJSON
			return a
		},
	}

	for name, mutate := range tests {
		t.Run(name, func(t *testing.T) {
			got, err := AuditLogToProto(mutate(base))
			if err == nil {
				t.Fatalf("AuditLogToProto() = %v, want error", got)
			}
			if got != nil {
				t.Errorf("AuditLogToProto() = %v on error, want nil", got)
			}
		})
	}
}

// List pages through the audit log newest first, leaving NextPageToken unset
// on the last page, and forwards every filter to the store.
func TestList(t *testing.T) {
	db := testutil.OpenDB(t)
	dbURL := os.Getenv("TEST_DB_URL")
	st, err := store.New(dbURL)
	if err != nil {
		t.Fatalf("store.New(): %v", err)
	}
	client := newClient(t, dbURL)
	ctx := context.Background()

	t.Run("empty log returns no entries and no next page token", func(t *testing.T) {
		testutil.ResetDB(t, db)
		res, err := client.List(ctx, &auditv1.ListRequest{})
		if err != nil {
			t.Fatalf("List(): %v", err)
		}
		if len(res.Logs) != 0 {
			t.Fatalf("List() returned %d logs, want 0", len(res.Logs))
		}
		if res.NextPageToken != nil {
			t.Fatalf("List() NextPageToken = %q, want nil", *res.NextPageToken)
		}
	})

	t.Run("paging through multiple pages terminates with nil next page token", func(t *testing.T) {
		testutil.ResetDB(t, db)
		actor := &store.Actor{Type: "user", ID: uuid.New()}
		total := store.MaxAuditLogsPerPage + 3
		for i := range total {
			if _, err := st.CreateFlag(ctx, fmt.Sprintf("flag-%03d", i), uuid.NewV7(), actor); err != nil {
				t.Fatalf("CreateFlag(%d): %v", i, err)
			}
		}

		var got []string
		var token *string
		for pages := 1; ; pages++ {
			if pages > 3 {
				t.Fatalf("still paging after %d pages, want 2", pages-1)
			}
			res, err := client.List(ctx, &auditv1.ListRequest{PageToken: token})
			if err != nil {
				t.Fatalf("List() page %d: %v", pages, err)
			}
			for _, l := range res.Logs {
				got = append(got, l.Id)
			}
			if res.NextPageToken == nil {
				break
			}
			token = res.NextPageToken
		}
		if len(got) != total {
			t.Fatalf("listed %d entries across pages, want %d", len(got), total)
		}
	})

	t.Run("filters narrow the response", func(t *testing.T) {
		testutil.ResetDB(t, db)
		actorA := &store.Actor{Type: "user", ID: uuid.New()}
		actorB := &store.Actor{Type: "user", ID: uuid.New()}

		envA, err := st.CreateEnv(ctx, "prod", uuid.NewV7(), actorA)
		if err != nil {
			t.Fatalf("CreateEnv(prod): %v", err)
		}
		flagA, err := st.CreateFlag(ctx, "checkout", uuid.NewV7(), actorA)
		if err != nil {
			t.Fatalf("CreateFlag(checkout): %v", err)
		}
		split := time.Now().UTC()
		time.Sleep(5 * time.Millisecond)
		if _, err := st.CreateEnv(ctx, "staging", uuid.NewV7(), actorB); err != nil {
			t.Fatalf("CreateEnv(staging): %v", err)
		}
		if _, err := st.CreateFlag(ctx, "search", uuid.NewV7(), actorB); err != nil {
			t.Fatalf("CreateFlag(search): %v", err)
		}

		tests := map[string]struct {
			req      *auditv1.ListRequest
			wantMin  int
			checkLog func(*testing.T, *auditv1.AuditLog)
		}{
			"actor id": {
				req:     &auditv1.ListRequest{ActorId: strPtr(actorA.ID.String())},
				wantMin: 1,
				checkLog: func(t *testing.T, l *auditv1.AuditLog) {
					if l.ActorId != actorA.ID.String() {
						t.Errorf("got actor %s, want %s", l.ActorId, actorA.ID)
					}
				},
			},
			"environment id": {
				req:     &auditv1.ListRequest{EnvironmentId: strPtr(envA.ID.String())},
				wantMin: 1,
				checkLog: func(t *testing.T, l *auditv1.AuditLog) {
					if ec := l.GetEnvironmentCreated(); ec != nil && ec.EnvironmentId != envA.ID.String() {
						t.Errorf("got env %s, want %s", ec.EnvironmentId, envA.ID)
					}
				},
			},
			"environment name": {
				req:     &auditv1.ListRequest{EnvironmentName: strPtr("PROD")},
				wantMin: 1,
			},
			"flag id": {
				req:     &auditv1.ListRequest{FlagId: strPtr(flagA.ID.String())},
				wantMin: 1,
			},
			"flag key": {
				req:     &auditv1.ListRequest{FlagKey: strPtr("CHECK")},
				wantMin: 1,
			},
			"from": {
				req:     &auditv1.ListRequest{From: timestamppb.New(split)},
				wantMin: 1,
				checkLog: func(t *testing.T, l *auditv1.AuditLog) {
					if l.CreatedAt.AsTime().Before(split) {
						t.Errorf("got created_at %v before %v", l.CreatedAt.AsTime(), split)
					}
				},
			},
			"to": {
				req:     &auditv1.ListRequest{To: timestamppb.New(split)},
				wantMin: 1,
				checkLog: func(t *testing.T, l *auditv1.AuditLog) {
					if !l.CreatedAt.AsTime().Before(split) {
						t.Errorf("got created_at %v not before %v", l.CreatedAt.AsTime(), split)
					}
				},
			},
		}

		for name, test := range tests {
			t.Run(name, func(t *testing.T) {
				res, err := client.List(ctx, test.req)
				if err != nil {
					t.Fatalf("List(): %v", err)
				}
				if len(res.Logs) < test.wantMin {
					t.Fatalf("List() returned %d logs, want at least %d", len(res.Logs), test.wantMin)
				}
				if res.NextPageToken != nil {
					t.Errorf("List() NextPageToken = %q, want nil", *res.NextPageToken)
				}
				if test.checkLog != nil {
					for _, l := range res.Logs {
						test.checkLog(t, l)
					}
				}
			})
		}
	})
}

// Invalid requests—bad page tokens, inverted time ranges, and malformed UUIDs—
// are rejected with InvalidArgument, even without the validation interceptor.
func TestListValidation(t *testing.T) {
	db := testutil.OpenDB(t)
	dbURL := os.Getenv("TEST_DB_URL")
	testutil.ResetDB(t, db)
	ctx := context.Background()

	client := newClient(t, dbURL)
	t1 := time.Date(2026, 4, 1, 10, 0, 0, 0, time.UTC)
	t2 := time.Date(2026, 4, 1, 11, 0, 0, 0, time.UTC)

	t.Run("with validation interceptor", func(t *testing.T) {
		tests := map[string]*auditv1.ListRequest{
			"invalid page token": {PageToken: strPtr("not-valid-base64!!!")},
			"empty page token":   {PageToken: strPtr("")},
			"from equals to":     {From: timestamppb.New(t1), To: timestamppb.New(t1)},
			"from after to":      {From: timestamppb.New(t2), To: timestamppb.New(t1)},
			"bad actor id":       {ActorId: strPtr("not-a-uuid")},
			"bad environment id": {EnvironmentId: strPtr("not-a-uuid")},
			"bad flag id":        {FlagId: strPtr("not-a-uuid")},
		}
		for name, req := range tests {
			t.Run(name, func(t *testing.T) {
				_, err := client.List(ctx, req)
				wantConnectCode(t, err, connect.CodeInvalidArgument)
			})
		}
	})

	// Without the validation interceptor, the handler itself still parses UUIDs
	// safely instead of panicking.
	t.Run("without validation interceptor", func(t *testing.T) {
		rawClient := newClientWith(t, dbURL)
		tests := map[string]*auditv1.ListRequest{
			"bad actor id":       {ActorId: strPtr("not-a-uuid")},
			"bad environment id": {EnvironmentId: strPtr("not-a-uuid")},
			"bad flag id":        {FlagId: strPtr("not-a-uuid")},
		}
		for name, req := range tests {
			t.Run(name, func(t *testing.T) {
				_, err := rawClient.List(ctx, req)
				wantConnectCode(t, err, connect.CodeInvalidArgument)
			})
		}
	})
}
