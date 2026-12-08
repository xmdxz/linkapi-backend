//go:build integration

package repository

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

func TestCanvasImageResultsPostgresLifecycle(t *testing.T) {
	store := NewCanvasImageResults(integrationDB)
	ctx := t.Context()
	id := uuid.NewString()
	result := json.RawMessage(`{"data":[{"b64_json":"AA=="}]}`)
	task := &service.ImageTaskRecord{ID: id, UserID: 7, APIKeyID: 9, CanvasGroup: 5, Fingerprint: "fixture", Status: service.ImageTaskStatusProcessing, CreatedAt: time.Now().Unix(), ExpiresAt: time.Now().Add(10 * time.Minute).Unix()}
	created, inserted, err := store.Create(ctx, task, time.Now().Add(30*time.Minute))
	require.NoError(t, err)
	require.True(t, inserted)
	require.Equal(t, id, created.ID)
	created, inserted, err = store.Create(ctx, task, time.Now().Add(30*time.Minute))
	require.NoError(t, err)
	require.False(t, inserted)
	require.Equal(t, id, created.ID)
	state, err := store.State(ctx, id)
	require.NoError(t, err)
	require.Equal(t, service.ImageTaskStatusProcessing, state.Status)
	task.Status, task.HTTPStatus = service.ImageTaskStatusCompleted, 200
	require.NoError(t, store.Finish(ctx, task, result))
	got, err := store.Result(ctx, id)
	require.NoError(t, err)
	require.Equal(t, result, got)
	require.NoError(t, store.Ack(ctx, id))
	_, err = store.Result(ctx, id)
	require.ErrorIs(t, err, service.ErrCanvasImageResultExpired)
	require.NoError(t, store.Ack(ctx, id))
	require.NoError(t, store.CleanupExpired(ctx))
}
