package store

import (
	"context"
	"database/sql"
	"strings"
	"time"
	"uuid"

	"github.com/nazifbara/feature-flag-platform/api/internal/apperr"
	"github.com/nazifbara/feature-flag-platform/api/internal/database"
)

// AuditLogsCursor is where a page of the audit log ends: the next page starts
// with the entry listed after it. Both fields must be set; a nil or incomplete
// cursor starts at the newest entry.
type AuditLogsCursor struct {
	AfterCreatedAt time.Time `json:"after_created_at"`
	AfterID        uuid.UUID `json:"after_id"`
}

// ListAuditLogsFilter narrows which entries ListAuditLogs returns. A nil
// field—or a blank EnvironmentName or FlagKey—leaves that filter out.
// EnvironmentName and FlagKey match substrings case-insensitively; From is
// inclusive and To is exclusive.
type ListAuditLogsFilter struct {
	ActorID         *uuid.UUID
	EnvironmentID   *uuid.UUID
	EnvironmentName *string
	FlagID          *uuid.UUID
	FlagKey         *string
	From            *time.Time
	To              *time.Time
}

// MaxAuditLogsPerPage is how many entries a page of the audit log holds at most.
const MaxAuditLogsPerPage = 50

// normalizeFilter trims and lowercases pattern and escapes PostgreSQL LIKE
// metacharacters (\, %, _) so the result can be wrapped in wildcards safely.
func normalizeFilter(pattern string) string {
	pattern = strings.TrimSpace(pattern)
	pattern = strings.ToLower(pattern)
	r := strings.NewReplacer("\\", "\\\\", "%", "\\%", "_", "\\_")
	return r.Replace(pattern)
}

// ListAuditLogs gives a page of the audit log entries filter keeps, newest
// first, starting after cursor, or at the newest for a nil or incomplete
// cursor, and the cursor for the next page, or nil when this page is the last.
func (s *Store) ListAuditLogs(ctx context.Context, cursor *AuditLogsCursor, filter ListAuditLogsFilter) ([]database.AuditLog, *AuditLogsCursor, error) {
	params := database.ListAuditLogsParams{
		Limit:         MaxAuditLogsPerPage + 1,
		ActorID:       filter.ActorID,
		EnvironmentID: filter.EnvironmentID,
		FlagID:        filter.FlagID,
	}
	if cursor != nil && cursor.AfterID != uuid.Nil() && !cursor.AfterCreatedAt.IsZero() {
		params.AfterCreatedAt = sql.NullTime{
			Valid: true,
			Time:  cursor.AfterCreatedAt,
		}
		params.AfterID = &cursor.AfterID
	}

	if filter.EnvironmentName != nil {
		f := normalizeFilter(*filter.EnvironmentName)
		params.EnvironmentName = sql.NullString{
			Valid:  f != "",
			String: "%" + f + "%",
		}
	}
	if filter.FlagKey != nil {
		f := normalizeFilter(*filter.FlagKey)
		params.FlagKey = sql.NullString{
			Valid:  f != "",
			String: "%" + f + "%",
		}
	}
	if filter.From != nil {
		params.From = sql.NullTime{
			Valid: true,
			Time:  *filter.From,
		}
	}
	if filter.To != nil {
		params.To = sql.NullTime{
			Valid: true,
			Time:  *filter.To,
		}
	}

	logs, err := s.Queries.ListAuditLogs(ctx, params)
	if err != nil {
		return nil, nil, apperr.FromDB(err, "can't list the logs")
	}
	var next *AuditLogsCursor
	if len(logs) > MaxAuditLogsPerPage {
		lastLog := logs[len(logs)-2]
		next = &AuditLogsCursor{
			AfterCreatedAt: lastLog.CreatedAt,
			AfterID:        lastLog.ID,
		}
		logs = logs[:len(logs)-1]
	}
	return logs, next, nil
}
