package service

import (
	"context"
	"regexp"
	"strings"
	"time"
	"unicode"

	"github.com/Wei-Shaw/sub2api/internal/composeupdate"
	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
)

const updateEventLimit = 100

var (
	updateEventKey    = regexp.MustCompile(`^[A-Za-z0-9._:+/-]+$`)
	updateEventAction = regexp.MustCompile(`^https://github\.com/[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+/actions/runs/[0-9]+(?:/attempts/[0-9]+)?$`)
	errUpdateEventsDB = infraerrors.ServiceUnavailable("UPDATE_EVENTS_UNAVAILABLE", "Update history is temporarily unavailable.")
)

type UpdateEventRepository interface {
	SaveUpdateEvents(context.Context, []composeupdate.Event) error
	ListUpdateEvents(context.Context, int) ([]composeupdate.Event, error)
	ListUpdateAttempts(context.Context, UpdateAttemptQuery) ([]UpdateAttempt, error)
}

type UpdateEventHistory struct {
	Events     []composeupdate.Event `json:"events"`
	SyncFailed bool                  `json:"sync_failed"`
}

func safeUpdateEvent(event composeupdate.Event) (composeupdate.Event, bool) {
	switch event.Source {
	case "release", "install", "upstream":
	default:
		return composeupdate.Event{}, false
	}
	switch event.Status {
	case "queued", "running", "succeeded", "failed", "warning", "skipped":
	default:
		return composeupdate.Event{}, false
	}
	validKey := func(value string, max int) bool { return len(value) <= max && updateEventKey.MatchString(value) }
	if !validKey(event.Stage, 64) || event.OccurredAt.IsZero() {
		return composeupdate.Event{}, false
	}
	if !validKey(event.ID, 255) {
		event.ID = ""
	}
	if !validKey(event.Version, 128) {
		event.Version = ""
	}
	if !validKey(event.OperationID, 255) {
		event.OperationID = ""
	}
	if len(event.URL) > 512 || !updateEventAction.MatchString(event.URL) {
		event.URL = ""
	}
	var summary strings.Builder
	var length int
	for _, char := range event.Message {
		if unicode.IsControl(char) || unicode.Is(unicode.Cf, char) || unicode.Is(unicode.Zl, char) || unicode.Is(unicode.Zp, char) {
			char = ' '
		}
		summary.WriteRune(char)
		length++
		if length == 255 {
			break
		}
	}
	event.Message = strings.TrimSpace(summary.String())
	event.OccurredAt = event.OccurredAt.UTC()
	return event, true
}

func (s *UpdateService) syncUpdateEvents(ctx context.Context) error {
	if s.composeUpdater == nil || s.updateEvents == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, 6*time.Second)
	defer cancel()
	fromHost, err := s.composeUpdater.Events(ctx)
	if err != nil {
		return err
	}
	events := make([]composeupdate.Event, 0, len(fromHost))
	for _, event := range fromHost {
		if safe, ok := safeUpdateEvent(event); ok && safe.ID != "" {
			events = append(events, safe)
		}
	}
	return s.updateEvents.SaveUpdateEvents(ctx, events)
}

func (s *UpdateService) ListUpdateEvents(ctx context.Context) (UpdateEventHistory, error) {
	history := UpdateEventHistory{Events: []composeupdate.Event{}}
	if s.updateEvents == nil {
		return history, nil
	}
	history.SyncFailed = s.syncUpdateEvents(ctx) != nil
	events, err := s.updateEvents.ListUpdateEvents(ctx, updateEventLimit)
	if err != nil {
		return UpdateEventHistory{}, errUpdateEventsDB
	}
	history.Events = events
	return history, nil
}

func (s *UpdateService) startUpdateEventSync() {
	if s.composeUpdater == nil || s.updateEvents == nil {
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	s.stopUpdateEventSync = cancel
	s.updateEventSyncDone = make(chan struct{})
	go func() {
		defer close(s.updateEventSyncDone)
		ticker := time.NewTicker(time.Minute)
		defer ticker.Stop()
		for {
			_ = s.syncUpdateEvents(ctx)
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
		}
	}()
}

func (s *UpdateService) StopUpdateEventSync() {
	if s != nil && s.stopUpdateEventSync != nil {
		s.stopUpdateEventSync()
		<-s.updateEventSyncDone
	}
}
