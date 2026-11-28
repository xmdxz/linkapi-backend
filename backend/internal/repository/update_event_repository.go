package repository

import (
	"context"
	"database/sql"
	"encoding/json"

	"github.com/Wei-Shaw/sub2api/internal/composeupdate"
	"github.com/Wei-Shaw/sub2api/internal/service"
)

type updateEventRepository struct {
	db *sql.DB
}

func NewUpdateEventRepository(db *sql.DB) service.UpdateEventRepository {
	return &updateEventRepository{db: db}
}

func (r *updateEventRepository) SaveUpdateEvents(ctx context.Context, events []composeupdate.Event) error {
	if len(events) == 0 {
		return nil
	}
	payload, err := json.Marshal(events)
	if err != nil {
		return err
	}
	_, err = r.db.ExecContext(ctx, `
INSERT INTO management_update_events (id, source, version, operation_id, stage, status, message, url, occurred_at)
SELECT id, source, version, operation_id, stage, status, message, COALESCE(url, ''), occurred_at
FROM jsonb_to_recordset($1::jsonb) AS event(
    id text, source text, version text, operation_id text, stage text, status text,
    message text, url text, occurred_at timestamptz
)
ORDER BY id
ON CONFLICT (id) DO NOTHING`, string(payload))
	return err
}

func (r *updateEventRepository) ListUpdateEvents(ctx context.Context, limit int) ([]composeupdate.Event, error) {
	rows, err := r.db.QueryContext(ctx, `
SELECT id, source, version, operation_id, stage, status, message, url, occurred_at
FROM management_update_events ORDER BY occurred_at DESC, id DESC LIMIT $1`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	events := make([]composeupdate.Event, 0)
	for rows.Next() {
		var event composeupdate.Event
		if err := rows.Scan(&event.ID, &event.Source, &event.Version, &event.OperationID,
			&event.Stage, &event.Status, &event.Message, &event.URL, &event.OccurredAt); err != nil {
			return nil, err
		}
		events = append(events, event)
	}
	return events, rows.Err()
}

func (r *updateEventRepository) ListUpdateAttempts(ctx context.Context, query service.UpdateAttemptQuery) ([]service.UpdateAttempt, error) {
	var afterAt any
	var afterSource, afterVersion, afterOperation string
	if query.After != nil {
		afterAt, afterSource, afterVersion, afterOperation = query.After.At, query.After.Source, query.After.Version, query.After.OperationID
	}
	rows, err := r.db.QueryContext(ctx, `
WITH attempts AS (
    SELECT source, ltrim_version AS version, operation_id, max(occurred_at) AS occurred_at,
        CASE
            WHEN bool_or(status = 'failed') THEN 'failed'
            WHEN bool_or(status = 'succeeded' AND (
                (source = 'release' AND stage IN ('workflow', 'branch_ci')) OR
                (source = 'install' AND stage IN ('discovery', 'health')) OR
                (source = 'upstream' AND stage IN ('merge_preflight', 'upstream_sync'))
            )) THEN CASE WHEN bool_or(status = 'warning') THEN 'warning' ELSE 'succeeded' END
            WHEN bool_or(source = 'release' AND stage = 'branch_ci' AND status = 'warning') THEN 'warning'
            WHEN bool_or(status = 'running' OR (source = 'install' AND stage <> 'discovery' AND status = 'succeeded')) THEN 'running'
            WHEN bool_or(status = 'warning') THEN 'warning'
            WHEN bool_or(status = 'queued') THEN 'queued'
            ELSE 'skipped'
        END AS outcome
    FROM (
        SELECT *, regexp_replace(version, '^v', '') AS ltrim_version
        FROM management_update_events
        WHERE operation_id <> '' AND ($1 = '' OR version IN ($1, 'v' || $1))
            AND (($2 = 'branch' AND source = 'release' AND version = '') OR ($2 = 'versions' AND (version <> '' OR source = 'upstream')))
    ) scoped
    GROUP BY source, ltrim_version, operation_id
), page AS (
    SELECT * FROM attempts
    WHERE ($3 = '' OR outcome = $3)
        AND ($4::timestamptz IS NULL OR occurred_at >= $4)
        AND ($5::timestamptz IS NULL OR occurred_at < $5)
        AND ($6::timestamptz IS NULL OR (occurred_at, source, version, operation_id) < ($6, $7, $8, $9))
    ORDER BY occurred_at DESC, source DESC, version DESC, operation_id DESC
    LIMIT $10
)
SELECT page.source, page.version, page.operation_id, page.occurred_at, page.outcome, detail.events
FROM page
CROSS JOIN LATERAL (
    SELECT json_agg(event ORDER BY occurred_at, id) AS events
    FROM management_update_events event
    WHERE event.source = page.source AND event.operation_id = page.operation_id
        AND event.version IN (page.version, 'v' || page.version)
) detail
ORDER BY page.occurred_at DESC, page.source DESC, page.version DESC, page.operation_id DESC`,
		query.Version, query.Scope, query.Outcome, query.From, query.To, afterAt, afterSource, afterVersion, afterOperation, query.Limit+1)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	attempts := make([]service.UpdateAttempt, 0)
	for rows.Next() {
		var attempt service.UpdateAttempt
		var detail []byte
		if err := rows.Scan(&attempt.Source, &attempt.Version, &attempt.OperationID, &attempt.OccurredAt, &attempt.Outcome, &detail); err != nil {
			return nil, err
		}
		if err := json.Unmarshal(detail, &attempt.Events); err != nil {
			return nil, err
		}
		attempt.OccurredAt = attempt.OccurredAt.UTC()
		for index := range attempt.Events {
			attempt.Events[index].OccurredAt = attempt.Events[index].OccurredAt.UTC()
		}
		attempts = append(attempts, attempt)
	}
	return attempts, rows.Err()
}
