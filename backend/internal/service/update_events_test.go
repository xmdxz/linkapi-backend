package service

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/Wei-Shaw/sub2api/internal/composeupdate"
	"github.com/stretchr/testify/require"
)

func TestSafeUpdateEventRetainsDiagnosticAndActionsLink(t *testing.T) {
	event := composeupdate.Event{
		ID: "actions:12:3:warning", Source: "release", OperationID: "actions:12:3", Stage: "branch_ci",
		Status: "warning", Message: "Build\n\x00\u202efailed " + strings.Repeat("检", 300),
		URL: "https://github.com/owner/repo/actions/runs/12/attempts/3", OccurredAt: time.Now(),
	}
	safe, ok := safeUpdateEvent(event)
	require.True(t, ok)
	require.Empty(t, safe.Version)
	require.Equal(t, event.URL, safe.URL)
	require.Contains(t, safe.Message, "Build   failed")
	require.NotContains(t, safe.Message, "\x00")
	require.NotContains(t, safe.Message, "\u202e")
	require.Equal(t, 255, utf8.RuneCountInString(safe.Message))

	for _, bad := range []string{"javascript:alert(1)", event.URL + "?token=secret", "https://github.com.evil.test/owner/repo/actions/runs/12"} {
		event.URL = bad
		safe, ok = safeUpdateEvent(event)
		require.True(t, ok)
		require.Empty(t, safe.URL)
	}
}

type updateEventRepositoryStub struct {
	record composeupdate.Event
}

func (*updateEventRepositoryStub) SaveUpdateEvents(context.Context, []composeupdate.Event) error {
	return nil
}

func (r *updateEventRepositoryStub) ListUpdateEvents(context.Context, int) ([]composeupdate.Event, error) {
	return []composeupdate.Event{r.record}, nil
}

func (*updateEventRepositoryStub) ListUpdateAttempts(context.Context, UpdateAttemptQuery) ([]UpdateAttempt, error) {
	return []UpdateAttempt{}, nil
}

func TestListUpdateEventsReturnsSavedHistoryOnHostFailure(t *testing.T) {
	updater := NewUpdateService(nil, nil, "0.2.26", "release")
	updater.configureCustomUpdate(filepath.Join(t.TempDir(), "missing.sock"))
	updater.updateEvents = &updateEventRepositoryStub{record: composeupdate.Event{ID: "saved"}}
	history, err := updater.ListUpdateEvents(context.Background())
	require.NoError(t, err)
	require.True(t, history.SyncFailed)
	require.Len(t, history.Events, 1)
	require.Equal(t, "saved", history.Events[0].ID)
}
