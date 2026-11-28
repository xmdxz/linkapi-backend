package repository

import (
	"context"
	"database/sql"
	"os"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/composeupdate"
	"github.com/Wei-Shaw/sub2api/internal/service"
	_ "github.com/lib/pq"
	"github.com/stretchr/testify/require"
)

func TestUpdateEventRepositoryPostgres(t *testing.T) {
	if os.Getenv("SUB2API_TEST_UPDATE_EVENTS_POSTGRES") != "1" {
		t.Skip("Requires a fresh disposable PostgreSQL database configured via PG* environment variables")
	}
	db, err := sql.Open("postgres", "")
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	var fresh bool
	if err := db.QueryRowContext(ctx, `SELECT to_regclass('schema_migrations') IS NULL`).Scan(&fresh); err != nil {
		t.Fatal("Could not check the disposable PostgreSQL database")
	}
	require.True(t, fresh, "use a fresh database")
	require.NoError(t, ApplyMigrations(ctx, db))
	require.NoError(t, ApplyMigrations(ctx, db))

	repo := NewUpdateEventRepository(db)
	start := time.Date(2026, time.November, 28, 0, 0, 0, 0, time.UTC)
	older := composeupdate.Event{ID: "install:1:pull:running", Source: "install", Version: "0.2.26-c.1.0",
		OperationID: "1", Stage: "pull", Status: "running", Message: "Pulling the approved image", OccurredAt: start}
	newer := composeupdate.Event{ID: "actions:2:1:warning", Source: "release", OperationID: "actions:2:1",
		Stage: "branch_ci", Status: "warning", Message: "An advisory check found an issue", OccurredAt: start.Add(time.Minute),
		URL: "https://github.com/owner/repo/actions/runs/2/attempts/1"}
	require.NoError(t, repo.SaveUpdateEvents(ctx, []composeupdate.Event{older, newer, older}))
	duplicate := older
	duplicate.Message = "Do not overwrite the first observation"
	require.NoError(t, repo.SaveUpdateEvents(ctx, []composeupdate.Event{duplicate, newer}))
	loaded, err := repo.ListUpdateEvents(ctx, 100)
	require.NoError(t, err)
	require.Len(t, loaded, 2)
	require.Equal(t, []string{newer.ID, older.ID}, []string{loaded[0].ID, loaded[1].ID})
	require.Equal(t, newer.URL, loaded[0].URL)
	require.Empty(t, loaded[0].Version)
	require.Empty(t, loaded[1].URL)
	require.Equal(t, older.Message, loaded[1].Message)
	require.True(t, newer.OccurredAt.Equal(loaded[0].OccurredAt))
	limited, err := repo.ListUpdateEvents(ctx, 1)
	require.NoError(t, err)
	require.Equal(t, loaded[:1], limited)

	installFailure := older
	installFailure.ID, installFailure.Stage, installFailure.Status = "install:1:health:failed", "health", "failed"
	installFailure.OccurredAt = start.Add(time.Hour)
	rollback := installFailure
	rollback.ID, rollback.Stage, rollback.Status = "install:1:rollback:succeeded", "rollback", "succeeded"
	rollback.OccurredAt = start.Add(2 * time.Hour)
	retry := rollback
	retry.ID, retry.OperationID, retry.Version, retry.Stage = "install:2:health:succeeded", "2", "v0.2.26-c.1.0", "health"
	unrelated := retry
	unrelated.ID, unrelated.OperationID, unrelated.Version = "install:3:health:succeeded", "3", "0.2.27-c.1.0"
	unrelated.OccurredAt = start.Add(3 * time.Hour)
	require.NoError(t, repo.SaveUpdateEvents(ctx, []composeupdate.Event{installFailure, rollback, retry, unrelated}))
	query := service.UpdateAttemptQuery{Scope: "versions", Version: "0.2.26-c.1.0", Limit: 1}
	attempts, err := repo.ListUpdateAttempts(ctx, query)
	require.NoError(t, err)
	require.Len(t, attempts, 2)
	require.Equal(t, "2", attempts[0].OperationID)
	require.Equal(t, "0.2.26-c.1.0", attempts[0].Version)
	require.Equal(t, "succeeded", attempts[0].Outcome)
	first := attempts[0]
	query.After = &service.UpdateAttemptCursor{At: first.OccurredAt, Source: first.Source, Version: first.Version, OperationID: first.OperationID}
	filteredFrom := start.Add(time.Hour)
	query.From, query.Outcome = &filteredFrom, "failed"
	attempts, err = repo.ListUpdateAttempts(ctx, query)
	require.NoError(t, err)
	require.Len(t, attempts, 1)
	require.Equal(t, "failed", attempts[0].Outcome)
	require.Equal(t, []composeupdate.Event{older, installFailure, rollback}, attempts[0].Events)
	branch, err := repo.ListUpdateAttempts(ctx, service.UpdateAttemptQuery{Scope: "branch", Limit: 12})
	require.NoError(t, err)
	require.Len(t, branch, 1)
	require.Equal(t, "warning", branch[0].Outcome)
	upstreamFailure := composeupdate.Event{ID: "actions:4:1:failed", Source: "upstream", OperationID: "actions:4:1",
		Stage: "upstream_sync", Status: "failed", Message: "Upstream sync failed", OccurredAt: start.Add(4 * time.Hour)}
	require.NoError(t, repo.SaveUpdateEvents(ctx, []composeupdate.Event{upstreamFailure}))
	attempts, err = repo.ListUpdateAttempts(ctx, service.UpdateAttemptQuery{Scope: "versions", Outcome: "failed", Limit: 12})
	require.NoError(t, err)
	require.Len(t, attempts, 2)
	require.Equal(t, []composeupdate.Event{upstreamFailure}, attempts[0].Events)
	require.Empty(t, attempts[0].Version)
}
