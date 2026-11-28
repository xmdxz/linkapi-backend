package composeupdate

import (
	"cmp"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"time"
)

type Event struct {
	ID          string    `json:"id"`
	Source      string    `json:"source"`
	Version     string    `json:"version"`
	OperationID string    `json:"operation_id"`
	Stage       string    `json:"stage"`
	Status      string    `json:"status"`
	Message     string    `json:"message"`
	URL         string    `json:"url,omitempty"`
	OccurredAt  time.Time `json:"occurred_at"`
}

const eventLimit = 80

func (a *Agent) eventPath() string { return filepath.Join(a.cfg.StateDir, "events.json") }

func (a *Agent) listEvents(w http.ResponseWriter, _ *http.Request) {
	a.recordUpstream()
	a.eventsMu.Lock()
	defer a.eventsMu.Unlock()
	writeJSON(w, http.StatusOK, a.events)
}

func (a *Agent) recordEvents(incoming ...Event) {
	if len(incoming) == 0 {
		return
	}
	a.eventsMu.Lock()
	defer a.eventsMu.Unlock()
	byID := make(map[string]Event, len(a.events)+len(incoming))
	for _, event := range a.events {
		byID[event.ID] = event
	}
	for _, event := range incoming {
		if _, exists := byID[event.ID]; !exists {
			byID[event.ID] = event
		}
	}
	if len(byID) == len(a.events) {
		return
	}
	next := make([]Event, 0, len(byID))
	for _, event := range byID {
		next = append(next, event)
	}
	slices.SortFunc(next, func(left, right Event) int {
		if order := right.OccurredAt.Compare(left.OccurredAt); order != 0 {
			return order
		}
		return cmp.Compare(left.ID, right.ID)
	})
	installCount, advisoryCount, upstreamSyncCount := 0, 0, 0
	next = slices.DeleteFunc(next, func(event Event) bool {
		switch {
		case event.Source == "install":
			installCount++
			return installCount > 24
		case event.Source == "upstream" && event.Version == "" && event.Stage == "upstream_sync":
			upstreamSyncCount++
			return upstreamSyncCount > 10
		case event.Source == "upstream" || event.Version == "":
			advisoryCount++
			return advisoryCount > 16
		default:
			return false
		}
	})
	if len(next) > eventLimit {
		remaining := eventLimit
		protected := 0
		for _, event := range next {
			if event.Source != "release" || event.Version == "" || event.Stage == "workflow" {
				protected++
			}
		}
		remaining -= protected
		next = slices.DeleteFunc(next, func(event Event) bool {
			if event.Source != "release" || event.Version == "" || event.Stage == "workflow" {
				return false
			}
			remaining--
			return remaining < 0
		})
		next = slices.Clip(next[:min(len(next), eventLimit)])
	}
	if err := writeAtomicJSON(a.eventPath(), next); err != nil {
		log.Print("could not persist updater history")
	}
	a.events = next
}

func (a *Agent) loadEvents() {
	a.events = []Event{}
	file, err := os.Open(a.eventPath())
	if err != nil {
		return
	}
	defer func() { _ = file.Close() }()
	var events []Event
	if DecodeJSON(file, &events) == nil && len(events) <= eventLimit && events != nil {
		a.events = events
	}
}

func (a *Agent) installEvent(job journal, stage, status, message string) {
	a.recordEvents(Event{
		ID: "install:" + job.ID + ":" + stage + ":" + status, Source: "install", Version: job.Version,
		OperationID: job.ID, Stage: stage, Status: status, Message: message, OccurredAt: time.Now().UTC(),
	})
}

func (a *Agent) blockingEvent(current string, offered *Release, operation *Operation) *Event {
	if operation != nil && (operation.Phase == "failed" || operation.Phase == "rollback_failed" || operation.Phase == "rolled_back") &&
		(newerVersion(operation.Version, current) || operation.Version == current) {
		return &Event{Source: "install", Version: operation.Version, OperationID: operation.ID,
			Stage: operation.Phase, Status: "failed", Message: operation.Message, OccurredAt: operation.StartedAt}
	}
	a.eventsMu.Lock()
	defer a.eventsMu.Unlock()
	seen := make(map[string]bool)
	for _, event := range a.events {
		if event.Source != "release" || event.Stage != "workflow" || seen[event.Version] {
			continue
		}
		seen[event.Version] = true
		if event.Status == "failed" && newerVersion(event.Version, current) &&
			(offered == nil || newerVersion(event.Version, offered.Version)) {
			for _, stage := range a.events {
				if stage.OperationID == event.OperationID && stage.Status == "failed" && stage.Stage != "workflow" {
					return &stage
				}
			}
			return &event
		}
	}
	for _, event := range a.events {
		if event.Source != "upstream" || event.Stage != "upstream_sync" {
			continue
		}
		switch event.Status {
		case "succeeded":
			return nil
		case "failed":
			for _, step := range a.events {
				if step.OperationID == event.OperationID && step.Status == "failed" && (step.Stage == "upstream_prepare" || step.Stage == "upstream_push") {
					return &step
				}
			}
			return &event
		}
	}
	return nil
}
