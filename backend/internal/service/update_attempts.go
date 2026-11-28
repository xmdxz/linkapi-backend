package service

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"strings"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/composeupdate"
	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
)

type UpdateAttempt struct {
	Source      string                `json:"source"`
	Version     string                `json:"version"`
	OperationID string                `json:"operation_id"`
	Outcome     string                `json:"outcome"`
	OccurredAt  time.Time             `json:"occurred_at"`
	Events      []composeupdate.Event `json:"events"`
}

type UpdateAttemptQuery struct {
	Version, Scope, Outcome string
	From, To                *time.Time
	Limit                   int
	Cursor                  string
	After                   *UpdateAttemptCursor
}

type UpdateAttemptCursor struct {
	At                           time.Time
	Source, Version, OperationID string
}

type UpdateAttemptHistory struct {
	Attempts   []UpdateAttempt `json:"attempts"`
	NextCursor string          `json:"next_cursor,omitempty"`
	SyncFailed bool            `json:"sync_failed"`
}

var ErrUpdateAttemptQuery = infraerrors.BadRequest("INVALID_UPDATE_HISTORY_QUERY", "Invalid update history filters or cursor.")

func (q *UpdateAttemptQuery) normalize() error {
	version := strings.TrimSpace(q.Version)
	q.Version = strings.TrimPrefix(version, "v")
	if q.Scope == "" {
		q.Scope = "versions"
	}
	if q.Limit == 0 {
		q.Limit = 12
	}
	if (q.Scope != "versions" && q.Scope != "branch") || (q.Scope == "branch" && q.Version != "") || (version != "" && q.Version == "") ||
		(q.Version != "" && (len(q.Version) > 128 || !updateEventKey.MatchString(q.Version))) ||
		q.Limit < 1 || q.Limit > 30 || (q.From != nil && q.To != nil && !q.From.Before(*q.To)) {
		return ErrUpdateAttemptQuery
	}
	switch q.Outcome {
	case "", "queued", "running", "succeeded", "failed", "warning", "skipped":
	default:
		return ErrUpdateAttemptQuery
	}
	if q.Cursor != "" {
		if len(q.Cursor) > 1024 {
			return ErrUpdateAttemptQuery
		}
		data, err := base64.RawURLEncoding.DecodeString(q.Cursor)
		var cursor UpdateAttemptCursor
		if err != nil || json.Unmarshal(data, &cursor) != nil || cursor.At.IsZero() ||
			(cursor.Source != "release" && cursor.Source != "install" && cursor.Source != "upstream") ||
			len(cursor.Version) > 128 || len(cursor.OperationID) > 255 || !updateEventKey.MatchString(cursor.OperationID) {
			return ErrUpdateAttemptQuery
		}
		q.After = &cursor
	}
	return nil
}

func (s *UpdateService) ListUpdateAttempts(ctx context.Context, query UpdateAttemptQuery) (UpdateAttemptHistory, error) {
	if err := query.normalize(); err != nil {
		return UpdateAttemptHistory{}, err
	}
	history := UpdateAttemptHistory{Attempts: []UpdateAttempt{}}
	if s.updateEvents == nil {
		return history, nil
	}
	history.SyncFailed = s.syncUpdateEvents(ctx) != nil
	attempts, err := s.updateEvents.ListUpdateAttempts(ctx, query)
	if err != nil {
		return UpdateAttemptHistory{}, errUpdateEventsDB
	}
	if len(attempts) == 0 {
		return history, nil
	}
	if len(attempts) > query.Limit {
		attempts = attempts[:query.Limit]
		last := attempts[len(attempts)-1]
		cursor, err := json.Marshal(UpdateAttemptCursor{At: last.OccurredAt, Source: last.Source, Version: last.Version, OperationID: last.OperationID})
		if err != nil {
			return UpdateAttemptHistory{}, errUpdateEventsDB
		}
		history.NextCursor = base64.RawURLEncoding.EncodeToString(cursor)
	}
	history.Attempts = attempts
	return history, nil
}
